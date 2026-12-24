package scheduler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

func TestLivenessUnavailableAndBatch(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	p.Add(&auth.Auth{UID: "u2", AccessToken: "at2", ExpiresAt: 9999999999})
	p.SetCredits("u1", 1000, 0)
	p.SetCredits("u2", 1000, 0)
	s := New(Config{Pool: p})

	if _, _, err := s.TestAccount(context.Background(), "u1", ""); !errors.Is(err, ErrLivenessUnavailable) {
		t.Fatalf("未接测活应返回 ErrLivenessUnavailable，got %v", err)
	}

	var mu sync.Mutex
	var seen []string
	done := make(chan struct{}, 10)
	s.SetLiveness(func(_ context.Context, uid, _ string, scheduled bool) (pool.LivenessResult, string, error) {
		mu.Lock()
		seen = append(seen, uid)
		mu.Unlock()
		done <- struct{}{}
		return pool.LivenessResult{At: time.Now(), OK: true}, "ok", nil
	})
	res, _, err := s.TestAccount(context.Background(), "u1", "")
	if err != nil || !res.OK {
		t.Fatalf("单号测活失败: res=%+v err=%v", res, err)
	}
	for len(done) > 0 {
		<-done
	}
	n, err := s.StartLivenessFor([]string{"u1", "u2"})
	if err != nil || n != 2 {
		t.Fatalf("批量测活应测 2 个号: n=%d err=%v", n, err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("批量测活超时未完成")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 { // 单号 1 次 + 批量 2 次
		t.Fatalf("测活调用次数错误: %v", seen)
	}
}
