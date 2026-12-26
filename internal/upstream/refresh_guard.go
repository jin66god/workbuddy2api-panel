// refresh_guard.go refresh 状态机护栏：拒绝记忆、不确定退避、成功结果复用。
//
// 语义对齐「上游把 refresh token 当一次性凭证」：
//   - invalid_grant / revoked → 会话已死（ErrSessionDead），记下该 RT，之后不再花第二次；
//   - 其它 12153 → 不确定（ErrSessionUncertain），按 1→2→4…封顶 30 分钟退避重问，
//     连续 6 次仍不确定才升级为会话失效；退避期内不再打上游；
//   - 成功结果对旧 RT 复用 60 秒，晚到的调用方不会拿旧 RT 再花一次。
package upstream

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
)

const (
	rtUncertainGiveUp  = 6
	rtRetryBase        = time.Minute
	rtRetryMax         = 30 * time.Minute
	rtRenewedReuseTTL  = 60 * time.Second
	refreshGuardMaxKey = 256
)

type rtUnsureEntry struct {
	n     int
	until time.Time
	err   error
	at    time.Time
}

type rtRenewedEntry struct {
	at        time.Time
	access    string
	refresh   string
	expiresAt int64
	domain    string
	uid       string
}

var refreshGuard = struct {
	mu      sync.Mutex
	refused map[string]string // rt -> 拒绝原因
	unsure  map[string]*rtUnsureEntry
	renewed map[string]rtRenewedEntry // 旧 rt -> 刷新结果
}{refused: map[string]string{}, unsure: map[string]*rtUnsureEntry{}, renewed: map[string]rtRenewedEntry{}}

// isSessionGoneBody 判断 12153 文案是否是「会话确实被吊销」的判词。
func isSessionGoneBody(body string) bool {
	l := strings.ToLower(body)
	return strings.Contains(l, "invalid_grant") || strings.Contains(l, "revoked")
}

func rtRetryWait(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	d := rtRetryBase
	for i := 1; i < n && d < rtRetryMax; i++ {
		d *= 2
	}
	if d > rtRetryMax {
		d = rtRetryMax
	}
	return d
}

// rtGuardCheck 在花 RT 之前检查：已被拒绝 → 直接返回会话失效；退避期内 → 返回缓存错误。
func rtGuardKey(a *auth.Auth, rt string) string {
	if a == nil {
		return "nil|" + rt
	}
	return fmt.Sprintf("%p|%s", a, rt)
}

func rtGuardCheck(a *auth.Auth, rt string) error {
	if rt == "" {
		return nil
	}
	rt = rtGuardKey(a, rt)
	refreshGuard.mu.Lock()
	defer refreshGuard.mu.Unlock()
	if why, ok := refreshGuard.refused[rt]; ok {
		return &Error{Kind: ErrSessionDead, Status: 401,
			Msg: "refresh token 已被上游拒绝，不再重放: " + why}
	}
	if e, ok := refreshGuard.unsure[rt]; ok && time.Now().Before(e.until) {
		return e.err
	}
	return nil
}

// rtGuardOnError 记录一次 refresh 失败：已死 → 记拒绝；不确定 → 计数+退避（达阈升级）。
func rtGuardOnError(a *auth.Auth, rt string, err error) error {
	ue, ok := err.(*Error)
	if !ok || rt == "" {
		return err
	}
	rt = rtGuardKey(a, rt)
	refreshGuard.mu.Lock()
	defer refreshGuard.mu.Unlock()
	switch ue.Kind {
	case ErrSessionDead:
		refreshGuard.refused[rt] = ue.Msg
		if len(refreshGuard.refused) > refreshGuardMaxKey {
			for k := range refreshGuard.refused {
				delete(refreshGuard.refused, k)
				break
			}
		}
		return err
	case ErrSessionUncertain:
		e := refreshGuard.unsure[rt]
		if e == nil {
			e = &rtUnsureEntry{at: time.Now()}
			refreshGuard.unsure[rt] = e
			if len(refreshGuard.unsure) > refreshGuardMaxKey {
				for k := range refreshGuard.unsure {
					delete(refreshGuard.unsure, k)
					break
				}
			}
		}
		e.n++
		e.err = err
		if e.n >= rtUncertainGiveUp {
			refreshGuard.refused[rt] = ue.Msg
			delete(refreshGuard.unsure, rt)
			return &Error{Kind: ErrSessionDead, Status: 401,
				Msg: "refresh 连续 6 次不确定失败，按会话失效处理: " + ue.Msg}
		}
		e.until = time.Now().Add(rtRetryWait(e.n))
		return err
	}
	return err
}

// rtGuardOnSuccess 清掉该 RT 的不确定记录。
func rtGuardOnSuccess(a *auth.Auth, rt string) {
	if rt == "" {
		return
	}
	rt = rtGuardKey(a, rt)
	refreshGuard.mu.Lock()
	delete(refreshGuard.unsure, rt)
	refreshGuard.mu.Unlock()
}

// rtRenewedReuse 检查旧 RT 的复用结果；命中则写回 a（新凭证），返回 true。
func rtRenewedReuse(a *auth.Auth, rt string) bool {
	if rt == "" || a == nil {
		return false
	}
	// 已经是别的 RT（说明别的调用已换新）就不动它。
	if cur := a.RefreshTokenValue(); cur != "" && cur != rt {
		return true
	}
	key := rtGuardKey(a, rt)
	refreshGuard.mu.Lock()
	e, ok := refreshGuard.renewed[key]
	if ok && time.Since(e.at) > rtRenewedReuseTTL {
		delete(refreshGuard.renewed, key)
		ok = false
	}
	refreshGuard.mu.Unlock()
	if !ok {
		return false
	}
	a.Lock()
	defer a.Unlock()
	a.AccessToken = e.access
	if e.refresh != "" {
		a.RefreshToken = e.refresh
	}
	if e.expiresAt > 0 {
		a.ExpiresAt = e.expiresAt
	}
	if e.domain != "" {
		a.Domain = e.domain
	}
	return true
}

// rtRenewedStore 记录一次成功刷新（按旧 RT 索引，60s 内复用）。
func rtRenewedStore(a *auth.Auth, rt, uid, access, refresh string, expiresAt int64, domain string) {
	if rt == "" {
		return
	}
	key := rtGuardKey(a, rt)
	refreshGuard.mu.Lock()
	refreshGuard.renewed[key] = rtRenewedEntry{at: time.Now(), access: access, refresh: refresh, expiresAt: expiresAt, domain: domain, uid: uid}
	if len(refreshGuard.renewed) > refreshGuardMaxKey {
		for k := range refreshGuard.renewed {
			delete(refreshGuard.renewed, k)
			break
		}
	}
	refreshGuard.mu.Unlock()
}

// ResetRefreshGuard 清空刷新护栏状态（拒绝记忆/不确定退避/结果复用）。
func ResetRefreshGuard() {
	refreshGuard.mu.Lock()
	refreshGuard.refused = map[string]string{}
	refreshGuard.unsure = map[string]*rtUnsureEntry{}
	refreshGuard.renewed = map[string]rtRenewedEntry{}
	refreshGuard.mu.Unlock()
}

// ---- 401 按需刷新防抖：刷新签发的令牌仍被 401 时不再反复刷新 ----
//
// 刷新接口持续成功、但新 access token 重发仍被网关（非 12153 的）401 拒绝时，如果每个
// 入站请求都照常按需刷新，就会每次请求都把一次性 refresh token 再轮换一遍——上游据此
// 把整条会话作废（12153 revoked）。两道窗口都按 (accessToken, refreshToken) 比对：
//   - fresh ：刷新刚签发的令牌组，视为「未确认」，窗口内收到 401 不再触发按需刷新；
//   - reject：已确认「刷新后重发仍 401」的令牌组，窗口内不再触发按需刷新。
//
// 换入新令牌（重新登录/导入/再次刷新）后旧记录自然失效（令牌值不再相等）。
const (
	refresh401FreshWindow  = 60 * time.Second
	refresh401RejectWindow = 60 * time.Second
)

type refresh401Stamp struct {
	at    string
	rt    string
	until time.Time
}

// refresh401Key 账号桶键：UID 优先，无 UID 的临时 auth 退回对象指针（与 RefreshToken 单飞同口径）。
func refresh401Key(a *auth.Auth) string {
	if a == nil {
		return ""
	}
	if a.UID != "" {
		return a.UID
	}
	return fmt.Sprintf("%p", a)
}

func (c *Client) refresh401Hit(m map[string]refresh401Stamp, a *auth.Auth) bool {
	if c == nil || a == nil {
		return false
	}
	at, rt := a.AccessTokenValue(), a.RefreshTokenValue()
	if at == "" || rt == "" {
		return false
	}
	c.refresh401Mu.Lock()
	e, ok := m[refresh401Key(a)]
	c.refresh401Mu.Unlock()
	return ok && e.at == at && e.rt == rt && time.Now().Before(e.until)
}

// markRefreshIssued 在刷新成功写回后记录「本次刷新的令牌组」（未确认窗口）。
func (c *Client) markRefreshIssued(a *auth.Auth) {
	if c == nil || a == nil {
		return
	}
	at, rt := a.AccessTokenValue(), a.RefreshTokenValue()
	if at == "" || rt == "" {
		return
	}
	c.refresh401Mu.Lock()
	if c.refresh401Fresh == nil {
		c.refresh401Fresh = map[string]refresh401Stamp{}
	}
	c.refresh401Fresh[refresh401Key(a)] = refresh401Stamp{at: at, rt: rt, until: time.Now().Add(refresh401FreshWindow)}
	c.refresh401Mu.Unlock()
}

// RefreshJustIssued 判断当前令牌组是不是刚由一次刷新签发（未确认窗口内）。
func (c *Client) RefreshJustIssued(a *auth.Auth) bool {
	if c == nil || a == nil {
		return false
	}
	return c.refresh401Hit(c.refresh401Fresh, a)
}

// RefreshAfter401Cooling 判断当前令牌组是否在「刷新后重发仍 401」的防抖窗口内。
func (c *Client) RefreshAfter401Cooling(a *auth.Auth) bool {
	if c == nil || a == nil {
		return false
	}
	return c.refresh401Hit(c.refresh401Reject, a)
}

// NoteRefreshAfter401Rejected 记录「刷新签发的令牌重发仍返回非 12153 的 401」：
// 同一组令牌 refresh401RejectWindow 内不再触发按需刷新。
// rejected 是这次失败请求所用的 access token；与当前令牌不一致（已被再次换新）时不记。
func (c *Client) NoteRefreshAfter401Rejected(a *auth.Auth, rejected string) {
	if c == nil || a == nil {
		return
	}
	at, rt := a.AccessTokenValue(), a.RefreshTokenValue()
	if at == "" || rt == "" {
		return
	}
	if rejected != "" && rejected != at {
		return
	}
	key := refresh401Key(a)
	now := time.Now()
	c.refresh401Mu.Lock()
	if c.refresh401Reject == nil {
		c.refresh401Reject = map[string]refresh401Stamp{}
	}
	if e, ok := c.refresh401Reject[key]; ok && e.at == at && e.rt == rt && now.Before(e.until) {
		c.refresh401Mu.Unlock()
		return // 窗口内重复命中：不刷日志、不顺延
	}
	c.refresh401Reject[key] = refresh401Stamp{at: at, rt: rt, until: now.Add(refresh401RejectWindow)}
	c.refresh401Mu.Unlock()
	log.Printf("WARN: [upstream] 刷新后重发仍 401 acct=%s: 同一组令牌 %s 内不再触发按需刷新（避免连续轮换 refreshToken）",
		logfmt.Label(a.UID, a.Nickname), refresh401RejectWindow)
}
