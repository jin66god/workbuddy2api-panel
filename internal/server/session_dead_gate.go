package server

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// 短窗连续多号 12153 止损熔断门。
//
// 背景：上游对国内号触发实时会话风控（或整批清 session）时，一个号会在请求上
// 当场 401 + refresh 12153（refresh token revoked）。本库既有换号逻辑在禁掉这
// 个号后立刻换下一个健康号重发同一笔请求，叠加客户端自动重试，会在几分钟内把
// 整池健康号逐个送死（实测 7 个 CN 号 4 分钟内全灭）。
//
// 策略：按 realm 独立计数——sessionDeadBurstWindow（60s）内同一 realm 出现
// >= sessionDeadBurstThreshold（2）个不同且原先未禁用的账号遭遇 12153 时，暂停
// 该 realm 派发 sessionDeadBurstPause（2 分钟）。
//   - 单号 12153 永不触发；已禁用的号复测再回 12153 不计入。
//   - 熔断期内：选号后直接 503 session_dead_circuit_open + Retry-After，零上游请求；
//     期内新命中不续期（保守自然解除）。
//   - 任意同 realm 账号请求成功（含单号测活）即提前解除并清空窗口计数。
//   - 状态只在进程内，重启清零。
var (
	sessionDeadBurstWindow = 60 * time.Second
	sessionDeadBurstPause  = 2 * time.Minute
)

const (
	sessionDeadBurstThreshold = 2
	sessionDeadCircuitCode    = "session_dead_circuit_open"
)

var errSessionDeadCircuit = errors.New("session dead circuit open: dispatch paused")

func normalizeSessionDeadRealm(realm string) string {
	if realm == "" {
		return "cn"
	}
	return realm
}

type sessionDeadGate struct {
	mu    sync.Mutex
	hits  map[string]map[string]time.Time // realm → uid → 最近一次 12153 时刻
	until map[string]time.Time            // realm → 熔断截止时刻
}

// note 记录账号 uid 在 realm 上发生的一次新 12153。
// wasDisabled 为真表示该号此前已禁用（复测再回 12153），不计入。
// 返回记账后该 realm 的熔断门是否处于激活态及截止时刻：
//   - 已激活（now < until）：不续期、不记账；
//   - 未激活：记录 hits[realm][uid]=now（同号覆盖不累计），剪枝窗外旧记录；
//     不同账号数达阈值即激活至 now+sessionDeadBurstPause、清空判定窗并打 WARN。
func (g *sessionDeadGate) note(realm, uid string, wasDisabled bool) (bool, time.Time) {
	if wasDisabled || uid == "" {
		return false, time.Time{}
	}
	realm = normalizeSessionDeadRealm(realm)
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if until, ok := g.until[realm]; ok {
		if now.Before(until) {
			return true, until
		}
		delete(g.until, realm)
	}
	if g.hits == nil {
		g.hits = map[string]map[string]time.Time{}
	}
	if g.until == nil {
		g.until = map[string]time.Time{}
	}
	hits := g.hits[realm]
	if hits == nil {
		hits = map[string]time.Time{}
		g.hits[realm] = hits
	}
	hits[uid] = now
	for u, t := range hits {
		if now.Sub(t) > sessionDeadBurstWindow {
			delete(hits, u)
		}
	}
	if len(hits) >= sessionDeadBurstThreshold {
		until := now.Add(sessionDeadBurstPause)
		g.until[realm] = until
		log.Printf("WARN: [server] 12153 止损熔断: %s 内 %d 个 %s 账号连续返回 12153 会话吊销，暂停该域派发至 %s（请检查外部 X-Device-Token 时效/平台画像或出口风控；到期自动恢复，单号测活通过可提前解除）",
			sessionDeadBurstWindow, len(hits), realm, until.Format(time.RFC3339))
		delete(g.hits, realm)
		return true, until
	}
	return false, time.Time{}
}

// paused 报告指定 realm 的熔断门当前是否处于激活态，并惰性清理已过期条目。
func (g *sessionDeadGate) paused(realm string) (time.Time, bool) {
	realm = normalizeSessionDeadRealm(realm)
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	until, ok := g.until[realm]
	if !ok {
		return time.Time{}, false
	}
	if !now.Before(until) {
		delete(g.until, realm)
		return time.Time{}, false
	}
	return until, true
}

// clear 在指定 realm 上有账号请求成功时调用：清空该分组的窗口命中记录；
// 若原先正处于激活熔断态则提前解除并记录 INFO 日志，返回 true。
func (g *sessionDeadGate) clear(realm, acctLabel string) bool {
	realm = normalizeSessionDeadRealm(realm)
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.hits, realm)
	until, ok := g.until[realm]
	if !ok {
		return false
	}
	delete(g.until, realm)
	if !now.Before(until) {
		return false
	}
	if acctLabel == "" {
		acctLabel = "(unknown)"
	}
	log.Printf("INFO: [server] 12153 止损熔断已解除: %s 账号 %s 请求成功，提前恢复该域派发",
		realm, acctLabel)
	return true
}

// sessionDeadRetryAfter 计算 Retry-After 秒数（至少 5 秒）。
func sessionDeadRetryAfter(until time.Time) int {
	sec := int(time.Until(until).Seconds())
	if sec < 5 {
		sec = 5
	}
	return sec
}

// sessionDeadCircuitError 组装熔断期内的错误文案与提示。
func sessionDeadCircuitError(until time.Time) (msg, hint string, retryAfter int) {
	retryAfter = sessionDeadRetryAfter(until)
	msg = fmt.Sprintf("multiple accounts just had their sessions revoked by upstream (12153); dispatch for this realm is paused until %s to protect healthy accounts",
		until.Format("15:04:05"))
	hint = "上游刚连续吊销了多个账号的会话（12153），网关已暂停向该域派发以防整池健康号被逐个清掉；到期自动恢复，修复外部 X-Device-Token/平台画像后对任意健康号测活通过即可提前解除"
	return msg, hint, retryAfter
}

// accountDisabled 返回 uid 在池中此刻是否已禁用；避免对已禁用号复测回 12153 时重复触发熔断。
func (h *Handler) accountDisabled(uid string) bool {
	if h == nil || h.cfg.Pool == nil || uid == "" {
		return false
	}
	st, ok := h.cfg.Pool.Status(uid)
	return ok && st.Disabled
}
