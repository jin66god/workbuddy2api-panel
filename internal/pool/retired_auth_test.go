package pool

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestRetiredPointerPunishmentsDoNotHitNewCredential 重新登录替换凭证后，
// 旧凭证对象上的 12153 计数/禁用/标记不得作用到新会话。
func TestRetiredPointerPunishmentsDoNotHitNewCredential(t *testing.T) {
	p := New("")
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u1.json")
	old := &auth.Auth{UID: "u1", AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: time.Now().Add(72 * time.Hour).Unix(), FilePath: fp}
	if err := old.SaveAtomic(); err != nil {
		t.Fatalf("save old: %v", err)
	}
	p.Add(old)
	if p.Pick() == nil {
		t.Fatal("old should be pickable")
	}
	p.NoteSessionDeadAuth(old) // count=1 旧凭证
	next := &auth.Auth{UID: "u1", AccessToken: "at-new", RefreshToken: "rt-new", ExpiresAt: time.Now().Add(72 * time.Hour).Unix()}
	if err := p.ReplaceLogin(old, next); err != nil {
		t.Fatalf("ReplaceLogin: %v", err)
	}
	if !old.IsRetired() {
		t.Fatal("old must be retired after replace")
	}
	// 旧凭证的后续惩罚全部无效，且不能把新会话打成禁用/失效。
	for i := 0; i < 5; i++ {
		if p.NoteSessionDeadAuth(old) {
			t.Fatal("retired auth NoteSessionDeadAuth must never disable")
		}
	}
	if p.DisableAuth(old, "old") {
		t.Fatal("retired auth DisableAuth must return false")
	}
	if p.MarkAuthRejectedAuth(old) {
		t.Fatal("retired auth MarkAuthRejectedAuth must return false")
	}
	st, _ := p.Status("u1")
	if st.Disabled || st.AuthRejected {
		t.Fatalf("new credential must remain healthy: %+v", st)
	}
	if got := p.Pick(); got != next {
		t.Fatalf("new credential should be picked, got %p want %p", got, next)
	}
	// 新凭证自身累计 3 次仍会禁用（不放松真实死号处置）。
	p.NoteSessionDeadAuth(next)
	p.NoteSessionDeadAuth(next)
	if p.NoteSessionDeadAuth(next) == false {
		t.Fatal("new credential should disable at threshold")
	}
	st, _ = p.Status("u1")
	if !st.Disabled {
		t.Fatalf("new credential should be disabled after 3 fails: %+v", st)
	}
}
