// 官网网页形状的请求（成长中心族：猫猫旅行、成长任务、连登、抽奖、热力图、补签卡、
// 积分补偿）。
//
// 为什么单独一套：这些接口只由官网网页发——桌面端点「成长中心」会在浏览器里打开
// www.workbuddy.cn/profile/growth-center，网页的 axios 实例只靠 Cookie 认人
// （withCredentials），不带 Authorization，X-Client-Platform 是 web，并带浏览器
// 的 UA 提示与 Sec-Fetch-*。用桌面后台服务的头（Bearer + X-User-Id + X-Domain）
// 打这些接口，渠道对不上。
//
// 登录态：POST {chatBase}/v2/plugin/device/auth/code 换一次性登录码，再用它打开
// {web}/console/client-login?code=&target=… 种下 session Cookie（7 天）。
package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

const (
	webPageGrowthCenter = "/profile/growth-center" // 成长中心（Referer 用）
	webSessionCookie    = "session"
	browserUA           = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36"
)

// webSession 单账号在一个网页域上的 Cookie 罐 + 取登录态的单飞锁。
type webSession struct {
	mu  sync.Mutex
	jar http.CookieJar
}

// webSessions 按「域|uid」隔离：同账号在 workbuddy.cn 与 codebuddy.cn 的登录态不同。
type webSessions struct {
	mu   sync.Mutex
	jars map[string]*webSession
}

func (c *Client) webSessionFor(a *auth.Auth) *webSession {
	key := c.webBase(a) + "|" + a.UID
	c.webSessOnce.Do(func() { c.webSess = &webSessions{jars: map[string]*webSession{}} })
	c.webSess.mu.Lock()
	defer c.webSess.mu.Unlock()
	ws, ok := c.webSess.jars[key]
	if !ok {
		jar, _ := cookiejar.New(nil)
		ws = &webSession{jar: jar}
		c.webSess.jars[key] = ws
	}
	return ws
}

// webBase 网页域：按凭证签发方选，老 codebuddy.cn 号不能打 workbuddy.cn。
func (c *Client) webBaseFor(a *auth.Auth) string {
	if a != nil {
		if d := a.DomainValue(); strings.Contains(d, "codebuddy.cn") {
			return "https://www.codebuddy.cn"
		}
	}
	if c.globalOn(a) {
		return "https://www.workbuddy.ai"
	}
	if c.WebBaseCN != "" {
		return c.WebBaseCN
	}
	return "https://www.workbuddy.cn"
}

// webHeaders 网页 axios 形状的头。不带 Authorization / X-User-Id / X-Domain /
// X-Product / X-Request-ID / X-Tenant-Id——网页真机一个都不发。
func (c *Client) webHeaders(req *http.Request, a *auth.Auth, referer string) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if req.Body != nil && req.Body != http.NoBody {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Client-Platform", "web")
	if a != nil && a.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
	}
	base := c.webBaseFor(a)
	if req.Method != http.MethodGet {
		req.Header.Set("Origin", base)
	}
	req.Header.Set("Referer", base+referer)
	ua := browserUA
	if c.UserAgent != "" {
		ua = c.UserAgent
	}
	req.Header.Set("User-Agent", ua)
	if c.UserAgent == "" {
		req.Header.Set("Sec-CH-UA", `"Chromium";v="152", "Not?A_Brand";v="24", "Google Chrome";v="152"`)
		req.Header.Set("Sec-CH-UA-Mobile", "?0")
		req.Header.Set("Sec-CH-UA-Platform", `"macOS"`)
	}
	if a != nil && a.IsGlobal() {
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	} else {
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")
}

// webJSON 按官网网页形状发请求并解信封。401 时清罐重取登录态一次。
func (c *Client) webJSON(a *auth.Auth, method, path, referer string, body any) (json.RawMessage, error) {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	do := func() (json.RawMessage, int, error) {
		ws := c.webSessionFor(a)
		jar, err := c.ensureWebSession(a, ws)
		if err != nil {
			// 取不到网页登录态（账号不支持取码 / 端点被拦 / 测试后端）：降级为无
			// Cookie 直发一次。网页接口在没有登录态时通常回 401，交由上面的判词
			// 逻辑处理；这比整条链路直接失败更接近官方「浏览器没登录」的形态。
			jar = ws.jar
		}
		var rdr io.Reader
		if raw != nil {
			rdr = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(context.Background(), method, c.webBaseFor(a)+path, rdr)
		if err != nil {
			return nil, 0, err
		}
		c.webHeaders(req, a, referer)
		hc := c.webClient(jar)
		resp, err := hc.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return nil, resp.StatusCode, err
		}
		if resp.StatusCode == http.StatusUnauthorized {
			// 12153 / Offline user session 走会话失效判词，其余 401 按网关拒绝网关层，
			// 交给调用方走 refresh 路径（与桌面形状的错误语义保持一致）。
			return nil, resp.StatusCode, &Error{Kind: Classify(resp.StatusCode, string(data)), Status: resp.StatusCode, Msg: clip(string(data))}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, resp.StatusCode, &Error{Kind: ErrClient, Status: resp.StatusCode, Msg: clip(string(data))}
		}
		return data, resp.StatusCode, nil
	}
	data, status, err := do()
	if err != nil {
		if ue, ok := err.(*Error); ok && ue.Status == http.StatusUnauthorized {
			// 401 先清罐重取登录态再试一次；仍 401 按判词返回（12153 → session dead）。
			c.dropWebSession(a)
			data, status, err = do()
		}
	}
	if err != nil {
		return nil, err
	}
	_ = status
	return unwrapEnvelope(data)
}

// webClient 带指定 Cookie 罐的 HTTP 客户端，复用主传输层（保留 TLS 指纹）。
func (c *Client) webClient(jar http.CookieJar) *http.Client {
	tr := http.DefaultTransport
	if c != nil && c.HTTP != nil && c.HTTP.Transport != nil {
		tr = c.HTTP.Transport
	}
	return &http.Client{Jar: jar, Transport: tr, Timeout: 30 * time.Second}
}

// dropWebSession 清掉某账号的网页登录态（401 后重取）。
func (c *Client) dropWebSession(a *auth.Auth) {
	key := c.webBaseFor(a) + "|" + a.UID
	if c.webSess == nil {
		return
	}
	c.webSess.mu.Lock()
	delete(c.webSess.jars, key)
	c.webSess.mu.Unlock()
}

var deviceCodeRE = regexp.MustCompile(`"(?:deviceCode|device_code|code)"\s*:\s*"([A-Za-z0-9_\-\.]{8,})"`)

// ensureWebSession 保证罐里有 session Cookie；没有就取一次性登录码换一次。
func (c *Client) ensureWebSession(a *auth.Auth, ws *webSession) (http.CookieJar, error) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if hasWebSession(ws.jar, c.webBaseFor(a)) {
		return ws.jar, nil
	}
	code, err := c.webDeviceCode(a)
	if err != nil {
		return nil, err
	}
	if err := c.webClientLogin(a, ws.jar, code); err != nil {
		return nil, err
	}
	if !hasWebSession(ws.jar, c.webBaseFor(a)) {
		return nil, &Error{Kind: ErrClient, Status: http.StatusUnauthorized, Msg: "client-login 未种下 session Cookie"}
	}
	return ws.jar, nil
}

func hasWebSession(jar http.CookieJar, base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	for _, ck := range jar.Cookies(u) {
		if ck.Name == webSessionCookie && ck.Value != "" {
			return true
		}
	}
	return false
}

// webDeviceCode POST /v2/plugin/device/auth/code（桌面后台服务同款：带账号令牌与
// refresh token，无登录态）。
func (c *Client) webDeviceCode(a *auth.Auth) (string, error) {
	req, err := http.NewRequest(http.MethodPost, c.chatBase(a)+"/v2/plugin/device/auth/code", bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.AccessTokenValue())
	if a.UID != "" {
		req.Header.Set("X-User-Id", a.UID)
	}
	if a.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
		req.Header.Set("X-Tenant-Id", a.EnterpriseID)
	}
	if d := a.DomainValue(); d != "" {
		req.Header.Set("X-Domain", d)
	} else {
		req.Header.Set("X-Domain", c.chatHost(a))
	}
	if rt := a.RefreshTokenValue(); rt != "" {
		req.Header.Set("X-Refresh-Token", rt)
	}
	resp, err := c.webClient(nil).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", &Error{Kind: Classify(resp.StatusCode, string(body)), Status: resp.StatusCode, Msg: clip(string(body))}
	}
	if m := deviceCodeRE.FindSubmatch(body); len(m) == 2 {
		return string(m[1]), nil
	}
	return "", fmt.Errorf("device/auth/code 响应里没有登录码: %s", clip(string(body)))
}

// webClientLogin 用登录码打开 client-login，跟 302 到成长中心页并收下 session Cookie。
func (c *Client) webClientLogin(a *auth.Auth, jar http.CookieJar, code string) error {
	target := url.Values{}
	target.Set("code", code)
	target.Set("target", webPageGrowthCenter)
	u := c.webBaseFor(a) + "/console/client-login?" + target.Encode()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	c.webHeaders(req, a, webPageGrowthCenter)
	resp, err := c.webClient(jar).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return &Error{Kind: ErrClient, Status: resp.StatusCode, Msg: "client-login 被拒"}
	}
	return nil
}

// unwrapEnvelope 解开 {"code":0,"data":…} 信封；code 非 0 视为业务错误。
func unwrapEnvelope(raw []byte) (json.RawMessage, error) {
	var env struct {
		Code *int            `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Code == nil {
		return raw, nil
	}
	if *env.Code != 0 {
		return nil, &Error{Kind: ErrClient, Status: http.StatusOK, Msg: fmt.Sprintf("code=%d %s", *env.Code, clip(env.Msg))}
	}
	return env.Data, nil
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		return s[:200]
	}
	return s
}
