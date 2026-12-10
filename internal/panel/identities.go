// 跨实例凭证指纹清单：同一账号挂在两台面板上会共用同一个 refresh token，
// 一方刷新后另一方必然拿到 12153 revoked（已实测：首尔活跃、圣何塞一天 68 次）。
// 这个接口只吐指纹（sha256 前 8 位），不含任何明文令牌，用于两台机器之间 diff：
//
//	curl -s -H "Authorization: Bearer $KEY" http://127.0.0.1:7863/panel/api/identities | jq
//
// 判定：同一 uid 在两台上的 rt_sha8 相同 → 确认是同一个 RT 在两处使用，必须
// 只保留一处（或换新凭证给另一处）。
package panel

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
)

// fingerprint8 令牌指纹：sha256 十六进制前 8 位（足够跨机比对，不可逆）。
func fingerprint8(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:8]
}

// instanceID 实例标识：默认主机名，供两台机器 diff 时区分来源。
func instanceID() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "unknown"
}

// identities GET /panel/api/identities
func (p *Panel) identities(w http.ResponseWriter, r *http.Request) {
	list := p.cfg.Pool.List()
	out := make([]map[string]any, 0, len(list))
	for _, st := range list {
		a := p.cfg.Pool.AuthByUID(st.UID)
		if a == nil {
			continue
		}
		out = append(out, map[string]any{
			"uid":           st.UID,
			"nickname":      st.Nickname,
			"realm":         st.Realm,
			"domain":        st.Domain,
			"rt_sha8":       fingerprint8(a.RefreshTokenValue()),
			"at_sha8":       fingerprint8(a.AccessTokenValue()),
			"at_expires_at": st.ATExpiresAt,
			"disabled":      st.Disabled,
			"renew_dead":    st.RenewDead,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"instance":   instanceID(),
		"identities": out,
	})
}
