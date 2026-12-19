package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type drainTestUpstream struct {
	HTTPUpstream
	cancel  context.CancelFunc
	stall   bool
	noUsage bool
	healthy bool
}

func (u drainTestUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		_, _ = io.WriteString(pw, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"OK\"}\n\n")
		if u.cancel != nil {
			u.cancel()
		}
		if u.stall {
			if !u.noUsage {
				_, _ = io.WriteString(pw, "data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n")
			}
			select {
			case <-req.Context().Done():
				_ = pw.CloseWithError(req.Context().Err())
			case <-time.After(7 * time.Second):
			}
			return
		}
		delay := 25 * time.Millisecond
		if u.healthy {
			delay = 5500 * time.Millisecond
		}
		select {
		case <-req.Context().Done():
			_ = pw.CloseWithError(req.Context().Err())
		case <-time.After(delay):
			_, _ = io.WriteString(pw, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":2}}}\n\n")
		}
	}()
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: pr}, nil
}

func TestOpenAIResponsesBoundedDrain(t *testing.T) {
	for _, mode := range []string{"terminal", "context", "writer", "writer_no_usage", "healthy"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			const body = `{"model":"gpt-6.3-astra","input":"hi","stream":true}`
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body)).WithContext(ctx)
			up := drainTestUpstream{cancel: cancel, stall: mode != "terminal"}
			cfg := &config.Config{}
			if mode == "healthy" {
				up = drainTestUpstream{healthy: true}
			}
			if mode == "writer" || mode == "writer_no_usage" {
				up.cancel = nil
				up.noUsage = mode == "writer_no_usage"
				cfg.Gateway.StreamKeepaliveInterval = 1
				c.Writer = &failingGinWriter{ResponseWriter: c.Writer, failAfter: 0}
			}
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: up}
			a := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test"}}
			start := time.Now()
			result, err := svc.Forward(ctx, c, a, []byte(body))
			elapsed := time.Since(start)
			require.Equal(t, !up.healthy, OpenAIClientDisconnected(c))
			if up.noUsage {
				require.NoError(t, ctx.Err())
				require.Nil(t, result)
				require.ErrorIs(t, err, context.Canceled)
				require.InDelta(t, 5, elapsed.Seconds(), .5)
				return
			}
			require.NoError(t, err)
			require.Equal(t, !up.healthy, result.ClientDisconnect)
			require.Equal(t, 3, result.Usage.InputTokens)
			require.Equal(t, 2, result.Usage.OutputTokens)
			if up.healthy {
				require.Greater(t, elapsed, 5*time.Second)
			} else if up.stall {
				require.InDelta(t, 5, elapsed.Seconds(), .5)
			} else {
				require.Less(t, elapsed, time.Second)
			}
		})
	}
}

func TestOpenAIStreamDrainScope(t *testing.T) {
	for _, tc := range []struct {
		platform string
		stream   bool
	}{
		{PlatformGemini, true}, {PlatformOpenAI, false},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := httptest.NewRequest("POST", "/v1/responses", nil)
		got, stop := bindOpenAIStreamDrain(req.Context(), c, &Account{Platform: tc.platform}, req, tc.stream)
		stop()
		require.Same(t, req, got)
		require.Nil(t, openAIDrainForRequest(c))
	}
	require.ErrorIs(t, openAIDrainResultError(&OpenAIUsage{}), context.Canceled)
	require.NoError(t, openAIDrainResultError(&OpenAIUsage{InputTokens: 1}))
}
