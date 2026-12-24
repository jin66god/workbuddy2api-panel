// 测活：面板单测、全部测活和定时测活给一个号发一条最短的真实对话（见 server.TestAccount）。
// 这里记上次测活的结果、测通后恢复这个号，以及挑出该定时测的号。
package pool

import (
	"sort"
	"time"
)

// ManualDisableReason 面板上手动点「禁用」写的原因。测活测通不解除这种禁用。
const ManualDisableReason = "manual disable (panel)"

// LivenessResult 一次测活的结果，账号卡片上的「上次测活」。存进 state.json，重启不丢。
type LivenessResult struct {
	At         time.Time `json:"at"`
	OK         bool      `json:"ok"`
	Model      string    `json:"model,omitempty"`
	Status     int       `json:"status,omitempty"`
	Error      string    `json:"error,omitempty"`
	TTFBMs     int64     `json:"ttfb_ms,omitempty"`
	DurationMs int64     `json:"duration_ms,omitempty"`
	Credit     float64   `json:"credit,omitempty"`
	// Scheduled 定时测活发起的；面板上点的为 false。
	Scheduled bool `json:"scheduled,omitempty"`
	// Recovered 测通后解除了冷却、熔断或网关自动加的禁用。
	Recovered bool `json:"recovered,omitempty"`
}

// RecordLiveness 记下这个号最近一次测活的结果；uid 不存在返回 false。
func (p *Pool) RecordLiveness(uid string, r LivenessResult) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	e.liveness = &r
	p.dirty.Store(true)
	return true
}

// RecoverAfterLiveness 测活测通后恢复这个号：清账号级冷却（限流、余额不足）和测的这个
// 模型的模型级冷却，解除网关自动加的禁用（凭证失效、风控限制，测通说明已经好了）。
// 熔断和连败计数在测活请求成功时已由 NoteSuccess 清掉。人工禁用、暂停选号不动。
// 返回这里有没有解除什么。
func (p *Pool) RecoverAfterLiveness(uid, model string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	now := time.Now()
	changed := false
	if e.disabled && e.reason != ManualDisableReason {
		e.disabled = false
		e.reason = ""
		e.sessionDeadFails = 0
		changed = true
	}
	if now.Before(e.until) {
		e.until = time.Time{}
		e.reason = ""
		e.softStreak = 0
		e.coolKind = 0
		changed = true
	}
	if mc, ok := e.modelCooldowns[model]; ok {
		delete(e.modelCooldowns, model)
		if now.Before(mc.Until) {
			changed = true
		}
	}
	if changed {
		p.dirty.Store(true)
	}
	return changed
}

// LivenessDue 定时测活要测的号：整个号在限流冷却、熔断或连败降权中的。
// 余额不足的冷却有余额刷新管，只是某个模型限额的号别的模型照常能用，都不测；
// 禁用（人工或网关自动）、暂停选号和凭证已失效的也不测。按 UID 排序。
func (p *Pool) LivenessDue(now time.Time) []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []string
	for uid, e := range p.byUID {
		if e.unusable() {
			continue
		}
		soft := now.Before(e.until) && e.coolKind == CoolSoft
		if soft || now.Before(e.breakerUntil) || now.Before(e.degradeUntil) {
			out = append(out, uid)
		}
	}
	sort.Strings(out)
	return out
}
