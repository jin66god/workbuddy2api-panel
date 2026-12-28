package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func TestResolveModelAuto(t *testing.T) {
	cases := []struct {
		in        string
		wantRealm string
		wantBare  string
		wantAuto  bool
	}{
		{"cn:deepseek-v4.1-flash", "cn", "deepseek-v4.1-flash", false},
		{"global:deepseek-v4.1-flash", "global", "deepseek-v4.1-flash", false},
		{"auto:deepseek-v4.1-flash", "", "deepseek-v4.1-flash", true},
		{"deepseek-v4.1-flash", "cn", "deepseek-v4.1-flash", false},
		{"Auto:deepseek-v4.1-flash", "cn", "Auto:deepseek-v4.1-flash", false},
		{"other:deepseek", "cn", "other:deepseek", false},
		{"", "cn", "", false},
	}
	for _, c := range cases {
		r, b, a := resolveModelEx(c.in)
		if r != c.wantRealm || b != c.wantBare || a != c.wantAuto {
			t.Errorf("resolveModelEx(%q) = (%q,%q,%v), want (%q,%q,%v)", c.in, r, b, a, c.wantRealm, c.wantBare, c.wantAuto)
		}
		r2, b2 := resolveModel(c.in)
		if r2 != c.wantRealm || b2 != c.wantBare {
			t.Errorf("resolveModel(%q) = (%q,%q), want (%q,%q)", c.in, r2, b2, c.wantRealm, c.wantBare)
		}
	}
}

func TestDecidePreferredFreeRealm(t *testing.T) {
	cases := []struct {
		cnRate, glRate string
		want           string
	}{
		{"0.11", "0", "global"},
		{"0", "0.11", "cn"},
		{"0", "0", ""},       // 两边都免费 → 不区分域
		{"0.11", "0.11", ""}, // 相等 → 合并池
		{"0.11", "0.2", ""},  // 都非 0 但不同 → 不区分域，合并池
		{"", "0.2", ""},      // 未知按非免费处理
	}
	for _, c := range cases {
		if got := decidePreferredFreeRealm(c.cnRate, c.glRate); got != c.want {
			t.Errorf("decidePreferredFreeRealm(%q,%q)=%q want %q", c.cnRate, c.glRate, got, c.want)
		}
	}
}

func TestParseRateValue(t *testing.T) {
	for _, in := range []string{"0", "0.11", " 1.62 "} {
		if _, ok := parseRateValue(in); !ok {
			t.Errorf("parseRateValue(%q) should parse", in)
		}
	}
	for _, in := range []string{"", "x0.11", "n/a"} {
		if _, ok := parseRateValue(in); ok {
			t.Errorf("parseRateValue(%q) should not parse", in)
		}
	}
}

// autoFakeUpstream 用假 Transport 模拟两域 chat 与 /v3/config 目录，把两域倍率写进 Client。
type autoCall struct {
	uid   string // Authorization token
	model string // 出站 body 里的 model
}

type autoFakeUpstream struct {
	up    *upstream.Client
	mu    sync.Mutex
	calls []autoCall
	fn    func(token string) (int, string)
}

func newAutoFakeUpstream(t *testing.T, bare, cnRate, glRate string, fn func(token string) (int, string)) *autoFakeUpstream {
	t.Helper()
	f := &autoFakeUpstream{fn: fn}
	f.up = &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			if strings.HasSuffix(r.URL.Path, "/v3/config") {
				rate := cnRate
				if strings.HasPrefix(u, "http://gl.test") {
					rate = glRate
				}
				body := `{"code":0,"data":{"models":[{"id":"` + bare + `","credits":"` + rate + `","maxOutputTokens":32768}]}}`
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/chat/completions") {
				raw, _ := io.ReadAll(r.Body)
				var peek struct {
					Model string `json:"model"`
				}
				_ = json.Unmarshal(raw, &peek)
				token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				f.mu.Lock()
				f.calls = append(f.calls, autoCall{uid: token, model: peek.Model})
				f.mu.Unlock()
				status, body := f.fn(token)
				ct := "application/json"
				if strings.HasPrefix(body, "data:") {
					ct = "text/event-stream"
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{ct}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			// 企业端点探测等其它请求：返回 404，让目录走 /v3/config 降级合并。
			return &http.Response{StatusCode: 404, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"code":1,"msg":"not found"}`))}, nil
		})},
		ChatBaseCN:     "http://cn.test",
		ChatBaseGlobal: "http://gl.test",
		BillingBaseCN:  "http://cn.test",
		GlobalEnabled:  true,
	}
	cnAcct := &auth.Auth{UID: "cn-seed", AccessToken: "cn-seed", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	glAcct := &auth.Auth{UID: "gl-seed", AccessToken: "gl-seed", ExpiresAt: time.Now().Add(time.Hour).Unix(), Domain: "www.workbuddy.ai"}
	if _, err := f.up.FetchModels(cnAcct); err != nil {
		t.Fatalf("seed cn model rates: %v", err)
	}
	f.up.FetchGlobalModelInfos(glAcct)
	return f
}

func (f *autoFakeUpstream) resetCalls() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

func (f *autoFakeUpstream) snapshot() []autoCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]autoCall(nil), f.calls...)
}

func TestAutoChatDisabledByDefault(t *testing.T) {
	f := newAutoFakeUpstream(t, "deepseek-v4.1-flash", "0.11", "0", func(token string) (int, string) {
		return 200, sseOK
	})
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}), Upstream: f.up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"auto:deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := f.snapshot()
	if len(calls) != 1 || calls[0].model != "auto:deepseek-v4.1-flash" {
		t.Fatalf("开关关闭时 auto: 应按原裸名语义透传（不剥前缀），实际 calls=%+v", calls)
	}
}

func TestAutoChatFreeGlobalFallbackOn11102(t *testing.T) {
	f := newAutoFakeUpstream(t, "deepseek-v4.1-flash", "0.11", "0", func(token string) (int, string) {
		if token == "gat1" {
			return 400, `{"code":11102,"msg":"model [deepseek-v4.1-flash] service info not found"}`
		}
		return 200, sseOK
	})
	cnA := &auth.Auth{UID: "cn1", AccessToken: "at1", ExpiresAt: 9999999999}
	glA := &auth.Auth{UID: "gl1", AccessToken: "gat1", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"}
	h := NewHandler(Config{Pool: testPoolWith(cnA, glA), Upstream: f.up, AutoRealmEnabled: true, GlobalEnabled: true})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"auto:deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := f.snapshot()
	if len(calls) != 2 || calls[0].uid != "gat1" || calls[1].uid != "at1" {
		t.Fatalf("应先用免费 global 号，11102 后回落 cn 号：calls=%+v", calls)
	}
	for _, c := range calls {
		if c.model != "deepseek-v4.1-flash" {
			t.Errorf("出站 body 应剥成裸模型名，实际 %q", c.model)
		}
	}
}

func TestAutoChatMergedPoolIgnoresNonZeroRateDiff(t *testing.T) {
	// 两边都不是 0 但倍率不同（cn 0.11 / global 0.2）→ 不区分域；把 cn 号冷却掉验证合并池用 global 号。
	f := newAutoFakeUpstream(t, "m-test", "0.11", "0.2", func(token string) (int, string) {
		return 200, sseOK
	})
	cnA := &auth.Auth{UID: "cn1", AccessToken: "at1", ExpiresAt: 9999999999}
	glA := &auth.Auth{UID: "gl1", AccessToken: "gat1", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"}
	p := testPoolWith(cnA, glA)
	p.CooldownSoftForModel("cn1", time.Hour, time.Now().Add(time.Hour), "m-test", "6004")
	h := NewHandler(Config{Pool: p, Upstream: f.up, AutoRealmEnabled: true, GlobalEnabled: true})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"auto:m-test","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := f.snapshot()
	if len(calls) != 1 || calls[0].uid != "gat1" {
		t.Fatalf("合并池应从另一域可用号出票：calls=%+v", calls)
	}
}

func TestAutoChatStickySurvivesAcrossRealms(t *testing.T) {
	f := newAutoFakeUpstream(t, "m-test", "0.11", "0.11", func(token string) (int, string) {
		return 200, sseOK
	})
	cnA := &auth.Auth{UID: "cn1", AccessToken: "at1", ExpiresAt: 9999999999}
	glA := &auth.Auth{UID: "gl1", AccessToken: "gat1", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"}
	p := testPoolWith(cnA, glA)
	sess := session.New(session.Config{TTL: time.Minute, Available: p.AvailableUIDs})
	h := NewHandler(Config{Pool: p, Upstream: f.up, Session: sess, AutoRealmEnabled: true, GlobalEnabled: true})
	send := func() string {
		rec := httptest.NewRecorder()
		body := `{"model":"auto:m-test","metadata":{"conversation_id":"conv-auto-1"},"messages":[{"role":"user","content":"hi"}]}`
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
		calls := f.snapshot()
		return calls[len(calls)-1].uid
	}
	first := send()
	f.resetCalls()
	second := send()
	if first != second {
		t.Fatalf("同一 auto: 会话两轮应命中同一绑定号（不因跨域或 key 漂移换号）：%s -> %s", first, second)
	}
	// 把绑定号在当前模型上冷却 → 允许落到另一域的号上，请求仍成功（200）。
	cooled := "cn1"
	if first == "at1" {
		cooled = "cn1"
	} else {
		cooled = "gl1"
	}
	p.CooldownSoftForModel(cooled, time.Hour, time.Now().Add(time.Hour), "m-test", "6004")
	f.resetCalls()
	third := send()
	if third == first || (third != "at1" && third != "gat1") {
		t.Fatalf("绑定号不可用后应换到可用号：first=%s third=%s", first, third)
	}
}

func TestCapacityAutoFields(t *testing.T) {
	f := newAutoFakeUpstream(t, "deepseek-v4.1-flash", "0.11", "0", func(token string) (int, string) {
		return 200, sseOK
	})
	cnA := &auth.Auth{UID: "cn1", AccessToken: "at1", ExpiresAt: 9999999999}
	glA := &auth.Auth{UID: "gl1", AccessToken: "gat1", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"}
	p := testPoolWith(cnA, glA)
	h := NewHandler(Config{Pool: p, Upstream: f.up, AutoRealmEnabled: true, GlobalEnabled: true})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/capacity?model=auto:deepseek-v4.1-flash", nil))
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["auto_realm"] != "global" || resp["auto_mode"] != "free" {
		t.Errorf("auto_realm/auto_mode 不符：%v", resp)
	}
	aa := resp["auto_accounts"].(map[string]any)
	if aa["cn"].(float64) != 1 || aa["global"].(float64) != 1 {
		t.Errorf("auto_accounts 不符：%v", aa)
	}
}

func TestAutoChatStickyAccount11102FallsBack(t *testing.T) {
	boundToken := ""
	f := newAutoFakeUpstream(t, "m-free", "0.11", "0", func(token string) (int, string) {
		if token == boundToken {
			return 400, `{"code":11102,"msg":"model [m-free] service info not found"}`
		}
		return 200, sseOK
	})
	cnA := &auth.Auth{UID: "cn1", AccessToken: "at1", ExpiresAt: 9999999999}
	glA := &auth.Auth{UID: "gl1", AccessToken: "gat1", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"}
	p := testPoolWith(cnA, glA)
	sess := session.New(session.Config{TTL: time.Minute, Available: p.AvailableUIDs})
	// 预绑定会话到某一个号（无论 cn 还是 gl），随后令该绑定号报 11102。
	bindKey := "conv-sticky-11102"
	boundUID, ok := sess.ResolveForModel(bindKey, "auto:m-free")
	if !ok {
		t.Fatal("预绑定失败")
	}
	if boundUID == "cn1" {
		boundToken = "at1"
	} else {
		boundToken = "gat1"
	}
	h := NewHandler(Config{Pool: p, Upstream: f.up, Session: sess, MaxRotate: 5, AutoRealmEnabled: true, GlobalEnabled: true})
	rec := httptest.NewRecorder()
	body := `{"model":"auto:m-free","metadata":{"conversation_id":"` + bindKey + `"},"messages":[{"role":"user","content":"hi"}]}`
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("绑定号 11102 后应回落成功，code=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := f.snapshot()
	if len(calls) > 3 {
		t.Fatalf("不应在旧粘性号上打转（调用次数=%d）：%+v", len(calls), calls)
	}
	served := calls[len(calls)-1].uid
	if served == boundToken {
		t.Fatalf("最终仍由报 11102 的旧号出票：calls=%+v", calls)
	}
}

func TestStickyStrategyRealm(t *testing.T) {
	if got := stickyStrategyRealm("cn", "global", true); got != "global" {
		t.Errorf("auto 免费域优先应用 pickRealm，got %q", got)
	}
	if got := stickyStrategyRealm("cn", "", true); got != "" {
		t.Errorf("auto 合并池应返回空串（既定默认），got %q", got)
	}
	if got := stickyStrategyRealm("cn", "global", false); got != "cn" {
		t.Errorf("非 auto 应保持原 realm，got %q", got)
	}
}

// 按生产 wiring 口径装配粘性路由（AvailableForModel / AssignableForModel 走 ResolveModelForSticky）。
func newAutoProdSession(p *pool.Pool) *session.Router {
	return session.New(session.Config{
		TTL: time.Minute,
		AvailableForModel: func(model string) []string {
			r, b := ResolveModelForSticky(model, true)
			return p.WeightedAvailableUIDsForModelRealm(b, r)
		},
		AssignableForModel: func(model string) []string {
			r, b := ResolveModelForSticky(model, true)
			return p.StickyAssignableForModelRealm(b, r)
		},
	})
}

func TestAutoChatStickyNewSessionsUseFreeRealmAndKeepOldBinding(t *testing.T) {
	f := newAutoFakeUpstream(t, "m-free", "0.11", "0", func(token string) (int, string) {
		return 200, sseOK
	})
	cnA := &auth.Auth{UID: "cn1", AccessToken: "at1", ExpiresAt: 9999999999}
	glA := &auth.Auth{UID: "gl1", AccessToken: "gat1", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"}
	p := testPoolWith(cnA, glA)
	sess := newAutoProdSession(p)
	h := NewHandler(Config{Pool: p, Upstream: f.up, Session: sess, AutoRealmEnabled: true, GlobalEnabled: true})
	sendConv := func(conv string) string {
		f.resetCalls()
		rec := httptest.NewRecorder()
		body := `{"model":"auto:m-free","metadata":{"conversation_id":"` + conv + `"},"messages":[{"role":"user","content":"hi"}]}`
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("conv %s code=%d body=%s", conv, rec.Code, rec.Body.String())
		}
		calls := f.snapshot()
		return calls[len(calls)-1].uid
	}
	for i := 0; i < 20; i++ {
		if tok := sendConv(fmt.Sprintf("conv-free-%d", i)); tok != "gat1" {
			t.Fatalf("新会话 #%d 应落到免费域 global 号，实际 %s", i, tok)
		}
	}
	// 老会话：预绑定在 cn1（收费域），请求时应保留不迁移到 global。
	sess.Bind("conv-old-cn", "cn1")
	if tok := sendConv("conv-old-cn"); tok != "at1" {
		t.Fatalf("老会话已有 cn 绑定应保留，实际落到 %s", tok)
	}
}

func TestAutoChatBothHiddenReturns400(t *testing.T) {
	f := newAutoFakeUpstream(t, "m-hid", "0.11", "0.11", func(token string) (int, string) {
		return 200, sseOK
	})
	p := testPoolWith(
		&auth.Auth{UID: "cn1", AccessToken: "at1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "gl1", AccessToken: "gat1", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"},
	)
	// 两域都 hidden → 400，零上游调用。
	h := NewHandler(Config{
		Pool: p, Upstream: f.up, AutoRealmEnabled: true, GlobalEnabled: true,
		ModelsHidden: []string{"cn:m-hid", "global:m-hid"},
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"auto:m-hid","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 400 {
		t.Fatalf("两域都 hidden 应 400，实际 code=%d", rec.Code)
	}
	if n := len(f.snapshot()); n != 0 {
		t.Fatalf("hidden 不应打上游，实际调用 %d 次", n)
	}

	// 只藏 cn → 自动跳过 cn 号、落到 global。
	f.resetCalls()
	h2 := NewHandler(Config{
		Pool: testPoolWith(
			&auth.Auth{UID: "cn2", AccessToken: "at2", ExpiresAt: 9999999999},
			&auth.Auth{UID: "gl2", AccessToken: "gat2", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"},
		),
		Upstream: f.up, AutoRealmEnabled: true, GlobalEnabled: true,
		ModelsHidden: []string{"cn:m-hid"},
	})
	rec2 := httptest.NewRecorder()
	h2.ServeHTTP(rec2, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"auto:m-hid","messages":[{"role":"user","content":"hi"}]}`)))
	if rec2.Code != 200 {
		t.Fatalf("只藏 cn 时 global 仍应可出票，code=%d", rec2.Code)
	}
	for _, c := range f.snapshot() {
		if c.uid == "at2" {
			t.Fatalf("cn 域已 hidden，不应打 cn 号：calls=%+v", f.snapshot())
		}
	}
}

func TestCapacityAutoMergedField(t *testing.T) {
	f := newAutoFakeUpstream(t, "deepseek-v4.1-flash", "0.11", "0.11", func(token string) (int, string) {
		return 200, sseOK
	})
	h := NewHandler(Config{
		Pool: testPoolWith(
			&auth.Auth{UID: "cn1", AccessToken: "at1", ExpiresAt: 9999999999},
			&auth.Auth{UID: "gl1", AccessToken: "gat1", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"},
		),
		Upstream: f.up, AutoRealmEnabled: true, GlobalEnabled: true,
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/capacity?model=auto:deepseek-v4.1-flash", nil))
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["auto_realm"] != "merged" || resp["auto_mode"] != "merged" {
		t.Errorf("merged 模式应返回明确值 merged，实际 %v", resp)
	}
}
