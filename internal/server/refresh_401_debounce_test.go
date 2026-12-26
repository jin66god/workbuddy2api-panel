package server

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// 刷新后重发仍返回 401：同一组令牌进入 60 秒防抖，后续请求不再触发按需刷新。
func TestGateway401RefreshDebounced(t *testing.T) {
	up := &gateway401Upstream{mode: "ok"}
	h, a := newGateway401Handler(t, up)

	doGateway401Chat(t, h)
	chat1, n1 := up.counts()
	if n1 != 1 {
		t.Fatalf("第一轮应刷新 1 次，实际 refreshN=%d", n1)
	}
	for i := 0; i < 3; i++ {
		doGateway401Chat(t, h)
	}
	chat2, n2 := up.counts()
	if n2 != n1 {
		t.Fatalf("防抖窗口内不应再次按需刷新：refreshN %d → %d", n1, n2)
	}
	if chat2 <= chat1 {
		t.Fatalf("应继续发生 chat 请求：chatN %d → %d", chat1, chat2)
	}
	st, ok := h.cfg.Pool.Status(a.UID)
	if !ok {
		t.Fatal("账号应仍在池中")
	}
	if st.Disabled || st.AuthRejected {
		t.Fatalf("防抖软冷却不应把号判死：disabled=%v auth_rejected=%v", st.Disabled, st.AuthRejected)
	}
}

// staleRefreshUpstream 第 1 次 chat 返回网关 401 的同时把账号令牌换成新值
// （模拟另一并发请求已刷新过），第 2 次 chat 期望带着新令牌来并返回 200。
type staleRefreshUpstream struct {
	mu       sync.Mutex
	a        *auth.Auth
	chatN    int
	refreshN int
	seenAuth []string
}

func (u *staleRefreshUpstream) client() *upstream.Client {
	return &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/refresh") {
				u.mu.Lock()
				u.refreshN++
				u.mu.Unlock()
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"code":0,"msg":"ok","data":{"accessToken":"at-3rd","refreshToken":"rt-3rd","expiresIn":3600}}`))}, nil
			}
			u.mu.Lock()
			u.chatN++
			n := u.chatN
			u.seenAuth = append(u.seenAuth, r.Header.Get("Authorization"))
			u.mu.Unlock()
			if n == 1 {
				u.a.Lock()
				u.a.AccessToken = "at-concurrent"
				u.a.RefreshToken = "rt-concurrent"
				u.a.Unlock()
				return &http.Response{StatusCode: 401, Header: http.Header{"Content-Type": []string{"text/html"}},
					Body: io.NopCloser(strings.NewReader(gateway401HTML))}, nil
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader(sseOK))}, nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
}

// 并发空窗：401 回来时账号令牌已被别的请求换新 → 不再刷新，直接用新令牌原位重发一次。
func TestGateway401StaleTokenRetriesNewTokenWithoutRefresh(t *testing.T) {
	a := &auth.Auth{UID: "stale1", AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: 9999999999}
	u := &staleRefreshUpstream{a: a}
	h := NewHandler(Config{Pool: testPoolWith(a), Upstream: u.client(), MaxRotate: 1})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		bytes.NewReader([]byte(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.refreshN != 0 {
		t.Fatalf("令牌已被并发刷新时不应再触发刷新，refreshN=%d", u.refreshN)
	}
	if u.chatN != 2 {
		t.Fatalf("应原位重发一次，chatN=%d", u.chatN)
	}
	if len(u.seenAuth) != 2 || u.seenAuth[0] != "Bearer at-old" || u.seenAuth[1] != "Bearer at-concurrent" {
		t.Fatalf("重发应换用新令牌，实际 Authorization=%v", u.seenAuth)
	}
}
