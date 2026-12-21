package panel

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/loginsite"
)

// TestLoginRequestTimeout 国内三端点超时 8s/4s/4s；国际版不设（由 client 兜底）。
func TestLoginRequestTimeout(t *testing.T) {
	cn := loginsite.For(loginsite.SiteCN)
	cases := []struct {
		url  string
		want time.Duration
	}{
		{"https://www.workbuddy.cn/v2/plugin/auth/state?platform=workbuddy", 8 * time.Second},
		{"https://www.workbuddy.cn/v2/plugin/auth/token?state=x", 4 * time.Second},
		{"https://www.workbuddy.cn/v2/plugin/login/account?state=x", 4 * time.Second},
		{"https://www.workbuddy.cn/v2/other", 0},
	}
	for _, c := range cases {
		if got := loginRequestTimeout(c.url, cn); got != c.want {
			t.Errorf("timeout(%s)=%v want %v", c.url, got, c.want)
		}
	}
	gl := loginsite.For(loginsite.SiteIntl)
	if got := loginRequestTimeout("https://www.workbuddy.ai/v2/plugin/auth/state?platform=workbuddy-ai", gl); got != 0 {
		t.Errorf("global timeout=%v want 0", got)
	}
}
