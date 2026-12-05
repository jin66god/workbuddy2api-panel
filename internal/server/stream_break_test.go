package server

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// breakingReader 先吐出已读到的字节，再返回错误——模拟「上游 200 之后把流剪断」。
type breakingReader struct {
	data []byte
	err  error
}

func (r *breakingReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func newBreakUpstream(body string) *upstream.Client {
	return &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(&breakingReader{data: []byte(body), err: errors.New("upstream connection reset")}),
			}, nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
}

// TestStreamUpstreamBreakAfter200IsStreamError 客户端未断开时，上游半途断流
// 必须记 502 stream_error：不能记成 Interrupted，更不能给账号记成功/绑粘性。
func TestStreamUpstreamBreakAfter200IsStreamError(t *testing.T) {
	const first = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"
	up := newBreakUpstream(first)
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	reqLog := reqlog.New(reqlog.Config{})
	bs := newBindStore()
	sess := session.New(session.Config{
		Store:              bs,
		Available:          func() []string { return []string{"u1"} },
		AvailableForModel:  func(string) []string { return []string{"u1"} },
		AssignableForModel: func(string) []string { return []string{"u1"} },
	})
	h := NewHandler(Config{Pool: p, Upstream: up, RequestLog: reqLog, Session: sess})

	body := `{"model":"glm-5.2","stream":true,"messages":[{"role":"system","content":"s"},{"role":"user","content":"u"}]}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))

	s := reqLog.Snapshot()
	if len(s.Recent) != 1 {
		t.Fatalf("recent = %d want 1", len(s.Recent))
	}
	ev := s.Recent[0]
	// 响应头已按 200 发出，reqlog 的 status 是真实 HTTP 码；失败归因靠 outcome。
	// stdout 流水行用 st.status=502 标记「上游在 200 之后中断」供运维检索。
	if ev.Status != http.StatusOK || ev.Outcome != reqlog.OutcomeStreamError || ev.OK {
		t.Fatalf("event = status %d outcome %q ok=%v; want 200 stream_error ok=false", ev.Status, ev.Outcome, ev.OK)
	}
	if st := p.List()[0]; st.SuccessCount != 0 || st.ErrTotal != 0 {
		t.Fatalf("success_count=%d err_total=%d; 上游断流既不应记成功也不应罚号", st.SuccessCount, st.ErrTotal)
	}
}

// TestStreamToolCallsWithoutUsageIsInterrupted 见过 tool_calls 分片但末帧 usage
// 始终没到：客户端拿到的参数可能半截，记账必须是 interrupted 而不是 success。
func TestStreamToolCallsWithoutUsageIsInterrupted(t *testing.T) {
	const sse = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"f\",\"arguments\":\"{\\\"a\\\":\"}}]}}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, sse, true })
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	reqLog := reqlog.New(reqlog.Config{})
	h := NewHandler(Config{Pool: p, Upstream: up, RequestLog: reqLog})

	body := `{"model":"glm-5.2","stream":true,"messages":[]}`
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))

	s := reqLog.Snapshot()
	if len(s.Recent) != 1 {
		t.Fatalf("recent = %d want 1", len(s.Recent))
	}
	if ev := s.Recent[0]; ev.Outcome != reqlog.OutcomeInterrupted || ev.Status != http.StatusOK {
		t.Fatalf("event = status %d outcome %q; want 200 interrupted", ev.Status, ev.Outcome)
	}
}

// TestStreamToolCallsExplicitNoUsageStaysSuccess 客户端显式关闭 include_usage 时，
// 没有 usage 是预期行为，不能误判成「被剪断」。
func TestStreamToolCallsExplicitNoUsageStaysSuccess(t *testing.T) {
	const sse = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"f\",\"arguments\":\"{}\"}}]}}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, sse, true })
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	reqLog := reqlog.New(reqlog.Config{})
	h := NewHandler(Config{Pool: p, Upstream: up, RequestLog: reqLog})

	body := `{"model":"glm-5.2","stream":true,"stream_options":{"include_usage":false},"messages":[]}`
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))

	s := reqLog.Snapshot()
	if len(s.Recent) != 1 || s.Recent[0].Outcome != reqlog.OutcomeSuccess {
		t.Fatalf("event = %+v; 显式关闭 usage 应仍是 success", s.Recent)
	}
}

// TestHealthzAuthProbe 认证债务探针：无死号 200，出现「重登能救」的禁用号转 503。
func TestHealthzAuthProbe(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: newFakeUpstream(t, func(string) (int, string, bool) { return 200, sseOK, true })})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz/auth", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthy probe = %d want 200 (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"reauth_required":0`) {
		t.Fatalf("body = %s", rec.Body.String())
	}

	p.Disable("u1", "refresh session dead")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz/auth", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("reauth probe = %d want 503 (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"reauth_required":1`) {
		t.Fatalf("body = %s", rec.Body.String())
	}

	// /healthz 主探针仍只按可达性给 200/503，但要把同一个数字带出来。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if !strings.Contains(rec.Body.String(), `"reauth_required":1`) {
		t.Fatalf("/healthz body = %s", rec.Body.String())
	}
}
