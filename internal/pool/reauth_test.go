package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestReauthClearsRejected 重登换上新凭证（upsert）后必须清掉「已失效/不可续期/连续计数」，
// 否则面板会一直显示「已失效·需重登」，看起来像重登没用。
func TestReauthClearsRejected(t *testing.T) {
	p := New("")
	old := &auth.Auth{UID: "u1", AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: time.Now().Add(72 * time.Hour).Unix()}
	p.Add(old)
	p.MarkAuthRejected("u1")
	p.NoteSessionDead("u1")
	if st, _ := p.Status("u1"); !st.AuthRejected {
		t.Fatalf("前置状态不对: %+v", st)
	}

	// 同一份凭证再 upsert 一次（定时扫描）不得清标记。
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: time.Now().Add(72 * time.Hour).Unix()})
	if st, _ := p.Status("u1"); !st.AuthRejected {
		t.Fatal("凭证未变时不应清除 auth_rejected（否则定时扫描会把状态抹掉）")
	}

	// 新凭证（RT 变了）= 重新授权 → 清标记并恢复可选。
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at-new", RefreshToken: "rt-new", ExpiresAt: time.Now().Add(72 * time.Hour).Unix()})
	st, _ := p.Status("u1")
	if st.AuthRejected || st.RenewDead {
		t.Fatalf("重登后状态未清: %+v", st)
	}
	if p.Pick() == nil {
		t.Fatal("重登后应恢复可选")
	}
}
