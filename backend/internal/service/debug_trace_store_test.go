//go:build unit

package service

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDebugTraceStore_ListNewestFirstWithFilters(t *testing.T) {
	store := newDebugTraceStore(4, time.Hour)

	firstAccount := int64(1)
	secondAccount := int64(2)
	store.Add(&DebugTrace{RequestID: "req-1", Platform: PlatformOpenAI, StatusCode: 200, AccountID: &firstAccount, CreatedAt: time.Now().Add(-2 * time.Minute)})
	store.Add(&DebugTrace{RequestID: "req-2", Platform: PlatformOpenAI, StatusCode: 502, ReasonCode: "fallback_exhausted", FallbackTriggered: true, AccountID: &secondAccount, CreatedAt: time.Now().Add(-time.Minute)})
	store.Add(&DebugTrace{RequestID: "req-3", Platform: PlatformAnthropic, StatusCode: 429, ReasonCode: "upstream_rate_limited", FallbackTriggered: true, AccountID: &firstAccount, CreatedAt: time.Now()})

	items := store.List(DebugTraceFilter{Limit: 10, OnlyErrors: true})
	require.Len(t, items, 2)
	require.Equal(t, "req-3", items[0].RequestID)
	require.Equal(t, "req-2", items[1].RequestID)

	filtered := store.List(DebugTraceFilter{
		Limit:        10,
		OnlyErrors:   true,
		Platform:     PlatformOpenAI,
		OnlyFallback: true,
		ReasonCode:   "fallback_exhausted",
		AccountID:    &secondAccount,
	})
	require.Len(t, filtered, 1)
	require.Equal(t, "req-2", filtered[0].RequestID)

	got, ok := store.Get(items[0].ID)
	require.True(t, ok)
	require.Equal(t, "req-3", got.RequestID)
}

func TestDebugTraceStore_RetryStorm(t *testing.T) {
	store := newDebugTraceStore(1000, 15*time.Minute)
	body := strings.Repeat("x", 253400)
	event := &OpsUpstreamErrorEvent{UpstreamRequestBody: body, UpstreamResponseBody: body, UpstreamStatusCode: 503}
	preview := `{"model":"test"}`
	trace := &DebugTrace{
		RequestBodyPreviewJSON: &preview,
		UpstreamErrors:         []*OpsUpstreamErrorEvent{event, event, event, event},
	}
	for i := 0; i < 687; i++ {
		store.Add(trace)
	}
	require.Len(t, store.items, 687)
	require.Less(t, store.usedBytes, 1<<20)
	require.Equal(t, body, event.UpstreamRequestBody)
	require.Equal(t, body, event.UpstreamResponseBody)
	got, ok := store.Get("dbg_687")
	require.True(t, ok)
	require.Equal(t, preview, *got.RequestBodyPreviewJSON)
	require.Len(t, got.UpstreamErrors, 4)
	for _, e := range got.UpstreamErrors {
		require.Empty(t, e.UpstreamRequestBody)
		require.Empty(t, e.UpstreamResponseBody)
		require.Equal(t, 503, e.UpstreamStatusCode)
	}
	got.UpstreamErrors[0].UpstreamStatusCode = 200
	require.Equal(t, 503, store.List(DebugTraceFilter{OnlyErrors: true})[0].UpstreamErrors[0].UpstreamStatusCode)
	t.Logf("687 traces, 2748 attempts: retained payload %d bytes", store.usedBytes)
}

func TestDebugTraceStore_ExpiresWithoutTraffic(t *testing.T) {
	store := newDebugTraceStore(2, 100*time.Millisecond)
	store.Add(&DebugTrace{ID: "old", CreatedAt: time.Now().Add(-time.Hour)})
	require.Empty(t, store.items)
	store.Add(&DebugTrace{ID: "live"})
	_, ok := store.Get("live")
	require.True(t, ok)
	require.Eventually(t, func() bool {
		store.mu.RLock()
		defer store.mu.RUnlock()
		return len(store.items) == 0 && store.usedBytes == 0 && store.items[:1][0].data == nil
	}, 2*time.Second, 10*time.Millisecond)
	_, ok = store.Get("live")
	require.False(t, ok)
}

func TestDebugTraceStore_EvictsByCountAndBytes(t *testing.T) {
	store := newDebugTraceStore(2, time.Hour)
	require.Equal(t, 32<<20, store.maxBytes)
	for _, id := range []string{"a", "b", "c"} {
		store.Add(&DebugTrace{ID: id})
	}
	_, ok := store.Get("a")
	require.False(t, ok)
	require.Len(t, store.items, 2)
	store.maxBytes = 1024
	store.Add(&DebugTrace{ID: "d", ErrorMessage: strings.Repeat("x", 700)})
	store.Add(&DebugTrace{ID: "e", ErrorMessage: strings.Repeat("y", 700)})
	store.Add(&DebugTrace{ID: "oversized", ErrorMessage: strings.Repeat("z", 2048)})
	require.Len(t, store.items, 1)
	require.Equal(t, "e", store.items[0].id)
	require.Equal(t, store.items[0].size(), store.usedBytes)
	require.LessOrEqual(t, store.usedBytes, store.maxBytes)
}

func TestDebugTraceStore_ConcurrentReadWrite(t *testing.T) {
	store := newDebugTraceStore(10, time.Minute)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				store.Add(&DebugTrace{ID: "live", StatusCode: 502})
				store.Get("live")
				store.List(DebugTraceFilter{OnlyErrors: true})
			}
		}()
	}
	wg.Wait()
	require.Len(t, store.List(DebugTraceFilter{}), 10)
}
