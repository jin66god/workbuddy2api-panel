package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func livenessTestPool(t *testing.T, uids ...string) *Pool {
	t.Helper()
	p := New("")
	for _, uid := range uids {
		p.Add(&auth.Auth{UID: uid, AccessToken: "at-" + uid, ExpiresAt: 9999999999})
		p.SetCredits(uid, 1000, 0)
	}
	return p
}

func TestLivenessRecordAndRecover(t *testing.T) {
	p := livenessTestPool(t, "u1", "u2")
	now := time.Now()

	if !p.RecordLiveness("u1", LivenessResult{At: now, OK: false, Model: "m", Status: 429}) {
		t.Fatal("RecordLiveness 应返回 true")
	}
	if st, ok := p.Status("u1"); !ok || st.LastLiveness == nil || st.LastLiveness.OK || st.LastLiveness.Status != 429 {
		t.Fatalf("Status.LastLiveness 未记录: %+v", st.LastLiveness)
	}
	if p.RecordLiveness("nope", LivenessResult{}) {
		t.Fatal("不存在的 uid 应返回 false")
	}

	// 软冷却测通后清除。
	p.Cooldown("u1", CoolSoft, time.Minute, "429 rate limit")
	if !p.RecoverAfterLiveness("u1", "m") {
		t.Fatal("测通应解除软冷却")
	}
	if st, _ := p.Status("u1"); st.Cooling {
		t.Fatalf("冷却应已清除: %+v", st)
	}

	// 网关自动禁用（非人工）测通后解禁。
	p.Disable("u1", sessionDeadReason)
	if !p.RecoverAfterLiveness("u1", "m") {
		t.Fatal("测通应解除网关自动禁用")
	}
	if st, _ := p.Status("u1"); st.Disabled {
		t.Fatalf("自动禁用应已解除: %+v", st)
	}

	// 人工禁用不动。
	p.Disable("u1", ManualDisableReason)
	if p.RecoverAfterLiveness("u1", "m") {
		t.Fatal("人工禁用不应被测活解除")
	}
	if st, _ := p.Status("u1"); !st.Disabled {
		t.Fatalf("人工禁用应保留: %+v", st)
	}
}

func TestLivenessDue(t *testing.T) {
	p := livenessTestPool(t, "cooling", "paused", "disabled", "auto-disabled", "healthy", "degraded")
	now := time.Now()

	p.Cooldown("cooling", CoolSoft, time.Minute, "429")
	p.Pause("paused")
	p.Disable("disabled", ManualDisableReason)
	p.Disable("auto-disabled", sessionDeadReason)
	p.CooldownUntilTomorrow4AM("healthy", "no credits")
	// degraded 用 breaker 截止模拟（字段语义同为「整个号临时不可用」）。
	p.Cooldown("degraded", CoolSoft, time.Minute, "429")

	due := p.LivenessDue(now)
	got := map[string]bool{}
	for _, uid := range due {
		got[uid] = true
	}
	if !got["cooling"] || !got["degraded"] {
		t.Fatalf("软冷却账号应进入定时测活: %v", due)
	}
	for _, uid := range []string{"paused", "disabled", "auto-disabled", "healthy"} {
		if got[uid] {
			t.Fatalf("%s 不应进入定时测活: %v", uid, due)
		}
	}
}
