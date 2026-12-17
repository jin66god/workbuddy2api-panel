package upstream

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 签到族 UA：只有 daily-checkin / checkin-activity-status 两条路径用 Electron 全串
// （CN WorkBuddy/<ver>，GL WorkBuddyAI/<ver> workbuddy-ai/<ver> + Chrome/Electron），
// 其余 billing 仍是 axios 默认串。
func TestCheckinUAAndBillingPathSelection(t *testing.T) {
	c := &Client{GlobalEnabled: true}
	cn := &auth.Auth{Domain: "www.workbuddy.cn"}
	gl := &auth.Auth{Domain: "www.workbuddy.ai"}
	const head = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) "
	const tail = " Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36"
	wantCN := head + "WorkBuddy/5.13.1" + tail
	wantGL := head + "WorkBuddyAI/5.12.5 workbuddy-ai/5.12.5" + tail
	if got := c.checkinUA(cn); got != wantCN {
		t.Fatalf("CN checkinUA=%q want %q", got, wantCN)
	}
	if got := c.checkinUA(gl); got != wantGL {
		t.Fatalf("GL checkinUA=%q want %q", got, wantGL)
	}
	for path, want := range map[string]string{
		"/v2/billing/meter/daily-checkin":           wantCN,
		"/v2/billing/meter/checkin-activity-status": wantCN,
		"/v2/billing/meter/get-user-resource":       "axios/1.16.1",
	} {
		req := httptest.NewRequest(http.MethodPost, "https://www.workbuddy.ai"+path, nil)
		c.BillingHeaders(req, cn)
		if got := req.Header.Get("User-Agent"); got != want {
			t.Errorf("path %s UA=%q want %q", path, got, want)
		}
	}
}

// /v3/config 探测 UA 两域都是 RPC 三段式；请求必须带 X-Requested-With。
func TestV3ConfigProbeUAAndRequestedWith(t *testing.T) {
	c := &Client{}
	if got := c.v3ProbeUA(&auth.Auth{Domain: "www.workbuddy.cn"}); got != "WorkBuddy/5.13.1 WorkBuddy/5.13.1 CLI/2.185.0" {
		t.Fatalf("CN v3ProbeUA=%q", got)
	}
	if got := c.v3ProbeUA(&auth.Auth{Domain: "www.workbuddy.ai"}); got != "workbuddy-ai/5.12.5 workbuddy-ai/5.12.5 CLI/2.181.0" {
		t.Fatalf("GL v3ProbeUA=%q", got)
	}
	var sawUA, sawXRW string
	c2 := testClient(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/v3/config") {
			sawUA = r.Header.Get("User-Agent")
			sawXRW = r.Header.Get("X-Requested-With")
			return jsonResp(200, `{"code":0,"data":{"models":[{"id":"glm-5.2"}],"agents":[{"name":"cli","models":["glm-5.2"]}]}}`), nil
		}
		return nil, nil
	})
	if _, err := c2.fetchV3ConfigModelMap(&auth.Auth{AccessToken: "at", UID: "u1", Domain: "www.workbuddy.cn"}, ""); err != nil {
		t.Fatalf("fetchV3ConfigModelMap: %v", err)
	}
	if sawUA != "WorkBuddy/5.13.1 WorkBuddy/5.13.1 CLI/2.185.0" {
		t.Fatalf("v3/config UA=%q", sawUA)
	}
	if sawXRW != "XMLHttpRequest" {
		t.Fatalf("v3/config X-Requested-With=%q want XMLHttpRequest", sawXRW)
	}
}
