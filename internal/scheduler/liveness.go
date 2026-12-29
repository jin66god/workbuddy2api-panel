// 测活排程：定时测活（每 schedule.liveness_minutes 分钟测一遍整个号在冷却、熔断中的号，
// 测通就提前恢复）、面板的「全部测活」和多选后的批量测活。测活本身在
// server.Handler.TestAccount，由 main 接上（SetLiveness）。

package scheduler

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// LivenessFunc 测活一个号（server.Handler.TestAccount）：model 为空时挑这个号能接的最便宜
// 的模型，返回结果和上游回复的文字。号不存在、挑不出模型返回 error，上游的失败写在结果里。
type LivenessFunc func(ctx context.Context, uid, model string, scheduled bool) (pool.LivenessResult, string, error)

// livenessAllConcurrency 全部测活同时测几个号。定时测活一个一个来，要测的号本来就少。
const livenessAllConcurrency = 1

var (
	// ErrLivenessBusy 已有一批测活在跑（全部测活或定时测活）。
	ErrLivenessBusy = errors.New("已有一批测活在跑，跑完再试")
	// ErrLivenessUnavailable 测活没接上（main 没调 SetLiveness，只在测试和裸用时出现）。
	ErrLivenessUnavailable = errors.New("liveness not available")
)

// SetLiveness 接上测活（server 建得比 scheduler 晚，事后接线）。
func (s *Scheduler) SetLiveness(fn LivenessFunc) {
	s.livenessMu.Lock()
	s.livenessFn = fn
	s.livenessMu.Unlock()
}

func (s *Scheduler) liveness() LivenessFunc {
	s.livenessMu.Lock()
	defer s.livenessMu.Unlock()
	return s.livenessFn
}

// TestAccount 面板单测一个号；不受「同时只跑一批」限制。
func (s *Scheduler) TestAccount(ctx context.Context, uid, model string) (pool.LivenessResult, string, error) {
	fn := s.liveness()
	if fn == nil {
		return pool.LivenessResult{}, "", ErrLivenessUnavailable
	}
	return fn(ctx, uid, model, false)
}

// StartLivenessAll 面板「全部测活」：后台测所有没被人工禁用的号（暂停选号、网关自动禁用
// 的也测），同时测 livenessAllConcurrency 个，结果记在各号的「上次测活」里。返回要测的号数。
func (s *Scheduler) StartLivenessAll() (int, error) {
	return s.startLivenessBatch("全部测活", func(st pool.Status) bool {
		return !st.Disabled || st.DisabledReason != pool.ManualDisableReason
	})
}

// StartLivenessFor 面板多选后的批量测活：后台测选中的号，人工禁用的也测（是使用者自己
// 挑的），不在池里的 uid 不管。并发和结果记法同全部测活，和它、定时测活共用「同时只跑
// 一批」。返回要测的号数。
func (s *Scheduler) StartLivenessFor(uids []string) (int, error) {
	want := make(map[string]bool, len(uids))
	for _, uid := range uids {
		want[uid] = true
	}
	return s.startLivenessBatch("批量测活", func(st pool.Status) bool { return want[st.UID] })
}

func (s *Scheduler) startLivenessBatch(kind string, pick func(pool.Status) bool) (int, error) {
	fn := s.liveness()
	if fn == nil {
		return 0, ErrLivenessUnavailable
	}
	if !s.livenessRunning.CompareAndSwap(false, true) {
		return 0, ErrLivenessBusy
	}
	var uids []string
	for _, st := range s.cfg.Pool.List() {
		if pick(st) {
			uids = append(uids, st.UID)
		}
	}
	go func() {
		defer s.livenessRunning.Store(false)
		s.runLiveness(context.Background(), fn, uids, livenessAllConcurrency, kind, false)
	}()
	return len(uids), nil
}

// RunLivenessNow 定时测活一轮：测 pool.LivenessDue 挑出的号，一个一个来。上一批还没跑完就跳过。
func (s *Scheduler) RunLivenessNow() {
	s.runLivenessScheduled(context.Background())
}

func (s *Scheduler) runLivenessScheduled(ctx context.Context) {
	fn := s.liveness()
	if fn == nil || !s.livenessRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.livenessRunning.Store(false)
	if uids := s.cfg.Pool.LivenessDue(time.Now()); len(uids) > 0 {
		s.runLiveness(ctx, fn, uids, 1, "定时测活", true)
	}
}

// runLiveness 按并发上限测完 uids，前后各记一行任务日志（kind 写是哪种测活）。
// conc<=1 时账号之间按任务节流等待（人工/定时批次都是如此）。
func (s *Scheduler) runLiveness(ctx context.Context, fn LivenessFunc, uids []string, conc int, kind string, scheduled bool) {
	shuffleStrings(uids)
	log.Printf("liveness %s开始：%d 个号", kind, len(uids))
	var ok, bad atomic.Int32
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	for i, uid := range uids {
		if ctx.Err() != nil {
			break
		}
		if i > 0 && conc <= 1 {
			if d := s.accountPacingDelay(); d > 0 {
				t := time.NewTimer(d)
				select {
				case <-ctx.Done():
					t.Stop()
				case <-t.C:
				}
			}
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(uid string) {
			defer wg.Done()
			defer func() { <-sem }()
			res, _, err := fn(ctx, uid, "", scheduled)
			switch {
			case err != nil:
				log.Printf("liveness WARN %v", err)
				bad.Add(1)
			case res.OK:
				ok.Add(1)
			default:
				bad.Add(1)
			}
		}(uid)
	}
	wg.Wait()
	log.Printf("liveness %s结束：%d 个通，%d 个不通", kind, ok.Load(), bad.Load())
}

// StartLiveness 启动定时测活循环：每 interval 跑一轮 RunLivenessNow。interval<=0 先不跑，
// 等 SetLivenessInterval 打开（面板改配置）。ctx 取消即退出。
func (s *Scheduler) StartLiveness(ctx context.Context, interval time.Duration) {
	if interval < 0 {
		interval = 0
	}
	s.livenessInterval.Store(int64(interval))
	if !s.livenessStarted.CompareAndSwap(false, true) {
		return
	}
	go func() {
		var logged time.Duration = -1
		for {
			cur := time.Duration(s.livenessInterval.Load())
			if cur != logged {
				if cur > 0 {
					log.Printf("scheduler: 定时测活每 %s（只测冷却、熔断中的号）", cur)
				} else if logged > 0 {
					log.Printf("scheduler: 定时测活已关闭")
				}
				logged = cur
			}
			if cur <= 0 {
				select {
				case <-ctx.Done():
					return
				case <-s.rearmLiveness:
					continue
				}
			}
			delay := cur + periodicJitter(cur, s.periodicJitterFor(false), "live")
			if delay < 0 {
				delay = 0
			}
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.rearmLiveness:
				timer.Stop() // 间隔已变：按新值重算
			case <-timer.C:
				s.runLivenessScheduled(ctx)
			}
		}
	}()
}

// SetLivenessInterval 热改定时测活间隔；<=0 关闭（面板关掉开关时）。
func (s *Scheduler) SetLivenessInterval(d time.Duration) {
	s.livenessInterval.Store(int64(max(d, 0)))
	poke(s.rearmLiveness)
}
