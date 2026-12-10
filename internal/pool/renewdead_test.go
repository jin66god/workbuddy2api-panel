package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestRenewDeadLifecycle 不可续期态的三条语义：
//   - MarkRenewDead 后 Status 透出 renew_dead + AT 到期快照；
//   - 幂等：重复标记不刷新首次时刻（否则面板上的「已持续多久」被自己的轮询重置）；
//   - 被任何「证明未死」的动作清掉：refresh 成功（ClearSessionDead）、手工复活
//     （ClearRenewDead）。
func TestRenewDeadLifecycle(t *testing.T) {
	at := time.Now().Add(8 * 24 * time.Hour).Truncate(time.Second)
	p := New("")
	p.Add(&auth.Auth{UID: "u1", ExpiresAt: at.Unix()})

	if st, _ := p.Status("u1"); st.RenewDead {
		t.Fatalf("初始不应为 renew_dead: %+v", st)
	}

	p.MarkRenewDead("u1")
	st, ok := p.Status("u1")
	if !ok || !st.RenewDead {
		t.Fatalf("MarkRenewDead 后应透出 renew_dead: %+v", st)
	}
	if st.RenewDeadAt.IsZero() {
		t.Fatal("renew_dead_at 不应为空")
	}
	if !st.ATExpiresAt.Equal(at) {
		t.Fatalf("ATExpiresAt = %v, want %v", st.ATExpiresAt, at)
	}
	if st.ATRemainingDays < 7 || st.ATRemainingDays > 9 {
		t.Fatalf("ATRemainingDays = %d, want ~8", st.ATRemainingDays)
	}

	// 幂等：第二次标记不得改写首次时刻。
	first := st.RenewDeadAt
	time.Sleep(2 * time.Millisecond)
	p.MarkRenewDead("u1")
	if st, _ := p.Status("u1"); !st.RenewDeadAt.Equal(first) {
		t.Fatalf("重复标记刷新了时刻: %v -> %v", first, st.RenewDeadAt)
	}

	// refresh 成功 = RT 链路重新成立 → 一并清掉不可续期标记。
	p.ClearSessionDead("u1")
	if st, _ := p.Status("u1"); st.RenewDead {
		t.Fatalf("ClearSessionDead 后 renew_dead 应被清: %+v", st)
	}

	// 单独清除路径（换上新凭证/手工复活）。
	p.MarkRenewDead("u1")
	p.ClearRenewDead("u1")
	if st, _ := p.Status("u1"); st.RenewDead {
		t.Fatalf("ClearRenewDead 后 renew_dead 应被清: %+v", st)
	}
}

// TestRenewDeadPersistRoundTrip 重启后不能失忆：renew_dead 必须进 state 快照，并在
// 恢复时还原（用内存往返验证，不依赖落盘 IO）。
func TestRenewDeadPersistRoundTrip(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", ExpiresAt: time.Now().Add(72 * time.Hour).Unix()})
	p.MarkRenewDead("u1")

	p.mu.Lock()
	sf := p.stateOverviewLocked()
	p.mu.Unlock()
	if sf.Accounts["u1"].RenewDeadAt == nil {
		t.Fatal("renew_dead_at 未进快照")
	}

	q := New("")
	q.Add(&auth.Auth{UID: "u1", ExpiresAt: time.Now().Add(72 * time.Hour).Unix()})
	q.mu.Lock()
	q.applyAccountsLocked(sf.Accounts)
	q.mu.Unlock()
	st, ok := q.Status("u1")
	if !ok || !st.RenewDead {
		t.Fatalf("重启后 renew_dead 丢失: %+v", st)
	}
}
