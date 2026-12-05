package upstream

import "testing"

// TestCNBillingBaseMatchesChatDomain 国内版计费 / 任务域必须与对话域同主机。
//
// 用 workbuddy.cn 签发的 access token 去请求 codebuddy.cn 的 billing 端点，会被
// APISIX 网关直接回 401 HTML；表现为「chat 正常、签到/余额 401、账号仍可用」。
func TestCNBillingBaseMatchesChatDomain(t *testing.T) {
	c := New()
	if c.ChatBaseCN != "https://www.workbuddy.cn" {
		t.Fatalf("ChatBaseCN = %q want https://www.workbuddy.cn", c.ChatBaseCN)
	}
	if c.BillingBaseCN != "https://www.workbuddy.cn" {
		t.Fatalf("BillingBaseCN = %q want https://www.workbuddy.cn（与对话域一致）", c.BillingBaseCN)
	}
}
