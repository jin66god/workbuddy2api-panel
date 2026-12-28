package pool

import (
	"encoding/json"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func orderedPool(t *testing.T, strategy string) *Pool {
	t.Helper()
	auth.SetGlobalEnabled(true)
	t.Cleanup(func() { auth.SetGlobalEnabled(true) })
	p := New("")
	for _, uid := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		p.Add(&auth.Auth{UID: uid})
	}
	for _, uid := range []string{"x", "y"} {
		p.Add(&auth.Auth{UID: uid, Domain: "workbuddy.ai"})
	}
	if err := p.SetScheduling(RegionStrategies{Domestic: strategy, International: strategy, Merged: strategy}, RegionAccountOrder{}); err != nil {
		t.Fatal(err)
	}
	p.SetCostExploreInterval(0)
	return p
}
func wantPick(t *testing.T, p *Pool, tried map[string]bool, model, realm, uid string) {
	t.Helper()
	a := p.PickExcludingForRealm(tried, model, realm)
	if a == nil {
		if uid != "" {
			t.Fatalf("pick nil; want %s", uid)
		}
		return
	}
	if a.UID != uid {
		t.Fatalf("pick %s; want %s", a.UID, uid)
	}
}
func TestRoundRobinAllAccountsAndIndependentCursors(t *testing.T) {
	p := orderedPool(t, RoundRobin)
	for i := 0; i < 21; i++ {
		wantPick(t, p, nil, "m", "cn", string(rune('a'+i%7)))
	}
	wantPick(t, p, nil, "m", "global", "x")
	wantPick(t, p, nil, "other", "cn", "a")
	wantPick(t, p, nil, "m", "global", "y")
	wantPick(t, p, nil, "m", "cn", "a")
	p.Pause("b")
	p.Disable("c", "test")
	p.CooldownSoftForModel("d", time.Hour, time.Now().Add(time.Hour), "m", "6004")
	p.SetMaxInFlight(1)
	if !p.Acquire("e") {
		t.Fatal("acquire")
	}
	wantPick(t, p, nil, "m", "cn", "f")
	p.Release("e")
	p.Revive("b")
	p.Revive("c")
	p.Revive("d")
	wantPick(t, p, nil, "m", "cn", "g")
	wantPick(t, p, nil, "m", "cn", "a")
	wantPick(t, p, nil, "m", "cn", "b")
}
func TestSequentialExhaustTemporaryAndModelIsolation(t *testing.T) {
	p := orderedPool(t, SequentialExhaust)
	for i := 0; i < 10; i++ {
		wantPick(t, p, nil, "m", "cn", "a")
	}
	p.NoteError("a")
	wantPick(t, p, map[string]bool{"a": true}, "m", "cn", "b")
	wantPick(t, p, nil, "m", "cn", "a")
	p.SetMaxInFlight(1)
	p.Acquire("a")
	wantPick(t, p, nil, "m", "cn", "b")
	p.Release("a")
	wantPick(t, p, nil, "m", "cn", "a")
	p.CooldownSoftForModel("a", time.Hour, time.Now().Add(time.Hour), "m", "6004")
	wantPick(t, p, nil, "m", "cn", "b")
	wantPick(t, p, nil, "other", "cn", "a")
	wantPick(t, p, nil, "m", "global", "x")
	p.Revive("a")
	wantPick(t, p, nil, "m", "cn", "b")
	p.Disable("b", "test")
	wantPick(t, p, nil, "m", "cn", "c")
}
func TestOrderedStrategiesRespectCostAndFloor(t *testing.T) {
	for _, strategy := range []string{RoundRobin, SequentialExhaust} {
		t.Run(strategy, func(t *testing.T) {
			p := orderedPool(t, strategy)
			p.SetCreditFloor(100)
			p.SetModelRateOf(func(realm, model string) string { return "1" })
			for uid := range p.byUID {
				p.SetCredits(uid, 50, 0)
			}
			p.NoteModelCost("c", "m", 0, 1000)
			wantPick(t, p, nil, "m", "cn", "c")
			p.CooldownSoftForModel("c", time.Hour, time.Now().Add(time.Hour), "m", "6004")
			wantPick(t, p, nil, "m", "cn", "")
			p.SetCredits("b", 200, 0)
			wantPick(t, p, nil, "m", "cn", "b")
		})
	}
}
func TestOrderedAllCoolingNoFallbackOrCrossRealm(t *testing.T) {
	for _, strategy := range []string{RoundRobin, SequentialExhaust} {
		t.Run(strategy, func(t *testing.T) {
			p := orderedPool(t, strategy)
			for _, uid := range []string{"a", "b", "c", "d", "e", "f", "g"} {
				p.Cooldown(uid, CoolSoft, time.Hour, "429")
			}
			wantPick(t, p, nil, "m", "cn", "")
			wantPick(t, p, nil, "m", "global", "x")
		})
	}
}
func TestOrderedCustomOrderHotUpdateAndMembership(t *testing.T) {
	p := orderedPool(t, RoundRobin)
	order := RegionAccountOrder{Domestic: []string{"c", "a", "c", "missing"}}
	p.SetScheduling(RegionStrategies{Domestic: RoundRobin, International: SequentialExhaust}, order)
	order.Domestic[0] = "g" // 注入后外部修改不污染池。
	for _, uid := range []string{"c", "a", "b", "d", "e", "f", "g", "c"} {
		wantPick(t, p, nil, "m", "cn", uid)
	}
	p.Remove("c")
	wantPick(t, p, nil, "m", "cn", "a")
	p.Add(&auth.Auth{UID: "h"})
	p.SetScheduling(RegionStrategies{Domestic: SequentialExhaust, International: RoundRobin}, RegionAccountOrder{})
	wantPick(t, p, nil, "m", "cn", "a")
	wantPick(t, p, nil, "m", "cn", "a")
	if p.SetScheduling(RegionStrategies{Domestic: "bad"}, RegionAccountOrder{}) == nil {
		t.Fatal("invalid strategy accepted")
	}
	wantPick(t, p, nil, "m", "cn", "a")
}
func TestOrderedPersistenceLocalAndSnapshot(t *testing.T) {
	for _, strategy := range []string{RoundRobin, SequentialExhaust} {
		t.Run(strategy, func(t *testing.T) {
			fp := filepath.Join(t.TempDir(), "state.json")
			p := New(fp)
			accounts := []*auth.Auth{{UID: "a"}, {UID: "b"}, {UID: "x", Domain: "workbuddy.ai"}, {UID: "y", Domain: "workbuddy.ai"}}
			p.SyncToDir(accounts)
			s := RegionStrategies{Domestic: strategy, International: strategy, Merged: strategy}
			p.SetScheduling(s, RegionAccountOrder{})
			wantPick(t, p, nil, "m", "cn", "a")
			wantPick(t, p, nil, "m", "global", "x")
			p.CooldownSoftForModel("a", time.Hour, time.Now().Add(time.Hour), "blocked", "6004")
			p.Close()
			q := New(fp)
			defer q.Close()
			q.SyncToDir(accounts)
			q.SetScheduling(s, RegionAccountOrder{})
			want := "a"
			gwant := "x"
			if strategy == RoundRobin {
				want = "b"
				gwant = "y"
			}
			wantPick(t, q, nil, "m", "cn", want)
			wantPick(t, q, nil, "m", "global", gwant)
			wantPick(t, q, nil, "blocked", "cn", "b")
			// Redis 快照与本地格式共用，JSON 往返后恢复指针。
			p.mu.Lock()
			raw, err := json.Marshal(snapshot{stateFile: p.stateOverviewLocked(), SavedAt: time.Now()})
			p.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			var snap snapshot
			if err = json.Unmarshal(raw, &snap); err != nil {
				t.Fatal(err)
			}
			r := New("")
			r.adoptSnapshot(snap)
			r.SyncToDir(accounts)
			r.SetScheduling(s, RegionAccountOrder{})
			wantPick(t, r, nil, "m", "cn", want)
		})
	}
}
func TestRoundRobinConcurrentFairnessAndLeases(t *testing.T) {
	p := orderedPool(t, RoundRobin)
	const n = 700
	got := make(chan string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); a := p.PickExcludingForRealm(nil, "m", "cn"); got <- a.UID }()
	}
	wg.Wait()
	close(got)
	counts := map[string]int{}
	for uid := range got {
		counts[uid]++
	}
	for _, uid := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		if counts[uid] != 100 {
			t.Fatal(fmt.Sprintf("unfair counts: %v", counts))
		}
	}
	p.SetMaxInFlight(1)
	success := make(chan bool, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); success <- p.Acquire("a") }()
	}
	wg.Wait()
	close(success)
	wins := 0
	for ok := range success {
		if ok {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("lease winners=%d", wins)
	}
	p.Release("a")
}
func TestSequentialCostExplorationDoesNotReplaceCurrent(t *testing.T) {
	p := orderedPool(t, SequentialExhaust)
	p.NoteModelCost("a", "m", 0, 1000)
	wantPick(t, p, nil, "m", "cn", "a")
	p.SetCostExploreInterval(time.Hour)
	wantPick(t, p, nil, "m", "cn", "b")
	wantPick(t, p, nil, "m", "cn", "a")
}

// TestMergedStrategyDefaultAndOrdered 合并池（realm 空：auto: 合并模式 / 未指定域选号）策略：
// 缺省加权随机（与历史一致）；pool.strategy.merged 设为 round_robin 时按有序策略轮转。
func TestMergedStrategyDefaultAndOrdered(t *testing.T) {
	q := New("")
	q.Add(&auth.Auth{UID: "a"})
	q.Add(&auth.Auth{UID: "b"})
	if got := q.StrategyForRealm(""); got != WeightedRandom {
		t.Fatalf("merged default strategy = %q want weighted_random", got)
	}
	if err := q.SetScheduling(RegionStrategies{
		Domestic: RoundRobin, International: WeightedRandom, Merged: RoundRobin,
	}, RegionAccountOrder{Domestic: []string{"b", "a"}}); err != nil {
		t.Fatal(err)
	}
	if got := q.StrategyForRealm(""); got != RoundRobin {
		t.Fatalf("merged strategy = %q want round_robin", got)
	}
	wantPick(t, q, nil, "m", "", "b")
	wantPick(t, q, nil, "m", "", "a")
	wantPick(t, q, nil, "m", "", "b")
	// 非法 merged 值被 Normalize 拒绝
	if err := q.SetScheduling(RegionStrategies{Merged: "bad"}, RegionAccountOrder{}); err == nil {
		t.Fatal("invalid merged strategy accepted")
	}
}
