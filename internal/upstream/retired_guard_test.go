package upstream

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

type retiredTripFunc func(*http.Request) (*http.Response, error)

func (f retiredTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestRetiredCredentialBlocksRefreshAndAdopt 退役凭证不得再刷新、写盘或采纳磁盘新令牌。
func TestRetiredCredentialBlocksRefreshAndAdopt(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u1.json")
	old := &auth.Auth{UID: "u1", AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: 9999999999, FilePath: fp}
	if err := old.SaveAtomic(); err != nil {
		t.Fatalf("save old: %v", err)
	}
	next := &auth.Auth{UID: "u1", AccessToken: "at-new", RefreshToken: "rt-new", ExpiresAt: 9999999999, FilePath: fp}
	calls := 0
	c := &Client{
		HTTP: &http.Client{Transport: retiredTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return nil, os.ErrInvalid
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
	if err := auth.ReplaceAtomic(old, next); err != nil {
		t.Fatalf("ReplaceAtomic: %v", err)
	}
	if !old.IsRetired() {
		t.Fatal("old credential should be retired")
	}
	if err := c.RefreshToken(old); err == nil {
		t.Fatal("retired credential refresh must fail")
	}
	if calls != 0 {
		t.Fatalf("retired credential must not hit upstream, calls=%d", calls)
	}
	if old.SaveAtomic() == nil {
		t.Fatal("retired credential save must fail")
	}
	raw, _ := os.ReadFile(fp)
	if !strings.Contains(string(raw), "rt-new") {
		t.Fatalf("retired save must not overwrite new credential file: %s", raw)
	}
	if adoptNewerTokensFromDisk(old) {
		t.Fatal("retired credential must not adopt disk tokens")
	}
	// 未退役的新对象仍可采纳磁盘上更新的 RT（跨进程刷新场景）。
	nextDisk := &auth.Auth{UID: "u1", AccessToken: "at-newer", RefreshToken: "rt-newer", ExpiresAt: 9999999999, FilePath: fp}
	if err := nextDisk.SaveAtomic(); err != nil {
		t.Fatalf("save disk next: %v", err)
	}
	if !adoptNewerTokensFromDisk(next) {
		t.Fatal("active credential should adopt newer disk tokens")
	}
	if next.RefreshTokenValue() != "rt-newer" {
		t.Fatalf("adopted RT=%q want rt-newer", next.RefreshTokenValue())
	}
}

// TestForAccountPromptCacheKeyIsolation 显式 prompt_cache_key 按账号隔离。
func TestForAccountPromptCacheKeyIsolation(t *testing.T) {
	m := ChatMeta{ConversationID: "conv-1", ConversationRequestID: "req-1", TraceID: "trace-1", PromptCacheKey: "client-key-1"}
	a := m.ForAccount("uid-a")
	b := m.ForAccount("uid-b")
	if a.PromptCacheKey == "" || b.PromptCacheKey == "" {
		t.Fatal("derived prompt_cache_key must be non-empty")
	}
	if a.PromptCacheKey == "client-key-1" || b.PromptCacheKey == "client-key-1" {
		t.Fatalf("explicit key must be rewritten per account: a=%q b=%q", a.PromptCacheKey, b.PromptCacheKey)
	}
	if a.PromptCacheKey == b.PromptCacheKey {
		t.Fatalf("different accounts must not share prompt_cache_key: %q", a.PromptCacheKey)
	}
	if a2 := m.ForAccount("uid-a"); a2.PromptCacheKey != a.PromptCacheKey {
		t.Fatalf("same account derivation must be stable: %q vs %q", a.PromptCacheKey, a2.PromptCacheKey)
	}
	if m.ForAccount("").PromptCacheKey != "client-key-1" {
		t.Fatal("empty uid should leave original value")
	}
	if (ChatMeta{}).ForAccount("uid-a").PromptCacheKey != "" {
		t.Fatal("empty key should stay empty")
	}
}

// TestPrepareBodyPromptCacheKeyOverride 出站 body 的显式 prompt_cache_key 被按账号值覆盖；
// 未传 explicit 时保持客户端原值。
func TestPrepareBodyPromptCacheKeyOverride(t *testing.T) {
	body := []byte(`{"model":"glm-5.2","messages":[{"role":"system","content":"s"},{"role":"user","content":"hi"}],"prompt_cache_key":"client-key"}`)
	c := &Client{}
	out := c.prepareBody(body, "cn", "u1", "", "derived-key")
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal out: %v", err)
	}
	if obj["prompt_cache_key"] != "derived-key" {
		t.Fatalf("prompt_cache_key=%v want derived-key", obj["prompt_cache_key"])
	}
	keep := c.prepareBody(body, "cn", "u1", "", "")
	obj = nil
	if err := json.Unmarshal(keep, &obj); err != nil {
		t.Fatalf("unmarshal keep: %v", err)
	}
	if obj["prompt_cache_key"] != "client-key" {
		t.Fatalf("without explicit override client key should be preserved, got %v", obj["prompt_cache_key"])
	}
}
