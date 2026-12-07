package upstream

import (
	"net/http/httptest"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestChatSentinelHeadersAreBooleanStrings 断言未鉴权/无 uid 时的 X-No-* 哨兵头
// 值是字符串 "true"（官方桌面端真机形态），不是 "1"。
//
// 回归位：曾发 "1"，与真机报文逐字比对不符——哨兵头是每条 chat 都带的固定形态，
// 值不同就是另一种客户端指纹。
func TestChatSentinelHeadersAreBooleanStrings(t *testing.T) {
	c := &Client{}
	req := httptest.NewRequest("POST", "https://example.com/v2/chat/completions", nil)
	a := &auth.Auth{UID: ""}
	c.ChatHeaders(req, a, "", ChatMeta{ConversationID: "c1", ConversationRequestID: "r1"})
	// 真机个人号只发这两条哨兵；X-No-Enterprise-Id / X-No-Department-Info 是
	// CodeBuddy CLI 的约定，WorkBuddy 桌面端从不发（见 headers.go）。
	for _, k := range []string{"X-No-Authorization", "X-No-User-Id"} {
		if got := req.Header.Get(k); got != "true" {
			t.Errorf("%s=%q want \"true\"", k, got)
		}
	}
}

// TestGlobalClientVersionMatchesPackage 断言国际版默认客户端版本与国际分发包一致
// （2026-12-02 国际版 5.11.7 真机抓包 + install-manifest appVersion / product.json
// genieVersion 三处一致）。
func TestGlobalClientVersionMatchesPackage(t *testing.T) {
	if defaultGlobalClientVersion != "5.11.7" {
		t.Fatalf("defaultGlobalClientVersion=%q want 5.11.7", defaultGlobalClientVersion)
	}
	c := &Client{}
	if got := c.clientVersionFor(&auth.Auth{Domain: "www.workbuddy.ai"}); got != "5.11.7" {
		t.Fatalf("global clientVersion=%q want 5.11.7", got)
	}
}

// TestCNClientVersionMatchesLatest 断言国内版默认客户端版本与官方分发包一致
// （2026-11-16 拆 5.11.3.43806934：package.json version / cli/product.json
// genieVersion / Homebrew workbuddy-cn cask 三处同为 5.11.3；内置 CLI 2.176.0）。
// 单独钉住 CN 常量：此前只有 global 的断言，CN 被改回旧值 CI 仍全绿。
func TestCNClientVersionMatchesLatest(t *testing.T) {
	if defaultClientVersion != "5.11.3" {
		t.Fatalf("defaultClientVersion=%q want 5.11.3", defaultClientVersion)
	}
	if defaultCliVersion != "2.176.0" {
		t.Fatalf("defaultCliVersion=%q want 2.176.0", defaultCliVersion)
	}
	c := &Client{}
	for _, a := range []*auth.Auth{nil, {Domain: "www.workbuddy.cn"}, {Domain: "www.codebuddy.cn"}} {
		if got := c.clientVersionFor(a); got != "5.11.3" {
			t.Fatalf("cn clientVersion=%q want 5.11.3 (domain=%v)", got, a)
		}
		if got := c.cliVersionFor(a); got != "2.176.0" {
			t.Fatalf("cn cliVersion=%q want 2.176.0 (domain=%v)", got, a)
		}
	}
	// CLI 段随分发包走：国际版 5.11.7 分发包内置同为 2.176.0（真机 refresh RPC UA 实测）。
	if got := c.cliVersionFor(&auth.Auth{Domain: "www.workbuddy.ai"}); got != "2.176.0" {
		t.Fatalf("global cliVersion=%q want 2.176.0", got)
	}
	// chat 链路 UA 首段恒驼峰，第二段才是品牌 slug；RPC 链路首段即 slug。
	if ua := c.defaultWorkBuddyUAFor(&auth.Auth{Domain: "www.workbuddy.ai"}); ua !=
		"WorkBuddy/5.11.7 workbuddy-ai/5.11.7 CLI/2.176.0" {
		t.Fatalf("global chat UA=%q 与真机两族形态不符", ua)
	}
	if ua := c.rpcUAFor(&auth.Auth{Domain: "www.workbuddy.ai"}); ua !=
		"workbuddy-ai/5.11.7 workbuddy-ai/5.11.7 CLI/2.176.0" {
		t.Fatalf("global rpc UA=%q 与分发包不符", ua)
	}
}
