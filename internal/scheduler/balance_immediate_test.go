package scheduler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestBalanceRefreshImmediateSkipsStagger 面板手动刷新不等账号级起跑错峰。
//
// 错峰窗口 = 周期 × jitter（默认 5m × 15% = 45s），周期任务需要它；
// 手动刷新跟着等会让按钮长时间停在「刷新中…」。这里把窗口压到 1s 并断言
// Immediate 版在 300ms 内返回。
func TestBalanceRefreshImmediateSkipsStagger(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"OK","data":{}}`))
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(&auth.Auth{
		UID: "u1", AccessToken: "at", RefreshToken: "rt",
		ExpiresAt: time.Now().Add(24 * time.Hour).Unix(),
	})
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})
	s.SetBalanceInterval(2 * time.Second)
	s.SetJitter(500, 0) // 50% × 2s = 1s 错峰窗口

	start := time.Now()
	s.RunBalanceRefreshNowImmediate()
	if d := time.Since(start); d > 300*time.Millisecond {
		t.Fatalf("手动刷新耗时 %v，应跳过 1s 错峰窗口（≤300ms）", d)
	}
}
