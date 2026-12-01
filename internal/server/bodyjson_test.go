package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestChatNonJSONBodyRejectedLocally 入站 body 不是 JSON 时由网关自己 400：
// 畸形体不再转给上游换回一句 11101（看不出是谁发的），且不为这次请求打上游。
func TestChatNonJSONBodyRejectedLocally(t *testing.T) {
	calls := 0
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		return 200, sseOK, true
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})

	// 现场形态：客户端把整段 HTTP 请求行当 body 发了。
	bad := "POST /v2/chat/completions HTTP/1.1\r\nHost: example\r\n\r\n{}"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(bad)))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d body=%s (畸形 JSON 必须本地 400)", rec.Code, rec.Body)
	}
	if calls != 0 {
		t.Errorf("upstream calls=%d want 0（畸形体不应打上游、不应扣积分）", calls)
	}
	if !strings.Contains(rec.Body.String(), "not valid JSON") {
		t.Errorf("body=%s 应说明不是合法 JSON", rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "POST /v2/chat") {
		t.Errorf("body=%s 应回显开头片段，方便定位发送方", rec.Body)
	}
}

// TestChatBOMJSONStillForwarded 带 UTF-8 BOM 的合法 JSON 不能被误判成畸形体。
func TestChatBOMJSONStillForwarded(t *testing.T) {
	calls := 0
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		return 200, sseOK, true
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})

	body := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"model":"glm-5.2","messages":[]}`)...)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body)))

	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s (BOM + 合法 JSON 必须照常转发)", rec.Code, rec.Body)
	}
	if calls != 1 {
		t.Errorf("upstream calls=%d want 1", calls)
	}
}
