package upstream

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestBillingDomainFollowsRequestHost 计费类请求的 X-Domain 必须与请求实际落点同域。
//
// 老账号文件里 domain 常写着 www.codebuddy.cn，而 billing base 早已统一到
// www.workbuddy.cn（真机样本这个头也是 www.workbuddy.cn）。继续按 auth domain 发
// 就是「头与请求打架」，比缺头更容易被识别。
func TestBillingDomainFollowsRequestHost(t *testing.T) {
	c := &Client{ChatBaseCN: "https://www.workbuddy.cn", BillingBaseCN: "https://www.workbuddy.cn"}
	a := &auth.Auth{AccessToken: "at", UID: "u1", Domain: "www.codebuddy.cn"}
	req := httptest.NewRequest(http.MethodPost, "https://www.workbuddy.cn/v2/billing/meter/x", nil)
	c.BillingHeaders(req, a)
	if got := req.Header.Get("X-Domain"); got != "www.workbuddy.cn" {
		t.Fatalf("X-Domain=%q want www.workbuddy.cn（与请求落点同域）", got)
	}
}

// TestMPPathDropsDesktopOnlyHeaders 小程序口径不带桌面端专属头：
// X-Client-* 三头与 X-Request-ID 都要撤掉，只剩平台段。
func TestMPPathDropsDesktopOnlyHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Write([]byte(`{"code":0,"msg":"OK","data":{"tasks":[]}}`))
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	a := &auth.Auth{AccessToken: "at", UID: "u1", Domain: "www.workbuddy.cn"}
	if _, err := c.growthJSONMP(a, http.MethodGet, "/activity/growth/tasks", nil); err != nil {
		t.Fatalf("growthJSONMP: %v", err)
	}
	if v := got.Get("X-Client-Platform"); v != mpPlatform {
		t.Errorf("X-Client-Platform=%q want %q", v, mpPlatform)
	}
	for _, k := range []string{"X-Client-Version", "X-Client-Product", "X-Request-ID"} {
		if v := got.Get(k); v != "" {
			t.Errorf("小程序口径不该带 %s=%q", k, v)
		}
	}
}
