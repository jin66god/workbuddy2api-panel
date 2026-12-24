package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

// orphanOnlySSE 构造一条只含孤立 DSML 闭合标记、没有可见正文与工具调用的上游 SSE。
func orphanOnlySSE(content string) string {
	var sb strings.Builder
	sb.WriteString(`data: {"id":"resp-1","object":"chat.completion.chunk","created":1,"model":"glm-5.2","choices":[{"index":0,"delta":{"role":"assistant"}}]}` + "\n\n")
	b, _ := json.Marshal(map[string]any{
		"id": "resp-1", "object": "chat.completion.chunk", "created": 1, "model": "glm-5.2",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": content}}},
	})
	sb.WriteString("data: " + string(b) + "\n\n")
	b, _ = json.Marshal(map[string]any{
		"id": "resp-1", "object": "chat.completion.chunk", "created": 1, "model": "glm-5.2",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
	})
	sb.WriteString("data: " + string(b) + "\n\n")
	sb.WriteString("data: [DONE]\n\n")
	return sb.String()
}

func TestChatOrphanMarkupOnlyStreamFails(t *testing.T) {
	const pipe = "\uFF5C\uFF5C"
	orphan := "\n</" + pipe + "DSML" + pipe + " invoke>\n</" + pipe + "DSML" + pipe + " calls>"

	rlog := reqlog.New(reqlog.Config{})
	t.Cleanup(rlog.Close)
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, orphanOnlySSE(orphan), true })
	h := NewHandler(Config{Pool: p, Upstream: up, RequestLog: rlog})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","stream":true,"messages":[{"role":"user","content":"hi"}]}`)))
	body := rec.Body.String()
	if strings.Contains(body, pipe) {
		t.Fatalf("响应流仍残留 DSML 标记: %s", body)
	}
	if strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("残缺流不应提前发 finish_reason=stop: %s", body)
	}
	if !strings.Contains(body, "upstream_parse") || !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("应写出 upstream_parse 错误帧与 [DONE]: %s", body)
	}
	snap := rlog.Snapshot()
	if len(snap.Recent) != 1 || snap.Recent[0].Outcome != reqlog.OutcomeStreamError {
		t.Fatalf("请求记录应记 stream_error: %+v", snap.Recent)
	}
	if st, ok := p.Status("u1"); !ok || st.Cooling {
		t.Fatalf("模型偶发的孤立标记不应冷却账号: %+v", st)
	}
}

func TestChatOrphanMarkupOnlyNonStreamReturns502(t *testing.T) {
	const pipe = "\uFF5C\uFF5C"
	orphan := "\n</" + pipe + "DSML" + pipe + " invoke>\n</" + pipe + "DSML" + pipe + " calls>"

	rlog := reqlog.New(reqlog.Config{})
	t.Cleanup(rlog.Close)
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, orphanOnlySSE(orphan), true })
	h := NewHandler(Config{Pool: p, Upstream: up, RequestLog: rlog})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","stream":false,"messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("非流式应回 502: code=%d body=%s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "orphan native tool call") {
		t.Fatalf("502 应说明原因: %s", rec.Body)
	}
	snap := rlog.Snapshot()
	if len(snap.Recent) != 1 || snap.Recent[0].Outcome != reqlog.OutcomeHTTPError {
		t.Fatalf("请求记录应记 http_error: %+v", snap.Recent)
	}
}

func TestChatOrphanMarkupWithProseCompletes(t *testing.T) {
	const pipe = "\uFF5C\uFF5C"
	content := "已完成检查。\n</" + pipe + "DSML" + pipe + " invoke>\n</" + pipe + "DSML" + pipe + " calls>"

	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, orphanOnlySSE(content), true })
	h := NewHandler(Config{Pool: p, Upstream: up})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","stream":true,"messages":[{"role":"user","content":"hi"}]}`)))
	body := rec.Body.String()
	if strings.Contains(body, pipe) {
		t.Fatalf("响应流仍残留 DSML 标记: %s", body)
	}
	if !strings.Contains(body, "已完成检查。") || !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("含可见正文时应正常收尾: %s", body)
	}
}
