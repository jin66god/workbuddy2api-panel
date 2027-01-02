package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func freeQuotaFakeUpstream(t *testing.T, limitBody string, counters *sync.Map) *upstream.Client {
	t.Helper()
	var mu sync.Mutex
	authorized := false
	return &upstream.Client{
		ChatBaseCN: "https://fake.example",
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			_ = raw
			bump := func(k string) {
				v, _ := counters.LoadOrStore(k, 0)
				counters.Store(k, v.(int)+1)
			}
			switch r.URL.Path {
			case "/v2/chat/rate-limit/progress":
				bump("progress")
				return jsonResp(200, `{"code":0,"data":{"models":[{"model":"deepseek-v4.1-flash","status":"pending_auth","percent":100,"reset_at":1767312000}]}}`), nil
			case "/v2/chat/rate-limit/authorize":
				bump("authorize")
				mu.Lock()
				authorized = true
				mu.Unlock()
				return jsonResp(200, `{"code":0,"data":{"quota":{"model":"deepseek-v4.1-flash","status":"authorized","percent":100,"reset_at":1767312000}}}`), nil
			case "/v2/chat/completions":
				bump("chat")
				mu.Lock()
				ok := authorized
				mu.Unlock()
				if !ok {
					return jsonResp(429, limitBody), nil
				}
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sseOK)),
				}, nil
			default:
				return jsonResp(404, `{"code":404,"msg":"not found"}`), nil
			}
		})},
	}
}

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestChatFreeQuotaCreditFallbackAuthorizesAndRetries(t *testing.T) {
	limitBody := `{"code":6004,"msg":"将在 2027-01-03 00:00:00 UTC+8 重置","displayType":"LIMIT_AUTHORIZE","resetAt":1800000000,"quota":{"model":"deepseek-v4.1-flash","status":"pending_auth","percent":100,"reset_at":1800000000}}`
	counters := &sync.Map{}
	up := freeQuotaFakeUpstream(t, limitBody, counters)
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	p.SetCredits("u1", 500, 0)
	p.SetCreditFloor(100)
	h := NewHandler(Config{Pool: p, Upstream: up, FreeQuotaCreditFallback: true})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"cn:deepseek-v4.1-flash","messages":[]}`))
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	get := func(k string) int {
		v, _ := counters.Load(k)
		if v == nil {
			return 0
		}
		return v.(int)
	}
	if get("chat") != 2 || get("authorize") != 1 {
		t.Fatalf("calls chat=%d authorize=%d progress=%d want chat=2 authorize=1", get("chat"), get("authorize"), get("progress"))
	}
	st, _ := p.Status("u1")
	if st.Cooling || len(st.RateLimitedModels) != 0 {
		t.Fatalf("model cooldown should be cleared after authorize: %+v", st)
	}
}

func TestChatFreeQuotaCreditFallbackOffByDefault(t *testing.T) {
	limitBody := `{"code":6004,"msg":"将在 2027-01-03 00:00:00 UTC+8 重置","displayType":"LIMIT_AUTHORIZE","resetAt":1800000000}`
	counters := &sync.Map{}
	up := freeQuotaFakeUpstream(t, limitBody, counters)
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"cn:deepseek-v4.1-flash","messages":[]}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d body=%s want 400 model_unavailable", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "6004") {
		t.Fatalf("body should carry upstream 6004: %s", rec.Body)
	}
	v, _ := counters.Load("authorize")
	if v != nil {
		t.Fatalf("fallback disabled but authorize called: %v", v)
	}
}
