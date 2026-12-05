package pool

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func addAuths(p *Pool, uids ...string) {
	for _, uid := range uids {
		p.Add(&auth.Auth{UID: uid, AccessToken: "at-" + uid})
	}
}

// TestAuthSummarySeparatesReauthAndRestricted 认证债务必须把「重登能救」
// 与「封禁救不了」分开计数，否则运维无法判断处置方式。
func TestAuthSummarySeparatesReauthAndRestricted(t *testing.T) {
	p := New("")
	addAuths(p, "u1", "u2", "u3", "u4", "u5", "u6")

	p.Disable("u1", "refresh session dead")                                                        // reauth
	p.Disable("u2", "account restricted by upstream (11140 request illegal); appeal in WorkBuddy") // restricted
	p.Disable("u3", "manual disable (panel)")                                                      // disabled
	p.NoteSessionDead("u4")                                                                        // 1 次，未达阈值 → session_dead
	p.SetCredits("u5", 0, 0)                                                                       // zero_credit
	p.SetCredits("u6", 10, 10)                                                                     // low_credit（默认保底 0）

	got := p.AuthSummary()
	if got.ReauthRequired != 1 {
		t.Errorf("reauth_required = %d want 1", got.ReauthRequired)
	}
	if got.Restricted != 1 {
		t.Errorf("restricted = %d want 1", got.Restricted)
	}
	if got.Disabled != 1 {
		t.Errorf("disabled = %d want 1", got.Disabled)
	}
	if got.SessionDead != 1 {
		t.Errorf("session_dead = %d want 1", got.SessionDead)
	}
	if got.ZeroCredit < 1 {
		t.Errorf("zero_credit = %d want >=1", got.ZeroCredit)
	}
	if got.LowCredit < 1 {
		t.Errorf("low_credit = %d want >=1", got.LowCredit)
	}
}

// TestAuthSummaryHealthyAccountIsOK 健康号不能进任何债务桶。
func TestAuthSummaryHealthyAccountIsOK(t *testing.T) {
	p := New("")
	addAuths(p, "ok")
	p.SetCredits("ok", 1000, 1000)
	got := p.AuthSummary()
	if got.ReauthRequired != 0 || got.Restricted != 0 || got.Disabled != 0 ||
		got.SessionDead != 0 || got.ZeroCredit != 0 || got.LowCredit != 0 {
		t.Fatalf("healthy summary = %+v", got)
	}
}
