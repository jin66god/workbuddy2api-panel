package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func TestDeviceTokenPanelAPI(t *testing.T) {
	up := &upstream.Client{}
	p := New(Config{Version: "test", APIKey: "k", Upstream: up, Pool: pool.New("")})
	do := func(method, path, body string, auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth {
			req.Header.Set("Authorization", "Bearer k")
		}
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		p.ServeHTTP(rr, req)
		return rr
	}
	// 未鉴权必须 401。
	if rr := do("PUT", "/panel/api/device_token", `{"token":"v3:abc"}`, false); rr.Code != http.StatusUnauthorized {
		t.Fatalf("no auth code=%d want 401", rr.Code)
	}
	// 全局推送。
	secret := "v3:secret-device-token-123456"
	rr := do("PUT", "/panel/api/device_token", `{"token":"`+secret+`","ttl_seconds":600}`, true)
	if rr.Code != http.StatusOK {
		t.Fatalf("put global code=%d body=%s", rr.Code, rr.Body)
	}
	if strings.Contains(rr.Body.String(), secret) {
		t.Fatal("PUT response must not echo full token")
	}
	// 按号推送。
	rr = do("PUT", "/panel/api/accounts/u1/device_token", `{"token":"v3:per-account-token"}`, true)
	if rr.Code != http.StatusOK {
		t.Fatalf("put per-account code=%d body=%s", rr.Code, rr.Body)
	}
	// 真机 30KB 级令牌（issue 实测 28–38KB）必须能通过推送。
	big := "v3:" + strings.Repeat("D", 30000)
	if rr = do("PUT", "/panel/api/accounts/u2/device_token", `{"token":"`+big+`"}`, true); rr.Code != http.StatusOK {
		t.Fatalf("30KB token push code=%d body=%s", rr.Code, rr.Body)
	}
	if strings.Contains(rr.Body.String(), big) {
		t.Fatal("30KB PUT response must not echo full token")
	}
	// 超过 128KiB 的请求体拒绝。
	tooBig := `{"token":"` + strings.Repeat("x", 129*1024) + `"}`
	if rr = do("PUT", "/panel/api/device_token", tooBig, true); rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized body code=%d want 400", rr.Code)
	}
	// 非法令牌含空格 → 400。
	if rr = do("PUT", "/panel/api/device_token", `{"token":"bad token"}`, true); rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid token code=%d want 400", rr.Code)
	}
	// 单号状态脱敏。
	rr = do("GET", "/panel/api/accounts/u1/device_token", "", true)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"source":"push_per_account"`) {
		t.Fatalf("account status code=%d body=%s", rr.Code, rr.Body)
	}
	if strings.Contains(rr.Body.String(), "per-account-token") {
		t.Fatal("account status leaked token")
	}
	// 全局状态 + 刷新 + 清全部。
	if rr = do("GET", "/panel/api/device_token", "", true); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"pushed_accounts":2`) {
		t.Fatalf("global status code=%d body=%s", rr.Code, rr.Body)
	}
	if rr = do("POST", "/panel/api/device_token/refresh", "", true); rr.Code != http.StatusOK {
		t.Fatalf("refresh code=%d", rr.Code)
	}
	rr = do("DELETE", "/panel/api/device_token?all=1", "", true)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"pushed_accounts":0`) {
		t.Fatalf("delete all code=%d body=%s", rr.Code, rr.Body)
	}
}
