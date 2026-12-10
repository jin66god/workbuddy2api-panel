package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestAuthRejectedBlocksPick 凭证被上游拒绝后立即退出选号，但不等同 disabled。
func TestAuthRejectedBlocksPick(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", ExpiresAt: time.Now().Add(72 * time.Hour).Unix()})
	if p.Pick() == nil {
		t.Fatal("初始应可选")
	}
	p.MarkAuthRejected("u1")
	if got := p.Pick(); got != nil {
		t.Fatalf("auth_rejected 后不应被选中: %+v", got)
	}
	st, _ := p.Status("u1")
	if !st.AuthRejected {
		t.Fatalf("Status 未透出 auth_rejected: %+v", st)
	}
	if st.Disabled {
		t.Fatal("auth_rejected 不应等同 disabled（保留凭证等重登覆盖）")
	}
	// 与 renew_dead 互斥：标记 auth_rejected 时清掉 renew_dead。
	if st.RenewDead {
		t.Fatal("auth_rejected 与 renew_dead 应互斥")
	}
	p.ClearAuthRejected("u1")
	if p.Pick() == nil {
		t.Fatal("Clear 后应恢复可选")
	}
}

// TestMarkRenewDeadKeepsSelectable 不可续期（RT 死、AT 未验）仍可服务、仍可被选中。
func TestMarkRenewDeadKeepsSelectable(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", ExpiresAt: time.Now().Add(72 * time.Hour).Unix()})
	p.MarkRenewDead("u1")
	if p.Pick() == nil {
		t.Fatal("renew_dead 仍应可选（还能用，只是到期即死）")
	}
	st, _ := p.Status("u1")
	if !st.RenewDead || st.AuthRejected {
		t.Fatalf("状态错位: %+v", st)
	}
}
