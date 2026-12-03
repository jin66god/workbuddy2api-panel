package server

import (
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// noSelectLogInterval 同一 (realm, model, 成因) 组合两条「选不到号」日志的最小间隔。
//
// 为什么要限频：选中不了号时每个请求都会走到这里，突发流量下（客户端按 1s 重试）
// 一分钟能刷出几百行，把真正的一次性故障挤出日志环。限频后仍能看见「最先发生的
// 那一次」以及成因随时间的变化（成因键参与去重）。
const noSelectLogInterval = time.Minute

var (
	noSelectMu   sync.Mutex
	noSelectLast = map[string]time.Time{}
)

// logNoSelectable 池子里挑不出可派发的账号时记一条（按 realm+model+成因限频）。
//
// why 由调用方按 pick 的判据顺序算好（pool.NoPickForRealm）：这条日志的价值全在
// 「是哪一类把号挡完的」——只报 total/healthy 仍然得靠人去猜，而 /status 上这些号
// 看起来全都正常。
// 打点时机是「最终错误码定稿之后」：选号失败不等于最终回 503——全池该模型繁忙时可能
// 回 400 model_busy，被封号潮暂停时回 upstream_restriction_wave。在选号处就地打日志，
// 文案里的状态码会与客户端实际收到的响应不一致。
func (h *Handler) logNoSelectable(realm, model string, status int, code string, why pool.NoPick) {
	if h.cfg.Pool == nil {
		return
	}
	key := fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%s", realm, model, status, code, why.String())
	now := time.Now()
	noSelectMu.Lock()
	if last, ok := noSelectLast[key]; ok && now.Sub(last) < noSelectLogInterval {
		noSelectMu.Unlock()
		return
	}
	if len(noSelectLast) > 512 { // 防 key 无限膨胀（模型名来自客户端）
		noSelectLast = map[string]time.Time{}
	}
	noSelectLast[key] = now
	noSelectMu.Unlock()

	tail := ""
	if onlyInFlightFull(why) {
		// healthy=0 与 in_flight_full=N 并排出现时，读者会以为账号出事。
		tail = "（全池在途占满，账号本身没有故障）"
	}
	log.Printf("WARN: [pool] no selectable account realm=%q model=%q no_pick{%s} —— 该域本请求最终返回 %d %s%s；按上面的计数定位是哪道闸门挡住了候选",
		realm, model, why.String(), status, code, tail)
}
