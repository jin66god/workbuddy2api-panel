package server

import (
	"testing"
	"time"
)

// TestGateway401BurstCoalescedIntoOneStrike 同一账号短窗内并发/连续网关 401 只做一次
// refresh 求证与计数；跨窗后的独立失败仍照常累计并按阈值禁用。
func TestGateway401BurstCoalescedIntoOneStrike(t *testing.T) {
	oldWin := gateway401BurstWindow
	gateway401BurstWindow = 20 * time.Millisecond
	defer func() { gateway401BurstWindow = oldWin }()

	up := &gateway401Upstream{mode: "reject"}
	h, _ := newGateway401Handler(t, up)

	// 同窗 3 次 401：只首个进入 refresh 求证/计数，不应被禁用且 refreshN=1。
	for i := 0; i < 3; i++ {
		doGateway401Chat(t, h)
	}
	_, n := up.counts()
	if n != 1 {
		t.Fatalf("burst 3x401 within window should coalesce to 1 refresh, refreshN=%d", n)
	}
	st, _ := h.cfg.Pool.Status("gw1")
	if st.Disabled {
		t.Fatal("burst within window must not disable account")
	}

	// 跨窗再独立失败 2 次：累计到 3 次阈值才禁用（每次 auth_rejected 阻止选号，测试中清掉）。
	h.cfg.Pool.ClearAuthRejected("gw1")
	time.Sleep(30 * time.Millisecond)
	doGateway401Chat(t, h)
	_, n = up.counts()
	if n != 2 {
		t.Fatalf("after window second independent 401 should refresh, refreshN=%d", n)
	}
	st, _ = h.cfg.Pool.Status("gw1")
	if st.Disabled {
		t.Fatal("2 independent failures must not disable yet")
	}
	h.cfg.Pool.ClearAuthRejected("gw1")
	time.Sleep(30 * time.Millisecond)
	doGateway401Chat(t, h)
	_, n = up.counts()
	if n != 3 {
		t.Fatalf("third independent 401 should refresh, refreshN=%d", n)
	}
	st, _ = h.cfg.Pool.Status("gw1")
	if !st.Disabled && !st.AuthRejected {
		t.Fatalf("third independent failure should disable or mark auth_rejected: %+v", st)
	}
}
