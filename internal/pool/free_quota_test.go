package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestFreeQuotaCreditCandidatesAndClear(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.SetCredits("u1", 500, 0)
	p.SetCreditFloor(100)
	until := time.Now().Add(2 * time.Hour)
	p.CooldownSoftForModel("u1", time.Minute, until, "deepseek-v4.1-flash", `{"code":6004,"msg":"limit"}`)

	cands := p.FreeQuotaCreditCandidates("deepseek-v4.1-flash", nil)
	if len(cands) != 1 || cands[0].Auth.UID != "u1" {
		t.Fatalf("cands=%+v want u1", cands)
	}
	// 瞬时频控 6001 不属于限免额度上限，不能成为候选
	p.mu.Lock()
	p.byUID["u1"].modelCooldowns["other"] = modelCooldown{Until: until, Reason: `{"code":6001,"msg":"per second"}`}
	p.mu.Unlock()
	if got := p.FreeQuotaCreditCandidates("other", nil); len(got) != 0 {
		t.Fatalf("transient 6001 must not be candidate: %+v", got)
	}
	// 积分低于保底 → 不作为候选
	p.SetCredits("u1", 50, 0)
	if got := p.FreeQuotaCreditCandidates("deepseek-v4.1-flash", nil); len(got) != 0 {
		t.Fatalf("below floor must be skipped: %+v", got)
	}
	p.SetCredits("u1", 500, 0)

	if !p.ClearModelRateCooldown("u1", "deepseek-v4.1-flash") {
		t.Fatal("ClearModelRateCooldown should clear 6004")
	}
	if got := p.FreeQuotaCreditCandidates("deepseek-v4.1-flash", nil); len(got) != 0 {
		t.Fatalf("after clear cands=%+v", got)
	}
	// 瞬时 6001 不可被 ClearModelRateCooldown 清除
	if p.ClearModelRateCooldown("u1", "other") {
		t.Fatal("transient 6001 cooldown must not be cleared")
	}
}

func TestFreeQuotaAuthorizedLocksPaidTierAndFloor(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.SetCredits("u1", 50, 0)
	p.SetCreditFloor(100)
	now := time.Now()
	p.MarkModelFreeQuotaAuthorized("u1", "m", now.Add(time.Hour))

	p.mu.RLock()
	e := p.byUID["u1"]
	authOK := e.freeQuotaAuthorized("m", now)
	p.mu.RUnlock()
	if !authOK {
		t.Fatal("freeQuotaAuthorized should be true within window")
	}
	if !p.floorBlockedForRealmModel(e, "m", "", now) {
		t.Fatal("authorized period must be blocked by credit floor when below floor")
	}
	// 到期后自动失效
	if e.freeQuotaAuthorized("m", now.Add(2*time.Hour)) {
		t.Fatal("authorization must expire after reset_at")
	}
}

func TestNoteModelCostKeepsPaidTierDuringAuthorized(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.SetCredits("u1", 500, 0)
	p.MarkModelFreeQuotaAuthorized("u1", "m", time.Now().Add(time.Hour))
	// 授权后出现一笔 usage.credit=0 的响应：不得把该模型写回免费层（tier 0）
	p.NoteModelCost("u1", "m", 0, 1000)
	p.mu.RLock()
	_, exists := p.byUID["u1"].modelCost["m"]
	p.mu.RUnlock()
	if exists {
		t.Fatal("zero-credit observation during authorized period must not write free-tier cost")
	}
	// 真实扣费观测应照常写入
	p.NoteModelCost("u1", "m", 0.5, 1000)
	p.mu.RLock()
	mc, ok := p.byUID["u1"].modelCost["m"]
	p.mu.RUnlock()
	if !ok || mc.CostPer1k <= 0 {
		t.Fatalf("paid observation should be recorded: %+v ok=%v", mc, ok)
	}
}
