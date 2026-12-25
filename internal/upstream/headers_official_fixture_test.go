package upstream

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 本文件用真机抓包导出（testdata/official_*_head.txt）钉住出站头集：
// 客户端发什么就发什么，**多发一个头同样是指纹**。
//
// 比对口径：
//   - 我们产出的每个头名都必须在样本里出现（多发的头直接红）；
//   - 样本里的每个头名都必须被产出（少数已知缺口显式列在 knownGap 里）。
//
// 已知缺口（写在这里，别再当「忘了」）：
//   - Content-Length / Host：由传输层写，不在 Header map 里；
//   - Content-Encoding: gzip：真机 chat 会把请求体 gzip，网关不压（上游侧同样没做）；
//   - Accept-Encoding：chat 链路交回 net/http 自动 gzip，只发 gzip 不发四段；
//   - Connection：由 applyConnectionHeader 在发请求前设置，本用例只调头构造函数。
var fixtureTransportGaps = map[string]bool{
	"content-length":   true,
	"host":             true,
	"content-encoding": true,
	"accept-encoding":  true,
	"connection":       true,
}

// loadFixtureHead 解析真机样本为小写头名集合（首行是请求行，跳过）。
func loadFixtureHead(t *testing.T, name string) map[string]bool {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatalf("open fixture %s: %v", name, err)
	}
	defer f.Close()
	out := map[string]bool{}
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		line := sc.Text()
		if first {
			first = false
			continue
		}
		if i := strings.IndexByte(line, ':'); i > 0 {
			out[strings.ToLower(strings.TrimSpace(line[:i]))] = true
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan fixture %s: %v", name, err)
	}
	if len(out) < 10 {
		t.Fatalf("fixture %s 解析出 %d 个头，样本可能为空", name, len(out))
	}
	return out
}

// diffHeaderNames 返回「我们多发的」与「样本有而我们缺的」两组头名。
func diffHeaderNames(got http.Header, want map[string]bool, skip map[string]bool) (extra, missing []string) {
	for k := range got {
		lk := strings.ToLower(k)
		if skip[lk] {
			continue
		}
		if !want[lk] {
			extra = append(extra, lk)
		}
	}
	for k := range want {
		if skip[k] || fixtureTransportGaps[k] {
			continue
		}
		if got.Get(k) == "" {
			missing = append(missing, k)
		}
	}
	return extra, missing
}

// TestChatHeadersMatchOfficialFixture chat 链路逐名对齐真机样本（样本取自 CN 5.11.3 时代，头名集合与 5.12.3 一致）。
func TestChatHeadersMatchOfficialFixture(t *testing.T) {
	want := loadFixtureHead(t, "official_chat_head.txt")
	c := &Client{ChatBaseCN: "https://www.workbuddy.cn"}
	// 样本是个人号（无企业 ID）：企业号会多出 X-Enterprise-Id / X-Userinfo /
	// X-Auth-Method，那三条另有 injectIdentityHeaders 的用例覆盖。
	a := &auth.Auth{
		AccessToken: "at-test",
		UID:         "wbuid-test",
		Domain:      "www.workbuddy.cn",
	}
	req := httptest.NewRequest(http.MethodPost, "https://www.workbuddy.cn/v2/chat/completions", nil)
	c.ChatHeaders(req, a, "", ChatMeta{
		ConversationID:        "f7c6c392-e016-43bb-beca-ab918b436668",
		ConversationRequestID: "01a194ad31c27d81804ee9915cf954fb",
		ConvSource:            "sess-1",
	})

	extra, missing := diffHeaderNames(req.Header, want, nil)
	if len(extra) > 0 {
		t.Errorf("多发了客户端从不发的头：%v", extra)
	}
	if len(missing) > 0 {
		t.Errorf("缺少真机必带的头：%v", missing)
	}
	// 逐项钉住几个容易回退的值形态。
	if v := req.Header.Get("Accept"); v != "application/json" {
		t.Errorf("Accept=%q want application/json（真机 chat 不发 event-stream）", v)
	}
	if v := req.Header.Get("X-Product"); v != "SaaS" {
		t.Errorf("X-Product=%q want SaaS", v)
	}
	if v := req.Header.Get("X-Private-Data"); v != "false" {
		t.Errorf("X-Private-Data=%q want false（国内个人号）", v)
	}
	if v := req.Header.Get("X-Agent-Type"); v != "main" {
		t.Errorf("X-Agent-Type=%q want main", v)
	}
	if v := req.Header.Get("baggage"); !strings.HasPrefix(v, "buddyId=,buddyName=,workbuddy.prompt_request_id=") ||
		!strings.Contains(v, ",workbuddy.client_platform=pc") || !strings.HasSuffix(v, ",x-agent-intent=craft") {
		t.Errorf("baggage 形态与真机不符: %q", v)
	}
	if v := req.Header.Get("X-Agent-Core"); v != agentCoreValue {
		t.Errorf("X-Agent-Core=%q want %q", v, agentCoreValue)
	}
	if v := req.Header.Get("X-Feature-Module"); v != featureModuleLocalTask {
		t.Errorf("X-Feature-Module=%q want %q（main 对话）", v, featureModuleLocalTask)
	}
}

// TestRefreshHeadersMatchOfficialFixture refresh 链路逐名对齐国际版真机样本。
// 国际版样本取自 5.9.4（当时还没有 X-Client-* 三头），本库按 5.12.3 对齐，
// 故三头在这一条用例里豁免。
func TestRefreshHeadersMatchOfficialFixture(t *testing.T) {
	want := loadFixtureHead(t, "official_gl_refresh_head.txt")
	c := &Client{}
	a := &auth.Auth{
		AccessToken:  "at-test",
		RefreshToken: "rt-test",
		UID:          "wbuid-gl",
		Domain:       "www.workbuddy.ai",
	}
	req := httptest.NewRequest(http.MethodPost, "https://www.workbuddy.ai/v2/plugin/auth/token/refresh", nil)
	c.RefreshHeaders(req, a)

	skip := map[string]bool{
		"x-client-version":  true,
		"x-client-platform": true,
		"x-client-product":  true,
	}
	extra, missing := diffHeaderNames(req.Header, want, skip)
	if len(extra) > 0 {
		t.Errorf("多发了客户端从不发的头：%v", extra)
	}
	if len(missing) > 0 {
		t.Errorf("缺少真机必带的头：%v", missing)
	}
	if v := req.Header.Get("User-Agent"); v != "workbuddy-ai/5.13.4 workbuddy-ai/5.13.4 CLI/2.185.0" {
		t.Errorf("refresh UA=%q want RPC 形态（首段即 slug）", v)
	}
	if v := req.Header.Get("X-Product"); v != "SaaS" {
		t.Errorf("X-Product=%q want SaaS", v)
	}
	if v := req.Header.Get("X-CodeBuddy-Request"); v != "" {
		t.Error("refresh 不该带 X-CodeBuddy-Request（真机只有 chat 带）")
	}
}

// TestNoInventedHeadersAnywhere 四条头族都不许出现「客户端从不发」的头。
//
// 这是本批修复的反向保护：X-Machine-ID / X-Session-ID 是网关自造指纹，
// Origin / Referer / Accept-Language 只属于浏览器 web 层，X-CodeBuddy-Request
// 只属于 chat。
func TestNoInventedHeadersAnywhere(t *testing.T) {
	a := &auth.Auth{AccessToken: "at", UID: "u1", RefreshToken: "rt", Domain: "www.workbuddy.cn"}
	c := &Client{ChatBaseCN: "https://www.workbuddy.cn"}
	build := map[string]func(*http.Request){
		"common":  func(r *http.Request) { c.CommonHeaders(r, a) },
		"chat":    func(r *http.Request) { c.ChatHeaders(r, a, "", ChatMeta{}) },
		"refresh": func(r *http.Request) { c.RefreshHeaders(r, a) },
		"billing": func(r *http.Request) { c.BillingHeaders(r, a) },
	}
	for name, fn := range build {
		req := httptest.NewRequest(http.MethodPost, "https://www.workbuddy.cn/x", nil)
		fn(req)
		for _, banned := range []string{"X-Machine-ID", "X-Session-ID"} {
			if v := req.Header.Get(banned); v != "" {
				t.Errorf("%s: 发了客户端从不发的 %s=%q", name, banned, v)
			}
		}
		if name != "common" {
			// CommonHeaders 是 refresh/chat 的公共底座，单独用例已覆盖：这三条
			// 浏览器语义头任何路径都不许有。
			for _, banned := range []string{"Origin", "Referer", "Accept-Language"} {
				if v := req.Header.Get(banned); v != "" {
					t.Errorf("%s: 发了浏览器语义头 %s=%q", name, banned, v)
				}
			}
		}
		if name != "chat" {
			if v := req.Header.Get("X-CodeBuddy-Request"); v != "" {
				t.Errorf("%s: 只有 chat 该带 X-CodeBuddy-Request，这里是 %q", name, v)
			}
		}
	}
}

// TestBillingHeadersFields billing 族关键字段（真机 21/21 条）：axios UA、
// 必带 X-Request-ID 与 X-Domain、不带 RPC 层的浏览器语义头。
func TestBillingHeadersFields(t *testing.T) {
	c := &Client{ChatBaseCN: "https://www.workbuddy.cn", BillingBaseCN: "https://www.workbuddy.cn"}
	a := &auth.Auth{AccessToken: "at", UID: "u1", Domain: "www.workbuddy.cn"}
	req := httptest.NewRequest(http.MethodPost, "https://www.workbuddy.cn/v2/billing/meter/x", nil)
	c.BillingHeaders(req, a)
	if v := req.Header.Get("User-Agent"); v != "axios/1.16.1" {
		t.Errorf("billing UA=%q want axios/1.16.1", v)
	}
	if id := req.Header.Get("X-Request-ID"); len(id) != 32 || !validTraceID(id) {
		t.Errorf("X-Request-ID=%q want 32 hex", id)
	}
	if v := req.Header.Get("X-Domain"); v != "www.workbuddy.cn" {
		t.Errorf("X-Domain=%q want www.workbuddy.cn", v)
	}
}
