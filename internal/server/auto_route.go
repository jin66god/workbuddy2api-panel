package server

import (
	"strconv"
	"strings"
)

// autoRealmPrefix 是「自动选域」模型名前缀：auto:<裸模型名>（与 cn:/global: 并列）。
// 可用时优先倍率低的域（例：global 0 < cn 0.11）；
// 首选域不可用时直接走另一域，不做逐请求试探。
const autoRealmPrefix = "auto"

// decideAutoRealm 是 auto 选域的纯决策（测试入口）：
//
//	cnAvail/glAvail：该域目录里有这个模型，且该域对此模型还有可出票账号
//	cnRate/glRate：该域生效倍率原文（norm 后形如 "0" / "0.11"；空串=未知）
//
// 规则：两域都可用 → 倍率低者；相等、任一边倍率未知、或只有一边有数 → cn。
// 只有一域可用 → 那一域。都不可用 → cn（交给既有选号错误路径报 no_healthy_account）。
func decideAutoRealm(cnAvail, glAvail bool, cnRate, glRate string) string {
	if !glAvail {
		return "cn"
	}
	if !cnAvail {
		return "global"
	}
	cnV, cnOK := parseRateValue(cnRate)
	glV, glOK := parseRateValue(glRate)
	if cnOK && glOK && glV < cnV {
		return "global"
	}
	return "cn"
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

// autoRealmFor 按池的实时状态为 auto:<bare> 选域（调用方已剥出裸模型名）。
//
// 这是 auto 路由的判定开关：不看历史结果、不存状态，每次请求现算——
// 账号被 6004 冷却（冷却到上游给的重置时刻）/积分触底/禁用时 CapacityForModel 立刻变 0，
// 拨片自动翻到另一域；冷却到期自动翻回。选域与选号之间的并发竞态由请求内顺延兜底。
func (h *Handler) autoRealmFor(bare string) string {
	cnAvail := h.autoRealmAvailable("cn", bare)
	glAvail := h.autoRealmAvailable("global", bare)
	cnRate, glRate := "", ""
	if h.cfg.Upstream != nil {
		cnRate = h.cfg.Upstream.ModelRate("cn", bare)
		glRate = h.cfg.Upstream.ModelRate("global", bare)
	}
	return decideAutoRealm(cnAvail, glAvail, cnRate, glRate)
}

// autoRealmAvailable 报告 realm 域此刻能否服务该模型：
//   - 目录里有这个模型（CN 走 10min 缓存目录；global 走 1h 缓存探测目录，GlobalEnabled 关则无）
//   - 该域对此模型还有可出票账号（CapacityForModel：健康 + 未被此模型冷却 + 未触底）
func (h *Handler) autoRealmAvailable(realm, bare string) bool {
	if h.cfg.Pool == nil {
		return false
	}
	n, _ := h.cfg.Pool.CapacityForModel(bare, realm)
	if n <= 0 {
		return false
	}
	if realm == "global" {
		if !h.cfg.GlobalEnabled {
			return false
		}
		ids, _ := h.fetchGlobalModels()
		for _, id := range ids {
			if id == bare {
				return true
			}
		}
		return false
	}
	for _, mi := range h.fetchDynamicModels() {
		if mi.ID == bare {
			return true
		}
	}
	return false
}
