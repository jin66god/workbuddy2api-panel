package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

// 流式响应以异常终态 finish_reason 收尾（abort/aborted/error/network_error）时，
// 日志必须归为 stream_error（客户端还在）或 interrupted（客户端已走），不能落到
// default 被记成 success；HTTP 200 与已透传的 SSE 字节保持不变。
func TestStreamAbnormalFinishIsNotSuccess(t *testing.T) {
	for _, finish := range []string{"abort", "aborted", "error", "network_error", "stop", "length"} {
		t.Run(finish, func(t *testing.T) {
			sse := `data: {"id":"demo","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"partial"}}]}` + "\n\n" +
				`data: {"id":"demo","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"` + finish + `"}],"usage":{"prompt_tokens":12,"completion_tokens":1,"total_tokens":13}}` + "\n\ndata: [DONE]\n\n"
			calls := 0
			up := newFakeUpstream(t, func(string) (int, string, bool) { calls++; return http.StatusOK, sse, true })
			reqLog := reqlog.New(reqlog.Config{})
			t.Cleanup(reqLog.Close)
			h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "fixture", ExpiresAt: 9999999999}), Upstream: up, RequestLog: reqLog})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
				strings.NewReader(`{"model":"glm-5.2","stream":true,"messages":[{"role":"user","content":"synthetic"}]}`)))
			abnormal := finish == "abort" || finish == "aborted" || finish == "error" || finish == "network_error"
			if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), "data: [DONE]") != 1 ||
				!strings.Contains(rec.Body.String(), `"finish_reason":"`+finish+`"`) || calls != 1 {
				t.Fatalf("wire status=%d calls=%d body=%s", rec.Code, calls, rec.Body)
			}
			recent := reqLog.Snapshot().Recent
			expected := reqlog.OutcomeSuccess
			if abnormal {
				expected = reqlog.OutcomeStreamError
			}
			if abnormal {
				if len(recent) != 1 || recent[0].FinishReason != finish {
					t.Fatalf("finish_reason=%q want %q (recent=%+v)", recent[0].FinishReason, finish, recent)
				}
			}
			if len(recent) != 1 || recent[0].Status != http.StatusOK || recent[0].Outcome != expected || recent[0].OK == abnormal {
				t.Fatalf("request result=%+v, want HTTP 200 outcome=%s", recent, expected)
			}
		})
	}
}
