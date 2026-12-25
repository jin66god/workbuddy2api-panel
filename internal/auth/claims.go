// claims.go 出站身份头所需的 JWT 声明读取（X-Auth-Method / X-Id-Source / X-Userinfo）。

package auth

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// TokenSource 从 AccessToken 的 JWT payload 里读 `token_source` 声明。
//
// 只用于**出站身份头**（X-Auth-Method / X-Userinfo.token_source），且只在该账号
// 有企业 ID 时才发送：token_source 描述「这次授权走了哪条流程」（企业切换等），
// 不是账号身份，个人号真机三头全不发（见 upstream.injectIdentityHeaders）。
func (a *Auth) TokenSource() string {
	if a == nil {
		return ""
	}
	return jwtClaim(a.AccessTokenValue(), "token_source")
}

// IdSource 从 AccessToken 的 JWT payload 里读 `id_source` 声明（官方客户端据此填
// 出站 X-Id-Source 头与 X-Userinfo.id_source 段）。
//
// 与 TokenSource 的差别：id_source 是**独立于企业态**的身份来源维度，个人号也可能带。
func (a *Auth) IdSource() string {
	if a == nil {
		return ""
	}
	return jwtClaim(a.AccessTokenValue(), "id_source")
}

// jwtClaim 解出 JWT payload 里的指定字符串声明；非 JWT / 解码失败返回空。
// 先按无填充 base64url 解（JWT 标准），失败再试带填充形态（兼容非标准签发方）。
func jwtClaim(token, name string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		if raw, err = base64.URLEncoding.DecodeString(parts[1]); err != nil {
			return ""
		}
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	v, _ := payload[name].(string)
	return strings.TrimSpace(v)
}

// RefreshExpiresAtValue 加锁读取 refresh token 到期时间（Unix 秒，0=未知）。
func (a *Auth) RefreshExpiresAtValue() int64 {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.RefreshExpiresAt
}

// AccessTokenIssuedAt 解 JWT 的 iat（签发时间）；非 JWT / 缺 iat 返回零值。
func (a *Auth) AccessTokenIssuedAt() time.Time {
	if a == nil {
		return time.Time{}
	}
	v := jwtNumericClaim(a.AccessTokenValue(), "iat")
	if v <= 0 {
		return time.Time{}
	}
	return time.Unix(v, 0)
}

func jwtNumericClaim(token, name string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return 0
	}
	seg := parts[1]
	if pad := len(seg) % 4; pad != 0 {
		seg += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(seg, "="))
	if err != nil {
		return 0
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return 0
	}
	switch v := m[name].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	}
	return 0
}
