package server

import (
	"strconv"
	"strings"
)

// autoRealmPrefix 是「自动选域」模型名前缀：auto:<裸模型名>（与 cn:/global: 并列）。
//
// 规则（仅在配置 auto_realm.enabled=true 时生效，默认关闭）：
//   - 某域对该模型的生效倍率为 0（免费）而另一域非 0 时，优先用免费域（该域当前
//     选不到号或返回 11102 模型不存在时，回落到两域合并池）；
//   - 其余情况（两边倍率相等、两边都非 0 但数值不同、或两边都免费）不区分 cn/global，
//     把两域可用账号放进同一候选池，走池内既有选号逻辑：会话粘性、快过期积分优先、
//     实测免费成本分层与权重策略；
//   - 域跟着号走：选中哪个域的账号就用哪个域出站、记账倍率与 effort 映射，出站前
//     按账号所在域重算；
//   - 注意：auto: 不保证会话粘性与前缀缓存连续性。同一会话优先复用已绑定号；绑定号
//     对该模型不可用而换号时可能落到另一域的号上，跨域换号会使前缀缓存重新计算。
//
// 选号与目录读取全程只读 Pool 状态与倍率缓存，不调用任何带 Pick 副作用的目录探测。
const autoRealmPrefix = "auto"

// stickyStrategyRealm 返回会话粘性判断选号策略用的 realm：auto 用首选选号域 pickRealm
// （pickRealm 为空 = 合并池，strategyForRealmLocked("") 取 pool.strategy.merged，缺省加权随机），
// 避免在 round_robin 等有序策略部署下因传空 realm 而被静默当成加权随机。
func stickyStrategyRealm(realm, pickRealm string, auto bool) string {
	if auto {
		return pickRealm
	}
	return realm
}

// decidePreferredFreeRealm 按两域生效倍率判断应优先的免费域：仅一边为 0 时返回该域，否则空串。
func decidePreferredFreeRealm(cnRate, glRate string) string {
	cnFree := isZeroRate(cnRate)
	glFree := isZeroRate(glRate)
	switch {
	case glFree && !cnFree:
		return "global"
	case cnFree && !glFree:
		return "cn"
	}
	return ""
}

func isZeroRate(raw string) bool {
	v, ok := parseRateValue(raw)
	return ok && v == 0
}

func parseRateValue(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// autoPreferredRealm 计算本请求的首选免费域：无免费优势（或该域此刻无可用号、
// global 总开关关闭）时返回空串，表示直接用两域合并候选池。
func (h *Handler) autoPreferredRealm(bare string) string {
	cnRate, glRate := "", ""
	if h.cfg.Upstream != nil {
		cnRate = h.cfg.Upstream.ModelRate("cn", bare)
		glRate = h.cfg.Upstream.ModelRate("global", bare)
	}
	pref := decidePreferredFreeRealm(cnRate, glRate)
	if pref == "global" && !h.cfg.GlobalEnabled {
		return ""
	}
	if pref != "" {
		if h.cfg.Pool == nil {
			return ""
		}
		if n, _ := h.cfg.Pool.CapacityForModel(bare, pref); n <= 0 {
			return ""
		}
	}
	return pref
}
