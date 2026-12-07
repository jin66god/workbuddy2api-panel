package loginsite

import (
	"strings"
	"testing"
)

func TestForAndForRealm(t *testing.T) {
	// 国际版只有 workbuddy.ai 一个站点；intl 与旧别名 workbuddy 指向同一个定义。
	if got := For("intl"); got.API != BaseWorkBuddy || got.Realm != RealmGlobal || got.Platform != "workbuddy-ai" {
		t.Errorf("For(intl)=%+v", got)
	}
	if got := For("workbuddy"); got.API != BaseWorkBuddy || got.ID != SiteIntl {
		t.Errorf("For(workbuddy)=%+v want intl 别名", got)
	}
	if got := For(""); got.ID != SiteCN || got.Realm != RealmCN || got.Platform != "workbuddy" {
		t.Errorf("For(empty)=%+v want cn", got)
	}
	if got := For("weird"); got.ID != SiteCN {
		t.Errorf("For(weird)=%+v want cn", got)
	}
	if got := ForRealm("global"); got.ID != SiteIntl || got.API != BaseWorkBuddy {
		t.Errorf("ForRealm(global)=%+v want intl/year", got)
	}
	if got := ForRealm("cn"); got.ID != SiteCN {
		t.Errorf("ForRealm(cn)=%+v", got)
	}
}

func TestSiteTableMatchesOfficialLinks(t *testing.T) {
	cn := For(SiteCN)
	state, token, account, _ := cn.Endpoints()
	if !strings.HasSuffix(state, "/v2/plugin/auth/state?platform=workbuddy") {
		t.Errorf("CN state 端点 platform 错: %s", state)
	}
	if !strings.Contains(state, "copilot.tencent.com") {
		t.Errorf("CN API base 错: %s", state)
	}
	if !strings.HasSuffix(token, "/v2/plugin/auth/token?state=") || !strings.HasSuffix(account, "/v2/plugin/login/account?state=") {
		t.Errorf("CN token/account 端点错: %s %s", token, account)
	}
	if cn.Domain != "www.workbuddy.cn" || cn.Version != ClientVersionWorkBuddyCN {
		t.Errorf("CN domain/version=%q/%q", cn.Domain, cn.Version)
	}
	if !strings.Contains(cn.UserAgent, "WorkBuddy/"+ClientVersionWorkBuddyCN) || !strings.Contains(cn.UserAgent, "CLI/"+ClientVersionBuiltinCLICN) {
		t.Errorf("CN UA 不是桌面端 RPC 族: %q", cn.UserAgent)
	}

	gl := For(SiteIntl)
	state, _, _, _ = gl.Endpoints()
	if state != "https://www.workbuddy.ai/v2/plugin/auth/state?platform=workbuddy-ai" {
		t.Errorf("GL state 端点错: %s", state)
	}
	if gl.Domain != "www.workbuddy.ai" || gl.Version != ClientVersionWorkBuddyGL {
		t.Errorf("GL domain/version=%q/%q", gl.Domain, gl.Version)
	}
	if !strings.Contains(gl.UserAgent, "workbuddy-ai/"+ClientVersionWorkBuddyGL) {
		t.Errorf("GL UA 错: %q", gl.UserAgent)
	}
}

func TestEndpointHeaders(t *testing.T) {
	cn := For(SiteCN)
	state := cn.HeadersForState("")
	for k, want := range map[string]string{
		"Content-Type":         "application/json",
		"X-Domain":             "www.workbuddy.cn",
		"X-Product":            "SaaS",
		"X-Custom-Channel-Id":  "unknown",
		"X-No-User-Id":         "true",
		"X-No-Enterprise-Id":   "true",
		"X-No-Department-Info": "true",
		"X-No-Authorization":   "true",
	} {
		if state[k] != want {
			t.Errorf("state header %s=%q want %q", k, state[k], want)
		}
	}
	if len(state["X-Request-ID"]) != 32 {
		t.Errorf("X-Request-ID 应为 32 hex: %q", state["X-Request-ID"])
	}
	if _, ok := state["X-Device-Token"]; ok {
		t.Error("无 device token 时不应发 X-Device-Token")
	}
	if got := cn.HeadersForState("v3:abc")["X-Device-Token"]; got != "v3:abc" {
		t.Errorf("device token 未透传: %q", got)
	}

	// token 端点真机没有 x-domain，也没有 Authorization。
	tok := cn.HeadersForToken()
	if _, ok := tok["X-Domain"]; ok {
		t.Error("auth/token 不应带 X-Domain")
	}
	if _, ok := tok["X-No-Authorization"]; !ok {
		t.Error("auth/token 应带 X-No-Authorization")
	}

	// account 端点带 x-domain 与 Bearer，但没有 x-no-authorization。
	acct := cn.HeadersForAccount("at-1")
	if acct["X-Domain"] != "www.workbuddy.cn" || acct["Authorization"] != "Bearer at-1" {
		t.Errorf("account 头错: %+v", acct)
	}
	if _, ok := acct["X-No-Authorization"]; ok {
		t.Error("login/account 不应带 X-No-Authorization")
	}

	gl := For(SiteIntl)
	if got := gl.HeadersForState("")["X-Domain"]; got != "www.workbuddy.ai" {
		t.Errorf("GL X-Domain=%q", got)
	}
}

func TestValidID(t *testing.T) {
	for _, id := range []string{"cn", "intl", "workbuddy", "INTL"} {
		if !ValidID(id) {
			t.Errorf("ValidID(%q)=false", id)
		}
	}
	for _, id := range []string{"", "global", "foo"} {
		if ValidID(id) {
			t.Errorf("ValidID(%q)=true", id)
		}
	}
}

func TestBaseForDomain(t *testing.T) {
	cases := map[string]string{
		"www.codebuddy.ai": BaseOfficial,
		"codebuddy.ai":     BaseOfficial,
		"a.b.codebuddy.ai": BaseOfficial,
		"www.workbuddy.ai": BaseWorkBuddy,
		"workbuddy.ai":     BaseWorkBuddy,
		"www.workbuddy.cn": "",
		"":                 "",
		"evilcodebuddy.ai": "",
	}
	for in, want := range cases {
		if got := BaseForDomain(in); got != want {
			t.Errorf("BaseForDomain(%q)=%q want %q", in, got, want)
		}
	}
}

func TestCodeSemantics(t *testing.T) {
	if !CodePending(CodeRetryFetchToken) || !CodePending(CodeRetryFetchAccount) {
		t.Error("11217/12151 应为 pending")
	}
	for _, c := range []int{CodeLicenseSeatLimit, CodeLicenseExpired, CodeTrialExpired} {
		if !CodeFatal(c) {
			t.Errorf("code %d 应为终态", c)
		}
		if CodePending(c) {
			t.Errorf("code %d 不应为 pending", c)
		}
	}
	if CodeFatal(0) || CodePending(0) {
		t.Error("code 0 不属于两类")
	}
}

func TestDecorateAuthURL(t *testing.T) {
	cn := For(SiteCN)
	got := DecorateAuthURL("https://www.workbuddy.cn/login?platform=workbuddy&state=abc", cn, "", "sess-1")
	if !strings.Contains(got, "version="+ClientVersionWorkBuddyCN) {
		t.Errorf("got %q, want version=%s", got, ClientVersionWorkBuddyCN)
	}
	if !strings.Contains(got, "loginSessionId=sess-1") {
		t.Errorf("CN 应带 loginSessionId: %q", got)
	}
	if !strings.Contains(got, "state=abc") || !strings.Contains(got, "platform=workbuddy") {
		t.Errorf("原有参数被破坏: %q", got)
	}

	// 国际版：version 跟 5.12.3，且不追加 loginSessionId。
	gl := For(SiteIntl)
	got = DecorateAuthURL("https://www.workbuddy.ai/login?platform=workbuddy-ai&state=abc", gl, "", "sess-1")
	if !strings.Contains(got, "version="+ClientVersionWorkBuddyGL) {
		t.Errorf("GL version 错: %q", got)
	}
	if strings.Contains(got, "loginSessionId") {
		t.Errorf("GL 不应带 loginSessionId: %q", got)
	}

	keep := "https://example.com/login?version=9.9.9"
	if got := DecorateAuthURL(keep, cn, "", "sess-1"); !strings.Contains(got, "version=9.9.9") {
		t.Errorf("已带 version 不应覆盖: %q", got)
	}

	// nonce 只对 workbuddy 平台生效，且不伪造空值。
	if got := DecorateAuthURL("https://example.com/login", cn, "n1", ""); !strings.Contains(got, "ww_device_nonce=n1") {
		t.Errorf("CN 应带 nonce: %q", got)
	}
	if got := DecorateAuthURL("https://example.com/login", cn, "", ""); strings.Contains(got, "ww_device_nonce") {
		t.Errorf("无 nonce 不应伪造: %q", got)
	}
	if got := DecorateAuthURL("https://example.com/login", gl, "n1", ""); strings.Contains(got, "ww_device_nonce") {
		t.Errorf("GL 不应带 nonce: %q", got)
	}

	bad := "://bad"
	if got := DecorateAuthURL(bad, cn, "", ""); got != bad {
		t.Errorf("非法 URL 应原样返回: %q", got)
	}
}

func TestNewLoginSessionID(t *testing.T) {
	id := NewLoginSessionID()
	if len(id) != 36 || strings.Count(id, "-") != 4 {
		t.Fatalf("不是 uuid v4 形态: %q", id)
	}
	if id[14] != '4' {
		t.Errorf("版本位不是 4: %q", id)
	}
	if NewLoginSessionID() == id {
		t.Error("两次生成不应相同")
	}
}
