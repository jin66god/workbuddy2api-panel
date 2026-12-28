// device_token_test.go X-Device-Token 注入 / 外部文件目录 / 内存推送与优先级单测。
package upstream

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// resetDeviceTokenFileCache 清空全局文件读取缓存，避免测试间串扰。
func resetDeviceTokenFileCache() {
	dtFileCache.mu.Lock()
	dtFileCache.entries = map[string]dtFileEntry{}
	dtFileCache.mu.Unlock()
}

// TestDeviceTokenInjected_WhenSet auth.Auth.DeviceToken 非空时 chat/billing 请求均注入。
func TestDeviceTokenInjected_WhenSet(t *testing.T) {
	resetDeviceTokenFileCache()
	a := &auth.Auth{AccessToken: "at", UID: "u1", DeviceToken: "tok-from-auth"}
	for _, tc := range []struct {
		name     string
		apply    func(c *Client, req *http.Request)
		wantPath string
	}{
		{"chat", func(c *Client, req *http.Request) { c.ChatHeaders(req, a, "", ChatMeta{}) }, "/v2/chat/completions"},
		{"billing", func(c *Client, req *http.Request) { c.BillingHeaders(req, a) }, "/v2/report"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Get("X-Device-Token")
				w.WriteHeader(200)
				_, _ = w.Write([]byte(`{"code":0}`))
			}))
			defer srv.Close()
			c := &Client{
				HTTP:          srv.Client(),
				ChatHTTP:      srv.Client(),
				ChatBaseCN:    srv.URL,
				BillingBaseCN: srv.URL,
			}
			req, _ := http.NewRequest(http.MethodPost, srv.URL+tc.wantPath, nil)
			tc.apply(c, req)
			resp, err := c.HTTP.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			resp.Body.Close()
			if got != "tok-from-auth" {
				t.Errorf("X-Device-Token = %q want %q", got, "tok-from-auth")
			}
		})
	}
}

// TestDeviceTokenNotInjected_WhenEmpty 所有来源皆空时不注入该头。
func TestDeviceTokenNotInjected_WhenEmpty(t *testing.T) {
	resetDeviceTokenFileCache()
	a := &auth.Auth{AccessToken: "at", UID: "u1"}
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Device-Token")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer srv.Close()
	c := &Client{
		HTTP:          srv.Client(),
		ChatHTTP:      srv.Client(),
		ChatBaseCN:    srv.URL,
		BillingBaseCN: srv.URL,
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v2/chat/completions", nil)
	c.ChatHeaders(req, a, "", ChatMeta{})
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	resp.Body.Close()
	if got != "" {
		t.Errorf("X-Device-Token = %q want empty (not injected)", got)
	}
}

// TestDeviceTokenSourcePriority 解析优先级：按号推送 > 外部文件/目录 > 全局推送 >
// 账号凭证 > 配置静态兜底。
func TestDeviceTokenSourcePriority(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "device_token")
	if err := os.WriteFile(fp, []byte("tok-from-file\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	cases := []struct {
		name       string
		file       string
		authTok    string
		cfgTok     string
		globalPush string
		uidPush    string
		want       string
	}{
		{"per_uid_push_wins", fp, "tok-auth", "tok-config", "tok-global-push", "tok-uid-push", "tok-uid-push"},
		{"file_over_global_push_auth_config", fp, "tok-auth", "tok-config", "tok-global-push", "", "tok-from-file"},
		{"global_push_over_auth_config", "", "tok-auth", "tok-config", "tok-global-push", "", "tok-global-push"},
		{"auth_over_config", "", "tok-auth", "tok-config", "", "", "tok-auth"},
		{"config_when_others_empty", "", "", "tok-config", "", "", "tok-config"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetDeviceTokenFileCache()
			c := &Client{DeviceToken: tc.cfgTok, DeviceTokenFile: tc.file}
			if tc.globalPush != "" {
				if _, err := c.SetPushedDeviceToken("", tc.globalPush, 0); err != nil {
					t.Fatalf("global push: %v", err)
				}
			}
			if tc.uidPush != "" {
				if _, err := c.SetPushedDeviceToken("u1", tc.uidPush, 0); err != nil {
					t.Fatalf("uid push: %v", err)
				}
			}
			a := &auth.Auth{AccessToken: "at", UID: "u1", DeviceToken: tc.authTok}
			if got := c.resolveDeviceToken(a); got != tc.want {
				t.Errorf("resolveDeviceToken() = %q want %q", got, tc.want)
			}
		})
	}
}

// TestDeviceTokenFileDirectoryPerUID 目录模式按号严格隔离、64KB 上限、默认令牌用于登录。
func TestDeviceTokenFileDirectoryPerUID(t *testing.T) {
	resetDeviceTokenFileCache()
	dir := t.TempDir()
	tok1 := "v3:" + strings.Repeat("A", 30000) // 真机 5.13.2 约 28–38KB，旧 4KB 上限会拒收
	if len(tok1) < 28000 || len(tok1) >= DeviceTokenMaxLen {
		t.Fatalf("test token len setup wrong: %d", len(tok1))
	}
	if err := os.WriteFile(filepath.Join(dir, "u1.txt"), []byte(tok1+"\n"), 0o600); err != nil {
		t.Fatalf("write u1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "default.txt"), []byte("tok-default\n"), 0o600); err != nil {
		t.Fatalf("write default: %v", err)
	}
	c := &Client{DeviceTokenFile: dir, DeviceToken: "cfg-tok"}
	a1 := &auth.Auth{AccessToken: "at", UID: "u1"}
	a2 := &auth.Auth{AccessToken: "at", UID: "u2"}
	if got := c.resolveDeviceToken(a1); got != tok1 {
		t.Fatalf("u1 directory token = %q (len %d) want 1.2KB token", got, len(got))
	}
	if got := c.resolveDeviceToken(a2); got != "" {
		t.Errorf("missing uid in directory must not fallback, got %q", got)
	}
	if got := c.LoginDeviceTokenFor(""); got != "tok-default" {
		t.Errorf("login default token = %q want tok-default", got)
	}
	if got := c.LoginDeviceTokenFor("u1"); got != tok1 {
		t.Errorf("login u1 token = %q want token file", got)
	}
	// 超 64KB 拒绝
	tooBig := filepath.Join(dir, "u3.txt")
	if err := os.WriteFile(tooBig, []byte("v3:"+strings.Repeat("B", DeviceTokenMaxLen)), 0o600); err != nil {
		t.Fatalf("write u3: %v", err)
	}
	if got := c.resolveDeviceToken(&auth.Auth{AccessToken: "at", UID: "u3"}); got != "" {
		t.Errorf("over-limit token should be rejected, got len %d", len(got))
	}
	// 非可见 ASCII 拒绝
	if err := os.WriteFile(filepath.Join(dir, "u4.txt"), []byte("bad\ntoken"), 0o600); err != nil {
		t.Fatalf("write u4: %v", err)
	}
	if got := c.resolveDeviceToken(&auth.Auth{AccessToken: "at", UID: "u4"}); got != "" {
		t.Errorf("multiline token should be rejected, got %q", got)
	}
}

// TestDeviceTokenPushStatusAndTTL 内存推送状态脱敏、TTL 过期与清除。
func TestDeviceTokenPushStatusAndTTL(t *testing.T) {
	resetDeviceTokenFileCache()
	c := &Client{DeviceToken: "cfg-tok"}
	secret := "v3:super-secret-token-value-1234"
	if _, err := c.SetPushedDeviceToken("", secret, time.Minute); err != nil {
		t.Fatalf("set global push: %v", err)
	}
	st := c.DeviceTokenStatus()
	if !st.Ready || st.Mode != "push_global" || st.Source != "push" {
		t.Fatalf("status = %+v", st)
	}
	if st.TokenLen != len(secret) || st.TokenPrefix == secret || strings.Contains(st.TokenPrefix, "secret-token") {
		t.Errorf("status should expose only masked prefix/len: %+v", st)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), secret) {
		t.Errorf("status json leaks full token")
	}
	if got := c.resolveDeviceToken(&auth.Auth{AccessToken: "at", UID: "u1"}); got != secret {
		t.Errorf("global push resolve = %q", got)
	}

	if _, err := c.SetPushedDeviceToken("u1", "tok-uid", time.Millisecond); err != nil {
		t.Fatalf("set uid push: %v", err)
	}
	if got := c.resolveDeviceToken(&auth.Auth{AccessToken: "at", UID: "u1"}); got != "tok-uid" {
		t.Fatalf("uid push should win over global, got %q", got)
	}
	time.Sleep(5 * time.Millisecond)
	if got := c.resolveDeviceToken(&auth.Auth{AccessToken: "at", UID: "u1"}); got != secret {
		t.Errorf("expired uid push should fall back to global push, got %q", got)
	}
	c.ClearPushedDeviceToken("")
	// 用过按号推送（sticky）后，按号条目过期/清掉也不会回退全局/静态令牌（防多号串用）；
	// 需要退出按号模式时清空全部推送。
	if got := c.resolveDeviceToken(&auth.Auth{AccessToken: "at", UID: "u1"}); got != "" {
		t.Errorf("per-uid mode should not fall back to static config after global cleared, got %q", got)
	}
	c.ClearAllPushedDeviceTokens()
	if got := c.resolveDeviceToken(&auth.Auth{AccessToken: "at", UID: "u1"}); got != "cfg-tok" {
		t.Errorf("after clear-all should fall back to config, got %q", got)
	}
	bigPush := "v3:" + strings.Repeat("C", 30000)
	if _, err := c.SetPushedDeviceToken("ubig", bigPush, 0); err != nil {
		t.Errorf("30KB pushed token should be accepted: %v", err)
	}
	if got := c.resolveDeviceToken(&auth.Auth{AccessToken: "at", UID: "ubig"}); got != bigPush {
		t.Errorf("big pushed token resolve len=%d want %d", len(got), len(bigPush))
	}
	if _, err := c.SetPushedDeviceToken("u1", strings.Repeat("x", DeviceTokenMaxLen+1), 0); err == nil {
		t.Errorf("over-limit pushed token should be rejected")
	}
	if _, err := c.SetPushedDeviceToken("u1", "bad token", 0); err == nil {
		t.Errorf("token with space should be rejected")
	}
}

// TestDeviceTokenIntlGate 国际版默认不发 X-Device-Token，开关打开后才发。
func TestDeviceTokenIntlGate(t *testing.T) {
	resetDeviceTokenFileCache()
	c := &Client{}
	c.SetDeviceTokenConfig("tok-cfg", "", false, 0)
	g := &auth.Auth{AccessToken: "at", UID: "gu1", Domain: "www.workbuddy.ai"}
	if got := c.resolveDeviceToken(g); got != "" {
		t.Errorf("global token default off, got %q", got)
	}
	c.SetDeviceTokenConfig("tok-cfg", "", true, 0)
	if got := c.resolveDeviceToken(g); got != "tok-cfg" {
		t.Errorf("global token with intl enabled = %q want tok-cfg", got)
	}
}

// TestDeviceTokenInjectedOnV3Config /v3/config 目录探测走手工拼头（不走 CommonHeaders），
// 真机 RPC 族（chat/busy、v3/config、report、refresh）恒带 X-Device-Token —— 此前漏了这一头。
func TestDeviceTokenInjectedOnV3Config(t *testing.T) {
	resetDeviceTokenFileCache()
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Device-Token")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"code":0,"data":{"models":[{"id":"m1"}],"agents":[{"name":"cli","models":["m1"]}]}}`))
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL}
	a := &auth.Auth{AccessToken: "at", UID: "u1", DeviceToken: "tok-v3cfg"}
	if _, err := c.fetchV3ConfigModelMap(a, "UA/1.0"); err != nil {
		t.Fatalf("fetchV3ConfigModelMap: %v", err)
	}
	if got != "tok-v3cfg" {
		t.Errorf("X-Device-Token = %q want tok-v3cfg", got)
	}
}

// TestDeviceTokenPerUIDPushExpiryNoFallback 按号推送条目过期后不回退全局/静态令牌（避免串号）；
// 状态给出 push_per_account/ready=false + note，最近推送时刻仍可读；清空全部推送退出按号模式。
func TestDeviceTokenPerUIDPushExpiryNoFallback(t *testing.T) {
	c := &Client{DeviceToken: "cfg-tok"}
	if _, err := c.SetPushedDeviceToken("u1", "tok-uid", time.Millisecond); err != nil {
		t.Fatalf("set uid push: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	a := &auth.Auth{AccessToken: "at", UID: "u1", DeviceToken: "auth-tok"}
	if got := c.resolveDeviceToken(a); got != "" {
		t.Errorf("expired per-uid push must not fall back to global/static token, got %q", got)
	}
	st := c.DeviceTokenStatus()
	if st.Mode != "push_per_account" || st.Ready {
		t.Errorf("status after expiry = %+v want push_per_account ready=false", st)
	}
	if st.Note == "" {
		t.Errorf("status should explain no-fallback state")
	}
	if st.LastPushAt == "" {
		t.Errorf("status should keep last_push_at after expiry")
	}
	c.ClearAllPushedDeviceTokens()
	if got := c.resolveDeviceToken(a); got != "auth-tok" {
		t.Errorf("after clear-all (exit per-uid mode) should fall back to auth token, got %q", got)
	}
}

// TestDeviceTokenMaxLenConfigurable 长度上限可配（默认 65536，可调大/调小，超上限钳到 Cap）。
func TestDeviceTokenMaxLenConfigurable(t *testing.T) {
	resetDeviceTokenFileCache()
	dir := t.TempDir()
	long := "v3:" + strings.Repeat("A", 30000)
	if err := os.WriteFile(filepath.Join(dir, "u1.txt"), []byte(long+"\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	a := &auth.Auth{AccessToken: "at", UID: "u1"}
	c := &Client{}
	c.SetDeviceTokenConfig("", dir, false, 4096)
	if got := c.resolveDeviceToken(a); got != "" {
		t.Errorf("30KB token should be rejected under max_len=4096, got len %d", len(got))
	}
	c.SetDeviceTokenConfig("", dir, false, 65536)
	if got := c.resolveDeviceToken(a); got != long {
		t.Errorf("30KB token should pass under default max_len, got len %d", len(got))
	}
	c.SetDeviceTokenConfig("", dir, false, 1<<30)
	if got := c.MaxDeviceTokenLen(); got != DeviceTokenMaxLenCap {
		t.Errorf("max_len should clamp to %d, got %d", DeviceTokenMaxLenCap, got)
	}
}
