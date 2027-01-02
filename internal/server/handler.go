// Package server 暴露 OpenAI 兼容 HTTP 接口，内部驱动 pool 挑号 + upstream 转发。
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/loglv"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/httpauth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/prompt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

// Config handler 依赖。
type Config struct {
	Pool      *pool.Pool
	Upstream  *upstream.Client
	APIKey    string // 空 = 不鉴权（静态值；与 Live 同时给出时 Live 优先）
	MaxRotate int    // 单请求最多换号次数，默认 3
	// Session 会话粘性路由器（可选；nil = 关闭粘性，纯 Pick 轮换）。
	Session *session.Router
	// StickyCount 返回当前粘性会话绑定数（供 /status）；nil 时报告 0。
	StickyCount func() int
	// RedisMode 观测字段（"upstash" / "noop"），供 /status 透出。
	RedisMode    string
	SoftCooldown time.Duration // 429/限流文案软冷却基数，默认 600s（连续触发指数退避，封顶 soft_rate_max）
	RefreshSkew  time.Duration // token 提前刷新窗口，默认 10m

	// Panel 管理面板 handler（可选；nil = 不挂载）。挂载在 /panel/ 前缀下，
	// 面板自带 Bearer 鉴权（同一 api_key）与内嵌静态资源，主路由只做转发。
	Panel http.Handler

	// Live 运行期可变配置（面板在线改 api_key / soft_rate / 脱敏开关时立即生效）。
	// nil 时回退静态字段（测试与裸用场景）。
	Live *livecfg.Holder

	// PromptMode "custom"（网关用自有提示词替换 system）/ "passthrough"（透传）。
	PromptMode string
	// PromptText custom/append 模式下注入的系统提示词文本（来自 config.PromptText）。
	PromptText string
	// PromptIdentityOverrideEnabled 仅对 passthrough/append 的客户端身份首句生效。
	PromptIdentityOverrideEnabled bool
	// PromptIdentityOverrideText 替换后的身份首句（空值使用默认）。
	PromptIdentityOverrideText string

	// GlobalEnabled global realm 路由开关（config global.enabled，缺省 true）。
	// handler 侧第三道闸（与 main 注入 auth 开关、upstream.GlobalEnabled 呼应）：
	// false（显式逃生门）时即便 auth realm=global 也不提供 global: 模型名
	// （modelList 不列 global 名单）。
	GlobalEnabled bool
	// AutoRealmEnabled auto: 前缀路由开关（config auto_realm.enabled，默认 false）。
	AutoRealmEnabled bool

	// ModelsHidden 模型黑名单原始条目（config models.hidden；Live 为 nil 的
	// 裸用/测试路径经 loadLive() 归一化后使用）。
	ModelsHidden []string

	// Usage 逐请求用量记录器（可选；nil = 不记录）。
	// 在 recordAttempt 这一唯一汇聚点调用，因此流式/非流式、成功/失败都会计入，
	// 且与 pool 的每账号累计器同源，两条口径不会漂移。
	Usage *usage.Recorder

	// RequestLog 请求指标与脱敏 JSONL 归档（可选；nil = 不记录）。
	RequestLog *reqlog.Recorder

	// RecordClientInfo 是否在请求日志里记录调用来源（客户端 IP / User-Agent）。
	// 来自 logging.request_client_info（缺省 true）；关闭时 reqlog 事件的来源字段
	// 保持为空，归档与面板都不出现来源信息。
	RecordClientInfo bool

	// RecordContext 是否把会话上下文（system + messages）记入请求事件。
	// 来自 logging.request_archive_context（缺省 false）：提示词是用户数据，
	// 默认不落盘。热生效，经 livecfg 快照。
	RecordContext bool

	// FreeQuotaCreditFallback 限免积分兜底（Live 为 nil 的裸用/测试路径使用）。
	FreeQuotaCreditFallback bool
}

// loadLive 返回当前运行期快照；Live 为 nil 时用静态字段合成。
func (h *Handler) loadLive() livecfg.Snapshot {
	if h.cfg.Live != nil {
		return h.cfg.Live.Load()
	}
	return livecfg.Snapshot{
		APIKey:                  h.cfg.APIKey,
		SoftCooldown:            h.cfg.SoftCooldown,
		RecordClientInfo:        h.cfg.RecordClientInfo,
		RecordContext:           h.cfg.RecordContext,
		FreeQuotaCreditFallback: h.cfg.FreeQuotaCreditFallback,
		HiddenModels:            livecfg.NormalizeHiddenModels(h.cfg.ModelsHidden),
	}
}

// softCooldown 返回当前生效的软冷却基数（热改优先，<=0 回退默认）。
// sessionTTL 返回当前会话粘性的有效期；粘性关闭时返回 0（归因按「无粘性」处理）。
func (h *Handler) sessionTTL() time.Duration {
	if h.cfg.Session == nil {
		return 0
	}
	return h.cfg.Session.TTL()
}

func (h *Handler) softCooldown() time.Duration {
	if d := h.loadLive().SoftCooldown; d > 0 {
		return d
	}
	if h.cfg.SoftCooldown > 0 {
		return h.cfg.SoftCooldown
	}
	return 600 * time.Second
}

// notFoundCooldown 上游 404 的固定短冷却时长。
// 与 SoftCooldown 分流的原因：404 是上游**偶发**路径缺失，不是"本账号在限流"，
// 若共用 soft_rate（600s 起 + 指数升级），一次偶发 404 会把好账号罚 10 分钟并逐次加倍。
// 故固定 60s 防雪崩即可，不随 soft_rate 配置、也不参与软退避指数。
const notFoundCooldown = 60 * time.Second

// modelBusyCooldown 14003「Model busy」的模型级停车窗口。
//
// 上游繁忙是**间歇**的：同一分钟内既有成功也有 14003，而旧处置把它归进通用 429
// → 账号级软冷却 60s，三个号各命中一次就叠成整分钟黑障、客户端连撞几次即熔断
// （issue #46）。这里改成只停「该账号 × 该模型」10s，账号继续服务其它模型；
// 宁可多交一次不扣费的 14003，也不要把 10 秒抖动停成整分钟不可用。
const modelBusyCooldown = 10 * time.Second

// modelBusyReason 是 CooldownModelBusy 写入 modelCooldowns 的原因前缀。
// ModelBlockedForRealm 把它带进 ModelBlockStatus.Reason，等待判定据此
// 排除 11102/11158/6004（那几类换号必败，等待没有意义）。
const modelBusyReason = "14003 model busy"

// modelBusyWaitMax 请求内等待的上限：与模型级冷却首档一致。
// 更久的阻塞不应拖住客户端，交给 503 + Retry-After。
const modelBusyWaitMax = 10 * time.Second

// modelBusyWaitFor 判断是否值得在请求内等一次再重试整轮（issue #46）。
//
// 只在四条同时成立时等待：
//   - 全池该模型都被模型级冷却挡住（st.Blocked）；
//   - 挡住的原因确为 14003 model busy（11102 换号必败，等了也是白等）；
//   - 上游/网关给出的最早解封时间在 modelBusyWaitMax 内；
//   - 本请求还没等过。
//
// 返回的时长是「最早解封还剩多久」；调用方再加抖动，避免解封瞬间多个请求
// 同时醒来形成二次聚团。
func modelBusyWaitFor(st pool.ModelBlockStatus, alreadyWaited bool) (time.Duration, bool) {
	if alreadyWaited || !st.Blocked || st.Until.IsZero() {
		return 0, false
	}
	if !strings.HasPrefix(st.Reason, modelBusyReason) {
		return 0, false
	}
	remaining := time.Until(st.Until)
	if remaining <= 0 || remaining > modelBusyWaitMax {
		return 0, false
	}
	return remaining, true
}

// ServiceName 网关身份标识。经 /healthz 响应体 service 字段与 X-Service 头同时透出：
// 宿主（如 workbuddy-switch 托管网关子进程）探测同端口的旧服务/其他服务时，对方即使
// 返回 2xx 也不带本标识，宿主据此可识别"假成功"。
const ServiceName = "workbuddy2api"

// Handler 主路由。
type Handler struct {
	cfg     Config
	mux     *http.ServeMux
	degrade degradeGate
	// wafIP WAF IP 级拦截状态机（fail-fast，wafip.go）：短窗多号 WAF 403 →
	// 激活期轮转遇 WAF 403 直接终止（不放大请求量）。进程内状态、重启清零。
	wafIP wafIPGate
	// restrict 上游封号潮的按域暂停闸门（restrict.go）：短窗内多个不同账号被
	// 11140 限制 → 暂停该域派发，避免轮转把剩余健康号逐个撞死。
	restrict restrictionGate
	// sessionDead 短窗连续多号 12153 止损熔断门（session_dead_gate.go）：按 realm
	// 独立计数，60s 内同域连掉 2 个不同号即暂停该域派发 2 分钟，防止换号轮转与
	// 客户端重试把整池健康号逐个送死。进程内状态、重启清零。
	sessionDead sessionDeadGate
	// cacheAff 会话级缓存亲和（cache_affinity.go）：粘性解绑后优先回到缓存还热着
	// 的那个号，避免几十万 token 前缀重算。仅在无粘性绑定时提供候选。
	cacheAff *cacheAffinity
	// chatTimeouts 「会话 + 账号」首包超时连续计数（chat_timeout.go，issue #13）：
	// 连续 N 次判定该号慢 → 解绑粘性与缓存亲和，让下一轮重新选号。
	chatTimeouts *chatTimeoutStreak
	// gw401 并发网关 401 合并（gateway401.go）：同账号并发在途请求同时吃 401 时
	// 只做一次 refresh 求证、只计一次 session dead。进程内状态、重启清零。
	gw401 gateway401Gate
	// freeQuotaNeg 国内版限免模型积分授权兜底的不可授权/失败短期负缓存（free_quota.go）。
	freeQuotaNeg freeQuotaNegCache
}

// NewHandler 构建 handler。
func NewHandler(cfg Config) *Handler {
	if cfg.MaxRotate <= 0 {
		cfg.MaxRotate = 3
	}
	if cfg.SoftCooldown <= 0 {
		cfg.SoftCooldown = 600 * time.Second // 软限流基数（连续触发按指数退避放大）
	}
	if cfg.RefreshSkew <= 0 {
		cfg.RefreshSkew = 10 * time.Minute
	}
	if cfg.PromptMode == "" {
		cfg.PromptMode = "custom" // 缺省 custom：网关自有提示词
	}
	h := &Handler{cfg: cfg, mux: http.NewServeMux(), cacheAff: newCacheAffinity(cacheAffinityTTL, cacheAffinityMax), chatTimeouts: newChatTimeoutStreak(10 * time.Minute)}
	h.mux.HandleFunc("POST /v1/chat/completions", h.withAuth(h.chatCompletions))
	// OpenAI Responses 协议（Codex CLI 等只走这条）：入站翻成 chat 体后复用同一条
	// 链路，出站把 chat SSE 翻回 Responses 事件流（见 responses.go）。
	h.mux.HandleFunc("POST /v1/responses", h.withAuth(h.responses))
	// 联网搜索（Anthropic Messages 兼容形态，见 messages.go）。路径刻意不占用
	// /v1/messages——那是 Anthropic 模型对话的标准路径，留给未来的 chat 转发。
	h.mux.HandleFunc("POST /v1/search/messages", h.withAuth(h.messages))
	h.mux.HandleFunc("GET /v1/models", h.withAuth(h.models))
	// 按模型查询可用账号容量（纯本地台账，不打上游）：供负载均衡/客户端探测
	// 「这个模型现在还有几个号能服务」，与 /status 的整池计数互补。
	h.mux.HandleFunc("GET /v1/capacity", h.withAuth(h.capacity))
	h.mux.HandleFunc("GET /status", h.withAuth(h.status))
	h.mux.HandleFunc("GET /healthz", h.healthz)
	// 认证债务探针：独立状态码给监控直接用，不必依赖 JSON path。
	h.mux.HandleFunc("GET /healthz/auth", h.healthzAuth)
	if cfg.Panel != nil {
		h.mux.Handle("/panel/", cfg.Panel) // /panel → /panel/ 由 ServeMux 自动重定向
	}
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 本地页面跨域（applyCORS，见 cors.go）：CORS 头必须在任何 WriteHeader 之前落，
	// 401/403 与流式响应也要让浏览器读得到真实错误。面板是管理面、与网关同源，
	// 刻意不回 CORS——放开等于让同机任意网页借管理员密钥读面板数据、改配置。
	// 预检不带凭据，直接 204；非本地来源不写头，照常落到下面的路由（浏览器读不到响应）。
	if p := r.URL.Path; !strings.HasPrefix(p, "/panel/") && !strings.HasPrefix(p, "/admin/") {
		if origin := r.Header.Get("Origin"); origin != "" && applyCORS(w.Header(), origin, strings.TrimSpace(h.loadLive().APIKey) != "") {
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
	}
	if h.cfg.RequestLog != nil && h.tracedRequest(r) {
		trace := &requestTrace{id: reqlog.NewRequestID(), start: time.Now(), path: r.URL.Path}
		if isSearchPath(r.URL.Path) {
			// 搜索不是模型调用，但面板「模型」列空着无法区分这类流量；
			// 用产品名标注（与 chat 的 model 字段并列展示）。
			trace.model = searchToolLabel
		}
		if h.loadLive().RecordClientInfo {
			trace.captureClientInfo(r)
		}
		r = r.WithContext(context.WithValue(r.Context(), requestTraceKey{}, trace))
		obs := &responseObserver{ResponseWriter: w}
		w.Header().Set("X-Request-Id", trace.id)
		h.cfg.RequestLog.Begin()
		defer func() {
			status := obs.status
			if status == 0 {
				status = http.StatusOK
			}
			h.cfg.RequestLog.Record(trace.event(status))
		}()
		h.mux.ServeHTTP(obs, r)
		return
	}
	h.mux.ServeHTTP(w, r)
}

// tracedRequest 判断该请求是否需要请求日志记账（指标 + JSONL 归档）。
//
// chat / responses / 搜索共用同一份账本：三者都消耗账号额度、都会因上游/账号问题
// 失败。不记账等于在面板「请求记录」与用量统计里完全看不见这类流量——/v1/responses
// 漏挂时的表现就是「Codex 在跑、面板一片空白、积分却掉了」。
// 判据是**入站路径**（在 ServeHTTP 入口求值），适配器内部改写后的路径不参与。
func (h *Handler) tracedRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	return r.URL.Path == "/v1/chat/completions" || r.URL.Path == responsesPath || isSearchPath(r.URL.Path)
}

// isSearchPath 判断是否为搜索端点。
func isSearchPath(path string) bool {
	return path == "/v1/search/messages"
}

func (h *Handler) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !httpauth.VerifyBearer(r, h.loadLive().APIKey) {
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "missing or invalid API key")
			return
		}
		next(w, r)
	}
}

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	total, healthy, _, _, _ := h.cfg.Pool.CountsDetailed()
	// 用 ServableNow 判定：healthy>0 但全占满在途时 chat 会 503，探活必须同口径，
	// 否则负载均衡器会把流量持续打进无法受理的实例。
	status := http.StatusOK
	if !h.cfg.Pool.ServableNow() {
		status = http.StatusServiceUnavailable
	}
	// realm_servable 域可服务维度：不改判活语义（存在性探活保持不变），
	// 只新增 CN/global 各自可达性供双域部署运维观察（任一域不可用单独告警）。
	realmServable := map[string]bool{
		"cn":     h.cfg.Pool.ServableForRealm("cn"),
		"global": h.cfg.Pool.ServableForRealm("global"),
	}
	auth := h.cfg.Pool.AuthSummary()
	// 恒无鉴权（负载均衡/编排探活只需 2xx/503 语义），身份靠 service 字段 + X-Service 头双保险。
	w.Header().Set("X-Service", ServiceName)
	writeJSON(w, status, map[string]any{
		"healthy":        healthy,
		"total":          total,
		"service":        ServiceName,
		"realm_servable": realmServable,
		// 认证债务：把「重登能救 / 封禁救不了 / 正在累计 12153」拆开，监控与面板同源。
		"reauth_required": auth.ReauthRequired,
		"restricted":      auth.Restricted,
		"disabled":        auth.Disabled,
		"session_dead":    auth.SessionDead,
		// 额度分层观测：0 分号本来就被 credit_floor 跳过，透出来才知道「为什么没选它」。
		"zero_credit":  auth.ZeroCredit,
		"low_credit":   auth.LowCredit,
		"credit_floor": auth.CreditFloor,
	})
}

// healthzAuth 认证债务独立探针：有「重登能救」或「封禁」的号就 503。
// session_dead / zero_credit 刻意不计失败——那些号现在还能用，把它变成 7×24
// 红灯会淹掉真正的「已死待重登」。
func (h *Handler) healthzAuth(w http.ResponseWriter, r *http.Request) {
	auth := h.cfg.Pool.AuthSummary()
	status := http.StatusOK
	if auth.ReauthRequired > 0 || auth.Restricted > 0 {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("X-Service", ServiceName)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, map[string]any{
		"service":         ServiceName,
		"ok":              status == http.StatusOK,
		"reauth_required": auth.ReauthRequired,
		"restricted":      auth.Restricted,
		"disabled":        auth.Disabled,
		"session_dead":    auth.SessionDead,
		"zero_credit":     auth.ZeroCredit,
		"low_credit":      auth.LowCredit,
		"credit_floor":    auth.CreditFloor,
	})
}

// capacity 按模型返回可用账号容量（GET /v1/capacity?model=cn:xxx）。
//
// 语义：
//   - model_available_accounts：该模型此刻能出票的账号数（健康 + 未被该模型冷却 +
//     未被积分保底挡住；不看在途，见 pool.CapacityForModel）；
//   - available_accounts：整池健康账号数（不按模型过滤，供对照）；
//   - models.hidden 点名的模型恒报 0——它已被网关拒绝调用，报非 0 会误导调度。
//
// 鉴权与 /status 同口径（withAuth）；model 缺失/空 → 400，未知模型按 0 计（不报错，
// 客户端可据此判断该模型在本实例是否可服务）。
func (h *Handler) capacity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	model := strings.TrimSpace(r.URL.Query().Get("model"))
	if model == "" {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	realm, bareModel, autoRealm := resolveModelEx(model)
	if autoRealm && !h.cfg.AutoRealmEnabled {
		realm, bareModel, autoRealm = "cn", model, false
	}
	modelAvailable, poolAvailable := h.cfg.Pool.CapacityForModel(bareModel, realm)
	if _, hidden := h.loadLive().HiddenModels[realm+":"+bareModel]; hidden {
		modelAvailable = 0
	}
	resp := map[string]any{
		"model":                    model,
		"model_available_accounts": modelAvailable,
		"available_accounts":       poolAvailable,
	}
	if autoRealm {
		hm := h.loadLive().HiddenModels
		cnN, _ := h.cfg.Pool.CapacityForModel(bareModel, "cn")
		glN, _ := h.cfg.Pool.CapacityForModel(bareModel, "global")
		if _, hidden := hm["cn:"+bareModel]; hidden {
			cnN = 0
		}
		if _, hidden := hm["global:"+bareModel]; hidden {
			glN = 0
		}
		pref := h.autoPreferredRealm(bareModel)
		resp["auto_mode"] = "merged"
		if pref != "" {
			resp["auto_mode"] = "free"
		} else {
			pref = "merged"
		}
		resp["auto_realm"] = pref
		resp["auto_accounts"] = map[string]int{"cn": cnN, "global": glN}
		resp["model_available_accounts"] = cnN + glN
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	total, healthy, cooling, disabled, inFlightFull := h.cfg.Pool.CountsDetailed()
	sticky := 0
	if h.cfg.StickyCount != nil {
		sticky = h.cfg.StickyCount()
	}
	redisMode := h.cfg.RedisMode
	if redisMode == "" {
		redisMode = "noop"
	}
	// cost_explore 探索台账（issue #136 §5 可观测性）：累计探索事件数 + 各
	// (域, 模型) 的最近探索时刻（键 "realm|model"）。与 accounts[].model_costs
	// 行对照即可读出「探索→毕业」全链路（单一事实来源，不做双表示）。零回归只增键。
	exploreEvents, exploreLast := h.cfg.Pool.CostExploreStatus()
	// 账号状态只取一次快照：下面的 accounts 与 credits 汇总共用同一份数据。两次
	// 分别 List() 会在并发窗口里读到不同快照（某个号刚好被禁用/复活时，两处数字
	// 会自相矛盾），也白白多跑一次 statusOf 遍历。
	accounts := h.cfg.Pool.List()
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":       accounts,
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
		// realm_totals 按域分组的计数汇总（双 realm 并存时运维一眼看到各域可用性）：
		// 只新增字段，既有 total/healthy/cooling/disabled/in_flight_full 汇总键不变（零回归）。
		"realm_totals": map[string]map[string]int{
			"cn":     countsMapFrom(h.cfg.Pool.CountsDetailedForRealm("cn")),
			"global": countsMapFrom(h.cfg.Pool.CountsDetailedForRealm("global")),
		},
		"sticky_sessions": sticky,
		// credits 顶层积分汇总：把「可用量」直接摊到接口根部，外部集成（面板 /
		// 费用插件）不必自己遍历 accounts 再求和——那种做法每个消费方都要重复实现，
		// 且极易漏掉「禁用号的 credits 已是 0、credits_raw 是冻结快照」的语义差别。
		//
		// available = 健康/冷却/暂停号的可用积分（禁用号已是 0）；
		// snapshot  = 含禁用号快照的总量（= 把死钱也算进去的旧口径，仅供诊断对照）；
		// quota     = 可用号的总额度。三者分开写，避免读者猜。
		"credits": func() map[string]any {
			var available, snapshot, quota int64
			byRealm := map[string]map[string]int64{}
			for _, st := range accounts {
				available += st.Credits
				snapshot += st.CreditsRaw
				if st.CreditsTotal > 0 {
					quota += st.CreditsTotal
				}
				r := st.Realm
				if r == "" {
					r = "cn"
				}
				agg := byRealm[r]
				if agg == nil {
					agg = map[string]int64{}
					byRealm[r] = agg
				}
				agg["available"] += st.Credits
				agg["snapshot"] += st.CreditsRaw
				agg["quota"] += st.CreditsTotal
			}
			return map[string]any{
				"available": available,
				"snapshot":  snapshot,
				"quota":     quota,
				"by_realm":  byRealm,
			}
		}(),
		"redis_mode": redisMode,
		// model_locks 当前有未过期模型级限流的 (域, 模型) 全清单：账号池视图回答
		// 「哪些号不能用」，本键回答「哪些模型不能用、锁了几个号、还要锁多久」。
		// 与 ModelBlocked（请求失败时的单模型判定）互补；无锁时为 null。零回归只增键。
		"model_locks": h.cfg.Pool.ModelLockView(),
		// credit_floor 生效的积分保底值（0 = 关闭）。与 accounts[].credits +
		// model_costs 对照即可判定「某号为何对某模型不出票」。零值也显式写出
		// （运维口径：缺失会让人误以为没记录）。
		"credit_floor": h.cfg.Pool.CreditFloor(),
		// cost_explore 事件与 per-model 时间戳（时间值由 encoding/json 写 RFC3339）。
		"cost_explore": map[string]any{
			"events_total": exploreEvents,
			"per_model":    exploreLast,
		},
	})
}

// countsMapFrom 把 CountsDetailed 五元组打包成 /status 的域分组建模。
func countsMapFrom(total, healthy, cooling, disabled, inFlightFull int) map[string]int {
	return map[string]int{
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
	}
}

// dynamicModelsCache 动态模型缓存。
var dynamicModelsCache struct {
	sync.RWMutex
	ids      []upstream.ModelInfo
	fetched  time.Time // 最近一次成功拉取时间
	lastFail time.Time // 最近一次拉取失败时间（负缓存）
}

const (
	// dynamicModelsTTL 模型目录缓存时长。曾是 1h；缩到 10min 对齐「面板实时、
	// API 缓存」的漂移痛点（PR #38 报告）：目录新增模型时面板立即可见，公开
	// /v1/models 最多滞后一个 TTL。再短就不值得——每次失效都是 2 次上游探测。
	dynamicModelsTTL        = 10 * time.Minute
	modelsFetchFailCooldown = 5 * time.Minute
)

// abnormalFinishReason 报告 finish_reason 是否表示流异常终止（不是正常收尾）。
// abort/aborted 是显式中止；error/network_error 是生成侧的异常终态——落到 default
// 会被记成 success，必须归 stream_error / interrupted。
func abnormalFinishReason(s string) bool {
	switch strings.TrimSpace(strings.ToLower(s)) {
	case "error", "abort", "aborted", "network_error":
		return true
	}
	return false
}

// models 返回模型列表：纯动态（缓存 10min），失败/无号返回空列表（无静态兜底——
// 拉不出目录即意味着上游不可用，假名单只会让客户端选到 11102 的模型）。
//
// 同一个端点两种协议共用：带 anthropic-version / ?beta 的请求走 Anthropic 形状
// （见 listing.go 的 anthropicModelList），其余照旧 object:list。
func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	entries := h.modelList()
	if wantsAnthropicModelShape(r) {
		writeJSON(w, http.StatusOK, anthropicModelList(entries))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   entries,
	})
}

// fmtCreditsPrefix 从上游 credits 原文提取倍率并格式化为 "[x0.05 credit]"。
// 上游格式不统一："x0.05 credits" / "x0.29" / "x0.00 credits" 等，
// 统一提取 x数字 部分，去 "credits" 后缀。
func fmtCreditsPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimSuffix(s, "credits")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return "[" + s + " credit]"
}

// applyModelInfoFields 把上游模型对象全字段（ModelInfo）按「空值省略」写出规则
// 合入 /v1/models 条目：name/description/credits/tags/vendor/能力旗标/
// max_allowed_size/reasoning_effort/reasoning_summary。CN 动态分支与 global
// 探测命中分支共用（两域模型对象同构），保证输出字段集一致。
// 不覆盖 id/object/created/owned_by 及调用方先前写好的基础字段；上游未下发的
// 字段（零值）整体省略——不编造。
func applyModelInfoFields(entry map[string]any, mi upstream.ModelInfo) map[string]any {
	if mi.Name != "" {
		entry["name"] = mi.Name
	}
	if mi.Description != "" {
		// 积分倍率前缀：从 "x0.05 credits" / "x0.29" 等格式提取纯数字，
		// 统一为 "[x0.05 credit]" 前缀拼入 description，方便下游面板直接展示。
		if mi.Credits != "" {
			entry["description"] = fmtCreditsPrefix(mi.Credits) + " " + mi.Description
		} else {
			entry["description"] = mi.Description // descriptionZh 中文描述
		}
	}
	if mi.Credits != "" {
		entry["credits"] = mi.Credits // 积分倍率原文（如 "x0.05"），仅展示
	}
	if len(mi.Tags) > 0 {
		entry["tags"] = mi.Tags
	}
	if mi.Vendor != "" {
		entry["vendor"] = mi.Vendor
	}
	if mi.IsDefault {
		entry["is_default"] = true
	}
	// 限时优惠（上游 modelPromotions）：credits 是**牌价**，promo_* 才是当前生效折扣。
	// 面板 /panel/api/models 一直有这三个字段，OpenAI 兼容端点此前没有——第三方客户端/
	// 启动器只读 /v1/models，于是限时免费的模型被显示成收费（或显示旧牌价）。
	// PromoFactor 用 != nil 判断而不是 != 0：0 恰恰是「限时免费」这个最该被看到的取值。
	if mi.PromoFactor != nil {
		entry["promo_factor"] = *mi.PromoFactor
		if mi.PromoCredits != "" {
			entry["promo_credits"] = mi.PromoCredits
		}
	}
	if mi.PromoLabel != "" {
		entry["promo_label"] = mi.PromoLabel
	}
	// 档位徽章（客户端「订阅优先」等）：与促销标签并列展示，不参与选号。
	if mi.TierLabel != "" {
		entry["tier_label"] = mi.TierLabel
		entry["subscription_priority"] = true
		if mi.TierID != "" {
			entry["tier_id"] = mi.TierID
		}
		if mi.TierNote != "" {
			entry["tier_hint"] = mi.TierNote
		}
	}
	if mi.SupportsImages {
		entry["supports_images"] = true // 多模态能力透出
	}
	if mi.SupportsReasoning {
		entry["supports_reasoning"] = true
		if mi.CanDisableThinking {
			entry["can_disable_thinking"] = true
		}
	}
	if mi.SupportsToolCall {
		entry["supports_tool_call"] = true
	}
	if mi.OnlyReasoning {
		entry["only_reasoning"] = true
	}
	if mi.MaxAllowedSize > 0 {
		entry["max_allowed_size"] = mi.MaxAllowedSize
	}
	if mi.ReasoningEffort != "" {
		entry["reasoning_effort"] = mi.ReasoningEffort
	}
	if mi.ReasoningSummary != "" {
		entry["reasoning_summary"] = mi.ReasoningSummary
	}
	return entry
}

// modelList 模型列表：CN 模型输出统一加 "cn:" 前缀（gateway 路由协议，与 resolveModel
// 对称）；global.enabled=true 时追加 global: 前缀的国际版名单。
// 纯动态：动态拉取失败/无号 → 该域空列表，无静态兜底。
func (h *Handler) modelList() []map[string]any {
	out := make([]map[string]any, 0)
	// models.hidden 黑名单：快照外提，避免逐条目重复 Load。
	hidden := h.loadLive().HiddenModels
	for _, mi := range h.fetchDynamicModels() {
		if _, ok := hidden["cn:"+mi.ID]; ok {
			continue
		}
		entry := map[string]any{
			"id":       "cn:" + mi.ID,
			"object":   "model",
			"created":  1753600000,
			"owned_by": "workbuddy",
		}
		// context_length / max_output_tokens 四级查找（upstream.model_catalog）：
		// 上游动态值（maxInputTokens/maxOutputTokens）权威 → 静态种子表 →
		// model.json 本地缓存 → models.dev 按需拉取（异步不阻塞本次响应，拉到后
		// 写 model.json 供下次命中）→ 1M 兜底 / max_output_tokens 省略。
		// 上游零值不再透出假 131072（误导 Codex/ZCode 等按 context_length 提前
		// 截断、白白丢上下文）。
		entry["context_length"] = upstream.ContextWindowListingV4(mi.ID, mi.ContextWindow, h.cfg.Upstream.HTTP)
		if mo, ok := upstream.MaxOutputTokensListingV4(mi.ID, mi.MaxTokens, h.cfg.Upstream.HTTP); ok {
			entry["max_output_tokens"] = mo
		}
		// 上游模型对象全字段透出（name/描述/标签/倍率/能力旗标等，空值省略）。
		entry = applyModelInfoFields(entry, mi)
		// effort 能力透出——远端 supportedEfforts 权威，缺失落到 CN 静态兜底表
		// （客户端可发现档位，不再盲传）。无档位 → 省略字段。
		efforts, def := upstream.EffortListing("cn", mi.ID, mi.Efforts, mi.DefaultEffort)
		if efforts != nil {
			entry["reasoning_supported_efforts"] = efforts
			if def != "" {
				entry["reasoning_default_effort"] = def
			}
		}
		// models.dev 形状的能力声明（modalities/limit/tool_call/reasoning/
		// reasoning_options）：纯追加，原有字段一个不动；给只认 models.dev 词表的
		// 下游（magpie 等）一份读得懂的声明。见 applyModelsDevShape。
		applyModelsDevShape(entry, mi, efforts, false)
		out = append(out, entry)
	}
	// global 模型名单：仅 GlobalEnabled=true 时列出（逃生门）。
	// 名单 = 纯动态探测结果（fetchGlobalModels，失败/无号 → 空）。
	if h.cfg.GlobalEnabled {
		// global 域 effort 能力三级查找：探测下发桶（权威）→ 静态兜底表 → 省略。
		// 先 fetchGlobalModels（内部探测并落 effort 桶），再按 id 取快照。
		globalIDs, globalAccount := h.fetchGlobalModels()
		// 探测对象形态的全字段条目（与 fetchGlobalModels 共享同一次探测缓存）：
		// 命中 id 才透出富字段；窄表/失败 → nil，按裸 ID 条目输出（不编造字段）。
		// globalAccount 为 nil（无 global 号）时返回 nil，跳过富字段映射。
		globalInfos := map[string]upstream.ModelInfo{}
		for _, mi := range h.cfg.Upstream.FetchGlobalModelInfos(globalAccount) {
			globalInfos[mi.ID] = mi
		}
		globalEfforts, globalDefaults := h.cfg.Upstream.GlobalEffortSnapshot()
		for _, id := range globalIDs {
			if _, ok := hidden["global:"+id]; ok {
				continue
			}
			entry := map[string]any{
				"id":       "global:" + id,
				"object":   "model",
				"created":  1753600000,
				"owned_by": "workbuddy",
			}
			// context_length / max_output_tokens 四级查找（与 CN 动态分支同口径）。
			var remoteCtx, remoteOut int64
			var gmi upstream.ModelInfo
			if mi, ok := globalInfos[id]; ok {
				entry = applyModelInfoFields(entry, mi)
				remoteCtx, remoteOut = mi.ContextWindow, mi.MaxTokens
				gmi = mi
			}
			entry["context_length"] = upstream.ContextWindowListingV4(id, remoteCtx, h.cfg.Upstream.HTTP)
			if mo, ok := upstream.MaxOutputTokensListingV4(id, remoteOut, h.cfg.Upstream.HTTP); ok {
				entry["max_output_tokens"] = mo
			}
			gefforts, gdef := upstream.EffortListing("global", id, globalEfforts[id], globalDefaults[id])
			if gefforts != nil {
				entry["reasoning_supported_efforts"] = gefforts
				if gdef != "" {
					entry["reasoning_default_effort"] = gdef
				}
			}
			applyModelsDevShape(entry, gmi, gefforts, false)
			out = append(out, entry)
		}
	}
	// 同域同名的优惠条目补标签：上游 hy4-flash-free 与 hy4-flash 的显示名都是
	// 「Hy4 flash」，一个 x0.00（限时免费）一个 x0.03 —— 只认 name 的客户端里这两行
	// 长得一样，选了免费那行可能实际发出付费 id（用户看到「用免费模型也在扣积分」）。
	disambiguatePromoNames(out)
	return out
}

// disambiguatePromoNames 给「同域内与兄弟模型重名」的优惠条目补上标签：
// 上游 hy4-flash-free 与 hy4-flash 的显示名都是「Hy4 flash」，一个 0 分（限时免费）、
// 一个 x0.03。只认 name 的客户端里这两行长一样，选了免费那行的可能实际发出付费 id。
//
// 只在「同域（id 前缀相同）+ 同名 + 带 promo_label」三条同时成立时改名；名字唯一的
// 条目不碰（多数优惠模型如夜间折扣没有同名兄弟），跨域同名也不碰（id 前缀本来就不同）。
// 同名的多条里，凡是自带标签的都补上自己的标签（标签不同时才能真正区分）；无标签的
// 兄弟保持官方名——把其中一条改掉、另一条不改反而更容易看错。
// id 一个字节都不动：路由与计费只看 id。
func disambiguatePromoNames(list []map[string]any) {
	realmName := func(e map[string]any) string {
		id, _ := e["id"].(string)
		realm := id
		if i := strings.IndexByte(id, ':'); i >= 0 {
			realm = id[:i]
		}
		name, _ := e["name"].(string)
		return realm + "|" + name
	}
	count := make(map[string]int, len(list))
	for _, e := range list {
		count[realmName(e)]++
	}
	for _, e := range list {
		name, _ := e["name"].(string)
		label, _ := e["promo_label"].(string)
		// 键在改名前取：改完 name 之后再算就是另一个键，重复判定会失效。
		// 凡是同名且自带标签的都补；无标签的兄弟保持官方名（只改一条反而更容易看错）。
		k := realmName(e)
		if name == "" || label == "" || count[k] < 2 {
			continue
		}
		e["name"] = name + "（" + label + "）"
	}
}

// fetchGlobalModels 返回 global 模型名单（纯动态探测结果）及被探测账号。
// 缓存/失败回落封在 upstream.FetchGlobalModels（内部 1h + 5min 负缓存）。
// 本方法只负责"何时探测"：池中无 global 账号 → 空名单 + nil 账号（零上游调用）。
// 返回的 acct 供调用方在同一账号上取富 ModelInfo（FetchGlobalModelInfos 与
// FetchGlobalModels 共享缓存，不会触发第二次上游探测）。
// GlobalEnabled=false 时 modelList 已不进入本分支（逃生门在调用方 gate）。
func (h *Handler) fetchGlobalModels() ([]string, *auth.Auth) {
	acct := h.cfg.Pool.PickExcludingForRealm(nil, "", "global")
	if acct == nil {
		return nil, nil
	}
	return h.cfg.Upstream.FetchGlobalModels(acct), acct
}

// fetchDynamicModels 从第一个可用 CN 账号拉模型列表（含 contextWindow/maxTokens），
// 缓存 10min。
// 选号与 /panel/api/models 完全同口径（AvailableUIDsForRealm("cn") 首个 + AuthByUID），
// 而非 Pool.Pick()：Pick 无 realm 过滤，混合池里可能选中 global 号去打 CN 端点，
// 表现为偶发失败/面板与 /v1/models 两套目录（PR #38 报告并给出的选号修复）。
// 缓存 + 5min 负缓存按既有语义**保留**（#38 原案整体删除缓存被拒）：公开端点逐请求
// 实时拉取 = 每次 2 个上游探测，客户端周期性刷新模型列表会持续打上游；上游故障时
// 无冷却窗口，客户端重试即放大请求量——负缓存正是为此设计（见 handler_test 吸收
// 上游 9832283 的注释）；且 cachedModelsSnapshot（gateway_hint 判定）依赖缓存写入。
func (h *Handler) fetchDynamicModels() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	if len(dynamicModelsCache.ids) > 0 && time.Since(dynamicModelsCache.fetched) < dynamicModelsTTL {
		out := dynamicModelsCache.ids
		dynamicModelsCache.RUnlock()
		return out
	}
	// 失败负缓存：冷却期内不再请求上游；有旧快照就沿用（模型目录不因瞬时失败整段消失）。
	if !dynamicModelsCache.lastFail.IsZero() && time.Since(dynamicModelsCache.lastFail) < modelsFetchFailCooldown {
		stale := dynamicModelsCache.ids
		dynamicModelsCache.RUnlock()
		return stale
	}
	dynamicModelsCache.RUnlock()

	uids := h.cfg.Pool.AvailableUIDsForRealm("cn")
	if len(uids) == 0 {
		return nil
	}
	if len(uids) > upstream.CatalogProbeAccounts {
		uids = uids[:upstream.CatalogProbeAccounts]
	}
	accts := make([]*auth.Auth, 0, len(uids))
	for _, uid := range uids {
		if a := h.cfg.Pool.AuthByUID(uid); a != nil {
			accts = append(accts, a)
		}
	}
	if len(accts) == 0 {
		return nil
	}
	infos, _, err := h.cfg.Upstream.FetchModelsFirstOK(accts)
	if err != nil || len(infos) == 0 {
		// 拉取失败只进负缓存（5min lastFail），不 NoteError：NoteError 喂的是 chat
		// 熔断器，models 端点偶发 5xx 跨界惩罚 chat 通道健康的账号；
		// models 拉取失败 ≠ 账号 chat 不可用。
		// 有上次成功快照就沿用（含负缓存期内也返回旧快照）：否则 /v1/models 对应段
		// 整段消失，客户端以为模型全没了。反向代价：已下架模型多留一个负缓存周期。
		if err == nil {
			err = fmt.Errorf("models api returned empty list")
		}
		log.Printf("WARN: [server] /v1/models: CN 模型目录拉取失败（%s 内不再重试，有旧快照则沿用）: %v",
			modelsFetchFailCooldown, err)
		dynamicModelsCache.Lock()
		dynamicModelsCache.lastFail = time.Now()
		stale := dynamicModelsCache.ids
		dynamicModelsCache.Unlock()
		return stale
	}
	dynamicModelsCache.Lock()
	dynamicModelsCache.ids = infos
	dynamicModelsCache.fetched = time.Now()
	dynamicModelsCache.lastFail = time.Time{} // 成功则清空负缓存
	dynamicModelsCache.Unlock()
	return infos
}

// cachedModelsSnapshot 只读模型目录缓存（TTL 内快照）；缓存冷/空 → nil。
// 不发起任何上游调用（hint 判定用：错误路径加一次 FetchModels 网络调用既拖慢
// 错误响应、又污染上游调用语义）。
func cachedModelsSnapshot() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	defer dynamicModelsCache.RUnlock()
	if len(dynamicModelsCache.ids) == 0 || time.Since(dynamicModelsCache.fetched) >= dynamicModelsTTL {
		return nil
	}
	return dynamicModelsCache.ids
}

func (h *Handler) chatCompletions(w http.ResponseWriter, r *http.Request) {
	// 客户端 IP 提取（按请求传递到 ChatStream，不透传时 upstream 侧忽略）；
	// 消除早年共享字段方案的并发交叉污染（issue：ClientIP 竞态）。
	clientIP := upstream.ExtractClientIP(r)
	// 请求体无大小上限（max_body_mb 已移除，对齐上游）：完整读入，超限类问题交由
	// 上游自然返回错误（其响应经既有错误分类链路透出，信息量更大）。#41 的截断
	// 防御语义保留在读错误路径——移除预拦截后，截断只可能来自客户端自己断流，
	// 读 body 出错就地 400，不把半截 JSON 喂上游 unmarshal 报 unexpected EOF 冤枉罚号。
	uploadStart := time.Now()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "read body: "+err.Error())
		return
	}
	// 慢上传可见性：读 body 的耗时是纯客户端侧成本，不计入任何上游指标。弱网或大
	// body 时它会伪装成「TTFB 很长」，把排障引到上游。超阈值只打一条 WARN，不拦截
	// （网关刻意不设 body 上限，见上方注释）。
	if d := time.Since(uploadStart); d >= slowUploadWarn {
		log.Printf("WARN: [server] slow upload: 读完请求体用了 %s（%d 字节，ua=%q）——客户端上传慢，勿当成上游 TTFB 高",
			d.Round(time.Millisecond), len(body), logfmt.ShortUA(r.UserAgent()))
	}
	// 入站必须是 JSON：畸形体（例如把整段 "POST /v2/chat HTTP/1.1..." 当 body）若原样
	// 转给上游，只会拿回「invalid character 'P' looking for beginning of value」+ 11101，
	// 从这句话看不出是谁发坏的。这里提前拦下并回 400，把开头片段带给客户端；BOM 先剥掉，
	// 避免误伤带 BOM 的合法请求。
	if trimmed := bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))); !json.Valid(trimmed) {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request",
			fmt.Sprintf("request body is not valid JSON; it starts with %q", logfmt.Truncate(string(trimmed), 48)))
		return
	}
	var peek struct {
		Stream bool   `json:"stream"`
		Model  string `json:"model"`
	}
	_ = json.Unmarshal(body, &peek)
	// 会话上下文（面板「请求记录」点行查看）：/v1/messages 与 /v1/responses 都先
	// 转成 chat 体再进来，所以这一处就覆盖三条入站协议。开关关时为零值 nil，不落盘。
	if h.loadLive().RecordContext {
		if tr := requestTraceFrom(r); tr != nil {
			tr.context = archiveContext(body)
		}
	}

	// 工具名名单：上游在没有 tools 的请求里会把工具调用吐成原生标记文本
	// （见 upstream/dsml.go），修复层用它做严格判定。名单来自「本请求声明的 tools」
	// 与「会话历史里出现过的工具名」两个来源——实测 tools 声明会在中转环节丢失，
	// 只认前者会让修复层在最需要它的场景下失效。
	// 在提示词/模型名改写之前取（那些改写不动 tools / messages[].tool_calls 子树）。
	// 一次解析同时取工具白名单与客户端请求的思考档位（避免大 body 反序列化两次）：
	// 后者用于流水行显示 effort=req->eff（issue #43）。
	reqHints := upstream.RequestHintsOf(body)
	declaredTools := reqHints.ToolNames

	// realm 前缀解析（D6）：model 名可能带 "[realm:]" 前缀。剥出 realm + bareModel，
	// bareModel 用于选号/粘性/出站 body 重写（前缀是网关侧路由协议，上游只认裸名）。
	// 裸名 → ("cn", 原串)，CN 现状零回归。
	// auto: 前缀：realm 保持空串 = 两域合并候选池，域跟着选中的号走；
	// 开关关闭（默认）时不识别该前缀，按原始裸名语义处理（默认行为零变化）。
	realm, bareModel, autoRealm := resolveModelEx(peek.Model)
	if autoRealm && !h.cfg.AutoRealmEnabled {
		realm, bareModel, autoRealm = "cn", peek.Model, false
	}
	if autoRealm {
		realm = ""
	}
	// routeModel：交给会话粘性/缓存亲和闭包的模型名。auto 保持 auto:<bare> 原样：
	// 绑定与可用号校验都按裸模型在合并池内进行，不会因为域漂移而查错绑定。
	routeModel := peek.Model
	// 测活（见 liveness.go）：钉死一个号只试一次，域跟着那个号走（模型名带它的域前缀），
	// 不跨域、不看 models.hidden、不碰会话粘性。
	pinned := livenessFrom(r.Context())
	modelRate := ""
	if h.cfg.Upstream != nil {
		modelRate = h.cfg.Upstream.ModelRate(realm, bareModel)
	}

	// 请求级统计：出口即打一行表格日志（任何路径都会走到）。
	st := newChatStat(time.Now(), body, peek.Stream)
	if reqHints.RequestedEffort != "" {
		st.effortReq = reqHints.RequestedEffort
		if h.cfg.Upstream != nil {
			st.effortEff = h.cfg.Upstream.ResolveEffortFor(realm, bareModel, reqHints.RequestedEffort)
		}
	}
	if tr := requestTraceFrom(r); tr != nil {
		tr.stat = st
		// 来源在 ServeHTTP 入口采集（此时才知道开关与请求头），此处转交给统计对象，
		// 让 stdout 流水行与归档事件共用同一份来源值，两处不会漂移。
		st.clientIP, st.userAgent = tr.clientIP, tr.userAgent
		// request_id 必须同步：不设它时 logChatRowEx 的
		// `rid= | out= | try= | credit=` 整段不会输出，上游末帧 usage.credit
		// （本次真实扣费）在流水里完全看不到，只能翻归档对 rid。归档与流水
		// 共用同一个 trace.id，两处必须能对上。
		st.requestID = tr.id
	}
	defer st.done()

	// models.hidden 黑名单：点名调用直接拒绝，不打上游、不占选号。
	// 与 /v1/models 的列表过滤对称（只藏列表不够，知道名字仍可硬调）。
	liveHidden := h.loadLive().HiddenModels
	hiddenDirect := false
	if autoRealm {
		// auto 跨两域：仅当两域都 hidden 时直接 400（只藏一域时选号跳过该域即可）。
		_, hc := liveHidden["cn:"+bareModel]
		_, hg := liveHidden["global:"+bareModel]
		hiddenDirect = hc && hg
	} else {
		_, hiddenDirect = liveHidden[realm+":"+bareModel]
	}
	if hiddenDirect && pinned == "" {
		writeOpenAIErrorHint(w, http.StatusBadRequest, "model_unavailable",
			"model is hidden by gateway configuration, try another model", "")
		st.status = http.StatusBadRequest
		st.outcome = reqlog.OutcomeHTTPError
		return
	}

	tried := map[string]bool{}
	// forcedRefresh 记录本请求内已因 401 token rejected 强制刷新过的账号：
	// 每账号最多一次，刷新成功重排重试，避免「401 → refresh → 仍 401」死循环。
	forcedRefresh := map[string]bool{}
	// staleRetried 记录本请求内已因「令牌已被别的请求刷新」而用新令牌原位重发过的账号：
	// 每账号最多一次（重发仍 401 就走刷新后仍 401 的软冷却分支，不再刷新）。
	staleRetried := map[string]bool{}
	var lastErr error
	// modelBlock 记录本次是否因「模型级冷却」而选不到号（下方 acct==nil 分支填充）。
	// 默认零值 Blocked=false = 按既有的"没有可用账号"口径报错。
	var modelBlock pool.ModelBlockStatus
	// noPick 选号失败的成因拆解：池里有号却只回一句 no_healthy_account 时，得能从
	// 响应本身看出是谁挡的（暂停 / 禁用 / 冷却 / 在途满 / 积分保底 / 本次已试过）。
	var noPick pool.NoPick
	// noPickFailed 本请求是否在选号处失败过。日志等错误码定稿后再打：选号失败最终
	// 可能回 400 model_busy 或 503，在选号处就写死状态码会与响应不一致。
	noPickFailed := false
	// 14003 全池短冷却时的「请求内等一次」状态（issue #46）：
	// busyWaited = 本请求已等过一次，最多只等一次，防止无限拖住客户端。
	busyWaited := false
	// slotWaited 本次请求是否已经为「号都在途占满」等过一轮名额（issue #117）。
	slotWaited := false
	// paramInvalidRetried 本次请求是否已为 11133（模型供应商拒绝参数）同号重试过一次。
	// 11133 的既定口径是请求级 fail-fast（同 body 换号也拒），但线上实测它也会偶发：
	// 被拒绝前已烧数秒（不像参数校验秒拒），隔一会儿同 body 重放就成功。故给一次
	// 同号重试（保住账号级前缀缓存，不换号不罚号、不占 MaxRotate 槽位），仍 11133
	// 才按原样 400 透传。
	paramInvalidRetried := false
	// afterToolsRetried 本次请求是否已为 11153（对话必须以 user 结尾）补空 assistant 重试过一次。
	afterToolsRetried := false
	// paramInvalidRetryUID 非空 = 下一轮要钉死用这个账号重试（同号才能保住账号级
	// 前缀缓存，换号就是几十万 token 的全量 miss）。
	paramInvalidRetryUID := ""

	// pickRealm：auto 请求的首选选号域（仅一边免费时非空，否则 "" = 合并池）。
	// 一旦回落到合并池（""），本请求后续轮次固定用合并池，不在两域间来回切。
	pickRealm := realm
	if autoRealm {
		pickRealm = h.autoPreferredRealm(bareModel)
	}

	// 会话粘性：从请求体提取会话键并解析绑定号（找不到/无效则 stickyUID 为空，走普通轮换）。
	// ExtractKey 与粘性开关解耦（issue #35 侧）：关闭粘性时会话头族的聚合主键仍按
	// 会话级（RequestIDForKey(sessKey)），不悄悄退化成轮级——提取本身与粘性无关。
	sessKey := session.ExtractKey(body)
	// bindKey 账号绑定与缓存槽实际使用的键：sessKey 为空时用内容派生键。
	//
	// 只发 metadata.user_id 的客户端被 ExtractKey 的 anti-monopoly 闸判成无会话键
	// （见 session.ExtractKey 注释），此前既不绑定账号、convID 也为空 → 每轮被轮换
	// 到新号 + 上游 cache_key 退化成每账号一个常量槽，两轮全量 miss。派生键是
	// system+首条 user 的哈希，天然是对话级——同一用户的并行对话首条 user 不同则键
	// 不同，照旧分散，不会复活 user 维度粘性。
	bindKey := sessKey
	if bindKey == "" {
		bindKey = session.DeriveCacheKey(body)
	}
	if pinned != "" {
		// 测活不碰会话粘性和出站会话 id 的记录：一句「hi」不能和以「hi」开头的真实对话串到一起。
		sessKey, bindKey = "", ""
	}
	stickyUID := ""
	if pinned == "" && h.cfg.Session != nil && bindKey != "" {
		// 按模型解析：绑定号在**当前模型**被 6004 限额时视为不可用 → 重新分配，
		// 而不是钉在限额号上反复失败（"限额后换不动号"的正解）。
		// 策略判断的 realm 入参用 strategyRealm（auto 用 pickRealm），避免合并池传空
		// 串恒返回 WeightedRandom 而在 round_robin 部署下偷换策略。
		strategyRealm := stickyStrategyRealm(realm, pickRealm, autoRealm)
		resolve := h.cfg.Session.ResolveForModel
		if h.cfg.Pool.StrategyForRealm(strategyRealm) != pool.WeightedRandom {
			resolve = h.cfg.Session.LookupForModel
		}
		if autoRealm && pickRealm != "" {
			// 免费域优先（新会话落免费域、老会话绑定保留）：
			// 先按合并池 Lookup 已有绑定——已绑在另一域（如 cn）的会话不迁移；
			// 无可用绑定（含绑定号已不可用）时才把新分配限定到首选免费域。
			// 非 WeightedRandom 策略下 LookupForModel 只查不分配，新会话交给下方
			// 选号循环在 pickRealm 内按该域策略挑选。
			if uid, ok := h.cfg.Session.LookupForModel(bindKey, routeModel); ok {
				stickyUID = uid
			} else if uid, ok := resolve(bindKey, pickRealm+":"+bareModel); ok {
				stickyUID = uid
			}
		} else if uid, ok := resolve(bindKey, routeModel); ok {
			stickyUID = uid
		}
	}
	// 缓存亲和兜底：粘性没有绑定（首次 / 上一轮因账号故障解绑）时，优先回到该会话
	// 上次吃到前缀缓存的号。命中率按账号隔离，换号等于把几十万 token 前缀全部重算。
	// 这里只填候选：号不可用时下面 PickByUIDForModel 返回 nil → 解绑 → 普通轮换，
	// 既有选号语义完全不变。
	if pinned == "" && stickyUID == "" && bindKey != "" {
		if uid := h.cacheAff.recall(bindKey); uid != "" {
			stickyUID = uid
		}
	}

	// 轮级聚合键：按 body 里最后一条 user 消息派生（同轮内所有上游调用同键，
	// 换 user 消息换键）。#170 起带会话键的客户端也统一走轮级（对齐官方桌面 CLI
	// 的 X-Conversation-Request-ID 轮级语义——TraceStartHook 每次 USER_PROMPT_SUBMIT
	// 清空重生成），故不再限 sessKey=="" 才计算；sessKey 由下方派生处以复合键方式
	// 入键（防不同会话同轮文本互撞）。
	// 必须在下方 prompt.Rewrite 之前取——改写会动 messages 内容，之后取会让键漂移。
	turnKey := session.TurnKey(body)

	// gateway_hint 判定所需的请求形态（image_url part）：在改写前取（与 turnKey
	// 同理）。11133「模型不支持图片」指向的前提。
	reqHasImage := hasImagePart(body)

	// 在途租约：成功选中即占名额；函数出口（含成功 return 与 panic）统一释放。
	var heldUID string
	defer func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
		}
	}()
	releaseHeld := func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
			heldUID = ""
		}
	}
	// unbindSticky 解绑当前会话粘性号（stickyUID 非空时）。供「粘性号不可用/被抢」与 fail 共用。
	// 幂等：stickyUID 已空则空操作；不会误解绑其他轮的绑定。仅当 Session != nil 时 stickyUID 才会非空。
	unbindSticky := func() {
		if stickyUID != "" {
			h.cfg.Session.Unbind(bindKey)
			stickyUID = ""
		}
	}
	// fail 在轮转失败分支统一：释放租约 + 若失败号正是粘性号则解绑（下次请求重新分配）。
	fail := func(uid string) {
		releaseHeld()
		if stickyUID != "" && uid == stickyUID {
			unbindSticky()
		}
	}
	// failKeepBinding 供**请求级错误**（内容拦截 / prompt 超长 / 图片无效 / 参数错 /
	// 空 text 段）使用：只释放租约，**不解绑会话粘性**。
	//
	// 这些错误与账号无关——同一个 body 换任何号都会撞，账号本身仍然健康、它的
	// 上游前缀缓存也还热着。一旦解绑，客户端重试会被分到另一个号上，十万~几十万
	// token 的前缀从头重算（实测同号命中 97-99%、换号 0-12%），观感就是「报错一次
	// 之后缓存再也不生效」，而且上游 content_blocked 成片出现时会连环换号，每一跳
	// 都是全量 miss。账号级故障（401/403/429 冷却、熔断、连败）仍走 fail() 解绑。
	failKeepBinding := func(string) {
		releaseHeld()
	}
	// ttfb 首 token 等待（仅流式有观测；非流式传 0 = 无观测，速率不扣减）。
	// 显式入参而不是读 st.ttfb：后者在流式分支里是**调用之后**才赋值的，
	// 靠顺序传递会让将来重排代码时静默把速率算回旧的错口径。
	recordAttempt := func(uid string, delta pool.TokenUsageDelta, credit float64, hasCredit bool, started time.Time, ttfb time.Duration) {
		st.attempts++
		if delta.HasPromptTokens {
			st.promptTokens = delta.PromptTokens
		}
		if delta.HasCompletionTokens {
			st.completionTokens = delta.CompletionTokens
		}
		if delta.HasTotalTokens {
			st.totalTokens = delta.TotalTokens
		} else if delta.HasPromptTokens || delta.HasCompletionTokens {
			st.totalTokens = st.promptTokens + st.completionTokens
		}
		delta.Model = bareModel
		if delta.Model == "" {
			delta.Model = peek.Model
		}
		latency := time.Since(started)
		latencyMs := latency.Milliseconds()
		if latencyMs < 1 {
			latencyMs = 1
		}
		delta.HasLatencyMs = true
		delta.LatencyMs = latencyMs

		// HasCompletionTokens 是「本次有没有 token 观测」的独立判断，与速率怎么算
		// 无关，所以留在调用点；速率本身的边界（TTFB 缺失/超界）收在 tokensPerSecond。
		if delta.HasCompletionTokens {
			if tps, ok := tokensPerSecond(delta.CompletionTokens,
				time.Duration(latencyMs)*time.Millisecond, ttfb); ok {
				delta.HasTokensPerSecond = true
				delta.TokensPerSecond = tps
			}
		}
		h.cfg.Pool.RecordTokenUsage(uid, delta)

		// 用量时序记录。ok 以「上游是否给了 usage」判定：空 delta 意味着这次尝试
		// 没拿到任何 token 统计（传输错误 / >=400 / 解析失败），计为失败尝试。
		// 失败也计入请求数——否则重试放大在「用量」视图里看不见。
		if h.cfg.Usage != nil {
			realm := "cn"
			if a, ok := h.cfg.Pool.Status(uid); ok && a.Realm != "" {
				realm = a.Realm
			}
			attemptRate := modelRate
			if autoRealm && h.cfg.Upstream != nil {
				attemptRate = h.cfg.Upstream.ModelRate(realm, bareModel)
			}
			h.cfg.Usage.Add(time.Now(), realm, uid, delta.Model, usage.Delta{
				PromptTokens:     delta.PromptTokens,
				HasPromptTokens:  delta.HasPromptTokens,
				CompletionTokens: delta.CompletionTokens,
				HasCompletion:    delta.HasCompletionTokens,
				TotalTokens:      delta.TotalTokens,
				HasTotal:         delta.HasTotalTokens,
				Credit:           credit,
				HasCredit:        hasCredit,
				HasCacheTokens:   st.hasCache,
				CacheHitTokens:   st.cacheHit,
				CacheMissTokens:  st.cacheMiss,
				ModelRate:        attemptRate,
				LatencyMs:        delta.LatencyMs,
				HasLatency:       delta.HasLatencyMs,
				TokensPerSecond:  delta.TokensPerSecond,
				HasTPS:           delta.HasTokensPerSecond,
			}, delta.HasTotalTokens || delta.HasCompletionTokens || delta.HasPromptTokens)
		}
	}

	// 系统提示词改写（出站前、轮转前；每个请求一次）。
	//   - custom：用自有提示词替换客户端 system/developer（从源头消灭 system 指纹误报）。
	//   - append：开头连续 system/developer 块后插自有提示词，既有消息逐字不动
	//     （客户端项目规范/工具约定与网关提示词并用，issue #129）。
	//   - passthrough + 降级期：换 Degraded 中性提示词直达，不再先撞 400。
	//   - passthrough / append 非降级期：透传客户端原始 system（append 则再插一条网关 system）。
	// 降级裁决：append 在降级期退化为 replace（Rewrite(Degraded)）——append 带
	// 指纹原文重试是确定性再撞墙，replace 是一次性最小抢救（issue #129 设计 §4）。
	degradedApplied := (h.cfg.PromptMode == "passthrough" || h.cfg.PromptMode == "append") && h.degrade.Active()
	// 先改客户端原始身份首句，再按模式决定是否追加网关提示词。
	// 降级期会整体换成 Degraded，不保留原始身份声明。
	if h.cfg.PromptIdentityOverrideEnabled && !degradedApplied &&
		(h.cfg.PromptMode == "passthrough" || h.cfg.PromptMode == "append") {
		body = prompt.OverrideHarnessIdentity(body, h.cfg.PromptIdentityOverrideText)
	}
	if h.cfg.PromptMode == "custom" && h.cfg.PromptText != "" {
		body = prompt.Rewrite(body, h.cfg.PromptText)
	} else if h.cfg.PromptMode == "append" && h.cfg.PromptText != "" && !degradedApplied {
		body = prompt.Append(body, h.cfg.PromptText)
	} else if degradedApplied {
		// 11-128 三层抢救的层2：先搬家（system 原文搬进首条 user，人格一字不丢），
		// 搬不动（无 system 文本/多模态 parts/无 user）才退回层3整体替换 Degraded。
		if moved, ok := prompt.MoveSystemToUser(body, prompt.Degraded); ok {
			body = moved
		} else {
			body = prompt.Rewrite(body, prompt.Degraded)
		}
	}
	// 渠道校验兜底：上游要求 messages[0] 必须是 system（首条 user 直接 400
	// 11-128「first message is not system prompt」，首条 developer 报
	// unapproved channel）——2026-10-20 真机实测三条对照，见 prompt.EnsureSystemFirst。
	// custom/append 天然以 system 开头，passthrough 透传客户端消息时可能首条就是
	// user，故这里统一兜一次。覆盖全部 realm：issue #231 是国际版先收紧，但上游
	// 国内版同源，CN 侧补一条中性 system 无副作用（本就是官方客户端形态）。
	body = prompt.EnsureSystemFirst(body, h.cfg.PromptText)

	// outbound model 名重写为 bareModel（D6）：realm 前缀是网关侧路由协议，
	// 上游不认前缀（global 账号也请求裸模型名）。裸名时 bareModel==peek.Model 恒等。
	if bareModel != peek.Model {
		body = rewriteModel(body, bareModel)
	}

	// 会话头族（issue #35）：后台按 X-Conversation-Request-ID（对话轮级）聚合请求，
	// 官方客户端一次 user send 内所有 tool call/重试/换号复用同一个 ID。此处**轮转
	// 循环外**生成一次，循环内每次出站原样复用 → 换号/重试/降级全部同 ID，后台不再
	// 碎片化（此前网关一个都不发，上游按 HTTP 请求逐条记账，同一对话几十上百个
	// RequestID）。
	//   - conversationID：body 提取（透传客户端原值，缺省空串——不伪造）；
	//   - conversationRequestID：入站 X-Conversation-Request-ID 透传优先，否则按
	//     粘性 key 进程内稳定生成；粘性 key 也空时走轮级兜底（TurnKey/TurnRequestID），
	//     无 user 消息时退化成本请求级随机——轮转内捕获一次即共享；
	//   - messageID 在 ChatHeaders 内每条消息生成（消息级独立，无需外部可见）。
	// ConversationID passes the client dialog id through. Clients that have none
	// (Anthropic / Claude Code traffic) fall back to the session key, otherwise
	// the upstream prompt_cache_key degrades into one constant per account and
	// every client on that account ends up sharing a single, constantly evicted
	// prefix-cache slot.
	convID := session.ResolveConversationID(body)
	if convID == "" {
		// 客户端没给对话 id 时用 bindKey：sessKey 为空（只发 user_id / 完全无标识）
		// 的客户端也要有一个**对话级**稳定键，否则 prompt_cache_key 退化成每账号
		// 一个常量槽，所有会话在同一槽里互相驱逐。bindKey 为内容派生键，对话级。
		convID = bindKey
	}
	chatMeta := upstream.ChatMeta{ConversationID: convID, ConvSource: bindKey, PromptCacheKey: session.ResolvePromptCacheKey(body)}
	if v := r.Header.Get("X-Conversation-Request-ID"); v != "" {
		chatMeta.ConversationRequestID = v
	} else if turnKey != "" && bindKey != "" {
		// 轮级复合键：bindKey 入键防跨会话同轮文本互撞（#170 统一轮级）。
		// 用 bindKey 而非 sessKey：只发 user_id 的客户端 sessKey 为空，此前落到
		// 下一分支生成纯 turnKey 键——同会话每轮换键，会话头族聚合随之断裂。
		chatMeta.ConversationRequestID = session.TurnRequestID(bindKey + ":" + turnKey)
	} else if turnKey != "" {
		// 无会话键客户端：纯轮级键（既有兜底语义不变，存量会话键值零漂移）。
		chatMeta.ConversationRequestID = session.TurnRequestID(turnKey)
	} else if bindKey != "" {
		// 残留空态兜底（无 user 消息/无可签名内容）：会话级聚合，好于请求级随机。
		chatMeta.ConversationRequestID = session.RequestIDForKey(bindKey)
	} else {
		// 无会话键也无轮级键：请求级随机（轮转内捕获一次即共享）。
		chatMeta.ConversationRequestID = session.TurnRequestID("")
	}
	chatMeta.TraceID = r.Header.Get("X-Trace-ID")

	// 限免积分兜底状态（free_quota.go）：仅 pool.free_quota_credit_fallback=true 时启用。
	// freeQuotaSignals 记录本请求从 6004/6023 错误体解析出的授权信号；freeQuotaAuthorized 记录
	// 已由本次请求授权续用的号（授权后立刻再撞限额 → 写负缓存防空转）；nonRateFailed 记录
	// 非限流原因失败的号（兜底候选必须跳过它们）。
	var freeQuotaSignals map[string]upstream.FreeQuotaLimitSignal
	freeQuotaAttempted := map[string]bool{}
	var freeQuotaAuthorized map[string]bool
	var nonRateFailed map[string]bool
	freeQuotaFallbackUsed := false
	freeQuotaExtraTurnAdded := false
	maxRotate := h.cfg.MaxRotate

	for i := 0; i < maxRotate; i++ {
		// 剩余预算检查（P0）：客户端 deadline 是整条请求的预算，上一跳花光后
		// 再发一跳注定被取消，用户只会拿到无信息量的 499。这里提前止损回 504。
		// budget>0 时同时收敛「等响应头」的时长（见 ChatMeta.HeaderBudget）。
		budget, ok := attemptBudgetFor(r.Context())
		if !ok {
			lastErr = errClientDeadline
			st.status = http.StatusGatewayTimeout
			break
		}
		chatMeta.HeaderBudget = budget

		// 选号：粘性号优先（PickByUIDForModel 已校验该模型可用性 + 在途未满），否则普通轮换。
		var acct *auth.Auth
		canFreeQuotaFallback := !freeQuotaFallbackUsed && h.canTryFreeQuotaCreditFallback(pinned, bareModel, realm) && r.Context().Err() == nil
		if pinned != "" {
			// 测活：不管冷却、禁用，就用这个号，失败了也不换号。
			if acct = h.cfg.Pool.AuthByUID(pinned); acct == nil || i > 0 {
				if acct == nil {
					lastErr = fmt.Errorf("account %s not available", pinned)
				}
				break
			}
		} else if paramInvalidRetryUID != "" {
			// 11133 偶发重试：钉死同号（不走 sticky / tried 路径）。该号若已不可用
			// （冷却 / 在途占满 / 模型限额）→ PickByUIDForModel 返回 nil，下面照常回落常规选号。
			acct = h.cfg.Pool.PickByUIDForModel(paramInvalidRetryUID, bareModel)
			paramInvalidRetryUID = ""
			if acct != nil && realm != "" && acct.Realm() != realm {
				acct = nil
			}
		} else if stickyUID != "" {
			acct = h.cfg.Pool.PickByUIDForModel(stickyUID, bareModel)
			if acct == nil || (realm != "" && acct.Realm() != realm) {
				// 粘性号在当前模型不可用（冷却/占满/该模型被 6004 限额）或 realm 不符 → 解绑，
				// 本次回落普通轮换。
				unbindSticky()
				acct = nil
			}
		}
		if acct == nil {
			// 模型感知 + realm 感知选号：模型非空时启用 6004 模型级冷却豁免
			// （healthyForModel），realm 谓词过滤跨域账号；auto 非免费优先时为合并池。
			// 开启限免积分兜底时先只选健康号，避免个别处于 WAF/熔断的冷却号抢在健康受限号的积分兜底前被捞出试探。
			pickFn := h.cfg.Pool.PickExcludingForRealm
			if canFreeQuotaFallback {
				pickFn = h.cfg.Pool.PickHealthyExcludingForRealm
			}
			if !autoRealm {
				acct = pickFn(tried, bareModel, realm)
			} else {
				// auto：先首选免费域（pickRealm，可为空），选不到号或只挑到该域 hidden
				// 号时回落两域合并池；一旦进入合并池 pickRealm 固定为 ""，后续轮次不再切回。
				for _, candRealm := range []string{pickRealm, ""} {
					for {
						acct = pickFn(tried, bareModel, candRealm)
						if acct == nil {
							break
						}
						if _, hide := liveHidden[acct.Realm()+":"+bareModel]; hide {
							tried[acct.UID] = true
							continue
						}
						break
					}
					if acct != nil || pickRealm == "" {
						break
					}
					pickRealm = ""
					log.Printf("INFO: [server] auto route: model=%s 首选免费域暂不可选，本请求回落合并池", bareModel)
				}
			}
		}
		if acct == nil && canFreeQuotaFallback {
			// 全池免费额度账号均已耗尽或受限：若显式开启了 pool.free_quota_credit_fallback，
			// 在满足积分保底的健康国内版受限号中尝试调用官方 /v2/chat/rate-limit/authorize 改用积分续用。
			forbiddenSkip := mergeSkipMap(nil, nonRateFailed)
			if cand := h.tryFreeQuotaCreditFallback(r.Context(), bareModel, forbiddenSkip, freeQuotaAttempted, freeQuotaSignals); cand != nil {
				freeQuotaFallbackUsed = true
				if freeQuotaAuthorized == nil {
					freeQuotaAuthorized = map[string]bool{}
				}
				freeQuotaAuthorized[cand.UID] = true
				delete(tried, cand.UID)
				acct = cand
			} else {
				// 无可授权候选（或全部低于保底/不可授权）时再回退到既有的全冷却最早到期兜底。
				acct = h.cfg.Pool.PickEarliestExpiryExcludingForRealm(tried, bareModel, realm)
			}
		}
		if acct == nil {
			st.status = http.StatusServiceUnavailable
			// 记下"是不是模型级阻塞"。选号返回 nil 有两种完全不同的成因：
			//   (a) 池子真的没有可用号（账号级冷却/在途占满/积分保底）；
			//   (b) 号都在，但每个号都对这个模型处于模型级冷却（11102/11158/6004）。
			// 两者此前都报 no_healthy_account，导致「模型不可用」被读成「号全挂了」。
			// 在这里取一次快照，供下方错误构造区分（issue #102 附带发现 1）。
			modelBlock = h.cfg.Pool.ModelBlockedForRealm(bareModel, realm)
			// 成因拆解与模型级阻塞分开取：前者答「号为什么选不中」，后者答「模型是不是
			// 被单独停牌」。两者同时成立时，hint 会各带一段，互不覆盖。
			noPick = h.cfg.Pool.NoPickForRealm(bareModel, realm, tried)
			noPickFailed = true
			// 14003 模型后端间歇繁忙：全池该模型都进了 10s 短冷却时，先等一次
			// 再重试整轮，而不是立刻 503。
			//
			// 为什么必须在网关内等：DSH / Codex 这类客户端实测**不读 Retry-After**，
			// 收到 503 后按固定 1s 间隔连撞，10s 窗口内打 10 次真实上游调用，最后
			// 客户端自己熔断——用户看到的就是「经常断」。网关等一次是唯一能保证
			// 「抖动对客户端不可见」的位置。
			//
			// 判据收紧（缺一不可）：
			//   - 本请求真的撞过 14003（sawModelBusy）：11102/11158/6004 换号必败，
			//     等了也是白等；
			//   - 全池该模型都被挡（modelBlock.Blocked）且原因确为 14003；
			//   - 最早解封在 modelBusyWaitMax 内（更久就让客户端按 Retry-After 等）；
			//   - 本请求还没等过（每请求最多一次）。
			if wait, ok := modelBusyWaitFor(modelBlock, busyWaited); ok {
				busyWaited = true
				// 不占换号次数、不占在途名额（此刻尚未选号）；带抖动防解封瞬间聚团。
				log.Printf("INFO: [server] model=%s: all accounts parked by 14003, waiting %s before one retry",
					bareModel, wait.Round(time.Millisecond))
				if !sleepCtx(r.Context(), waitPast(wait)) {
					break // 客户端已断连：不再等
				}
				tried = map[string]bool{} // 等待后允许重新尝试全部账号
				i--                       // 等待不计入换号次数
				continue
			}
			// issue #117：全池该模型没号，但原因不是冷却而是**在途占满**时，等一个
			// 名额再试一次。此前直接 503「all accounts are temporarily unavailable」，
			// 而真实情况是并发把剩下的号打满 max_in_flight：两号池里一号撞 6004 锁
			// 模型后只剩 3 个名额，第 4 个并发请求必然 503，其实几十毫秒后就有名额。
			// 只等一次、不占在途名额；上限 modelBusyWaitMax（与 14003 同一预算）。
			// 放在 14003 busy-wait 之后：那是有解封时刻的确定性等待，优先级更高。
			if !slotWaited && h.cfg.Pool.SlotWaitForRealm(bareModel, realm, tried) {
				slotWaited = true
				log.Printf("INFO: [server] model=%s: all healthy accounts at in-flight cap, waiting up to %s then retry once (issue #117)",
					bareModel, modelBusyWaitMax)
				if !waitForSlot(r.Context(), h.cfg.Pool, bareModel, realm, tried) {
					break // 客户端已断连：不必再等
				}
				i-- // 等待不算一次换号：槽位留给真正的尝试
				continue
			}
			break
		}
		st.uid = acct.UID
		if autoRealm && h.cfg.Upstream != nil && reqHints.RequestedEffort != "" {
			st.effortEff = h.cfg.Upstream.ResolveEffortFor(acct.Realm(), bareModel, reqHints.RequestedEffort)
		}
		// 同步昵称：请求流水行只写 uid8 时无法直观看是哪一号，昵称随本次选号带入日志行。
		st.nick = acct.Nickname
		tried[acct.UID] = true

		// 占用在途名额：Pick 已跳过满额账号，此处 CAS 兜底并发抢名额的竞态。
		if !h.cfg.Pool.Acquire(acct.UID) {
			if pinned != "" {
				// 测活不等名额：这个号在途已满，说明正在接请求，回 503 让人稍后再测。
				lastErr = fmt.Errorf("account is at its in-flight limit, test again later")
				break
			}
			// 若被抢的正是粘性号，立即解绑并回落普通轮换，避免下一轮仍撞同一个
			// 满载粘性号再浪费一次 PickByUID 往返（语义与 fail()/PickByUID-nil 的解绑一致）。
			if stickyUID != "" && acct.UID == stickyUID {
				unbindSticky()
			}
			if !rotateBackoff(i, r.Context()) {
				// 客户端已断连：换号重试无意义，终止轮转走末端错误透传。
				break
			}
			continue // 最后一个名额被并发抢走 → 换号
		}
		heldUID = acct.UID

		// 上游封号潮闸门：该域正在被成批限制时，拿到号也不要发请求（换号只会
		// 把同一个限制重复撞一遍）。fail 释放租约，带 Retry-After 让客户端稍后重试。
		if until, paused := h.restrict.paused(acct.Realm(), time.Now()); paused {
			fail(acct.UID)
			st.status = http.StatusServiceUnavailable
			// Retry-After 用真实剩余时长（至少 5 秒），避免客户端按固定 30s 反复撞门。
			retryAfter := int(time.Until(until).Seconds())
			if retryAfter < 5 {
				retryAfter = 5
			}
			w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfter))
			lastErr = fmt.Errorf("%w (realm=%s until=%s)", errRestrictionPause, acct.Realm(), until.Format(time.RFC3339))
			log.Printf("WARN: [server] dispatch paused realm=%q until=%s (upstream restriction wave), fail fast",
				acct.Realm(), until.Format(time.RFC3339))
			break
		}

		// 12153 止损熔断门：同域刚连续多个号被吊销时，拿到号也不发请求（换号只会
		// 把剩余健康号逐个送去撞同一堵墙）。fail 释放租约，带 Retry-After 让客户端稍后重试。
		if until, paused := h.sessionDead.paused(acct.Realm()); paused {
			fail(acct.UID)
			st.status = http.StatusServiceUnavailable
			w.Header().Set("Retry-After", fmt.Sprintf("%d", sessionDeadRetryAfter(until)))
			lastErr = fmt.Errorf("%w (realm=%s until=%s)", errSessionDeadCircuit, acct.Realm(), until.Format(time.RFC3339))
			log.Printf("WARN: [server] 12153 circuit open realm=%q until=%s, fail fast", acct.Realm(), until.Format(time.RFC3339))
			break
		}

		// token 临近过期 → 先 refresh（失败冷却换号）
		if acct.NeedsRefresh(h.cfg.RefreshSkew) {
			if err := h.cfg.Upstream.RefreshToken(acct); err != nil {
				var ue *upstream.Error
				// refresh token 失效 ≠ 账号不可用：AT 尚未过期时本请求仍会成功
				// （生产实测：refresh 恒 12153 的号 chat 仍 200）。这种号不罚、也
				// 不换号——直接拿现有 AT 发这一次请求，否则一次预刷新失败就会永久
				// 禁用掉一个还能干活的健康号。
				if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead && acct.AccessTokenUsable() {
					log.Printf("INFO: [server] 账号 %s refresh token 已失效但 access token 仍有效，用现有 token 继续",
						logfmt.Label(acct.UID, acct.Nickname))
				} else {
					lastErr = err
					if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead {
						wasDisabled := h.accountDisabled(acct.UID)
						h.cfg.Pool.DisableAuth(acct, "refresh session dead")
						if active, until := h.sessionDead.note(acct.Realm(), acct.UID, wasDisabled); active {
							fail(acct.UID)
							st.status = http.StatusServiceUnavailable
							w.Header().Set("Retry-After", fmt.Sprintf("%d", sessionDeadRetryAfter(until)))
							lastErr = fmt.Errorf("%w (realm=%s until=%s)", errSessionDeadCircuit, acct.Realm(), until.Format(time.RFC3339))
							break
						}
					} else {
						h.cfg.Pool.NoteError(acct.UID)
					}
					fail(acct.UID)
					if !rotateBackoff(i, r.Context()) {
						break // ctx 取消：终止轮转（refresh 失败换号退避）
					}
					continue
				}
			} else if err := acct.SaveAtomicRetry(); err != nil {
				// 刷新成功但落盘失败：下次启动会用旧 token，必须暴露
				log.Printf("ERR: [server] chat refresh acct=%s: save auth failed: %v", logfmt.Label(acct.UID, acct.Nickname), err)
			}
		}

		// 客户端 IP 按请求传递（PassthroughIP 开启时注入；消除共享字段竞态）。
		attemptStarted := time.Now()
		// 本次尝试使用的 access token：401 回来时用它判断这次失败是不是「旧令牌」
		// （并发请求已把令牌刷新过时，不能拿新令牌再去刷新）。
		usedAT := acct.AccessTokenValue()
		// 会话头族按当前尝试账号隔离：换号不复用旧账号的 X-Conversation-ID 等会话 ID。
		rc, status, respBody, terr := h.cfg.Upstream.ChatStreamContext(r.Context(), acct, upstream.ReplyAfterToolsIfKnown(bareModel, body), clientIP, chatMeta.ForAccount(acct.UID))
		// 分类信封一次成型：upstream 已在错误路径返回 *upstream.Error（Kind +
		// Retry-After 头解析）。传输层错误（非 *Error）走抖动换号分支；防御分支
		// （terr 为 nil 但 status>=400，如 ErrNone 兜底）回落本地 Classify，双保险。
		var uerr *upstream.Error
		if errors.As(terr, &uerr) {
			status = uerr.Status
		}
		// 客户端在拿到上游响应头之前就走了（用户点停止 / 前置 CDN 回源超时 /
		// AsyncOpenAI 类客户端 timeout）：这里的传输层错误只是 context.Canceled 的
		// 投影，归因是「人走了」，不是上游故障，更不是账号的问题。
		// 此前它和真抖动共用一条分支：NoteFailures 给健康号喂一次连败（达阈降权出池）、
		// fail 解绑粘性，末端再回 503 no_healthy_account，把客户端中断记成上游不可用。
		// 非流式的同类误判已按 499 口径修过（见下方 Aggregate 分支），流式这条在
		// 「响应头未到」的窗口里仍是老行为。
		// 只覆盖 uerr == nil：上游真回了 4xx 信封时保留原归因与账号处置。
		// 客户端仍在但 ctx 被取消（空闲看门狗掐流）不会命中——看门狗取消的是派生 ctx，
		// r.Context() 不 done（与 isUpstreamTimeout 的 clientGone 判据同源）。
		if uerr == nil && terr != nil && r.Context().Err() != nil {
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			st.status = 499
			st.outcome = reqlog.OutcomeInterrupted
			st.phase = phasePreHeader // 响应头都还没到：不知道上游是否已开始生成
			log.Printf("WARN: [server] stream acct=%s model=%s: 调用方断开（%v），未写回程、不罚号",
				logfmt.Label(acct.UID, acct.Nickname), bareModel, terr)
			return
		}
		if uerr == nil && terr != nil {
			// 上游超时 / 停滞：**不换号、不罚号**。
			//
			// 超时不是账号的问题：同一份请求换到别的号，撞上的是同一个慢上游，
			// 只会把客户端拖到 MaxRotate × header_timeout（部署值 600s 时最坏
			// 约半小时），期间还给一串健康号喂连败计数。此前全仓没有任何超时
			// 识别，超时和"网络抖动"共用同一条换号路径。
			//
			// 判定三态：net.Error.Timeout()（ResponseHeaderTimeout / Client.Timeout）、
			// 显式 deadline（DeadlineExceeded / os.ErrDeadlineExceeded）、以及
			// **客户端仍在但 ctx 被取消**——那只能是我们自己的空闲看门狗掐的流，
			// 也就是上游停滞。客户端主动断连时 r.Context() 已取消，走下面的抖动分支。
			if isUpstreamTimeout(terr, r.Context().Err() != nil) {
				recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
				st.status = http.StatusServiceUnavailable
				lastErr = fmt.Errorf("%w: %v", errUpstreamTimeout, terr)
				log.Printf("WARN: [server] upstream timeout acct=%s: %v (rotation stopped, account not penalized)",
					logfmt.Label(acct.UID, acct.Nickname), terr)
				// issue #13：全局慢时不轮转是对的，但「单账号/单模型慢」与全局慢无法区分，
				// 粘性会让会话永远钉在同一个号上反复撞满额超时。这里只计数：
				// 同一会话在同一账号上连续 N 次首包超时后解绑粘性与缓存亲和，
				// 下一次请求重新选号；账号本身不记连败、不进冷却。
				if bindKey != "" && h.chatTimeouts != nil {
					streakKey := bindKey + "|" + acct.UID
					if n := h.chatTimeouts.note(streakKey); n >= upstreamTimeoutUnbindStreak {
						if h.cfg.Session != nil {
							h.cfg.Session.Unbind(bindKey)
						}
						if h.cacheAff != nil {
							h.cacheAff.forget(bindKey)
						}
						h.chatTimeouts.reset(streakKey)
						log.Printf("WARN: [server] 会话连续 %d 次首包超时（acct=%s）→ 已解绑粘性与缓存亲和，下轮重新选号（账号不记失败，bind长度=%d）",
							n, logfmt.Label(acct.UID, acct.Nickname), len(bindKey))
					}
				}
				break
			}
			// 网络层抖动：归因到**出口**，不记到号上（egress.go）。
			//
			// 走到这里的传输层失败只可能来自直连路径（本库没有代理池，所有账号共用
			// 同一个上游域名出口）。拨号/TLS 失败发生在上游看到这个号之前，不携带任何
			// 「这个号坏了」的证据；此前无条件 NoteFailures(acct.UID)，一次链路抖动会
			// 顺着轮转给被选中的号逐个记连败（MaxRotate=3 就是 3 个号），几轮请求就把
			// 整池喂到 degradeThreshold 临时出池，而链路只断了几秒。
			//
			// 改为记出口：同域账号共用一个秒级阶梯（1s 起、翻倍、封顶 15s），换号换不到
			// 别的链路，所以连续失败到 egressGiveUpStreak 直接 503，不再空转轮转。
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			st.status = http.StatusServiceUnavailable
			lastErr = terr
			streak := h.cfg.Pool.NoteEgressFailure(egressKey(acct), time.Now())
			fail(acct.UID)
			if streak >= egressGiveUpStreak {
				// 链路连续失败：换号只是把同样的等待与失败重复一遍（换不到别的链路），
				// 快速失败让客户端按自己的节奏重试。
				break
			}
			if !sleepCtx(r.Context(), egressBackoff(streak, egressBackoffBase)) {
				break // ctx 取消：终止轮转（传输层错误换路退避）
			}
			continue
		}
		if status >= 400 {
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			st.status = status
			var kind upstream.ErrKind
			if uerr != nil {
				kind = uerr.Kind
			} else {
				kind = upstream.Classify(status, string(respBody))
				uerr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody)}
			}
			// 11153「对话必须以 user 消息结尾」：个别模型拒绝「工具结果后直接跟 user」的
			// 历史。请求形态问题、换号必再撞 & 会罚健康号，按请求级抢救：在工具结果与
			// 尾部 user 之间补一条空 assistant 同号重试一次（不罚号、不占轮转槽位），
			// 并记住该模型后续直接带修好形态发出。
			if upstream.IsAfterToolsRefused(string(respBody)) {
				if fixed, ok := upstream.ReplyAfterTools(body); ok {
					upstream.RememberAfterTools(bareModel)
					if !afterToolsRetried {
						afterToolsRetried = true
						body = fixed
						paramInvalidRetryUID = acct.UID // 同号重试（形态问题与账号无关，但保住前缀缓存）
						log.Printf("retry: model=%s acct=%s upstream 11153 must end with user message → 工具结果后补空 assistant 同号重试", bareModel, acct.UID)
						failKeepBinding(acct.UID)
						i--
						continue
					}
				}
			}
			// 11-128 通道校验失败：请求级错误，**不罚号、不轮转**——出站指纹与首条
			// 角色决定结果，换任何账号都是同一堵墙，轮转只会把同一个错误放大
			// MaxRotate 倍。上游原文（displayTips 明示「可能不是官方客户端发出」）
			// 对排查最有价值，原样透传 400。根因（首条非 system / 缺会话头）
			// 已在请求入口修复，这里只剩兜底观测。
			if kind == upstream.ErrChannelRefused {
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "request rejected by upstream channel verification (11-128)"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "channel_refused", msg,
					h.hintOf(upstream.ErrChannelRefused, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 内容拦截误报（passthrough/append 模式首遇）：判定为 system 指纹误报，
			// 触发降级到次日 00:00 CST，换 Degraded 中性提示词同请求内重试（append
			// 降级重试同样退化为 replace——原文在场只会确定性再撞 400）。
			// 第二次仍被拦（用户内容本身触发审核）→ 回内容防火墙错误（见下分支）。
			// 内容问题非账号问题：applyErrorPolicy 不罚账号（见 ErrContentBlocked 分支）。
			if kind == upstream.ErrContentBlocked && (h.cfg.PromptMode == "passthrough" || h.cfg.PromptMode == "append") && !degradedApplied {
				h.degrade.Trigger()
				body = prompt.Rewrite(body, prompt.Degraded)
				degradedApplied = true
				delete(tried, acct.UID) // 单账号池也能拿到重试机会（降级重试占一次名额）
				releaseHeld()
				log.Printf("content-blocked (likely fingerprint false positive) -> degraded prompt retry")
				continue
			}
			if kind == upstream.ErrContentBlocked {
				// 内容命中网关内容防火墙：立即回客户端，**不轮转**——换任何账号都会撞同一
				// 审核，轮转纯属浪费时间。不罚账号（ErrContentBlocked 分支无冷却/熔断/NoteError）。
				// error-passthrough：message 装上游 body 原文（code/msg/requestId 原样），
				// 不再改写成网关固定文案——客户端必须看到真实错误才能排查。
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				// 请求级错误：只释放租约，不解绑粘性（详见 failKeepBinding 注释）。
				failKeepBinding(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					// 空 body 兜底：无上游原文可透传，保留可读分类文案（不编造原文）。
					msg = "content blocked by upstream content firewall"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "content_blocked", msg,
					h.hintOf(upstream.ErrContentBlocked, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11115「prompt is too long」：立即透传上游原文回客户端，**不罚号不轮转**
			// ——上下文超限是请求的问题（同一 body 换任何号都超限，白扔健康号配额；
			// 与 WAF IP fail-fast 同哲学：确定与账号无关的错误直接终止轮转）。
			// applyErrorPolicy ErrPromptTooLong 分支零动作，fail 只释放租约。
			// message 装上游 body 原文（含真实 token 数与上限值——上游原文是最有价值
			// 的错误信息，客户端必须看到，禁止固定词覆盖）。
			if kind == upstream.ErrPromptTooLong {
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				writeOpenAIErrorHint(w, http.StatusBadRequest, "prompt_too_long", promptTooLongMessage(string(respBody)),
					h.hintOf(upstream.ErrPromptTooLong, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 图片格式/数据无效：立即透传上游原文回客户端，不罚号不轮转。
			// 同一 body 换账号仍是同样的解析结果，轮转只会放大无效请求。
			if kind == upstream.ErrImageInvalid {
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "image request was rejected by upstream"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "image_invalid", msg,
					h.hintOf(upstream.ErrImageInvalid, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 请求体解析失败（11101）：与 11115 / 图片无效同一哲学——同一 body 换任何
			// 账号都是同样的解析结果，轮转只会放大无效请求（每号一次上游调用 +
			// rotateBackoff 占用在途名额）。更要紧的是：继续轮转后末端会落到
			// 「其余保持 503」，把确定失败的请求伪装成"账号不可用、稍后再试"，
			// 客户端于是对必然失败的请求无限重试。立即透传上游原文回 400。
			if kind == upstream.ErrBadParams {
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "chat request body was rejected by upstream"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "bad_params", msg,
					h.hintOf(upstream.ErrBadParams, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11151 空 text 段：与上面三条同一哲学——出站前已补位，走到这里是兜底，
			// 同一 body 换任何账号都会被同一处拒绝。立即透传上游原文回 400。
			if kind == upstream.ErrEmptyContent {
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "a message in the request history has empty content"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "empty_content", msg,
					h.hintOf(upstream.ErrEmptyContent, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11148 tool_calls 与 tool 结果不匹配：请求内容级配对断裂（上游明示重试
			// 无效）。同一 body 换任何账号都是同一处 400，轮转只会白打整池并给健康号
			// 记连败。立即透传上游原文回 400。
			if kind == upstream.ErrToolMismatch {
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "tool calls and tool results do not match"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "tool_call_mismatch", msg,
					h.hintOf(upstream.ErrToolMismatch, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11133 模型供应商拒绝参数：同上，确定性请求级错误，换号无效。
			if kind == upstream.ErrModelParamInvalid {
				// 11133 偶发：同号重试一次（见 paramInvalidRetried 注释）。
				if upstream.IsModelParamInvalid(string(respBody)) && !paramInvalidRetried {
					paramInvalidRetried = true
					log.Printf("retry: model=%s acct=%s upstream 11133 model_param_invalid（疑似偶发），%s 后同号重试一次",
						bareModel, acct.UID, paramInvalidRetryWait)
					if !sleepCtx(r.Context(), paramInvalidRetryWait) {
						break // 客户端已断连：不必再试
					}
					failKeepBinding(acct.UID)
					paramInvalidRetryUID = acct.UID // 下一轮钉死同号（保住前缀缓存）
					i--                             // 重试不消耗 MaxRotate 槽位
					continue
				}
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "request parameters were rejected by the model provider"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "model_param_invalid", msg,
					h.hintOf(upstream.ErrModelParamInvalid, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11102「该模型 id 上游不存在」：模型级而非账号级——同一 body 换遍全池是同一
			// 句话，轮转只会白打号、给每个号写一笔 (账号,模型) 负缓存（一次写错的 id 就
			// 变成全池避让），末端还会给出「换另一个号重试」这种反向建议。立即透传上游
			// 原文回 400，不发下次请求、不罚号。
			if kind == upstream.ErrModelMissing {
				// auto 路由：当前优先域账号报 11102（该域无此模型）且尚未回落合并池
				// → 本请求转合并池重试（fail 释放租约并解绑旧粘性号、tried 已排除当前号，不罚号）。每请求最多一次。
				if autoRealm && pickRealm != "" {
					pickRealm = ""
					fail(acct.UID)
					log.Printf("INFO: [server] auto route: model=%s 首选域无此模型(11102)，本请求回落合并池", bareModel)
					i--
					continue
				}
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "upstream does not have this model id"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "model_unavailable", msg,
					h.hintOf(upstream.ErrModelMissing, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 6021「queue.full.title」渠道级容量满载：**不罚号不轮转**，立即透传
			// 上游原文回客户端（503 + upstream_busy）。上游集群排队打满时换任何
			// 账号都撞同一堵墙——按限流处置会逐号软冷却，实测 2 秒绞杀整池健康号
			// （2026-10-15 实案），且换号白撞把无效请求放大 MaxRotate 倍。客户端
			// 按 SDK 退避重试即可；等待窗口过去渠道恢复即成功。
			if kind == upstream.ErrUpstreamBusy {
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				// 只释放租约，**不解绑会话粘性**：这是上游容量信号（6020/6021 排队、
				// 11134 provider 过载），账号本身没有任何过错。换号会丢掉账号级
				// prompt 前缀缓存（实测同号 97-99%、换号 0-12%），客户端按
				// Retry-After 重试时理应回到同一个号。真换了号并成功，成功分支会用
				// Bind 覆盖旧绑定，粘性照样跟随。
				releaseHeld()
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "upstream capacity is full (queue.full); retry after a short wait"
				}
				// 6020 带 data.retry_after（实测 40s）时，上游给的是通道级排队口径：
				// 队列按 client_user_type 全局共享，换号/立刻重试都撞同一堵墙。回
				// 429 + Retry-After 让客户端按上游给的时长睡；没有该字段（6021 队列满）
				// 才是「间歇空窗」，保持 503 让客户端自行短退避。
				busyStatus := queueBusyStatus(w, string(respBody))
				writeOpenAIErrorHint(w, busyStatus, "upstream_busy", msg,
					h.hintOf(upstream.ErrUpstreamBusy, string(respBody), bareModel, reqHasImage, uerr))
				st.status = busyStatus
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// Cloudflare 520/522/524 回源失败：**不罚号不轮转**，立即 503 + 摘要。
			// 所有账号共用同一个入口域名，换号只是把同一条失败路径重打 N 次，
			// 还会把每个健康号各记一次连续失败（阈值 3 → 全池熔断 1h）。
			if kind == upstream.ErrGatewayDown {
				h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := ""
				if uerr != nil {
					msg = uerr.Msg
				}
				if strings.TrimSpace(msg) == "" {
					msg = "upstream gateway error (Cloudflare 5xx): origin unreachable"
				}
				w.Header().Set("Retry-After", "30")
				writeOpenAIErrorHint(w, http.StatusServiceUnavailable, "upstream_gateway_error", msg,
					h.hintOf(upstream.ErrGatewayDown, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusServiceUnavailable
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 401 token rejected（网关层，无业务信封）：与 12153 不同，本地
			// expiresAt 未到时上游也可能提前吊销 token，refresh 有机会自愈。
			// 每账号每请求强制刷新一次：成功 → 重排本号（不消耗换号名额）；
			// 失败 → 会话链已失效，按连续计数软着陆（阈值 3 次），达阈禁用。
			if kind == upstream.ErrTokenRejected {
				// 凭证已被重新登录替换：旧在途请求不得再刷新、计死或把冷却打到新会话上。
				if acct.IsRetired() {
					log.Printf("INFO: [server] 401 token rejected acct=%s model=%s: 凭证已重新登录（旧对象退役），旧请求仅换号",
						logfmt.Label(acct.UID, acct.Nickname), bareModel)
					lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody)}
					fail(acct.UID)
					if !rotateBackoff(i, r.Context()) {
						break
					}
					continue
				}
				// 并发空窗：这次 401 用的是旧令牌（账号令牌已被别的请求刷新）→ 不刷新，
				// 直接用新令牌原位重发一次；否则会拿刚签发的一次性 refreshToken 再轮换一遍。
				if curAT := acct.AccessTokenValue(); usedAT != "" && curAT != "" && curAT != usedAT && !staleRetried[acct.UID] {
					staleRetried[acct.UID] = true
					log.Printf("INFO: [server] 401 token rejected acct=%s model=%s: 令牌已被并发刷新，用新令牌原位重发（不刷新）",
						logfmt.Label(acct.UID, acct.Nickname), bareModel)
					fail(acct.UID)
					delete(tried, acct.UID)
					i--
					continue
				}
				// 刚刷新签发的令牌仍被 401 / 已在「刷新后仍 401」防抖窗口内 → 不再按需刷新：
				// 每次请求都刷新会把一次性 refreshToken 连续轮换掉，上游据此作废整条会话。
				if !forcedRefresh[acct.UID] && !h.cfg.Upstream.RefreshJustIssued(acct) && !h.cfg.Upstream.RefreshAfter401Cooling(acct) {
					// 并发合并窗：同一账号并发的在途请求同时吃网关 401 时，窗口内只让首个
					// 请求进入 refresh 求证与 session dead 计数，其余按同一次事件跳过
					//（不刷新、不罚号，仍按失败换号），避免瞬间打满连续 3 次阈值误杀。
					if !h.gw401.claim(acct.UID, time.Now()) {
						log.Printf("INFO: [server] 401 token rejected acct=%s model=%s: 同账号并发 401 合并窗内，跳过刷新与计死",
							logfmt.Label(acct.UID, acct.Nickname), bareModel)
						var ra time.Duration
						if uerr != nil {
							ra = uerr.RetryAfter
						}
						lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: ra}
						fail(acct.UID)
						if !rotateBackoff(i, r.Context()) {
							break
						}
						continue
					}
					forcedRefresh[acct.UID] = true
					if rerr := h.cfg.Upstream.RefreshToken(acct); rerr == nil {
						if serr := acct.SaveAtomicRetry(); serr != nil {
							log.Printf("ERR: [server] 401 refresh acct=%s: save auth failed: %v", logfmt.Label(acct.UID, acct.Nickname), serr)
						}
						h.cfg.Pool.ClearSessionDead(acct.UID)
						log.Printf("INFO: [server] 401 token rejected acct=%s model=%s: refreshed, retrying same account",
							logfmt.Label(acct.UID, acct.Nickname), bareModel)
						fail(acct.UID)
						delete(tried, acct.UID)
						i-- // 刷新后重试同号不占换号名额（forcedRefresh 保证每号至多一次）
						continue
					} else {
						lastErr = rerr
						log.Printf("WARN: [server] 401 token rejected acct=%s model=%s: refresh failed: %v",
							logfmt.Label(acct.UID, acct.Nickname), bareModel, rerr)
						if acct.IsRetired() {
							log.Printf("INFO: [server] 401 refresh acct=%s: 刷新期间凭证已重新登录（旧对象退役），不罚新会话，仅换号",
								logfmt.Label(acct.UID, acct.Nickname))
							fail(acct.UID)
							if !rotateBackoff(i, r.Context()) {
								break
							}
							continue
						}
						// 先分辨 refresh 失败是「应用层判词」还是「又一次边缘拦截」：
						// 只有明确判词才计 session dead；无判词（HTML 401/403、5xx、
						// 429、传输错误）只软冷却——否则 refresh 端点被边缘拦时，
						// 健康号会在 3 次 401 后被误禁用（issue #66 形态）。
						// 静态 Key 无 RT，refresh 必然失败，保持旧的计死语义。
						if acct.RefreshTokenValue() == "" || refreshFailureIsVerdict(rerr) {
							// 明确判词 = 凭证已被上游拒绝：立即退出选号（不等 3 次阈值），
							// 否则死号还会被派单直到阈值到。
							wasDisabled := h.accountDisabled(acct.UID)
							h.cfg.Pool.MarkAuthRejectedAuth(acct)
							if h.cfg.Pool.NoteSessionDeadAuth(acct) {
								log.Printf("WARN: [server] 账号 %s 连续 %d 次 token 失效 → 禁用（需重新登录）",
									logfmt.Label(acct.UID, acct.Nickname), pool.SessionDeadThreshold())
							}
							if active, until := h.sessionDead.note(acct.Realm(), acct.UID, wasDisabled); active {
								fail(acct.UID)
								st.status = http.StatusServiceUnavailable
								w.Header().Set("Retry-After", fmt.Sprintf("%d", sessionDeadRetryAfter(until)))
								lastErr = fmt.Errorf("%w (realm=%s until=%s)", errSessionDeadCircuit, acct.Realm(), until.Format(time.RFC3339))
								break
							}
						} else {
							// 用有界软冷却而非固定 60s：防「chat 恒 401 但 refresh 恒成功」
							// 的降级 token 每 60s 轮换一次 RT。
							h.cfg.Pool.CooldownSoftRate(acct.UID, jitterDur(wafCooldownBase), time.Time{}, "gateway 401 (refresh inconclusive)")
							log.Printf("INFO: [server] 账号 %s 网关 401，refresh 未给出明确判词 → 不计 session dead: %v",
								logfmt.Label(acct.UID, acct.Nickname), rerr)
						}
						fail(acct.UID)
						if !rotateBackoff(i, r.Context()) {
							break
						}
						continue
					}
				}
				// 走到这里：刷新签发的令牌重发仍 401，或已在「刷新后仍 401」防抖窗口内。
				// 记 60 秒防抖——同一组令牌不再触发按需刷新（避免每次请求都轮换一次性
				// refreshToken）；不计 session dead，只软冷却让轮转绕开它。
				h.cfg.Upstream.NoteRefreshAfter401Rejected(acct, usedAT)
				h.cfg.Pool.CooldownSoftRate(acct.UID, jitterDur(wafCooldownBase), time.Time{}, "gateway 401 (after successful refresh)")
				log.Printf("INFO: [server] 账号 %s 刷新后仍网关 401 → 不计 session dead，软冷却（同一组令牌 60s 内不再刷新）",
					logfmt.Label(acct.UID, acct.Nickname))
				lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: uerr.RetryAfter}
				fail(acct.UID)
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// lastErr 携带完整 body（uerr.Msg 在 upstream 侧截断 200 字符，透传语义
			// 要求原文全量）+ Kind/RetryAfter（末端映射与冷却时长共用）。
			lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: uerr.RetryAfter}
			h.applyErrorPolicyFor(acct, acct.UID, kind, string(respBody), bareModel, uerr)
			isFreeQuotaRateErr := kind == upstream.ErrSoftRate && upstream.IsFreeQuotaRateLimit(string(respBody))
			if isFreeQuotaRateErr {
				if freeQuotaSignals == nil {
					freeQuotaSignals = map[string]upstream.FreeQuotaLimitSignal{}
				}
				freeQuotaSignals[acct.UID] = upstream.ParseFreeQuotaLimitSignal(string(respBody))
				if freeQuotaAuthorized[acct.UID] {
					h.noteFreeQuotaPostAuthRateLimit(acct.UID, bareModel)
				}
			} else {
				if nonRateFailed == nil {
					nonRateFailed = map[string]bool{}
				}
				nonRateFailed[acct.UID] = true
			}
			fail(acct.UID)
			// 12153 止损熔断门：这一跳刚触发/命中熔断（applyErrorPolicyFor 里已记账），
			// 立即终止轮转，不再把同域剩余健康号逐个送去撞同一堵墙。
			if until, paused := h.sessionDead.paused(acct.Realm()); paused {
				st.status = http.StatusServiceUnavailable
				w.Header().Set("Retry-After", fmt.Sprintf("%d", sessionDeadRetryAfter(until)))
				lastErr = fmt.Errorf("%w (realm=%s until=%s)", errSessionDeadCircuit, acct.Realm(), until.Format(time.RFC3339))
				break
			}
			// WAF IP 级 fail-fast（优先于 rotateBackoff 退避——IP 级拦截时退避无意义）：
			// 该次 WAF 403 喂入 IP 级状态机，若激活（短窗多号命中，IP 被拦而非账号）
			// 则立即终止轮转——继续换号只会把请求放大 MaxRotate 倍打同一出口 IP，
			// 加重风控。账号级软冷却已在上方 applyErrorPolicy 照常记账。
			if kind == upstream.ErrWafBlock && h.wafIP.noteWaf(acct.UID) {
				break
			}
			// 若本轮最后一跳撞上非瞬时模型限额（6000/6003/6004/6007/6008/6023），且开启了限免积分授权兜底、
			// 本请求尚未触发兜底，多给 1 跳进入下一轮选号/兜底分支（避免 maxRotate=1 或全池刚好试满时漏掉授权重试）。
			if isFreeQuotaRateErr && i == maxRotate-1 && !freeQuotaFallbackUsed && !freeQuotaExtraTurnAdded &&
				h.canTryFreeQuotaCreditFallback(pinned, bareModel, realm) && r.Context().Err() == nil {
				maxRotate++
				freeQuotaExtraTurnAdded = true
			}
			if !rotateBackoff(i, r.Context()) {
				break // ctx 取消：终止轮转（分类错误换号退避）
			}
			continue
		}
		// 成功判定与粘性绑定一律**延后到这一跳真正成功之后**（见下方流式/非流式分支）：
		// 上游「200 已开流 + 一帧 error」是真实形态（6004 限流、内容拦截、审核），
		// 此前在读第一帧之前就 NoteSuccess + 清 11102 负缓存 + 绑粘性 → 被限流的号
		// 记成健康、粘性把会话钉死在它身上，后续每一轮都打同一个限流号。
		if peek.Stream {
			// 流式：透传结束后立即关闭上游 body，避免 defer 在轮转场景下堆积 fd。
			st.status = http.StatusOK
			// 首包已到 → 「同会话同账号连续首包超时」计数清零（issue #13）。
			if bindKey != "" && h.chatTimeouts != nil {
				h.chatTimeouts.reset(bindKey + "|" + acct.UID)
			}
			stats := newChatStatsReaderSince(rc, st.start)
			// gateway_hint（SSE）：成功状态 200 已开流，中途 error 帧透传时附加
			// hint 字段（hintFn 惰性求值——正常流零开销，只有真撞到 error 帧才
			// 组装请求上下文做判定）。
			// errFrame：上游 error 帧原文（观察者旁路采集），用于流尾的账号处置。
			var errFrame string
			// 标记修复：上游在没有 tools 的请求里会把工具调用吐成原生标记文本，
			// 这里在透传前还原成 delta.tool_calls（见 upstream/dsml.go）。
			// 第二个参数为 true = 名单为空时启用弱判定——tools 声明在链路上丢失是
			// 实测最常见的泄漏成因，只做严格判定等于对主场景不设防。
			repair := upstream.NewMarkupRepair(declaredTools, true)
			sErr := upstream.StreamHint(w, stats, upstream.FrameHintFunc(func() upstream.HintContext {
				return h.hintContext(bareModel, reqHasImage)
			}), upstream.WithErrorFrameObserver(func(payload string) { errFrame = payload }),
				upstream.WithMarkupRepair(repair),
				// 客户端自己断开时上游只是被动跟随，别把断流记成上游故障（日志归因）：
				// 这条 WARN 会顶掉真正的上游断流，让「错误汇总」失去信噪比。
				upstream.WithClientGoneFn(func() bool { return r.Context().Err() != nil }))
			// 末帧 usage 缺失 + 见过工具调用分片 = 上游把流剪在 usage 之前结束，
			// 客户端拿到的参数可能半截。状态码仍是 200（可见语义不动），但记账
			// 不能记 success，否则这类失败在面板里永远是 0。
			_, hasUsage := stats.Tokens()
			switch {
			case upstream.IsEmptyStreamError(sErr):
				// 上游 200 但空流（0 有效帧）：StreamHint 已写 error 帧 + [DONE]
				// 兜底（HTTP 头已发出只能 200），但这是上游缺陷不是成功——日志/
				// 状态收敛到 502 观测，与非流式 Aggregate 空流→502 upstream_parse
				// 同语义（此前 `_ =` 吞错把失败流记成 200，运维看到假成功）。
				// 只认 IsEmptyStreamError：客户端断连的写失败不误标（人已走，
				// 502 观测没有意义）。
				st.status = http.StatusBadGateway
				st.outcome = reqlog.OutcomeStreamError
				log.Printf("WARN: [server] stream acct=%s model=%s: empty upstream stream (200+0 frames)", logfmt.Label(acct.UID, acct.Nickname), bareModel)
			case upstream.IsOrphanMarkupError(sErr):
				// 上游只吐出孤立的 DSML 闭合标记（剥离后既无可见正文也无任何 tool_calls）：
				// StreamHint 已在流尾写 error 帧（Responses 翻成 response.failed，Anthropic
				// 翻成 error），防止客户端回合静默空转；此处记为 stream_error 供面板排障，
				// 但不冷却账号（属模型偶发长上下文截断幻觉，非账号限流或失效）。
				st.status = http.StatusBadGateway
				st.outcome = reqlog.OutcomeStreamError
				log.Printf("WARN: [server] stream acct=%s model=%s: stripped %d orphan native tool call closing tag(s) with empty response (tool names known=%d)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, repair.Orphan(), len(declaredTools))
			case errFrame != "":
				// 上游以 error 帧报错（6004 限流 / 内容拦截 / 审核）：按帧内容分类并
				// 处置账号——**不记成功、不清 11102 负缓存、不绑粘性**。此前这些动作
				// 在流开始前就做了，于是一个正在限流的号被当成健康号，粘性还会把
				// 整个会话钉在它身上，后续每轮都失败。
				kind := upstream.FrameKind(errFrame)
				h.applyErrorPolicyFor(acct, acct.UID, kind, errFrame, bareModel, nil)
				if freeQuotaAuthorized[acct.UID] && kind == upstream.ErrSoftRate && upstream.IsFreeQuotaRateLimit(errFrame) {
					h.noteFreeQuotaPostAuthRateLimit(acct.UID, bareModel)
				}
				st.status = http.StatusServiceUnavailable
				st.outcome = reqlog.OutcomeStreamError
				log.Printf("WARN: [server] stream acct=%s model=%s: upstream error frame kind=%s payload=%s",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, kind, logfmt.Truncate(errFrame, 200))
			case sErr != nil:
				// sErr 同时承载「写客户端失败」与「读上游失败」两种来源，不能一律
				// 当成客户端走了。先看 r.Context()：客户端确实断开时，上游帧无恙，
				// 账号健康，照常记成功并续绑；客户端还在时上游半途断流，是上游/出口
				// 的问题——记 502 观测并打 WARN，既不记 success，也不把会话绑到一个
				// 刚断流的号上（中途断流无法可靠归因到账号，不罚号）。
				if r.Context().Err() != nil {
					st.outcome = reqlog.OutcomeInterrupted
					st.phase = phaseStreaming // 上游帧已开始透传，客户端中途离开
					h.cfg.Pool.NoteSuccess(acct.UID)
					h.sessionDead.clear(acct.Realm(), logfmt.Label(acct.UID, acct.Nickname))
					h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
					if bindKey != "" && h.cfg.Session != nil {
						h.cfg.Session.Bind(bindKey, acct.UID)
					}
				} else {
					st.status = http.StatusBadGateway
					st.outcome = reqlog.OutcomeStreamError
					log.Printf("WARN: [server] stream acct=%s model=%s: 上游在 200 之后中断（客户端未断开）: %v",
						logfmt.Label(acct.UID, acct.Nickname), bareModel, sErr)
				}
			case abnormalFinishReason(stats.FinishReason()):
				// 流以异常终态结束（abort/aborted/error/network_error）：既不是正常收尾
				// 也不是 error 帧。保留已发出的 200 与 SSE 字节不动，只归类记账——
				// 落到 default 会被记成 success，失败在面板上永远是 0。
				st.finishReason = stats.FinishReason()
				if r.Context().Err() != nil {
					st.outcome = reqlog.OutcomeInterrupted
				} else {
					st.outcome = reqlog.OutcomeStreamError
				}
			case stats.ToolCalls() > 0 && !hasUsage && usageRequested(body):
				// 工具调用分片发完就结束、末帧 usage 始终没到：客户端拿着半截
				// JSON 参数只能拒跑，这一回合实际没跑成。状态码保持 200（发出去
				// 的字节一个不动），只把 outcome 收敛成 interrupted 并留一行 WARN。
				st.outcome = reqlog.OutcomeInterrupted
				log.Printf("WARN: [server] stream acct=%s model=%s: 工具调用流在末帧 usage 前结束（finish=%q，客户端拿到的参数可能半截）",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, stats.FinishReason())
			default:
				// 真成功：这一跳读完且上游没有报错，才记成功并让粘性跟上。
				st.outcome = reqlog.OutcomeSuccess
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.sessionDead.clear(acct.Realm(), logfmt.Label(acct.UID, acct.Nickname))
				// 11102 负缓存清命：该账号该模型实测成功，立即解除避让（不必等 TTL 到期）。
				// BlockModelClear 按 "11102" reason 前缀识别，只清 11102 条目、不碰 6004 独立冷却。
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				// 粘性跟随最终成功号：本轮成功的账号成为该会话的粘性绑定（覆盖旧绑定）。
				// 若 sticky 号失败、轮换到别的号成功，这里把会话重绑到新号，多轮对话下一跳不再随机抽。
				if bindKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(bindKey, acct.UID)
				}
			}
			credit, hasCredit := stats.Credit()
			if hit, miss, ok := stats.CacheTokens(); ok {
				st.cacheHit, st.cacheMiss, st.hasCache = hit, miss, true
			}
			recordAttempt(acct.UID, stats.Usage(), credit, hasCredit, attemptStarted, stats.TTFB())
			// WARN 信号放 recordAttempt 之后：st.promptTokens 此时才是本次的观测值。
			if st.hasCache {
				cacheMissWarn.noteCacheTokens(bareModel, st.promptTokens, st.cacheHit, st.cacheMiss, acct.UID, logfmt.Label(acct.UID, acct.Nickname), bindKey, h.sessionTTL())
				h.noteCacheAffinity(bindKey, acct.UID, st.hasCache, st.promptTokens, st.cacheHit)
			}
			if n := repair.Converted(); n > 0 {
				// 修复命中：上游本来会把工具调用吐成正文标记，这里已还原成 tool_calls。
				// 打一行便于运维确认「这次不再空转」以及统计发生率。
				log.Printf("INFO: [server] stream acct=%s model=%s: repaired %d native tool call(s) from assistant text (tool names known=%d)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, n, len(declaredTools))
			} else if m := repair.Seen(); m > 0 {
				// 识别到标记却没还原：说明判定没过（工具名不合规 / 块内夹带正文 /
				// 参数畸形）。单独记一行，排障时能一眼区分「没识别到」与「识别到但拒绝」。
				log.Printf("WARN: [server] stream acct=%s model=%s: saw %d native tool call block(s) but repaired none (tool names known=%d)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, m, len(declaredTools))
			}
			// issue #44：上游会给「声明了 tools、零 tool_calls、finish_reason=stop」的
			// 合法终态，客户端据此把回合当成正常完成、工具一次没跑、任务静默停住。
			// 网关侧此前完全无痕，排障只能靠客户端抓帧。这里只记一行 INFO：
			// 不改流、不改状态码、不改 usage——模型「判断这轮不需要工具」是合法行为，
			// 记 WARN 会让日志巡检把它当异常。
			// 改写成可重试错误会让正常回合反复重试、每次都真实计费。
			// 反例边界：没声明 tools 的纯对话出现 stop 完全正常，故必须带 len>0。
			if repair.Converted() == 0 && len(declaredTools) > 0 && stats.ToolCalls() == 0 &&
				stats.FinishReason() == "stop" && !stats.SawErrorFrame() {
				loglv.Debugf("INFO: [server] stream acct=%s model=%s: finish_reason=stop with zero tool_calls despite %d declared tool(s) (本轮无工具调用，正常收尾)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, len(declaredTools))
			}
			if k := repair.Orphan(); k > 0 && !upstream.IsOrphanMarkupError(sErr) {
				log.Printf("WARN: [server] stream acct=%s model=%s: stripped %d orphan native tool call closing tag(s) from assistant text (tool names known=%d)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, k, len(declaredTools))
			}
			st.ttfb = stats.TTFB()
			// usage 缺失时保留 chatStat.toks 的 -1 哨兵（观测缺失 → 显示 "-"），
			// 不写入零值——否则「没观测到 usage」被伪造成「测得 0 token」，
			// 与非流式走 completionTokens 返回 -1 的口径不一致。
			if toks, hasUsage := stats.Tokens(); hasUsage {
				st.toks = toks
			}
			// 成本账本：末帧 usage 带 credit 与 token 总数时记录实测单价，
			// 供下次选号把免费/便宜的号排在前面。
			if hasCredit {
				st.credit = credit
				st.hasCredit = true
				if total, tok := stats.TotalTokens(); tok && total > 0 {
					h.cfg.Pool.NoteModelCost(acct.UID, bareModel, credit, total)
				}
			}
			rc.Close()
			return
		}
		resp, err := upstream.Aggregate(rc)
		rc.Close()
		if err != nil {
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			// 调用方先走了（前置 CDN 回源超时、AsyncOpenAI 类客户端 timeout、用户点停止）：
			// 上游当时还在正常输出，网关也没出错。此前一律记 502 upstream_parse，把别人掐断
			// 报成上游故障——线上一天 11 次，全部恰好 total=15.0s、tok=-、do=1~3s（上游头已回、
			// 正文还在流），src 全是 EdgeOne 回源节点。
			// 实测（2026-10-29）：EdgeOne 回源默认 15s 超时，直连与非 EdgeOne 入口同请求 39.4s / 16.8s 均 200。
			// 499 = nginx 的 client closed request，与真 5xx 一眼可分；不写响应体（连接已关）。
			// 文案保留 err 原文（含 "context canceled"），错误汇总可据此归类为客户端中断。
			if cerr := r.Context().Err(); cerr != nil {
				log.Printf("WARN: [server] sync acct=%s model=%s: 调用方断开（%v），上游输出已丢弃（CDN 回源超时常见于 EdgeOne 默认 15s）",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, cerr)
				st.status = 499
				st.outcome = reqlog.OutcomeInterrupted
				st.phase = phaseStreaming // 上游响应头已到（Aggregate 读 body 时被取消）
				return
			}
			// 上游流解析失败：客户端还没看到任何输出，回 502 并告知原因。
			writeOpenAIError(w, http.StatusBadGateway, "upstream_parse", err.Error())
			st.status = http.StatusBadGateway
			st.outcome = reqlog.OutcomeHTTPError
			return
		}
		// 标记修复（非流式）：把正文里的原生工具调用标记还原成 message.tool_calls。
		// 只在「没有结构化 tool_calls」且「finish_reason 为 stop」时生效（见 dsml.go）；
		// 名单为空时走弱判定（tools 声明在中转环节丢失是常态）。
		mrepair := upstream.RepairAggregatedResponse(resp, declaredTools, true)
		if mrepair.OrphanOnly() {
			credit, _, hasCredit := usageCreditTotal(resp)
			if usage, ok := resp["usage"].(map[string]any); ok {
				if hit, miss, okC := cacheTokensFromUsage(usage); okC {
					st.cacheHit, st.cacheMiss, st.hasCache = int64(hit), int64(miss), true
				}
			}
			recordAttempt(acct.UID, usageDeltaFromResponse(resp), credit, hasCredit, attemptStarted, 0)
			if hasCredit {
				st.credit = credit
				st.hasCredit = true
			}
			msg := fmt.Sprintf("upstream returned %d orphan native tool call closing tag(s) without call body", mrepair.Orphan())
			log.Printf("WARN: [server] non-stream acct=%s model=%s: stripped %d orphan native tool call closing tag(s) with empty response (tool names known=%d)",
				logfmt.Label(acct.UID, acct.Nickname), bareModel, mrepair.Orphan(), len(declaredTools))
			writeOpenAIError(w, http.StatusBadGateway, "upstream_parse", msg)
			st.status = http.StatusBadGateway
			st.outcome = reqlog.OutcomeHTTPError
			st.toks = completionTokens(resp)
			return
		}
		if n := mrepair.Converted(); n > 0 {
			log.Printf("INFO: [server] non-stream model=%s: repaired %d native tool call(s) from assistant text (tool names known=%d)",
				bareModel, n, len(declaredTools))
		} else if m := mrepair.Seen(); m > 0 {
			log.Printf("WARN: [server] non-stream model=%s: saw %d native tool call block(s) but repaired none (tool names known=%d)",
				bareModel, m, len(declaredTools))
		}
		if k := mrepair.Orphan(); k > 0 {
			log.Printf("WARN: [server] non-stream acct=%s model=%s: stripped %d orphan native tool call closing tag(s) from assistant text (tool names known=%d)",
				logfmt.Label(acct.UID, acct.Nickname), bareModel, k, len(declaredTools))
		}
		credit, total, hasCredit := usageCreditTotal(resp)
		if usage, ok := resp["usage"].(map[string]any); ok {
			if hit, miss, okC := cacheTokensFromUsage(usage); okC {
				st.cacheHit, st.cacheMiss, st.hasCache = hit, miss, true
			}
		}
		recordAttempt(acct.UID, usageDeltaFromResponse(resp), credit, hasCredit, attemptStarted, 0)
		if st.hasCache {
			cacheMissWarn.noteCacheTokens(bareModel, st.promptTokens, st.cacheHit, st.cacheMiss, acct.UID, logfmt.Label(acct.UID, acct.Nickname), bindKey, h.sessionTTL())
			h.noteCacheAffinity(bindKey, acct.UID, st.hasCache, st.promptTokens, st.cacheHit)
		}
		writeJSON(w, http.StatusOK, resp)
		st.status = http.StatusOK
		if bindKey != "" && h.chatTimeouts != nil {
			h.chatTimeouts.reset(bindKey + "|" + acct.UID)
		}
		st.outcome = reqlog.OutcomeSuccess
		st.toks = completionTokens(resp)
		// 非流式同理：聚合成功（无 error 帧、非空流）才算这一跳成功，事后才记成功/绑粘性。
		h.cfg.Pool.NoteSuccess(acct.UID)
		h.sessionDead.clear(acct.Realm(), logfmt.Label(acct.UID, acct.Nickname))
		h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
		if bindKey != "" && h.cfg.Session != nil {
			h.cfg.Session.Bind(bindKey, acct.UID)
		}
		// 成本账本（非流式）：从聚合响应的 usage 取 credit 与 token 总数。
		if hasCredit {
			st.credit = credit
			st.hasCredit = true
			h.cfg.Pool.NoteModelCost(acct.UID, bareModel, credit, total)
		}
		return
	}
	// 末端错误透传（error-passthrough）：上游返回的错误原样透传，不再规范化成固定文案。
	// 上游返回（*upstream.Error）→ error.message 装**上游 body 原文**（code/msg/
	// requestId 原样保留）。HTTP 状态码按 OpenAI 兼容口径映射类别：ErrSoftRate → 429
	// （限流语义、客户端应等待重试），其余保持 503。本地调度类错误（无可用账号/
	// 传输层抖动/非上游返回的 lastErr）→ 保留自有文案 no_healthy_account（本地错误
	// 没有上游原文可透传，不编造）。
	// 轮转耗尽 / WAF 止损等退出路径不经过选号失败分支，modelBlock 仍是零值：
	// 在这里补一次快照。否则同一件「全池该模型只是忙」的事，走选号失败是
	// 503 model_busy + Retry-After，走轮转耗尽却是 429 rate_limit 且没有
	// Retry-After（MaxRotate=1 时必现）。
	if !modelBlock.Blocked {
		modelBlock = h.cfg.Pool.ModelBlockedForRealm(bareModel, realm)
	}
	status := http.StatusServiceUnavailable
	code := "no_healthy_account"
	msg := "all accounts are temporarily unavailable, please retry later"
	// 上游超时：轮转已在传输层分支止损（见 isUpstreamTimeout），这里给一条**能区分**
	// 的文案，别混进"没有可用账号"——两者的排查方向完全不同。
	if errors.Is(lastErr, errUpstreamTimeout) {
		code = "upstream_timeout"
		msg = "upstream timed out: rotation stopped (another account would hit the same slow upstream), please retry later"
	}
	// 客户端预算耗尽（P0）：不再发新一跳，回 504 让调用方区分「上游慢」与「我自己的
	// deadline 快到了」。以前这种请求会被客户端自己取消，只留一条 499 无从诊断。
	if errors.Is(lastErr, errClientDeadline) {
		status = http.StatusGatewayTimeout
		code = "client_deadline_exceeded"
		msg = "request deadline is nearly exhausted (client timeout): no budget left for another upstream attempt; raise the client timeout and retry"
	}
	// 封号潮暂停：不是账号池耗尽，明确告知客户端是上游在成批限制、稍后重试。
	if errors.Is(lastErr, errRestrictionPause) {
		status = http.StatusServiceUnavailable
		code = "upstream_restriction_wave"
		msg = "upstream is restricting accounts in batches; dispatch paused for this realm, please retry later"
	}
	// 12153 止损熔断：不是池子耗尽，而是上游刚连续吊销多个会话、网关主动刹车。
	if errors.Is(lastErr, errSessionDeadCircuit) {
		status = http.StatusServiceUnavailable
		code = sessionDeadCircuitCode
		msg = "multiple accounts just had their sessions revoked by upstream (12153); dispatch paused for this realm to protect healthy accounts, please retry later"
	}
	// gateway_hint（末端透传）：上游错误按 Kind + 原文 + 请求形态判定；本地调度类
	// 错误（无上游原文）走 noHealthyHint —— 裸名落错域时改写成带前缀的指引。
	hint := h.noHealthyHint(peek.Model, realm, bareModel)
	// upstreamMsgPassed 记录 error.message 是否已被上游原文占据：模型级阻塞分支
	// 据此决定要不要覆盖 msg（上游原文优先，含 requestId）。
	upstreamMsgPassed := false
	var ue *upstream.Error
	if errors.As(lastErr, &ue) {
		hint = h.hintOf(ue.Kind, ue.Msg, bareModel, reqHasImage, ue)
		switch ue.Kind {
		case upstream.ErrSoftRate:
			status = http.StatusTooManyRequests
			code = "rate_limit_exceeded"
			msg = "rate limited: all accounts are cooling down, please wait a moment and try again"
		case upstream.ErrTokenRejected:
			// 全池 401 网关拒绝（refresh 也救不回）：503 + 明确 code，
			// 让客户端与运维一眼区分「过载」与「凭证失效、需重新登录」。
			code = "token_rejected"
			msg = "all accounts' credentials were rejected by upstream (401); re-login required"
		case upstream.ErrWafBlock:
			if h.wafIP.active() {
				// IP 级拦截措辞（fail-fast 终止路径）：网关出口 IP 被 WAF 拦截、
				// 轮转已止损、窗口过后自动解除。客户端提前重试无意义（换号不换 IP）；
				// 有上游原文时原文优先（下方统一）。
				code = "waf_ip_blocked"
				msg = "waf ip-level block: upstream firewall is blocking the gateway IP, rotation stopped; retry after the block window expires"
			}
		case upstream.ErrGatewayDown:
			// 防御路径（正常已在轮转循环内 fail-fast）：503 + 可重试语义。
			code = "upstream_gateway_error"
			msg = "upstream gateway error (Cloudflare 5xx): origin unreachable, retry after a short wait"
			w.Header().Set("Retry-After", "30")
		case upstream.ErrUpstreamBusy:
			// 6020/6021 渠道级排队/容量满载（防御路径：正常已在轮转循环内
			// fail-fast 拦截）。6020 带 data.retry_after 时按上游给的时长回
			// 429 + Retry-After；6021 无该字段保持 503。上游原文（下方统一
			// 透传）含 requestId，客户端可直接对账。
			code = "upstream_busy"
			status = queueBusyStatus(w, ue.Msg)
			msg = "upstream capacity is full (queue.full); retry after a short wait"
		case upstream.ErrModelBusy:
			// 14003 模型后端间歇繁忙：503 + 可重试语义，并带 Retry-After。
			// 不能用 400 model_unavailable —— 那是「换模型」的信号，
			// 而 14003 等几秒就好，客户端应当重试同一模型。
			status = http.StatusServiceUnavailable
			code = "model_busy"
			msg = "model backend is temporarily busy; retry after a short wait"
		case upstream.ErrModelMissing, upstream.ErrModelBlocked:
			// 11102「该模型 id 上游不存在」：上游原文（下方统一透传）已经写清了原因，但
			// code 此前停在默认的 no_healthy_account —— 那是"服务端过载"的语义，
			// 客户端据此会不断重试（#81 里就是 503 → 客户端自动重试 5 次），而真正
			// 该做的是换个模型（11102）或有权限的号（11158）。用 400 + 明确的 code
			// 把不可重试的性质讲清楚。防御路径：两者正常都已在轮转循环内处置。
			code = "model_unavailable"
			status = http.StatusBadRequest
		case upstream.ErrToolMismatch:
			// 防御路径（正常已在轮转循环内 fail-fast 400）：本轮换号解决不了，
			// 不能回 503 —— 那是「服务端过载、稍后重试」的语义，客户端会无限重发。
			code = "tool_call_mismatch"
			status = http.StatusBadRequest
		case upstream.ErrModelParamInvalid:
			// 同上：参数被模型供应商拒绝是确定性请求错误，回 400 而不是 503。
			code = "model_param_invalid"
			status = http.StatusBadRequest
		}
		if s := strings.TrimSpace(ue.Msg); s != "" {
			// 上游原文优先：透传 code/msg/requestId，不拼接本地前缀。
			msg = s
			upstreamMsgPassed = true
		}
	}
	// 模型级阻塞覆盖上面的通用文案（放在最后 = 优先级最高）。
	//
	// 为什么能覆盖 code 而不丢信息：modelBlock.Reason 就是 BlockModelBackoff 存下的
	// 上游原因，已在 hint 里原样带出，所以覆盖 message 不会丢掉上游信息，反而补上
	// 了上游不会告诉客户端的两件事——「有几个号被挡」和「最早什么时候解封」。
	//
	// 用 400 而非 503：这是"你选的这个模型当前不可用"，不是"服务端暂时过载"。
	// 换号重试必然同样失败，客户端不该按可重试错误处理。
	// 14003 短时繁忙：不套用 model_unavailable（400 不可重试），改为 503 + Retry-After。
	modelBusyBlock := modelBlock.Blocked && strings.HasPrefix(modelBlock.Reason, modelBusyReason)
	if modelBusyBlock {
		status = http.StatusServiceUnavailable
		code = "model_busy"
		if !upstreamMsgPassed {
			msg = "model backend is temporarily busy; retry after a short wait"
		}
		hint = fmt.Sprintf("model_busy: %d account(s) parked on this model for up to %s",
			modelBlock.Count, modelBusyWaitMax)
		if !modelBlock.Until.IsZero() {
			secs := int(time.Until(modelBlock.Until).Seconds() + 0.999)
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			hint += "; earliest unblock at " + modelBlock.Until.Format(time.RFC3339)
		}
	}
	if modelBlock.Blocked && !modelBusyBlock {
		code = "model_unavailable"
		// 有上游原文时保留它（含 requestId，用户要拿去向上游反馈），只把"有几个号
		// 被挡、最早何时解封"这类本地调度信息放进 gateway_hint。
		if !upstreamMsgPassed {
			msg = "model is unavailable on every account (per-model cooldown), try another model"
		}
		hint = fmt.Sprintf("model_blocked: %d account(s) cooling down this model", modelBlock.Count)
		if !modelBlock.Until.IsZero() {
			hint += "; earliest unblock at " + modelBlock.Until.Format(time.RFC3339)
		}
		if s := strings.TrimSpace(modelBlock.Reason); s != "" {
			hint += "; upstream: " + s
		}
		status = http.StatusBadRequest
	}
	// 成因拆解（本地调度事实）：有号却选不到时，把各类计数直接塞进 gateway_hint ——
	// 用户不必登服务器翻日志就知道该等冷却、恢复暂停、提并发还是调积分保底。
	// 只挂在本地选号失败上：带上游原文的错误（token/内容/参数）与「号选不中」无关。
	// 全池在途占满：账号是好的，只是每个号都跑满了 pool.max_in_flight。
	// 此时回 503 no_healthy_account 等于告诉客户端「服务挂了」，下游会盲目重试并把
	// 槽位压得更满；改成 429 + Retry-After（标准「过载，稍后重试」语义）。
	// Retry-After 固定 5s：名额随请求收尾释放，无法预估空出时间；持续撞满说明并发上限偏小。
	if code == "no_healthy_account" && onlyInFlightFull(noPick) {
		status, code = http.StatusTooManyRequests, "pool_busy"
		msg = "all accounts are busy with in-flight requests; retry after a short wait"
		w.Header().Set("Retry-After", strconv.Itoa(poolBusyRetryAfterSec))
	}
	if (code == "no_healthy_account" || code == "pool_busy") && noPick.Total > 0 {
		if hint != "" {
			hint += "; "
		}
		hint += "no_pick{" + noPick.String() + "}"
	}
	if noPickFailed {
		h.logNoSelectable(realm, bareModel, status, code, noPick)
	}
	st.errMsg = terminalErrorText(lastErr, code)
	writeOpenAIErrorHint(w, status, code, msg, hint)
	st.status = status
	st.outcome = reqlog.OutcomeHTTPError
}

// terminalErrorText 把轮转耗尽的末端错误整理成请求记录的一行根因（截断 + 压单行）。
func terminalErrorText(err error, code string) string {
	if err == nil {
		return code
	}
	var ue *upstream.Error
	if errors.As(err, &ue) {
		if strings.TrimSpace(ue.Msg) == "" {
			return fmt.Sprintf("upstream %s (http %d, empty body)", ue.Kind, ue.Status)
		}
		return logfmt.TruncateOneLine(ue.Msg, 300)
	}
	return logfmt.TruncateOneLine(err.Error(), 300)
}

// tokensPerSecond 计算吐字速率（token/s），返回 (速率, 是否有意义)。
//
// 分母用「生成耗时」= 端到端耗时 - 首 token 等待（TTFB），不是端到端耗时。
//
// 为什么要减：不减的话，首 token 等待越长、报告速率被压得越低。同一模型换个
// 上游或网络，TTFB 从 0.3s 涨到 2s，速率能凭空掉一半——读起来像"模型变慢了"，
// 其实只是排队久了。issue #34 报的正是这个，维护者也确认「速率计算时并没有减去
// 首token到达时间」。
//
// ttfb<=0 表示没有观测：非流式回复天然没有「首个 data 帧」（日志里那一列记的是
// "-"）。此时不猜、不扣——凭空假定一个 TTFB 会把分母推向零、把速率抬成虚高，
// 比不扣更糟。只有真测到才扣。
//
// 同理，ttfb 不小于总耗时时（时钟粒度、或 TTFB 落在计时终点之后）退回端到端耗时，
// 避免零/负分母。token 数为负哨兵值（-1 = 观测缺失）时返回 false。
//
// 扣除后不足 minGenWindow 也退回端到端（issue #127）：ttfb 量的是「首个 SSE 帧
// 到达」，当上游把整个响应攒到最后一次性下发（假流式/中间层攒批刷新——首帧与
// 末帧几乎同时到）时，total−ttfb 只剩几毫秒，拿它当分母会把几百 token 除成
// 上万 tok/s 的幻数。这种形态下「生成时长」根本不可测，诚实的分母只有端到端。
//
// 用量账本（handler）与控制台流水行（logging.go）都走这一个函数：两处各算一遍时
// 口径漂移过一次（流水行漏扣 TTFB、与面板数字对不上），共用是防再次分叉的唯一办法。
func tokensPerSecond(completionTokens int64, total, ttfb time.Duration) (float64, bool) {
	if completionTokens < 0 || total <= 0 {
		return 0, false
	}
	gen := total
	if ttfb > 0 {
		if g := total - ttfb; g >= minGenWindow {
			gen = g
		}
	}
	return float64(completionTokens) / gen.Seconds(), true
}

// minGenWindow 可信生成窗口的下限：扣除 TTFB 后剩余窗口不足该值即视为「生成
// 时长不可测」，退回端到端耗时（见 tokensPerSecond 注释，issue #127）。
// 真流式下首帧到末帧通常铺满剩余窗口，200ms 远低于正常生成时长，不影响真实
// 快速输出（如缓存命中后的爆发）被如实报告。
const minGenWindow = 200 * time.Millisecond

// promptTooLongMessage 11115 透传 message：上游 body 原文（含真实 token 数/
// 上限值/requestId，客户端自行排查）；空 body 兜底为可读分类短文案（不编造原文）。
func promptTooLongMessage(body string) string {
	if strings.TrimSpace(body) == "" {
		return "prompt is too long"
	}
	return body
}

// usageCreditTotal 从聚合响应取 usage.credit 与 total_tokens（成本台账非流式入口）。
// 任一字段缺失/非法 → ok=false（不记录）。
func usageCreditTotal(resp map[string]any) (credit float64, total int, ok bool) {
	usage, _ := resp["usage"].(map[string]any)
	if usage == nil {
		return 0, 0, false
	}
	c, _ := usage["credit"].(float64)
	t, _ := usage["total_tokens"].(float64)
	if t <= 0 {
		return 0, 0, false
	}
	return c, int(t), true
}

// egressKey 这次传输层失败该记到哪个出口上。
//
// 键 = "direct:" + 域：cn 与 global 是不同的上游域名与网络环境，共用一条阶梯会让一个
// 域的抖动压住另一个域刚恢复的那几秒。本库没有代理池，出口身份只能到域这一级；将来
// 若接入代理，应把节点 ID 拼进键（而不是在账号上猜）。
func egressKey(a *auth.Auth) string {
	realm := "cn"
	if a != nil && a.Realm() != "" {
		realm = a.Realm()
	}
	return "direct:" + realm
}

// rotateBackoff 轮转间指数退避 + 抖动（WAF 403 修复 P0-2）：第 i 次轮转失败
// （continue 换号前）等待 backoffAfter(i)（500ms·2^i 封顶 8s，±25% 抖动），
// ctx 取消（客户端断连/优雅停机）返回 false——调用方立即终止轮转（客户端已走，
// 换号重试无意义）。退避是「换号前歇一下」让上游频控窗口滑过；正常单号请求
// （首次成功）不经过本函数，零开销。
func rotateBackoff(i int, ctx context.Context) bool {
	d := backoffAfter(i)
	if d <= 0 {
		return ctx.Err() == nil
	}
	if !sleepCtx(ctx, d) {
		log.Printf("WARN: [server] rotate backoff aborted: ctx cancelled")
		return false
	}
	return true
}

// errUpstreamTimeout 上游超时的哨兵：末端出口据此给出与「没号可用」可区分的文案。
var errUpstreamTimeout = errors.New("upstream timeout")

// errClientDeadline 客户端自己的 deadline 已不足以再发一跳上游请求。
//
// 与 errUpstreamTimeout 的区别：那是「上游慢」，这是「调用方给的时间本来就快用完
// 了」。两者都终止轮转，但末端状态码不同（503 vs 504），运维据此判断是该扩容上游
// 还是该让客户端调大 timeout。
var errClientDeadline = errors.New("client deadline nearly exhausted")

// 剩余预算收敛（P0）。客户端 deadline 是整条请求（含所有换号重试）的预算，
// 但每一跳的上游调用此前只受 ResponseHeaderTimeout（默认 120s）约束——
// 2026-11-07 实案：60s 预算的请求第一跳撞 11134（瞬时），第二跳带着 120s 的
// header 超时硬等，27s 后被客户端自己的 deadline 取消，用户拿到的是什么都没有
// 的 499，而不是「上游 provider 不可用」。
//
// 规则：
//   - 没有 deadline（本地 curl / 服务端调用）→ 不设上限，行为完全不变；
//   - remaining 已不足 minAttemptBudget → 不再发新请求，末端 504；
//   - 否则预算 = remaining - attemptDeadlineMargin，留出把 5xx/超时写回客户端的
//     时间。预算大于 ResponseHeaderTimeout 时后者先触发，语义与旧行为一致——
//     这个 ctx 只会「更早」结束，永不放宽既有超时。
const (
	attemptDeadlineMargin = 1500 * time.Millisecond
	minAttemptBudget      = 2 * time.Second
	// slowUploadWarn 读请求体的耗时告警阈值：5s 以上的上传在流水行里会表现为
	// 「TTFB 很长」，归因时必须能把客户端侧成本摘出去。
	slowUploadWarn = 5 * time.Second
)

// attemptBudgetFor 计算本跳可用的 ctx 预算。返回 0 表示不设上限（调用方无 deadline）。
// ok=false 表示剩余预算已不足以再发一次上游请求。
func attemptBudgetFor(ctx context.Context) (time.Duration, bool) {
	dl, has := ctx.Deadline()
	if !has {
		return 0, true
	}
	remaining := time.Until(dl)
	if remaining < minAttemptBudget {
		return 0, false
	}
	budget := remaining - attemptDeadlineMargin
	if budget < time.Second {
		return 0, false
	}
	return budget, true
}

// isUpstreamTimeout 判断这一跳的失败是否属于「上游超时 / 停滞」。超时不是账号的
// 问题，换号注定白换（同一份请求撞同一个慢上游），必须止损：不轮转、不罚号。
// 三态判定见传输层错误分支的注释。
func isUpstreamTimeout(err error, clientGone bool) bool {
	if err == nil {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	return !clientGone && errors.Is(err, context.Canceled)
}

// applyErrorPolicy 按错误分类对账号施加冷却/禁用/熔断策略（最终版状态机）。
// kind 是唯一权威分类（来自 upstream.Classify / ChatStreamContext 的 *Error 信封），
// 此处不再按原始 status 二次判断。仅在 chatCompletions 轮转循环内调用：内容拦截
// 会立即 400 返回，其余种类 continue 换号（continue 前由 rotateBackoff 退避）。
//
// 十条路径，各司其职：
//   - ErrHardCredit → CooldownUntilTomorrow4AM：即时硬冷却到次日 04:00（等签到恢复）。
//   - ErrSoftRate → 优先对齐上游重置墙钟（带「将在 … 重置」时 6004 走模型级豁免、
//     非 6004 走账号级，均不指数堆加）；无重置时间才走有界退避。冷却时长优先采信
//     Retry-After 头（uerr.RetryAfter，body 文案墙钟之外的头形态来源）。
//   - ErrWafBlock → 账号级软冷却：**不 Disable**——WAF 403 是 IP/指纹维频控信号，
//     罚过即走、到期自愈。时长优先 Retry-After 头；缺失按 wafCooldownBase(60s)
//     起 · softStreak 指数、封顶 soft_rate_max 的既有 CooldownSoftRate 有界退避。
//     基数经 jitterDur 抖动（防多账号同相位冷却到期再聚团）。
//   - ErrNotFound → Cooldown(CoolSoft, notFoundCooldown 固定 60s)：短冷却防雪崩。
//   - ErrSessionDead → Disable：session 死亡，永久禁用（需人工重登）。
//   - ErrContentBlocked → 不罚账号；passthrough 首遇触发降级重试，最终仍拦则回 400。
//   - ErrBadParams → 不罚账号，且与 ErrPromptTooLong/ErrImageInvalid 同待遇：
//     调用方在轮转循环内即刻 400 透传原文终止（换号必然同样失败）。
//   - ErrPromptTooLong → 11115：请求的问题不是账号的问题。零动作（不冷却/不熔断/
//     不 NoteError、不喂连败），chatCompletions 已直接透传原文返回不轮转。
//   - ErrImageInvalid → 图片格式/数据无效：请求的问题不是账号的问题（同一 body
//     换任何号都会得到相同的解析错误）。零动作（不冷却/不熔断/不 NoteError、
//     不喂连败），chatCompletions 已直接透传原文返回不轮转。
//   - ErrModelMissing → 零动作：11102「该模型 id 上游不存在」是模型级（换遍全池同一句），
//     循环内即刻 400 终止，且不写负缓存。
//   - ErrModelBlocked → BlockModelBackoff：(账号, 模型) 11158 负缓存避让（换到有权限的号仍可成功）。
//   - ErrServer → NoteError：喂单一连续失败计数器 fails + 累计错误 errTotal，
//     达到 breakerThreshold 触发熔断（指数退避）。
//   - 其他（default：ErrClient/ErrNone）→ 只换号不罚（防雪崩），不喂熔断；ErrClient
//     额外喂连败计数（NoteFailures，issue #114）：未知 4xx 连败 N 次临时出池。
//
// body 仅在 ErrSoftRate/ErrAccountFault 分支用于解析重置时间/分野；model 为请求
// 携带的模型名。uerr 是 ChatStreamContext 返回的分类信封（可携带 RetryAfter）；
// 零值/防御路径下为 nil，冷却时长回落既有计算。
// refreshFailureIsVerdict 判定 refresh 失败是否为「上游应用层明确判词」。
//
// 网关 401 有两种成因，响应体可能完全一样（APISIX/openresty 的 HTML 页，无业务
// 信封），单看 401 分不出来：
//
//	a) token 真失效 → refresh 被应用层拒绝（4xx 判词）→ 该计 session dead；
//	b) 网关瞬时拦截（风控/边缘抖动）→ refresh 端点自己也被拦（HTML 401/403、
//	   5xx、429、传输错误）→ 没有判词，不能据此杀号。
//
// 只有 (a) 返回 true。判据与 Classify 的分类口径一致：非 *upstream.Error（传输层
// 错误）、5xx、429、ErrTokenRejected/ErrWafBlock（无信封拦截页）都算「无判词」；
// 其余 4xx（12153 session dead、invalid_grant、11140 等）才是明确拒绝。
//
// 为什么要这层区分：refresh 端点同样挂在 /v2/* 上，边缘瞬时拦截时它也回 HTML 页。
// 把「拦截」当「判词」计入，就等于换个地方复发同一个误杀（3 次即禁用健康号）。
func refreshFailureIsVerdict(err error) bool {
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		return false
	}
	if ue.Status >= 500 || ue.Status == http.StatusTooManyRequests {
		return false
	}
	if ue.Kind == upstream.ErrTokenRejected || ue.Kind == upstream.ErrWafBlock || ue.Kind == upstream.ErrSessionUncertain {
		return false
	}
	return ue.Status >= 400 && ue.Status < 500
}

func (h *Handler) applyErrorPolicy(uid string, kind upstream.ErrKind, body, model string, uerr *upstream.Error) {
	h.applyErrorPolicyFor(nil, uid, kind, body, model, uerr)
}

// applyErrorPolicyFor 同 applyErrorPolicy，但携带本次选中的凭证对象 acct：
// 账号级惩罚（12153 计数/禁用/标记失效）按当前凭证指针校验，防止重新登录换上新凭证后
// 旧在途请求的失败误杀新会话。acct 为 nil 时保持按 uid 的旧行为。
func (h *Handler) applyErrorPolicyFor(acct *auth.Auth, uid string, kind upstream.ErrKind, body, model string, uerr *upstream.Error) {
	switch kind {
	case upstream.ErrModelBusy:
		// 14003 模型后端间歇繁忙：只停(账号×模型) 10s，**不碰账号级 until**。
		// 账号整体仍健康，其它模型照常可选；换号也继续（不同号可能落到不同分片）。
		h.cfg.Pool.CooldownModelBusy(uid, model, modelBusyCooldown, modelBusyReason)
	case upstream.ErrHardCredit:
		// 402 + 余额关键词即积分耗尽：同步冷却到次日 04:00（签到任务 09/21 点恢复），
		// 不需要异步核查（冗余）。立即换号。
		h.cfg.Pool.CooldownUntilTomorrow4AM(uid, "余额不足")
	case upstream.ErrSoftRate:
		// 聊天限流一律按「账号 × 模型」隔离：6004/6000 是明说的用量配额，普通 429
		// 同样是「这个模型被限流」——实测同号换模型立刻可用。按账号冷却会把一次模型
		// 抖动放大成整号停摆（其它模型全被连坐），正是「全池被推到 2h 封顶」的同源问题。
		// 无模型上下文（搜索端点 / 后台任务）由池自动回落账号级软冷却。
		//
		// 冷却时长优先级：body 重置墙钟 > Retry-After 头 > base（不做指数堆加）。
		modelRateLimited := upstream.IsModelRateLimit(body)
		// 模型级冷却的 reason 存可读文案：6004/6000 直接存上游原文（含重置时刻），
		// 普通 429 加统一前缀，面板与全池判定（modelBlockAllSoftRate）靠它区分。
		modelReason := "429 model rate limit"
		if s := strings.TrimSpace(body); s != "" {
			if modelRateLimited {
				modelReason = s
			} else {
				modelReason = "429 model rate limit: " + s
			}
		}
		if resetAt, ok := upstream.ParseRateReset(body); ok {
			h.cfg.Pool.CooldownSoftForModel(uid, h.softCooldown(), resetAt, model, modelReason)
			return
		}
		// body 无重置文案但带 Retry-After 头 → 冷却到该时刻。
		if uerr != nil && uerr.RetryAfter > 0 {
			h.cfg.Pool.CooldownSoftForModel(uid, h.softCooldown(), time.Now().Add(uerr.RetryAfter), model, modelReason)
			return
		}
		// 无重置时间 → 模型级停车 base 时长（基数取 h.softCooldown()，热改立即生效）。
		h.cfg.Pool.CooldownSoftForModel(uid, h.softCooldown(), time.Time{}, model, modelReason)
	case upstream.ErrWafBlock:
		// WAF 403（无业务信封拦截形态）。软冷却复用 CooldownSoftRate 家族：基数
		// wafCooldownBase（60s，抖动后落 [45s,75s]）、softStreak 指数升级、封顶
		// soft_rate_max、冷却中兜底探测不翻倍——全部继承既有语义。
		// Retry-After 头优先（WAF 拦截页可能带该头）。不 Disable。
		if uerr != nil && uerr.RetryAfter > 0 {
			h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Now().Add(uerr.RetryAfter), "waf 403 block (retry-after)")
			return
		}
		h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Time{}, "waf 403 block")
	case upstream.ErrTokenRejected:
		// 网关层 401（无业务信封）：调用方必须已按 refreshFailureIsVerdict 求证过
		// （chat 循环 / search 预刷新路径），能到这里即「refresh 给出明确判词」或
		// 「账号无 RT（静态 Key）」。与 12153 同用连续计数软着陆：单次可能是网关
		// 抖动，连续 3 次才禁用，避免一次 401 就永久杀号。
		hit := false
		if acct != nil {
			hit = h.cfg.Pool.NoteSessionDeadAuth(acct)
		} else {
			hit = h.cfg.Pool.NoteSessionDead(uid)
		}
		if hit {
			log.Printf("WARN: [server] 账号 %s 连续 %d 次 token 失效（401 网关拒绝）→ 禁用（需重新登录）",
				logfmt.Label(uid, ""), pool.SessionDeadThreshold())
		}
	case upstream.ErrSessionDead:
		wasDisabled := false
		if st, ok := h.cfg.Pool.Status(uid); ok {
			wasDisabled = st.Disabled
		}
		realm := ""
		if acct != nil {
			realm = acct.Realm()
			h.cfg.Pool.DisableAuth(acct, "12153 session dead")
		} else {
			h.cfg.Pool.Disable(uid, "12153 session dead")
		}
		h.sessionDead.note(realm, uid, wasDisabled)
	case upstream.ErrSessionUncertain:
		// 12153 但文案未给出 invalid_grant/revoked：不确定失败，不罚号、不计 session dead；
		// Client 侧已按 1→2→4…退避，连续 6 次才升级为 ErrSessionDead。
		log.Printf("INFO: [server] 账号 %s refresh 12153 不确定失败（未给出 invalid_grant/revoked）→ 不罚号，退避后重试: %s",
			logfmt.Label(uid, ""), logfmt.Truncate(body, 200))
	case upstream.ErrNotFound:
		// 404 短冷却（软冷却），防雪崩。固定 notFoundCooldown，不随 soft_rate 退避：
		// 偶发路径缺失不是限流信号，不该按限流惩罚升级。
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, notFoundCooldown, "upstream 404")
	case upstream.ErrAccountFault:
		// 账号级授权/配额故障按业务码分野（口径与 Classify 的 accountFaultMarkers 一致）：
		//   - 11140 + "request illegal" → 账号被上游限制（异常行为/风控），重登无效、
		//     只能在 WorkBuddy 官方渠道提交反馈申诉。连续 accountRestrictedThreshold
		//     次才硬禁用：单次可能是上游瞬时风控误判，先累计不杀号（与 12153 的
		//     连续 N 次语义一致），达阈后置 Disabled 并写明申诉路径。
		//   - 14017（trial not activated）→ register 未完成，补完 register 后可能自愈，
		//     **保持软冷却**（禁用会让用户补完 register 后仍无法用）。
		// 11-128（通道校验失败）已在 Classify 分流为 ErrChannelRefused，走不到这里。
		if upstream.IsAccountRestricted(body) {
			// 连坐判定：同一 realm 短窗内多个不同账号被限制 → 暂停该域派发。
			// 阈值随本域可用号数缩放，避免小池子过早停派、大池子过晚止损。
			realm, healthy := "", 0
			if a := h.cfg.Pool.AuthByUID(uid); a != nil {
				realm = a.Realm()
				_, healthy, _, _, _ = h.cfg.Pool.CountsDetailedForRealm(realm)
			}
			if pause := h.restrict.note(realm, uid, healthy, time.Now()); pause > 0 {
				log.Printf("WARN: [server] upstream restriction wave realm=%q: dispatch paused %s (threshold %d, %d healthy)",
					realm, pause, restrictionThreshold(healthy), healthy)
			}
			if h.cfg.Pool.NoteAccountRestricted(uid) {
				log.Printf("WARN: [server] 账号 %s 连续 %d 次 11140 账号限制 → 禁用（需在 WorkBuddy 提交反馈申诉）",
					logfmt.Label(uid, ""), pool.AccountRestrictedThreshold())
			}
			return
		}
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, h.softCooldown(), "account fault (14017)")
	case upstream.ErrChannelRefused:
		// 11-128 通道校验失败是**请求级**错误（上游认为请求不是官方客户端发出），
		// 账号本身健康：不冷却、不熔断、不累计错误计数，也不轮转（见 chat 循环的
		// ErrChannelRefused 分支：直接透传上游原文回 400）。与 ErrContentBlocked
		// 同待遇，由调用方决定是否终止轮转。
	case upstream.ErrGatewayDown:
		// CF 回源失败是渠道级故障：所有账号共用同一入口，换号改变不了回源。
		// 零动作（不冷却/不熔断/不 NoteError），chat 循环已 fail-fast 终止轮转。
	case upstream.ErrServer:
		// 5xx 上游故障：Classify 已把 ≥500 判为 ErrServer，在此喂熔断计数（不再手写 status>=500）。
		// 例外：无业务码的裸 HTTP 500（Bare500）不罚号，只换号。
		if uerr != nil && uerr.Bare500 {
			log.Printf("WARN: [server] acct=%s: 裸 HTTP 500 无业务码，不罚号（换号继续）", logfmt.Label(uid, ""))
			return
		}
		h.cfg.Pool.NoteError(uid)
	case upstream.ErrContentBlocked:
		// 内容策略拦截（误报）：内容问题非账号问题，不罚账号（无冷却/熔断/NoteError）。
		// passthrough 模式由 chatCompletions 内降级重试处理；custom 模式本不会到此分支。
	case upstream.ErrPromptTooLong:
		// 11115「prompt is too long」：请求的问题不是账号的问题（同一 body 换任何
		// 号都超限）。零动作（不冷却/不熔断/不 NoteError，同 ErrContentBlocked 待遇），
		// chatCompletions 已直接透传原文返回不轮转——该分支只为文档完备。
	case upstream.ErrImageInvalid:
		// 图片格式/数据无效：请求的问题不是账号的问题（同一 body 换任何号都会
		// 得到相同解析错误）。零动作，chatCompletions 已 fail-fast 透传。
	case upstream.ErrEmptyContent:
		// 11151 空 text 段：请求内容的问题（历史里某个 text 段是空串/缺失），同一 body
		// 换任何账号都是同样的拒绝。零动作（不冷却/不熔断/不 NoteError/不喂连败）；
		// 出站前 empty_text_part.go 已补位，走到这里说明补位没覆盖该形态，
		// chatCompletions 已 fail-fast 400 透传原文、终止轮转。
	case upstream.ErrToolMismatch:
		// 11148 tool_calls 与 tool 结果不匹配：请求历史的问题，同一 body 换任何账号
		// 都是同样的 400（上游明示重试无效）。零动作；chatCompletions 已 fail-fast
		// 400 透传原文、终止轮转。这类错误此前落 ErrClient，会被当账号故障喂连败。
	case upstream.ErrModelParamInvalid:
		// 11133 模型供应商拒绝参数：请求的问题（缺/空 messages、模型不支持该能力、
		// 参数形态不符）。零动作；chatCompletions 已 fail-fast 400 透传原文。
		// 能力判定（是否该换模型）由 hint 层按模型目录给出，不在此罚号。
	case upstream.ErrBadParams:
		// 请求体解析失败（400 + Unmarshal chat params failed / 11101）：发给上游的 body
		// 有问题（网关侧不再截断，均为客户端畸形 JSON）。换了账号照样 400，
		// 不罚账号（无冷却/熔断/NoteError，同 ErrContentBlocked 待遇）；chatCompletions
		// 已 fail-fast 400 透传原文、终止轮转——「换号可能有不同模型权限」属 11102
		// （ErrModelBlocked）的分类域，与本类无关。
	case upstream.ErrUpstreamBusy:
		// 6021「queue.full.title」渠道级容量满载：账号余额健康、未限流、session 未死，
		// 换号也撞同一堵墙。零动作（不冷却/不熔断/不 NoteError/不喂连败，同
		// ErrContentBlocked 待遇）；chatCompletions 已 fail-fast 503 透传原文、
		// 终止轮转——该分支只为文档完备。
	case upstream.ErrModelMissing:
		// 11102「该模型 id 在上游不存在」：模型级而非账号级——换遍全池是同一句。零动作
		// （不冷却/不熔断/不 NoteError/不喂连败），也**不写 (账号,模型) 负缓存**：一次
		// 客户端写错的 id 不该把该模型从全池里锁掉。轮转终止与 400 透传原文由
		// chatCompletions 的请求级分支负责。
	case upstream.ErrModelBlocked:
		// 11158「该账号类型无此模型权限」（11102 走上面的请求级分支，不在此）：
		// (账号, 模型) 负缓存避让。复用 modelCooldowns 机制（与 6004 同域），
		// 选号侧 healthyForModel 对该账号自动避开该模型。
		// 立即换号（本轮 continue），该账号该模型冷却，下次选号避开——换到有权限的
		// 账号真能成功，故这里保留轮转。
		h.cfg.Pool.BlockModelBackoff(uid, model, upstream.ModelBlockReasonFor(body))
	default:
		// 其余（ErrClient/ErrNone）：只换号不罚（防雪崩），不喂熔断。
		// ErrClient（未知 4xx）喂连败计数（issue #114）：连续 N 次该形态失败 →
		// 账号临时出池（NoteFailures 达阈降权），单次/偶发不罚（不误伤）。ErrNone
		// 到这里属防御路径（status>=400 但分类成功），语义不明不喂。
		if kind == upstream.ErrClient {
			h.cfg.Pool.NoteFailures(uid)
		}
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// usageRequested 报告客户端是否期望末帧 usage：网关在 body 没带 stream_options
// 时会自动补 {include_usage:true}（payload.go），所以只有显式 false 才算不要。
func usageRequested(body []byte) bool {
	var v struct {
		StreamOptions *struct {
			IncludeUsage *bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	if json.Unmarshal(body, &v) != nil || v.StreamOptions == nil || v.StreamOptions.IncludeUsage == nil {
		return true
	}
	return *v.StreamOptions.IncludeUsage
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeOpenAIError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "api_error",
			"code":    code,
		},
	})
}

// wafCooldownBase WAF 403 软冷却基数（建议 60s 起；抖动 ±25% 后落 [45s,75s]，
// 实际进入 CooldownSoftRate 后再按 softStreak 指数、封顶 soft_rate_max）。
// 与 SoftCooldown 分流的原因：WAF 403 是 IP/指纹维频控，信号比 429「账号级限流」轻
// （账号本身健康），但比 404 重（带粘性会连环）；60s 级的快速避让已足够让频控窗口
// 滑过。抖动复用 backoff.go jitterDur（单一来源）。
const wafCooldownBase = 60 * time.Second

// writeOpenAIErrorHint 同 writeOpenAIError，另在 error 对象上附加
// error.gateway_hint（hint 为空串时不带字段——未覆盖形态不编造）。
// message 仍是上游原文透传（hint 只做并列补充，绝不替换/包装 message）。
// queueBusyStatus 渠道级排队（6020/6021）的对外状态码。
//
// 6020 的 body 会带 data.retry_after（实测 40s）——那是「整条通道多久后重试」的
// 口径，队列按 client_user_type 全局共享，换号与立刻重试都只是把同一份请求多发
// 几次。此时回 429 + Retry-After，让客户端按上游给的时长睡；6021（队列满、无该
// 字段）保持 503，属于间歇空窗、客户端短退避有机会穿透。
func queueBusyStatus(w http.ResponseWriter, body string) int {
	d, ok := upstream.QueueRetryAfter([]byte(body))
	if !ok {
		return http.StatusServiceUnavailable
	}
	secs := int((d + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	return http.StatusTooManyRequests
}

func writeOpenAIErrorHint(w http.ResponseWriter, status int, code, msg, hint string) {
	if hint == "" {
		writeOpenAIError(w, status, code, msg)
		return
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message":      msg,
			"type":         "api_error",
			"code":         code,
			"gateway_hint": hint,
		},
	})
}

// hasImagePart 报告聊天请求体是否携带多模态 image_url part（OpenAI 兼容形态
// messages[].content[] {type:"image_url"}）。畸形/其他形态一律 false（hint 侧
// 宁缺勿滥：判不出带图就不给「模型不支持图片」指向）。
func hasImagePart(body []byte) bool {
	var peek struct {
		Messages []struct {
			// content 既可能是 part 数组，也可能是纯字符串或 null（system 文本、
			// tool 消息）。按 []struct 直接解析会让**整个** Unmarshal 失败，
			// 从而漏掉另一条消息里的图片——先按 RawMessage 收下，逐条容错。
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &peek) != nil {
		return false
	}
	for _, m := range peek.Messages {
		var parts []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(m.Content, &parts) != nil {
			continue // 字符串 / null / 畸形形态：本条没有 image part
		}
		for _, p := range parts {
			if p.Type == "image_url" {
				return true
			}
		}
	}
	return false
}

// poolBusyRetryAfterSec 全池在途占满时的 Retry-After（秒）。固定值：名额随请求收尾
// 释放、无法预估；5s 与 upstream_busy 的缺省口径一致，够一次对话收尾。
const poolBusyRetryAfterSec = 5

// onlyInFlightFull 本域账号只是「在途名额占满」，没有别的拦路成因。
// tried 不计入：本轮试过的号同样是「正在忙」，不该把结论拉回 no_healthy_account。
func onlyInFlightFull(n pool.NoPick) bool {
	return n.InFlightFull > 0 && n.Healthy == 0 && n.Cooling == 0 &&
		n.Paused == 0 && n.Disabled == 0 && n.Floor == 0
}

// noHealthyHint 选号失败（no_healthy_account）的 gateway_hint。
//
// 裸模型名默认落 cn 域（resolveModel）：池里若只有另一域的号，选号必然失败，而固定
// 文案指向的 /status 永远是健康的——客户端据此只会一直重试，看不到真正该改的是模型名。
// 这里在「请求确实是裸名」且「另一域有该模型的健康号」时，改写成可操作的带前缀写法；
// 其余情况一律退回固定文案（不编造能力事实）。
//
// 显式带前缀的请求不做改写：前缀不是它失败的原因，建议换域反而误导。
func (h *Handler) noHealthyHint(requestedModel, realm, bareModel string) string {
	if requestedModel != bareModel {
		return upstream.NoHealthyAccountHint()
	}
	other := "global"
	if realm == "global" {
		other = "cn"
	}
	if len(h.cfg.Pool.AvailableUIDsForModelRealm(bareModel, other)) > 0 {
		return upstream.NoHealthyAccountHintForModel(bareModel, other)
	}
	return upstream.NoHealthyAccountHint()
}

// hintContext 组装 chatCompletions 的 gateway_hint 判定上下文：请求裸模型名 +
// 是否带图 + 模型目录 supports_images 声明（目录未收录 → ModelInCatalog=false，
// 不做「不支持」判定，防查不到误判）。仅错误路径调用（成功请求零开销）。
//
// 目录查询只读既有缓存快照（cachedModelsSnapshot），**不触发上游拉取**：错误路径
// 加一次 FetchModels 网络调用既拖慢错误响应、又污染上游调用语义（错误风暴时放大
// 请求量——与 WAF IP fail-fast 的「不放大请求量」哲学相悖）。缓存冷（最近 10min 未
// 拉过）→ ModelInCatalog=false，11133 退中性 hint（宁缺勿滥，不编造能力事实）。
func (h *Handler) hintContext(bareModel string, hasImage bool) upstream.HintContext {
	ctx := upstream.HintContext{Model: bareModel, HasImage: hasImage}
	if bareModel == "" {
		return ctx
	}
	for _, mi := range cachedModelsSnapshot() {
		if mi.ID == bareModel {
			ctx.ModelInCatalog = true
			ctx.ModelSupportsImages = mi.SupportsImages
			return ctx
		}
	}
	return ctx
}

// hintOf 末端错误透传的统一 hint 入口：kind + 上游原文 + 请求上下文 →
// gateway_hint 文案（upstream.GatewayHint 单一事实来源）。uerr 为 nil 时回落
// body 原文判定（防御路径）。transport 层错误（lastErr 非 *upstream.Error 且
// 上游没回 body）→ 无 hint（不编造）。
func (h *Handler) hintOf(kind upstream.ErrKind, body, bareModel string, hasImage bool, uerr *upstream.Error) string {
	msg := body
	if uerr != nil && uerr.Msg != "" {
		msg = uerr.Msg
	}
	return upstream.GatewayHint(kind, msg, h.hintContext(bareModel, hasImage))
}
