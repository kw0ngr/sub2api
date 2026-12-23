package service

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultDebugTraceMaxEntries = 1000
	defaultDebugTraceTTL        = 15 * time.Minute
)

type DebugTrace struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`

	RequestID        string `json:"request_id,omitempty"`
	ClientRequestID  string `json:"client_request_id,omitempty"`
	Method           string `json:"method,omitempty"`
	Path             string `json:"path,omitempty"`
	InboundEndpoint  string `json:"inbound_endpoint,omitempty"`
	UpstreamEndpoint string `json:"upstream_endpoint,omitempty"`

	UserID    *int64 `json:"user_id,omitempty"`
	APIKeyID  *int64 `json:"api_key_id,omitempty"`
	AccountID *int64 `json:"account_id,omitempty"`
	GroupID   *int64 `json:"group_id,omitempty"`

	Platform      string `json:"platform,omitempty"`
	Model         string `json:"model,omitempty"`
	UpstreamModel string `json:"upstream_model,omitempty"`
	Stream        bool   `json:"stream"`
	UserAgent     string `json:"user_agent,omitempty"`

	StatusCode         int    `json:"status_code"`
	UpstreamStatusCode *int   `json:"upstream_status_code,omitempty"`
	ErrorType          string `json:"error_type,omitempty"`
	ErrorCode          string `json:"error_code,omitempty"`
	ErrorMessage       string `json:"error_message,omitempty"`

	ReasonCode string `json:"reason_code,omitempty"`
	ReasonHint string `json:"reason_hint,omitempty"`

	RequestBodyBytes            *int     `json:"request_body_bytes,omitempty"`
	RequestBodyPreviewJSON      *string  `json:"request_body_preview_json,omitempty"`
	RequestBodyPreviewStrategy  string   `json:"request_body_preview_strategy,omitempty"`
	RequestBodyPreviewTruncated bool     `json:"request_body_preview_truncated,omitempty"`
	RequestBodyTruncatedPaths   []string `json:"request_body_truncated_paths,omitempty"`

	ResponseBodyPreview   *string `json:"response_body_preview,omitempty"`
	ResponseBodyTruncated bool    `json:"response_body_truncated,omitempty"`
	RequestHeadersJSON    *string `json:"request_headers_json,omitempty"`

	FallbackTriggered  bool   `json:"fallback_triggered"`
	AccountSwitchCount *int   `json:"account_switch_count,omitempty"`
	SchedulerLayer     string `json:"scheduler_layer,omitempty"`
	StickySessionHit   *bool  `json:"sticky_session_hit,omitempty"`
	StickyPreviousHit  *bool  `json:"sticky_previous_hit,omitempty"`

	AuthLatencyMs      *int64 `json:"auth_latency_ms,omitempty"`
	RoutingLatencyMs   *int64 `json:"routing_latency_ms,omitempty"`
	UpstreamLatencyMs  *int64 `json:"upstream_latency_ms,omitempty"`
	ResponseLatencyMs  *int64 `json:"response_latency_ms,omitempty"`
	TimeToFirstTokenMs *int64 `json:"time_to_first_token_ms,omitempty"`

	UpstreamErrors []*OpsUpstreamErrorEvent `json:"upstream_errors,omitempty"`
}

type DebugTraceFilter struct {
	Limit        int
	RequestID    string
	Path         string
	Platform     string
	ReasonCode   string
	AccountID    *int64
	OnlyErrors   bool
	OnlyFallback bool
}

type debugTraceEntry struct {
	id        string
	createdAt time.Time
	data      []byte
}

func (e debugTraceEntry) size() int {
	return cap(e.data) + len(e.id)
}

type debugTraceStore struct {
	mu         sync.RWMutex
	items      []debugTraceEntry
	maxEntries int
	maxBytes   int
	usedBytes  int
	ttl        time.Duration
	seq        atomic.Uint64
}

func newDebugTraceStore(maxEntries int, ttl time.Duration) *debugTraceStore {
	if maxEntries <= 0 {
		maxEntries = defaultDebugTraceMaxEntries
	}
	if ttl <= 0 {
		ttl = defaultDebugTraceTTL
	}
	return &debugTraceStore{
		items:      make([]debugTraceEntry, 0, maxEntries),
		maxEntries: maxEntries,
		maxBytes:   32 << 20,
		ttl:        ttl,
	}
}

var defaultDebugTraceStore = newDebugTraceStore(defaultDebugTraceMaxEntries, defaultDebugTraceTTL)

func RecordDebugTrace(trace *DebugTrace) {
	defaultDebugTraceStore.Add(trace)
}

func GetDebugTrace(id string) (*DebugTrace, bool) {
	return defaultDebugTraceStore.Get(id)
}

func ListDebugTraces(filter DebugTraceFilter) []*DebugTrace {
	return defaultDebugTraceStore.List(filter)
}

func ResetDebugTraceStoreForTest() {
	defaultDebugTraceStore = newDebugTraceStore(defaultDebugTraceMaxEntries, defaultDebugTraceTTL)
}

func (s *debugTraceStore) Add(trace *DebugTrace) {
	if s == nil || trace == nil {
		return
	}
	entry := *trace
	now := time.Now()
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = now
	}
	if now.Sub(entry.CreatedAt) >= s.ttl {
		return
	}
	if strings.TrimSpace(entry.ID) == "" {
		entry.ID = "dbg_" + strconv.FormatUint(s.seq.Add(1), 10)
	}

	// 重试落库仍需原始事件，调试缓存只保留元数据和独立的预览。
	entry.UpstreamErrors = make([]*OpsUpstreamErrorEvent, 0, len(trace.UpstreamErrors))
	for _, event := range trace.UpstreamErrors {
		if event == nil {
			continue
		}
		meta := *event
		meta.UpstreamRequestBody = ""
		meta.UpstreamResponseBody = ""
		entry.UpstreamErrors = append(entry.UpstreamErrors, &meta)
	}
	// 序列化切断子串对大请求缓冲区的引用，按实际缓冲区容量限制缓存。
	data, err := json.Marshal(&entry)
	if err != nil {
		return
	}
	item := debugTraceEntry{id: strings.Clone(entry.ID), createdAt: entry.CreatedAt, data: data}
	if item.size() > s.maxBytes {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) == 0 {
		time.AfterFunc(min(s.ttl, time.Minute), s.expire)
	}
	for len(s.items) >= s.maxEntries || s.usedBytes+item.size() > s.maxBytes {
		s.usedBytes -= s.items[0].size()
		s.items = slices.Delete(s.items, 0, 1)
	}
	s.items = append(s.items, item)
	s.usedBytes += item.size()
}

func (s *debugTraceStore) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.items = slices.DeleteFunc(s.items, func(item debugTraceEntry) bool {
		if now.Sub(item.createdAt) < s.ttl {
			return false
		}
		s.usedBytes -= item.size()
		return true
	})
	if len(s.items) > 0 {
		time.AfterFunc(min(s.ttl, time.Minute), s.expire)
	}
}

func (s *debugTraceStore) Get(id string) (*DebugTrace, bool) {
	if s == nil || strings.TrimSpace(id) == "" {
		return nil, false
	}
	items := s.list(DebugTraceFilter{Limit: 1}, id)
	if len(items) == 0 {
		return nil, false
	}
	return items[0], true
}

func (s *debugTraceStore) List(filter DebugTraceFilter) []*DebugTrace {
	return s.list(filter, "")
}

func (s *debugTraceStore) list(filter DebugTraceFilter, id string) []*DebugTrace {
	if s == nil {
		return nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}

	s.mu.RLock()
	items := slices.Clone(s.items)
	s.mu.RUnlock()
	now := time.Now()
	result := make([]*DebugTrace, 0, min(limit, len(items)))
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if now.Sub(item.createdAt) >= s.ttl || (id != "" && id != item.id) {
			continue
		}
		var trace DebugTrace
		if json.Unmarshal(item.data, &trace) == nil && matchDebugTraceFilter(&trace, filter) {
			result = append(result, &trace)
		}
		if len(result) == limit {
			break
		}
	}
	return result
}

func matchDebugTraceFilter(item *DebugTrace, filter DebugTraceFilter) bool {
	if item == nil {
		return false
	}
	if filter.OnlyErrors && item.StatusCode < 400 && len(item.UpstreamErrors) == 0 {
		return false
	}
	if filter.OnlyFallback && !item.FallbackTriggered {
		return false
	}
	if requestID := strings.TrimSpace(filter.RequestID); requestID != "" {
		if item.RequestID != requestID && item.ClientRequestID != requestID {
			return false
		}
	}
	if path := strings.TrimSpace(filter.Path); path != "" && !strings.Contains(strings.ToLower(item.Path), strings.ToLower(path)) {
		return false
	}
	if platform := strings.TrimSpace(filter.Platform); platform != "" && !strings.EqualFold(item.Platform, platform) {
		return false
	}
	if reason := strings.TrimSpace(filter.ReasonCode); reason != "" && !strings.EqualFold(item.ReasonCode, reason) {
		return false
	}
	if filter.AccountID != nil {
		if item.AccountID == nil || *item.AccountID != *filter.AccountID {
			return false
		}
	}
	return true
}
