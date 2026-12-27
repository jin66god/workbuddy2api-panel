// device_token.go 外部设备令牌（X-Device-Token）面板 API：内存推送 / 状态 / 清除 / 刷新。
//
// 路由（均复用面板 Bearer api_key 鉴权，语义见 internal/upstream/device_token.go）：
//
//	PUT    /panel/api/device_token                    全局推送 {"token","ttl_seconds"}
//	DELETE /panel/api/device_token[?all=1]            清全局；all=1 清全局 + 全部按号
//	GET    /panel/api/device_token                    脱敏状态（不含完整令牌）
//	POST   /panel/api/device_token/refresh            立即清文件缓存并淘汰过期推送
//	PUT    /panel/api/accounts/{uid}/device_token     按号推送 {"token","ttl_seconds"}
//	DELETE /panel/api/accounts/{uid}/device_token     清按号推送
//	GET    /panel/api/accounts/{uid}/device_token     单号解析来源（脱敏）
//
// 推送的令牌只驻留进程内存、不落盘；turing-sdk / Node / Wine 由外部供给器运行，
// 本仓不内置也不伪造令牌。
package panel

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

const deviceTokenBodyMax = 128 << 10

// deviceTokenPutBody 推送请求体（ttl_seconds 省略/0 = 不设硬过期，上限 86400）。
type deviceTokenPutBody struct {
	Token      string `json:"token"`
	TTLSeconds *int64 `json:"ttl_seconds"`
}

// upstreamForDeviceToken 取共享上游 client（nil 时回 501 并返回 nil）。
func (p *Panel) upstreamForDeviceToken(w http.ResponseWriter) *upstream.Client {
	if p.cfg.Upstream == nil {
		writeErr(w, http.StatusNotImplemented, "upstream client unavailable")
		return nil
	}
	return p.cfg.Upstream
}

// decodeDeviceTokenPut 解析并校验推送请求体（上限 128 KiB；业务校验由 upstream 层做）。
func decodeDeviceTokenPut(w http.ResponseWriter, r *http.Request) (token string, ttl time.Duration, ok bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, deviceTokenBodyMax+1))
	if err != nil || len(raw) > deviceTokenBodyMax {
		writeErr(w, http.StatusBadRequest, "invalid body (max 128 KiB)")
		return "", 0, false
	}
	var req deviceTokenPutBody
	if err := json.Unmarshal(raw, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return "", 0, false
	}
	if req.TTLSeconds != nil {
		if *req.TTLSeconds < 0 || *req.TTLSeconds > 86400 {
			writeErr(w, http.StatusBadRequest, "ttl_seconds out of range (0..86400)")
			return "", 0, false
		}
		ttl = time.Duration(*req.TTLSeconds) * time.Second
	}
	return req.Token, ttl, true
}

// deviceTokenGet GET /panel/api/device_token —— 脱敏状态。
func (p *Panel) deviceTokenGet(w http.ResponseWriter, r *http.Request) {
	c := p.upstreamForDeviceToken(w)
	if c == nil {
		return
	}
	writeJSON(w, http.StatusOK, c.DeviceTokenStatus())
}

// deviceTokenPut PUT /panel/api/device_token —— 推送全局令牌。
func (p *Panel) deviceTokenPut(w http.ResponseWriter, r *http.Request) {
	p.deviceTokenPutForUID(w, r, "")
}

// accountDeviceTokenPut PUT /panel/api/accounts/{uid}/device_token —— 按号推送。
func (p *Panel) accountDeviceTokenPut(w http.ResponseWriter, r *http.Request) {
	p.deviceTokenPutForUID(w, r, r.PathValue("uid"))
}

func (p *Panel) deviceTokenPutForUID(w http.ResponseWriter, r *http.Request, uid string) {
	c := p.upstreamForDeviceToken(w)
	if c == nil {
		return
	}
	tok, ttl, ok := decodeDeviceTokenPut(w, r)
	if !ok {
		return
	}
	st, err := c.SetPushedDeviceToken(uid, tok, ttl)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// deviceTokenDelete DELETE /panel/api/device_token[?all=1]。
func (p *Panel) deviceTokenDelete(w http.ResponseWriter, r *http.Request) {
	c := p.upstreamForDeviceToken(w)
	if c == nil {
		return
	}
	if r.URL.Query().Get("all") == "1" {
		c.ClearAllPushedDeviceTokens()
	} else {
		c.ClearPushedDeviceToken("")
	}
	writeJSON(w, http.StatusOK, c.DeviceTokenStatus())
}

// accountDeviceTokenDelete DELETE /panel/api/accounts/{uid}/device_token。
func (p *Panel) accountDeviceTokenDelete(w http.ResponseWriter, r *http.Request) {
	c := p.upstreamForDeviceToken(w)
	if c == nil {
		return
	}
	c.ClearPushedDeviceToken(r.PathValue("uid"))
	writeJSON(w, http.StatusOK, c.DeviceTokenStatus())
}

// accountDeviceTokenGet GET /panel/api/accounts/{uid}/device_token —— 单号来源（脱敏）。
func (p *Panel) accountDeviceTokenGet(w http.ResponseWriter, r *http.Request) {
	c := p.upstreamForDeviceToken(w)
	if c == nil {
		return
	}
	uid := r.PathValue("uid")
	var a *auth.Auth
	if p.cfg.Pool != nil {
		a = p.cfg.Pool.AuthByUID(uid)
	}
	writeJSON(w, http.StatusOK, c.AccountDeviceTokenStatus(uid, a))
}

// deviceTokenRefresh POST /panel/api/device_token/refresh —— 立即重读文件并淘汰过期条目。
func (p *Panel) deviceTokenRefresh(w http.ResponseWriter, r *http.Request) {
	c := p.upstreamForDeviceToken(w)
	if c == nil {
		return
	}
	c.InvalidateDeviceTokenCaches()
	writeJSON(w, http.StatusOK, c.DeviceTokenStatus())
}
