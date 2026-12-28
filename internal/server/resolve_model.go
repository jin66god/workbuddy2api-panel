package server

import "strings"

// resolveModel 解析模型名协议（PLAN D6 · 2026-12-27 加 auto:）：
//
//	分布式前缀： "[realm:]model"
//
// 取第一个 ":"，前段恰为 "cn"/"global"/"auto" 才剥离；否则视为裸名，realm=cn、bare=原串。
// 大小写敏感（前缀必须是精确的小写枚举）。bare 即出站/选号/账本使用的裸模型名。
//
// auto: 是「自动选域」（开关 auto_realm.enabled 控制）：解析后 realm 为空串，
// 表示不固定域（合并候选池或免费域优先，规则见 auto_route.go）。裸名/显式 cn/显式 global 语义不变。
//
// 导出为 ResolveModel（cmd/server/main.go 粘性闭包需要），包内简写 resolveModel。
func resolveModel(model string) (realm, bare string) {
	realm, bare, _ = resolveModelEx(model)
	return realm, bare
}

// resolveModelEx 同 resolveModel，第三返回值报告是否为 auto: 前缀（realm 此时为空串）。
func resolveModelEx(model string) (realm, bare string, auto bool) {
	idx := strings.IndexByte(model, ':')
	if idx < 0 {
		return "cn", model, false
	}
	prefix := model[:idx]
	switch prefix {
	case "cn", "global":
		return prefix, model[idx+1:], false
	case autoRealmPrefix:
		return "", model[idx+1:], true
	}
	return "cn", model, false
}

// ResolveModel 是 resolveModel 的导出面（跨包调用）。
func ResolveModel(model string) (realm, bare string) { return resolveModel(model) }
