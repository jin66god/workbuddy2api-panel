// gateway401.go 同一账号并发网关 401 合并窗。
//
// 同一账号并发的多条在途请求可同时收到网关 401（APISIX/openresty HTML 页，
// token 被边缘判死）：每个 401 若各自做 refresh 求证并各计一次 session dead，
// 连续 3 次阈值会在 ~1 秒内被打满并禁用账号。它们是一次事件，不是三次。
// 窗口内只让首个 401 进入求证/计数，其余跳过（仍按失败换号，不罚号）。
package server

import (
	"sync"
	"time"
)

// gateway401BurstWindow 同一账号两次网关 401 至少间隔这么久才算两次独立失败。
// var 供测试注入。
var gateway401BurstWindow = 5 * time.Second

// gateway401Gate 网关 401 的每账号合并窗（Handler 内嵌，零值可用）。
type gateway401Gate struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// claim 报告该账号本次网关 401 是否算一次新的失败（窗口内首个 true，其余 false）。
func (g *gateway401Gate) claim(uid string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.last == nil {
		g.last = map[string]time.Time{}
	}
	if t, ok := g.last[uid]; ok && now.Sub(t) < gateway401BurstWindow {
		return false
	}
	g.last[uid] = now
	if len(g.last) > 4096 {
		for u, t := range g.last {
			if now.Sub(t) >= gateway401BurstWindow {
				delete(g.last, u)
			}
		}
	}
	return true
}
