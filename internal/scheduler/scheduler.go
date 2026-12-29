// Package scheduler 定时任务：签到 / 活跃上报 / 猫猫旅行 / token keepalive 四类独立排程。
// 签到成功后重新查余额，余额 > 0 的冷却账号自动解冻。
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/cst"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// Config 调度器依赖。
//
// 任务开关用「禁用」命名而非「启用」：零值 Config 即四类任务都启用（hours 回落默认），
// 与引入开关前的行为逐字一致（老调用方/老测试无需改动）。
type Config struct {
	Pool           *pool.Pool
	Upstream       *upstream.Client
	CheckinHours   []int // 默认 [9, 21]
	TravelHours    []int // 默认 [9,21]：一趟派出 + 一趟领奖闭环
	ActivityHours  []int // 默认 [10]
	KeepaliveHours []int // 默认 [22]
	BlackcatHours  []int // 默认 [23]：夜猫子（23:00–08:00 计数窗口）
	GrowthHours    []int // 默认 [1]：成长任务队列（Sequential 族每日零点解锁一环，
	// 01:00 自动扫描+执行；避开零点整防解锁竞态）

	// AccountSpreadMinutes / AccountSpreadMinGapSeconds 账号级随机摊开
	// （issue #45）：窗口 > 0 时，每个账号在「时点 + [0, 窗口)」内的确定性
	// 偏移处执行，可选最小间隔；0 = 关闭，保持整点按顺序执行。
	// 手动入口（面板「全部签到」等）始终立即执行，不受此配置影响。
	AccountSpreadMinutes       int
	AccountSpreadMinGapSeconds int

	// TaskSlotJitter / TaskKindStagger / TaskAccountDelay / TaskAccountJitter：
	//   - TaskSlotJitter：整点/周期任务启动随机延迟上限（[0, d)，0 = 准点）；
	//   - TaskKindStagger：同一槽位多类任务按顺序错开的基础间隔（0 = 同时派发）；
	//   - TaskAccountDelay + TaskAccountJitter：同一任务内账号之间「固定间隔 + 随机附加」
	//     （jitter 在 [0, jitter) 里随机，0 = 不附加），打散多账号同秒请求的时间指纹。
	TaskSlotJitter    time.Duration
	TaskKindStagger   time.Duration
	TaskAccountDelay  time.Duration
	TaskAccountJitter time.Duration
	// KeepaliveAccountDelay 保活专用账号间大间隔（0 = 沿用 TaskAccountDelay）；
	// >0 时保活按该基础间隔 + TaskAccountJitter 错开，且脱离整点槽位异步执行。
	KeepaliveAccountDelay time.Duration

	// KeepaliveRefreshWindow 周期保活的临期窗口：排程到点的 token 保活只刷新
	// NeedsRefresh(window) 为真的账号（剩余有效期 <= window，或已过期/无 expiry），
	// 避免每天对全部账号轮换 refresh token（上游对 RT 有反放，轮换面越大越危险）。
	// 面板手动「全部保活」（RunKeepaliveNow）不受本窗口影响，始终全量刷新。
	// 0 = 未配置（New 回落默认 7 天）。
	KeepaliveRefreshWindow time.Duration
	// KeepaliveAged 按 token 年龄续期的阈值（0=关闭）。
	KeepaliveAged time.Duration

	// ExpiringSoonWindow 快过期积分窗口：签到/余额刷新查余额时，把到期时间
	// <= now+window 的套餐余额标记为"快过期"（pool 据此做最早到期优先，见
	// entry.creditsEarliestExpiry）。<=0 时不做路由门槛；展示仍使用完整逐包数据。
	ExpiringSoonWindow time.Duration

	// CheckinDisabled 显式关闭签到排程（对应 config 的 schedule.checkin_enabled=false）。
	// 禁用后不再有任何签到时点。旅行不再搭签到便车（已剥离为独立排程）。
	CheckinDisabled bool
	// TravelDisabled 显式关闭猫猫旅行排程（schedule.travel_enabled=false）。
	TravelDisabled bool
	// ActivityDisabled 显式关闭活跃上报排程（schedule.activity_enabled=false）。
	ActivityDisabled bool
	// KeepaliveDisabled 显式关闭 token 保活排程（schedule.keepalive_enabled=false）。
	KeepaliveDisabled bool
	// BlackcatDisabled 显式关闭夜猫子排程（schedule.blackcat_enabled=false）。
	BlackcatDisabled bool
	// GrowthDisabled 显式关闭成长任务自动排程（schedule.growth_enabled=false）。
	GrowthDisabled bool

	// IncludeDisabledInTasks 让「保号类」四任务（签到 / 活跃上报 / token 保活 / 余额刷新）
	// 对已禁用（disabled）的账号也执行（schedule.include_disabled_in_tasks）。
	// 缺省 false = 保持「禁用的跳过」既有语义；打开后禁用号照常签到保号，但**仍不参与
	// 选号**——pool.pick 侧的 disabled 过滤与本开关无关。
	IncludeDisabledInTasks bool

	// GrowthHook 成长任务队列执行回调（panel.RunGrowthQueueOnce：扫描全部账号
	// 待办并执行，与面板「执行全部待办」按钮同管线）。调度器只管时点不管实现——
	// panel 在 scheduler 之后构造，用 SetGrowthHook 事后挂载；nil 时到点跳过。
	GrowthHook func()

	// TaskSweepHook 任务补领清扫回调（panel.RunTaskSweepOnce：把「已达标未领」
	// 的任务奖励领掉，不跑任何行为链路）。与 GrowthHook 同款延迟挂载；nil 时
	// ticker 到点跳过。见 issue #174：成长队列与「一键完成」都不负责这条补领链路。
	TaskSweepHook func()
}

// Scheduler 调度器。
type Scheduler struct {
	cfg Config

	// mu/adoptTried 领养当日失败记录：uid → 自然日（CST）。门槛未达的账号当日不再重试，
	// 避免同日多趟对上游重试轰炸；进程重启即清零（无需持久化）。
	mu         sync.Mutex
	adoptTried map[string]string

	// schedMu 保护排程参数（时点/开关）；Reconfigure 可在运行期热改（面板保存配置时调用）。
	// rearmSchedule/rearmBalance/rearmSweep 是「排程已变，立即重算」通知：Run 与
	// 各周期循环各自消费，分别用独立 channel（同 channel 被多个 select 消费会丢信号）。
	schedMu       sync.Mutex
	rearmSchedule chan struct{}
	rearmBalance  chan struct{}
	rearmSweep    chan struct{}

	// balanceInterval 余额刷新间隔（纳秒，0=暂停）。atomic 读写：执行循环每轮读当前值，
	// SetBalanceInterval 可任意时刻热改（面板保存配置）。
	balanceInterval atomic.Int64

	// kindRunning 每类任务的「上一批是否仍在窗口内执行」标志（issue #45）。
	// 窗口 > 0 时 runBatch 不再等待任务结束；若同一 kind 上一批还没跑完
	// （窗口跨过下一个时点），跳过本次派发，避免同类任务并发。
	kindRunning [6]atomic.Bool

	// balanceJitter/sweepJitter 周期抖动比例（千分比 0-500 = 0-50%，atomic 读写）。
	// >0 时余额刷新/补领清扫的下一轮间隔在 ±frac×interval 内随机偏移（见 humanize.go），
	// 不再精确固定间隔打卡。余额刷新另把账号遍历摊开（spreadStaggerDelay）。
	balanceJitter atomic.Int64
	sweepJitter   atomic.Int64

	// nightAccountCap 夜间任务参与上限（>0 = 只让积分最高的前 N 个号参加夜猫子）。
	// atomic 读写，Reconfigure 可热改。0 = 不限（旧行为）。
	nightAccountCap atomic.Int64

	// sweepInterval 任务补领清扫间隔（纳秒，0=暂停）。语义同 balanceInterval：
	// SetTaskSweepInterval 可热改（面板保存配置后下一轮生效）。
	sweepInterval atomic.Int64

	// lastBalanceRefresh 最近一次后台余额刷新的完成时刻（Unix 纳秒，0=尚未跑过）。
	// 供面板「到期提醒」标注数据年龄：卡片展示的是这份快照，必须让年龄可读，
	// 否则界面 5 秒轮询会让人误以为数据也是 5 秒级新鲜。
	lastBalanceRefresh atomic.Int64

	// balanceStarted/sweepStarted 保证周期循环只起一次：Start* 可被 main 与热重载重复
	// 调用，间隔热改统一走 Set*Interval，不重复起 goroutine。
	balanceStarted  atomic.Bool
	sweepStarted    atomic.Bool
	livenessStarted atomic.Bool

	// 测活（liveness.go）：livenessFn 由 main 在 server 建好后接上；livenessInterval 定时
	// 测活间隔（纳秒，0=暂停），rearmLiveness 是它的重算通知；livenessRunning 保证全部
	// 测活和定时测活同时只跑一批。
	livenessMu       sync.Mutex
	livenessFn       LivenessFunc
	livenessInterval atomic.Int64
	rearmLiveness    chan struct{}
	livenessRunning  atomic.Bool

	// 任务时间指纹打散参数（时间纳秒，atomic 热更新）。
	taskSlotJitter    atomic.Int64
	taskKindStagger   atomic.Int64
	taskAccountDelay  atomic.Int64
	taskAccountJitter atomic.Int64
	// keepaliveAccountDelay 保活专用账号间大间隔（0 = 沿用 task_account_delay）。
	keepaliveAccountDelay atomic.Int64
	// keepaliveRunning 保活异步执行时的防重入标记（上一轮未结束则跳过本次触发）。
	keepaliveRunning atomic.Bool
}

// New 构建。
func New(cfg Config) *Scheduler {
	if len(cfg.CheckinHours) == 0 {
		cfg.CheckinHours = []int{9, 21}
	}
	if len(cfg.TravelHours) == 0 {
		cfg.TravelHours = []int{9, 21}
	}
	if len(cfg.ActivityHours) == 0 {
		cfg.ActivityHours = []int{10}
	}
	if len(cfg.KeepaliveHours) == 0 {
		cfg.KeepaliveHours = []int{22}
	}
	if len(cfg.BlackcatHours) == 0 {
		cfg.BlackcatHours = []int{23}
	}
	if cfg.KeepaliveRefreshWindow == 0 {
		cfg.KeepaliveRefreshWindow = 7 * 24 * time.Hour
	}
	s := &Scheduler{
		cfg:           cfg,
		adoptTried:    make(map[string]string),
		rearmSchedule: make(chan struct{}, 1),
		rearmBalance:  make(chan struct{}, 1),
		rearmSweep:    make(chan struct{}, 1),
		rearmLiveness: make(chan struct{}, 1),
	}
	s.SetTaskPacing(cfg.TaskSlotJitter, cfg.TaskKindStagger, cfg.TaskAccountDelay, cfg.TaskAccountJitter)
	s.SetKeepaliveAccountDelay(cfg.KeepaliveAccountDelay)
	return s
}

// SetTaskPacing 热更新任务时间指纹打散参数（负值按 0 处理）。
func (s *Scheduler) SetTaskPacing(slotJitter, kindStagger, accountDelay, accountJitter time.Duration) {
	clamp := func(d time.Duration) int64 {
		if d < 0 {
			return 0
		}
		return int64(d)
	}
	s.taskSlotJitter.Store(clamp(slotJitter))
	s.taskKindStagger.Store(clamp(kindStagger))
	s.taskAccountDelay.Store(clamp(accountDelay))
	s.taskAccountJitter.Store(clamp(accountJitter))
}

func (s *Scheduler) taskSlotJitterDur() time.Duration { return time.Duration(s.taskSlotJitter.Load()) }
func (s *Scheduler) taskKindStaggerDur() time.Duration {
	return time.Duration(s.taskKindStagger.Load())
}
func (s *Scheduler) taskAccountDelayDur() time.Duration {
	return time.Duration(s.taskAccountDelay.Load())
}
func (s *Scheduler) taskAccountJitterDur() time.Duration {
	return time.Duration(s.taskAccountJitter.Load())
}

// jitterCap 返回 [0, cap) 内的随机时长；cap<=0 返回 0。
func jitterCap(cap time.Duration) time.Duration {
	if cap <= 0 {
		return 0
	}
	return time.Duration(time.Now().UnixNano() % int64(cap))
}

// SetKeepaliveAccountDelay 热更新保活专用账号间大间隔（负值按 0 处理）。
func (s *Scheduler) SetKeepaliveAccountDelay(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.keepaliveAccountDelay.Store(int64(d))
}

func (s *Scheduler) keepaliveAccountDelayDur() time.Duration {
	return time.Duration(s.keepaliveAccountDelay.Load())
}

// keepaliveAccountPacingDelay 保活账号间等待：配了专用大间隔就用它（+ jitter），
// 否则沿用通用账号间隔。
func (s *Scheduler) keepaliveAccountPacingDelay() time.Duration {
	if d := s.keepaliveAccountDelayDur(); d > 0 {
		if j := s.taskAccountJitterDur(); j > 0 {
			d += jitterCap(j)
		}
		return d
	}
	return s.accountPacingDelay()
}

// accountPacingDelay 账号间等待：基础间隔 + [0, jitter) 随机附加。
func (s *Scheduler) accountPacingDelay() time.Duration {
	d := s.taskAccountDelayDur()
	if j := s.taskAccountJitterDur(); j > 0 {
		d += jitterCap(j)
	}
	return d
}

// ExpiringSoonWindow 返回当前快过期路由窗口（读取时与热配置写在 schedMu 下同步）。
func (s *Scheduler) ExpiringSoonWindow() time.Duration {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.ExpiringSoonWindow
}

// SetExpiringSoonWindow 热更新快过期路由窗口。窗口变化时清空池内旧快照，避免在下一轮
// 余额刷新覆盖前，继续用旧窗口得出的最早到期顺序选号。
func (s *Scheduler) SetExpiringSoonWindow(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.schedMu.Lock()
	changed := s.cfg.ExpiringSoonWindow != d
	s.cfg.ExpiringSoonWindow = d
	poolRef := s.cfg.Pool
	s.schedMu.Unlock()
	if changed && poolRef != nil {
		poolRef.ClearExpiringSnapshots()
	}
}

// keepaliveRefreshWindow 返回周期保活的临期窗口（配置快照）。
func (s *Scheduler) keepaliveRefreshWindow() time.Duration {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.KeepaliveRefreshWindow
}

// SetKeepaliveAged 热更新按 token 年龄续期阈值（0=关闭）。
func (s *Scheduler) SetKeepaliveAged(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.schedMu.Lock()
	s.cfg.KeepaliveAged = d
	s.schedMu.Unlock()
}

func (s *Scheduler) keepaliveAged() time.Duration {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.KeepaliveAged
}

// keepaliveAgedDue 报告该账号是否该「按年龄」续期：AT 签发已满 aged，或 RT 距到期 < 10 天。
func keepaliveAgedDue(a *auth.Auth, aged time.Duration) bool {
	if a == nil || aged <= 0 {
		return false
	}
	if rte := a.RefreshExpiresAtValue(); rte > 0 && time.Until(time.Unix(rte, 0)) <= 10*24*time.Hour {
		return true
	}
	if iat := a.AccessTokenIssuedAt(); !iat.IsZero() && time.Since(iat) >= aged {
		return true
	}
	return false
}

// keepaliveAgedGap 按年龄续期之间的最小间隔（错峰，避免同秒批量刷新）。
var keepaliveAgedGap = 5 * time.Minute

// SetKeepaliveRefreshWindow 热更新周期保活的临期窗口
// （schedule.keepalive_refresh_window，面板保存配置后调用）。
// 用独立 setter 而非并入 Reconfigure：后者已有 12 个位置参数，继续追加会让调用点
// 难以校对；本字段只影响保活过滤，语义独立。<=0 视为不过滤（等价全量刷新）。
func (s *Scheduler) SetKeepaliveRefreshWindow(d time.Duration) {
	s.schedMu.Lock()
	s.cfg.KeepaliveRefreshWindow = d
	s.schedMu.Unlock()
}

// Reconfigure 热更新排程参数（面板保存配置后调用）：改时点/开关并通知运行中的循环重算。
// 空 hours 视为「未配置」保留原值（与 config.normalize 的回落语义一致）。
// SetGrowthHook 挂载/替换成长任务队列回调（panel 构造晚于 scheduler，事后接线）。
func (s *Scheduler) SetGrowthHook(fn func()) {
	s.schedMu.Lock()
	s.cfg.GrowthHook = fn
	s.schedMu.Unlock()
}

// includeDisabledInTasks 返回保号类任务是否应覆盖禁用账号（配置快照，供循环开头取一次）。
func (s *Scheduler) includeDisabledInTasks() bool {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.IncludeDisabledInTasks
}

// SetIncludeDisabledInTasks 热更新「保号类任务是否覆盖禁用账号」
// （schedule.include_disabled_in_tasks）。
// 用独立 setter 而非并入 Reconfigure：后者已有 12 个位置参数，继续追加会让调用点难以
// 校对；本开关语义独立（只影响账号过滤，不影响时点），单独设值更清晰。
func (s *Scheduler) SetIncludeDisabledInTasks(v bool) {
	s.schedMu.Lock()
	s.cfg.IncludeDisabledInTasks = v
	s.schedMu.Unlock()
}

func (s *Scheduler) Reconfigure(checkinHours, travelHours, activityHours, keepaliveHours, blackcatHours, growthHours []int,
	checkinDisabled, travelDisabled, activityDisabled, keepaliveDisabled, blackcatDisabled, growthDisabled bool) {
	s.schedMu.Lock()
	if len(checkinHours) > 0 {
		s.cfg.CheckinHours = checkinHours
	}
	if len(travelHours) > 0 {
		s.cfg.TravelHours = travelHours
	}
	if len(activityHours) > 0 {
		s.cfg.ActivityHours = activityHours
	}
	if len(keepaliveHours) > 0 {
		s.cfg.KeepaliveHours = keepaliveHours
	}
	if len(blackcatHours) > 0 {
		s.cfg.BlackcatHours = blackcatHours
	}
	if len(growthHours) > 0 {
		s.cfg.GrowthHours = growthHours
	}
	s.cfg.CheckinDisabled = checkinDisabled
	s.cfg.TravelDisabled = travelDisabled
	s.cfg.ActivityDisabled = activityDisabled
	s.cfg.KeepaliveDisabled = keepaliveDisabled
	s.cfg.BlackcatDisabled = blackcatDisabled
	s.cfg.GrowthDisabled = growthDisabled
	s.schedMu.Unlock()
	poke(s.rearmSchedule)
	poke(s.rearmBalance)
}

// poke 非阻塞发一次唤醒信号（已有待处理信号则忽略，语义等价）。
func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// nextFire 返回 now 之后最近的一个整点触发时间；hours 为本地小时（0-23）。
func nextFire(now time.Time, hours []int) time.Time {
	var earliest time.Time
	for _, h := range hours {
		// 档位按北京时间判定：宿主跑在 UTC 时 now.Location() 会让 activity_hours=[10]
		// 实际落在 CST 18:00。日界口径统一由 cst 包决定。
		t := cst.At(now, h)
		if !t.After(now) {
			t = t.Add(24 * time.Hour)
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest
}

// taskKind 调度任务类型。
type taskKind int

const (
	taskCheckin taskKind = iota
	taskTravel
	taskActivity
	taskKeepalive
	taskBlackcat
	taskGrowth
)

// nextWake 返回 now 之后最近的唤醒时刻，以及该时刻需要执行的全部任务。
// 多类任务若配到同一小时（如签到与旅行都含 9），该时刻多类任务需一并执行。
// 已显式禁用的任务不进候选（nextFire 对其零值返回零时间，nextWake 再跳过零时点）。
// 排程参数在 schedMu 下快照，与 Reconfigure 的并发写隔离。
func (s *Scheduler) nextWake(now time.Time) (time.Time, []taskKind) {
	s.schedMu.Lock()
	checkinHours, keepaliveHours, blackcatHours := s.cfg.CheckinHours, s.cfg.KeepaliveHours, s.cfg.BlackcatHours
	travelHours, activityHours := s.cfg.TravelHours, s.cfg.ActivityHours
	checkinOff, keepaliveOff, blackcatOff := s.cfg.CheckinDisabled, s.cfg.KeepaliveDisabled, s.cfg.BlackcatDisabled
	growthHours, growthOff := s.cfg.GrowthHours, s.cfg.GrowthDisabled
	travelOff, activityOff := s.cfg.TravelDisabled, s.cfg.ActivityDisabled
	s.schedMu.Unlock()

	type slot struct {
		at   time.Time
		kind taskKind
	}
	var slots []slot
	if !checkinOff {
		slots = append(slots, slot{nextFire(now, checkinHours), taskCheckin})
	}
	if !travelOff {
		slots = append(slots, slot{nextFire(now, travelHours), taskTravel})
	}
	if !activityOff {
		slots = append(slots, slot{nextFire(now, activityHours), taskActivity})
	}
	if !keepaliveOff {
		slots = append(slots, slot{nextFire(now, keepaliveHours), taskKeepalive})
	}
	if !blackcatOff {
		slots = append(slots, slot{nextFire(now, blackcatHours), taskBlackcat})
	}
	if !growthOff {
		slots = append(slots, slot{nextFire(now, growthHours), taskGrowth})
	}
	var earliest time.Time
	for _, sl := range slots {
		if sl.at.IsZero() {
			continue
		}
		if earliest.IsZero() || sl.at.Before(earliest) {
			earliest = sl.at
		}
	}
	if earliest.IsZero() {
		return time.Time{}, nil
	}
	var kinds []taskKind
	for _, sl := range slots {
		if !sl.at.IsZero() && sl.at.Equal(earliest) {
			kinds = append(kinds, sl.kind)
		}
	}
	return earliest, kinds
}

// wakeupGraceDelay 迟到唤醒补跑的派发前网络宽限：Windows Modern Standby exit 后
// 网络栈/DNS 1-2s 才恢复（issue #152 实测 dial tcp lookup no such host 与
// Kernel-Power 507 standby exit ≤1s 重合），宽限 5s 覆盖 90%+ 唤醒场景。
// 只对迟到补跑生效（准点触发零延迟），零配置。测试可缩短（与
// travelAccountDelay「测试可置 0」同口径）。
var wakeupGraceDelay = 5 * time.Second

// wakeupLateThreshold 迟到判定阈值：now 晚于槽位计划时刻超过 1s 才算迟到补跑。
// 毫秒级抖动（timer 正常触发的偏移量级）不算，避免准点触发被误宽限。
const wakeupLateThreshold = 1 * time.Second

// awaitWakeupGrace 迟到唤醒补跑派发前的网络宽限：槽位时刻已过点超过阈值
// （机器刚从睡眠唤醒）时先等满 wakeupGraceDelay 让网络栈/DNS 就绪再派发。
// 准点/阈值内抖动零延迟直接放行。ctx 取消立即返回 false（优雅停机不等宽限
// 睡满，本批放弃，下轮 nextWake 照旧从"现在"起算）。返回是否继续派发。
func awaitWakeupGrace(ctx context.Context, planned time.Time) bool {
	if late := time.Since(planned); late <= wakeupLateThreshold {
		return ctx.Err() == nil // 准点触发：零延迟放行
	}
	log.Printf("wakeup grace %s: late catch-up for slot %s", wakeupGraceDelay, planned.Format("15:04"))
	return sleepCtx(ctx, wakeupGraceDelay)
}

// wallclockCheckStep 墙钟校验段长：等待槽位时单次 timer 的最大时长，每段醒来用
// 墙钟重判是否到点。值是「时点精度」与「空闲唤醒频率」的折中——60s 段内时点
// 偏差上限 60s，对签到/保活类任务足够。
const wallclockCheckStep = time.Minute

// slotWake waitSlot 的三态结果。
type slotWake int

const (
	slotFired  slotWake = iota // 墙钟已到达计划时点：补跑本批
	slotRearm                  // 排程已变（Reconfigure）：上层重算下一次唤醒
	slotCancel                 // ctx 取消：上层优雅退出
)

// waitSlot 分段等待到 next 的**墙钟**时刻（next 由 nextFire 用 time.Date 构造、
// 不携带单调读数，time.Until 对它是纯墙钟差）。
//
// 为什么不一把 time.NewTimer(time.Until(next)) 睡到底：timer 的等待基于单调时钟，
// macOS / Windows Modern Standby 睡眠会冻结它——睡眠时长不足整个等待时，fire
// 被顺延「睡眠时长」（墙钟已过点、timer 还要继续等），时点被错过且不会立即补跑；
// 睡眠时长超过整个等待时倒是无害的（唤醒瞬间 timer 到期，awaitWakeupGrace 补跑）。
// 分段睡、每段醒来用墙钟重判，把冻结的影响限制在一段之内：睡眠结束后的第一段
// 末尾必然发现「墙钟已越过时点」并立即补跑，偏差上限 = step + 睡眠落段余量。
//
// ctx 取消 / rearmSchedule（在线改配置重排）在每段的 select 里随时返回，段长
// 不影响两者响应性。返回三态见 slotWake。
func (s *Scheduler) waitSlot(ctx context.Context, next time.Time, step time.Duration) slotWake {
	for {
		wallRemain := time.Until(next)
		if wallRemain <= 0 {
			return slotFired
		}
		d := wallRemain
		if d > step {
			d = step
		}
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return slotCancel
		case <-s.rearmSchedule:
			timer.Stop()
			return slotRearm
		case <-timer.C:
			// 段末回到循环顶用墙钟重判：正常推进时若干段后到点；单调时钟被
			// 睡眠冻结时，墙钟大幅前进，至多一段之后即到点补跑。
		}
	}
}

// Run 主循环，阻塞直到 ctx 取消。
// Reconfigure 触发 rearmSchedule 时提前唤醒重算（新时点/开关立即生效）。
func (s *Scheduler) Run(ctx context.Context) {
	for {
		next, kinds := s.nextWake(time.Now())
		if next.IsZero() {
			// 四类任务全部禁用：不空转，等重排通知（在线改配置重新启用）或退出信号。
			select {
			case <-ctx.Done():
				return
			case <-s.rearmSchedule:
				continue
			}
		}
		switch s.waitSlot(ctx, next, wallclockCheckStep) {
		case slotCancel:
			return
		case slotRearm:
			continue // 排程已变：重算下一次唤醒
		case slotFired:
			// 到点任务在排程时确定（不依赖唤醒时刻的小时数），迟到唤醒也不会漏跑。
			// 迟到唤醒（睡眠跨过槽位时刻，timer 在唤醒瞬间才到期）先等网络宽限：
			// 唤醒瞬间 DNS 未就绪，零宽限派发等于把唯一一次补跑机会打在注定失败
			// 的窗口里（issue #152）；准点触发零延迟不受影响。
			if !awaitWakeupGrace(ctx, next) {
				return // ctx 取消：放弃本批，优雅退出
			}
			// 整点启动随机延迟（[0, task_slot_jitter)）：避免所有部署在整点同一秒起跑。
			if d := s.taskSlotJitterDur(); d > 0 {
				if !sleepCtx(ctx, jitterCap(d)) {
					return
				}
			}
			// 唤醒时全部并行派发：每类一个 goroutine，慢任务族（如活跃上报
			// 多号 × 间隔 ≈ 数分钟睡眠）不再阻塞同槽其他任务族；返回前等全部
			// 任务收尾（下一轮 nextWake 照旧从"现在"起算，多轮重叠的风险与
			// 串行版相同——nextWake 只挑现在之后的时点）。
			s.runBatch(ctx, kinds)
		}
	}
}

// runBatch 派发一批任务（同一唤醒时刻的多类任务）。
//
// 窗口关闭（默认）：与历史行为一致，并行派发并等全部完成返回。
// 窗口开启：**不等**。账号级偏移最长可达窗口（默认配置建议 30–60 分钟），
// 同步等待会把下一个时点（例如 9 点签到摊到 10 点）整轮挤掉——那不是延迟，
// 而是过了时点直接选下一天，等于漏跑。此时每类任务自己起 goroutine 执行，
// runBatch 立即返回；并用 kindRunning 做重入保护，上一批没跑完不再派发第二批。
func (s *Scheduler) runBatch(ctx context.Context, kinds []taskKind) {
	window, _ := s.spreadSettings()
	if window > 0 {
		for i, k := range kinds {
			if !s.kindRunning[k].CompareAndSwap(false, true) {
				log.Printf("schedule: %s 上一批仍在窗口内执行，跳过本次派发", taskKindName(k))
				continue
			}
			delay := time.Duration(i) * s.taskKindStaggerDur()
			go func(k taskKind, delay time.Duration) {
				defer s.kindRunning[k].Store(false)
				if delay > 0 && !sleepCtx(ctx, delay) {
					return
				}
				s.dispatch(ctx, k, true)
			}(k, delay)
		}
		return
	}
	var wg sync.WaitGroup
	for i, k := range kinds {
		delay := time.Duration(i) * s.taskKindStaggerDur()
		wg.Add(1)
		go func(k taskKind, delay time.Duration) {
			defer wg.Done()
			if delay > 0 && !sleepCtx(ctx, delay) {
				return
			}
			s.dispatch(ctx, k, false)
		}(k, delay)
	}
	wg.Wait()
}

// dispatch 执行一类任务。spread=true 时按账号级确定性偏移摊开。
func (s *Scheduler) dispatch(ctx context.Context, k taskKind, spread bool) {
	switch k {
	case taskCheckin:
		s.runCheckin(ctx, spread)
	case taskTravel:
		s.runTravel(spread)
	case taskActivity:
		s.runActivityCtx(ctx, spread)
	case taskKeepalive:
		// 配了保活专用大间隔（如 3m–5m）时脱离整点槽位异步执行，避免多账号慢速续期
		// 阻塞同槽位的夜猫子 / 成长任务；同一时刻仅允许一轮保活运行。
		if s.keepaliveAccountDelayDur() > 0 {
			if !s.keepaliveRunning.CompareAndSwap(false, true) {
				log.Printf("keepalive: 上一轮保活仍在运行，跳过本次整点触发")
				return
			}
			go func() {
				defer s.keepaliveRunning.Store(false)
				s.runKeepalive(spread, true)
			}()
			return
		}
		s.runKeepalive(spread, true)
	case taskBlackcat:
		s.runBlackcat(spread)
	case taskGrowth:
		// 成长任务队列：回调在 panel 侧异步启动（返回不等执行完），nil 未挂载则跳过。
		s.schedMu.Lock()
		hook := s.cfg.GrowthHook
		s.schedMu.Unlock()
		if hook != nil {
			hook()
		}
	}
}

// taskKindName 日志用任务名。
func taskKindName(k taskKind) string {
	switch k {
	case taskCheckin:
		return "签到"
	case taskTravel:
		return "旅行"
	case taskActivity:
		return "活跃上报"
	case taskKeepalive:
		return "Token 保活"
	case taskBlackcat:
		return "夜猫子"
	case taskGrowth:
		return "成长任务"
	}
	return "unknown"
}

// sleepCtx 可取消的等待：ctx 取消立即返回 false（优雅停机不必等限速睡醒），
// 等满返回 true。d<=0 立即放行。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// RunCheckinNow 立即对所有账号执行签到 + 余额刷新 + 解冻。
// 冷却中的账号也参与（签到就是为了解冻它们）；禁用账号默认跳过——
// 若 schedule.include_disabled_in_tasks 打开则一并执行（禁用只关选号，不停保号）。
// 旅行已从签到剥离为独立排程（travel_hours），不再搭签到便车。
// 末尾追加连登管家（streak.go）：可兑换档位自动兑换 + 抽奖次数自动抽完——
// 连登兑换按天数解锁，挂在每日签到后即「到天数那天自动完成兑换→抽奖闭环」。
func (s *Scheduler) RunCheckinNow() { s.runCheckin(context.Background(), false) }

func (s *Scheduler) runCheckin(ctx context.Context, spread bool) {
	expiringSoon := s.ExpiringSoonWindow()
	includeDisabled := s.includeDisabledInTasks()
	list := s.cfg.Pool.List()
	shufflePoolList(list)
	// retryUIDs 本轮「瞬时失败」的账号：本批跑完后按 checkinRetryDelays 后台补签。
	// 上游对签到偶发返回 500 + code 10001「签到失败，请稍后重试」，而 DailyCheckin 的
	// 内联重试只有 2s/4s——覆盖不了分钟级沉降，此前只能等下一轮排程（12 小时后），
	// 漏一天就是断连登。
	var retryUIDs []string
	var plan *spreadPlan
	if spread {
		uids := make([]string, 0, len(list))
		for _, st := range list {
			uids = append(uids, st.UID)
		}
		plan = s.planSpread(taskCheckin, uids)
	}
	list = plan.order(list)
	for i, st := range list {
		plan.wait(st.UID)
		if i > 0 {
			if !sleepCtx(ctx, s.accountPacingDelay()) {
				return
			}
		}
		if st.Disabled && !includeDisabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		// 无 refresh token 的账号默认跳过（保号以刷新为前提）；但静态 API Key 例外——
		// 它没有 refresh token 也不需要刷新，下方余额刷新（企业口径）是 credit_floor
		// 与面板额度的唯一数据源，必须照跑。带 access token 的 JWT 账号保持现状跳过。
		if a == nil || (a.RefreshTokenValue() == "" && !a.IsAPIKey()) {
			continue
		}
		// D4 门控：realm=global 账号无签到体系，直接跳过（不发起任何上游调用，避免风控）。
		// 经 auth.Realm() 统一判定：逃生门（global.enabled=false）下 global 账号被降级为 cn、
		// 按 CN 处理——这是逃生门的刻意语义（纯 CN 部署锁死一切 global），与引用处一致。
		if a.IsGlobal() {
			// 国际版签到：不是「无签到体系」——端点与客户端都在，只是活动常年未配置。
			// 走「先查状态、仅 active 且当日未签才 claim」，活动未开启时零写请求。
			s.checkinGlobal(a)
			continue
		}
		// 企业版与静态 API Key 账号均无签到体系（企业版上游 400 code 10001「企业账号
		// 不支持该操作」；API Key 无个人账号身份）：跳过签到，但**不 continue**——
		// 下方余额查询照常跑（企业额度走 get-enterprise-user-usage 口径，且是
		// credit_floor 判定与面板额度展示的唯一数据源）。
		// token_source=enterprise_switch 不再是门控判据（issue #4）：签到与成长任务
		// 对该形态实测正常，企业形态一律以 enterpriseId 为准。
		if a.SupportsPersonalEndpoints() {
			done, cerr := s.checkinOne(a, st.UID, st.Nickname)
			if !done && cerr != nil && upstream.IsTransientBilling(cerr) {
				// 只有「过一会儿再试可能好」的失败才值得排补签。业务拒绝（企业号
				// 10001「不支持该操作」、参数错）重试必然同样失败，排进去只会每天
				// 多打几轮无效请求。
				retryUIDs = append(retryUIDs, st.UID)
			}
		}
		// 分桶查余额：配置窗口内的积分单独标记，同时记录最早未来到期批次与
		// 按自然日聚合的全部批次（首页快照与「检查」共用同一口径）。
		remain, total, expiring, earliestAt, earliestRemaining, buckets, err := s.cfg.Upstream.UserResourceSnapshot(a, expiringSoon)
		if err != nil {
			log.Printf("user-resource %s: %v", logfmt.Label(st.UID, st.Nickname), err)
			continue
		}
		s.cfg.Pool.ReenableIfCredits(st.UID, remain, total)
		s.cfg.Pool.SetCreditsSnapshot(st.UID, pool.CreditsSnapshot{
			Remain:            remain,
			Total:             total,
			Expiring:          expiring,
			EarliestAt:        earliestAt,
			EarliestRemaining: earliestRemaining,
			ExpiryBuckets:     poolExpiryBuckets(buckets),
		})
	}
	s.RunStreakBonusNow()
	// 补签放在本批收尾之后：不阻塞主排程（后台 goroutine），且只在真有瞬时失败时启动。
	s.startCheckinRetry(ctx, retryUIDs)
}

// checkinOne 单账号签到。主批与延后补签共用同一份判据（本地已签记账、上游幂等
// 拒绝），日志文案与主批原实现逐字一致。
//
// 返回 done=true 表示今天已经签成（本地记账命中 / 签到成功 / 上游幂等拒绝）；
// done=false 且 err!=nil 才是真失败，由调用方按 IsTransientBilling 决定是否补签。
func (s *Scheduler) checkinOne(a *auth.Auth, uid, nickname string) (done bool, err error) {
	label := logfmt.Label(uid, nickname)
	// 本地已记录今天签到（登录 / 手动 / 上一轮排程 / 上一档补签）→ 不再盲发一次
	// 注定 400 的请求。lastCheckinDay 只在收到上游成功或「今天已签到」幂等响应后
	// 置位，跨自然日自动失效，不会漏签。
	if s.cfg.Pool.CheckinDoneToday(uid) {
		log.Printf("checkin %s: 今日已签到（本地记录），跳过", label)
		return true, nil
	}
	if err := s.cfg.Upstream.DailyCheckin(a); err != nil {
		// "今天已签到"是幂等成功（上游对重复签到返回 code!=0），不再当失败打 error 行。
		if upstream.IsAlreadyCheckin(err) {
			s.cfg.Pool.NoteCheckinDone(uid)
			log.Printf("checkin %s: 今天已签到（幂等）", label)
			return true, nil
		}
		log.Printf("checkin %s: %v", label, err)
		return false, err
	}
	// 首次签到成功此前静默——排查「签到到底跑没跑」时无迹可循（幂等行只在重复
	// 触发时出现），成功也落一行。
	s.cfg.Pool.NoteCheckinDone(uid)
	log.Printf("checkin %s: 签到成功", label)
	return true, nil
}

// RunActivityNow 立即对池内所有可用账号执行一次对话活跃上报。
// 禁用账号默认跳过（schedule.include_disabled_in_tasks 打开时一并上报）；
// 无 AccessToken 的跳过；账号间限速 activityAccountDelay。
// CN 与 global 账号**都上报**（PR #45 实测国际版 /v2/report 在 workbuddy.ai 上
// code=0 OK，点亮连登）；一条上报同时点亮 growth 连登 + 解锁 first_buddy 任务。
// 上报成功后续跑 streak 自检（checkActivityStreak）：回读连登天数，发现
// 「上报 200 但 streak 没涨」的静默丢弃（只读 oracle，不做重试）。
// RunActivityNow 是无 ctx 的外部入口（面板/测试一次性触发）；排程主循环走
// runActivity（ctx 取消时立即放弃剩余账号，不等限速睡满）。
func (s *Scheduler) RunActivityNow() { s.runActivityCtx(context.Background(), false) }

// runActivityCtx 活跃上报遍历，随 ctx 取消立即退出；spread=true 时按账号级
// 确定性偏移摊开（issue #45）。
func (s *Scheduler) runActivityCtx(ctx context.Context, spread bool) {
	first := true
	includeDisabled := s.includeDisabledInTasks()
	list := s.cfg.Pool.List()
	shufflePoolList(list)
	var plan *spreadPlan
	if spread {
		uids := make([]string, 0, len(list))
		for _, st := range list {
			uids = append(uids, st.UID)
		}
		plan = s.planSpread(taskActivity, uids)
	}
	list = plan.order(list)
	for _, st := range list {
		plan.wait(st.UID)
		if st.Disabled && !includeDisabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.AccessTokenValue() == "" {
			continue
		}
		// 企业版 / 静态 API Key 无个人成长体系：/v2/report 本身返回 200
		// （不报错），但它唯一的作用是点亮 growth 连登天数 / 解锁 first_buddy 领养——
		// 这几类账号都是 403 或被静默丢弃，即**零收益**。该类"静默无效"最易被忽略
		// （日志无异常），故显式跳过，不给上游多发一次请求。
		if !a.SupportsPersonalGrowth() {
			continue
		}
		// global 账号同样上报（PR #45 实测国际版 /v2/report 在 workbuddy.ai 上 code=0 OK，
		// 点亮连登）；realmBase 路由/头由 upstream.billingJSON/BillingHeaders 按 realm 切，
		// 无需改动 upstream。此处曾按「D4 门控：global 无活跃体系」跳过 global，实测该
		// 判断不成立——国际版 /v2/report 可用，跳过即国际版账号永远点不亮连登（上游
		// a190252 同口径修复）。checkin/travel 的 global 门控不受影响，仍跳过。
		if !first {
			if !sleepCtx(ctx, activityAccountDelay) {
				return // 优雅停机：不等限速睡满，剩余账号下轮再报
			}
		}
		first = false
		cid := upstream.OfficialConversationID()
		if err := s.cfg.Upstream.ReportChatActivity(a, cid, ""); err != nil {
			log.Printf("activity %s: %v", logfmt.Label(a.UID, a.Nickname), err)
			continue
		}
		s.checkActivityStreak(a) // 上报成功 → 回读 streak 自检
	}
}

// checkActivityStreak 上报成功后回读连登天数（只读 oracle，发现静默失败）。
// 背景：REPORT-active-map.md §2 实测「上报 200 但静默丢弃」（缺 userId 时 progress 不动），
// 上报 200 ≠ streak 计分——需要回读验证闭环。
// 异常检测口径：days==0 → warn（report OK but streak.days=0 (silent drop?)）；
// GET 失败 → warn 但不影响主流程（上报本身已成功，按天幂等，不做重试）。
// 日志每号一行、一眼可 grep：`activity %s: streak days=%d`（成功也打，方便对账）。
// 返回 true 表示「上报 OK 但 streak 可疑」（days==0 或回读失败），供测试断言。
func (s *Scheduler) checkActivityStreak(a *auth.Auth) bool {
	days, err := s.cfg.Upstream.GrowthStreak(a)
	if err != nil {
		log.Printf("activity %s: streak check failed (report OK): %v", logfmt.Label(a.UID, a.Nickname), err)
		return true
	}
	if days == 0 {
		log.Printf("activity %s: report OK but streak.days=0 (silent drop?)", logfmt.Label(a.UID, a.Nickname))
		return true
	}
	log.Printf("activity %s: streak days=%d", logfmt.Label(a.UID, a.Nickname), days)
	return false
}

// RunKeepaliveNow 立即对所有账号刷新 token；session 死亡的自动禁用。
// 禁用账号默认跳过；若 schedule.include_disabled_in_tasks 打开，禁用号也会续期 token
// （这是轮换用法下把闲置号保持可用的关键），但**不再对已禁用的号重复计数 12153**——
// 它已经是终态，再计一次只会打出一行「— 禁用」的误导日志。
// 12153 禁用走 Pool.NoteSessionDead 的**连续计数**语义：一次刷新失败不再立即杀号，
// 连续 sessionDeadThreshold 次（3 次）才禁用（P0-1：13 个 disabled 号全是历史误判）。
// 刷新成功 → ClearSessionDead 清计数（错误判定的账号有复活路径）。
// 手动入口始终全量；排程到点走 selective=true（只刷新临期窗口内的账号）。
func (s *Scheduler) RunKeepaliveNow() { s.runKeepalive(false, false) }

// runKeepalive 保活遍历。spread=true（排程路径）时按账号级偏移错开，见 spread.go。
// selective=true（排程路径）时按临期窗口过滤：token 距过期还早的账号本轮跳过，
// 不轮换其 refresh token。窗口 <=0 视为不过滤（退化为全量）。
func (s *Scheduler) runKeepalive(spread, selective bool) {
	var window time.Duration
	if selective {
		window = s.keepaliveRefreshWindow()
		if window <= 0 {
			selective = false
		}
	}
	includeDisabled := s.includeDisabledInTasks()
	var lastAgedRenew time.Time
	list := s.cfg.Pool.List()
	shufflePoolList(list)
	var plan *spreadPlan
	if spread {
		uids := make([]string, 0, len(list))
		for _, st := range list {
			uids = append(uids, st.UID)
		}
		plan = s.planSpread(taskKeepalive, uids)

	}
	list = plan.order(list)
	for i, st := range list {
		plan.wait(st.UID)
		if i > 0 {
			if d := s.keepaliveAccountPacingDelay(); d > 0 {
				time.Sleep(d)
			}
		}
		if st.Disabled && !includeDisabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.RefreshTokenValue() == "" {
			continue
		}
		// NeedsRefresh 对已过期/无 expiry 返回 true，天然兜底；静态 Key 恒 false
		// 且上面已按无 RT 跳过。
		agedDue := keepaliveAgedDue(a, s.keepaliveAged())
		if selective && !a.NeedsRefresh(window) && !agedDue {
			continue
		}
		if agedDue && !a.NeedsRefresh(window) {
			if !lastAgedRenew.IsZero() {
				if wait := keepaliveAgedGap - time.Since(lastAgedRenew); wait > 0 {
					time.Sleep(wait)
				}
			}
			lastAgedRenew = time.Now()
		}
		if err := s.cfg.Upstream.RefreshToken(a); err != nil {
			var ue *upstream.Error
			// refresh token 失效 ≠ 账号不可用：AT 还没过期时 chat 仍正常（issue #83）。
			// 这种号不计 session dead——否则连续几轮保活就会禁用掉一个还能干活的
			// 健康号，面板却显示「疑似登录失效」。日志降到 INFO：面板错误汇总按
			// WARN 聚合，打 WARN 会让「保活失败」一直挂在页面上。
			if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead && a.AccessTokenUsable() {
				log.Printf("INFO: keepalive %s: refresh token 已失效但 access token 仍有效，本轮跳过（对话仍可用）",
					logfmt.Label(st.UID, st.Nickname))
				// 标出「不可续期」：保活这条路已经断了，AT 用完后无法续期。
				// 与 session dead 分开记，面板才能按 AT 剩余天数提前安排重登。
				s.cfg.Pool.MarkRenewDead(st.UID)
				continue
			}
			log.Printf("keepalive %s: %v", logfmt.Label(st.UID, st.Nickname), err)
			if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead && !st.Disabled {
				if s.cfg.Pool.NoteSessionDeadAuth(a) {
					log.Printf("keepalive %s: 连续 %d 次 12153 session dead — 禁用", logfmt.Label(st.UID, st.Nickname), pool.SessionDeadThreshold())
				}
			}
			continue
		}
		s.cfg.Pool.ClearSessionDead(st.UID) // 刷新成功清误判计数，失败不该累计
		if agedDue {
			age := ""
			if iat := a.AccessTokenIssuedAt(); !iat.IsZero() {
				age = fmt.Sprintf("，上一枚 AT 签发 %.1f 小时前", time.Since(iat).Hours())
			}
			log.Printf("keepalive %s: 按年龄续期成功（阈值 %s%s）", logfmt.Label(st.UID, st.Nickname), s.keepaliveAged(), age)
		}
		if err := a.SaveAtomicRetry(); err != nil {
			log.Printf("keepalive %s save: %v", logfmt.Label(st.UID, st.Nickname), err)
		}
	}
}

// poolExpiryBuckets 把 upstream 的按日到期批次转换为 pool 结构。两个包字段同构，
// 手工转换是为了不让底层 pool 反向依赖 upstream。
func poolExpiryBuckets(in []upstream.ExpiryBucket) []pool.ExpiryBucket {
	if len(in) == 0 {
		return nil
	}
	out := make([]pool.ExpiryBucket, len(in))
	for i, b := range in {
		out[i] = pool.ExpiryBucket{Date: b.Date, ExpireAt: b.ExpireAt, Remain: b.Remain}
	}
	return out
}

// RunBalanceRefreshNow 并发查询余额并更新池内 credits（周期任务口径）。
// 账号范围：默认跳过禁用账号；schedule.include_disabled_in_tasks 打开时一并刷新
// （轮换用法下据此判断下一个该启用谁）。注意 ReenableIfCredits 对 disabled 是
// no-op，所以本开关**不会**导致禁用号被自动解冻——它只让已有账号的积分保持新鲜。
// 解冻语义与签到一致（ReenableIfCredits：余额 > 0 的冷却账号自动解冻），
// 但不做签到、不刷新 token——只让"积分"这个观测量保持新鲜。
func (s *Scheduler) RunBalanceRefreshNow() { s.runBalanceRefresh(true) }

// RunBalanceRefreshNowImmediate 面板手动全量刷新：不做账号级起跑错峰。
//
// 错峰窗口 = 周期 × jitter（默认 5m × 15% = 45s），周期任务用它消除「同一秒全池
// 同动作」的指纹；但手动刷新是用户明确要「现在」拿到最新余额，跟着等 0–45s 会让
// 按钮长时间停在「刷新中…」，看起来像卡死。
func (s *Scheduler) RunBalanceRefreshNowImmediate() { s.runBalanceRefresh(false) }

func (s *Scheduler) runBalanceRefresh(staggered bool) {
	var wg sync.WaitGroup
	expiringSoon := s.ExpiringSoonWindow()
	includeDisabled := s.includeDisabledInTasks()
	// 账号级起跑错峰（人味化，humanize.go）：并发齐射改为窗口内逐号错开，
	// 消除「同一秒全池同动作」的时间指纹。窗口量级 = frac×interval（周期抖动
	// 关闭时为 0 = 旧行为全并发）；偏移逐号、逐轮独立——固定映射会把「每轮第
	// i 个号」钉在同一相对位置。手动刷新走 Immediate 版，stagger 恒为 0。
	var stagger time.Duration
	if staggered {
		stagger = spreadIntervalStagger(time.Duration(s.balanceInterval.Load()), s.periodicJitterFor(false))
	}
	list := s.cfg.Pool.List()
	shufflePoolList(list)
	for _, st := range list {
		if st.Disabled && !includeDisabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil {
			continue
		}
		wg.Add(1)
		go func(a *auth.Auth, uid string, wait time.Duration) {
			defer wg.Done()
			if wait > 0 && !sleepCtx(context.Background(), wait) {
				return
			}
			remain, total, expiring, earliestAt, earliestRemaining, buckets, err := s.cfg.Upstream.UserResourceSnapshot(a, expiringSoon)
			if err != nil {
				// 401 网关层 token 失效：本地 expiresAt 未到时上游也可能提前吊销，
				// 与 12153 不同，refresh 有机会自愈。强制刷新一次并重试本号；
				// 仍失败才计入连续失效（达阈禁用），避免每 5 分钟无限空刷 401。
				//
				// atRejected 记录「本次已经拿 access token 实打过上游、并被 401 拒绝」
				// 这一硬事实：这种号 AT 已经死了，不能再按本地 expiresAt 认为「仍有效」。
				// 否则 refresh 失败后会被下面的跳过分支永久豁免，死号留在池里每 5 分钟
				// 空刷一次 401（issue #14 的 7 天日志里三个号刷了约 1700 次）。
				atRejected := false
				var ue *upstream.Error
				if errors.As(err, &ue) && ue.Kind == upstream.ErrTokenRejected {
					atRejected = true
					if rerr := s.cfg.Upstream.RefreshToken(a); rerr == nil {
						if serr := a.SaveAtomicRetry(); serr != nil {
							log.Printf("ERR: [scheduler] balance refresh acct=%s: save auth failed: %v",
								logfmt.Label(uid, a.Nickname), serr)
						}
						s.cfg.Pool.ClearSessionDead(uid)
						log.Printf("INFO: [scheduler] balance 401 acct=%s: token refreshed, retrying",
							logfmt.Label(uid, a.Nickname))
						remain, total, expiring, earliestAt, earliestRemaining, buckets, err =
							s.cfg.Upstream.UserResourceSnapshot(a, expiringSoon)
					} else {
						err = rerr
					}
				}
				if err != nil {
					log.Printf("balance %s: %v", logfmt.Label(uid, a.Nickname), err)
					var fe *upstream.Error
					if errors.As(err, &fe) && (fe.Kind == upstream.ErrTokenRejected || fe.Kind == upstream.ErrSessionDead) {
						// refresh token 失效 ≠ 账号不可用：AT 未过期时不必计死
						// （与 keepalive 同一判据，issue #83）。计死会在连续几轮
						// 余额刷新（每 5 分钟一轮）后禁用掉一个健康的号。
						//
						// 但「本次已经拿 AT 打过上游并被 401」是另一回事：那种情况下
						// AT 已被上游明确拒绝，本地 expiresAt 只是过期的记账，不能
						// 拿它当「仍有效」的证据。atRejected 时直接计死。
						if !atRejected && fe.Kind == upstream.ErrSessionDead && a.AccessTokenUsable() {
							log.Printf("INFO: [scheduler] balance %s: refresh token 已失效但 access token 仍有效，不计 session dead",
								logfmt.Label(uid, a.Nickname))
							// 顺手标出「不可续期」：这类号还能接请求但已无法续期，
							// 面板要单独展示，运维才知道何时必须重登。
							s.cfg.Pool.MarkRenewDead(uid)
							return
						}
						if atRejected {
							// 本次 AT 已被上游 401 拒：完全不可用，立即退出选号。
							s.cfg.Pool.MarkAuthRejectedAuth(a)
						}
						if s.cfg.Pool.NoteSessionDeadAuth(a) {
							log.Printf("WARN: [scheduler] 账号 %s 连续 %d 次 token 失效 → 禁用（需重新登录）",
								logfmt.Label(uid, a.Nickname), pool.SessionDeadThreshold())
						}
					}
					return
				}
			}
			s.cfg.Pool.ReenableIfCredits(uid, remain, total)
			s.cfg.Pool.SetCreditsSnapshot(uid, pool.CreditsSnapshot{
				Remain:            remain,
				Total:             total,
				Expiring:          expiring,
				EarliestAt:        earliestAt,
				EarliestRemaining: earliestRemaining,
				ExpiryBuckets:     poolExpiryBuckets(buckets),
			})
		}(a, st.UID, spreadStaggerDelay(stagger, st.UID))
	}
	wg.Wait()
	s.lastBalanceRefresh.Store(time.Now().UnixNano())
}

// SetJitter 热改周期抖动比例（千分比；<=0 关闭）。balance 与 sweep 各自独立。
func (s *Scheduler) SetJitter(balancePermill, sweepPermill int) {
	if balancePermill < 0 {
		balancePermill = 0
	}
	if sweepPermill < 0 {
		sweepPermill = 0
	}
	s.balanceJitter.Store(int64(balancePermill))
	s.sweepJitter.Store(int64(sweepPermill))
}

// SetNightAccountCap 热改夜间参与上限；<0 视为 0（不限）。
func (s *Scheduler) SetNightAccountCap(n int) {
	if n < 0 {
		n = 0
	}
	s.nightAccountCap.Store(int64(n))
}

// NightAccountCap 当前夜间参与上限。
func (s *Scheduler) NightAccountCap() int { return int(s.nightAccountCap.Load()) }

// capByCredits 夜间任务候选收窄：按积分降序取前 cap 个（余额未知/相同的顺序不稳定，
// 但候选集每天基本不变，无需额外确定性）。cap<=0 或候选不超上限时原样返回。
//
// 排序用 CreditsRaw 而不是 Credits：Credits 是对外的「可用量」（禁用号恒 0），而本函数
// 是在**参与任务**的候选里挑余额高的，禁用号（IncludeDisabledInTasks 打开时）也在候选
// 内、同样要跑保号任务。用可用量排序会把它们统一压到末尾，等于改变了既有分配顺序。
func capByCredits(list []pool.Status, cap int) []pool.Status {
	if cap <= 0 || len(list) <= cap {
		return list
	}
	sorted := append([]pool.Status(nil), list...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].CreditsRaw > sorted[j-1].CreditsRaw; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	return sorted[:cap]
}

// periodicJitterFor 当前生效的周期抖动（千分比 → 比例）。
func (s *Scheduler) periodicJitterFor(sweep bool) float64 {
	if sweep {
		return float64(s.sweepJitter.Load()) / 1000
	}
	return float64(s.balanceJitter.Load()) / 1000
}

// StartBalanceRefresh 后台周期性余额刷新（独立 ticker goroutine，ctx 取消即停）。
// interval<=0 不启动（schedule.balance_refresh_enabled=false 时 main 不调用即可）。
// 独立于 Run 的小时制排程：余额是分钟级观测量，不值得为它扩展 nextFire 的粒度。
// 运行期可用 SetBalanceInterval 热改间隔（下一轮生效）。
func (s *Scheduler) StartBalanceRefresh(ctx context.Context, interval time.Duration) {
	if interval < 0 {
		interval = 0
	}
	s.balanceInterval.Store(int64(interval))
	// interval<=0 也要起 goroutine：启动时关闭、面板里再打开（SetBalanceInterval）时，
	// 没有 goroutine 就没有任何接收者，poke 落空 → 界面显示「每 5 分钟」但永不刷新，
	// creditsExpiring 与到期快照全冻结，「快过期积分优先」静默失效。
	if !s.balanceStarted.CompareAndSwap(false, true) {
		return
	}
	go func() {
		// 启动即刷一轮：进程重启（含升级到带按日批次的版本）后旧 state 可能没有
		// credits_expiry_buckets；不等第一个 ticker，首页快照就能拿到与「检查」
		// 同口径的完整数据，避免升级后前 5 分钟仍显示旧口径。
		if time.Duration(s.balanceInterval.Load()) > 0 {
			s.RunBalanceRefreshNow()
		}
		var logged time.Duration
		for {
			cur := time.Duration(s.balanceInterval.Load())
			// 人味化抖动：间隔在 ±frac×interval 内偏移（每轮重取，进程种子稳定），
			// 不再精确固定间隔打卡。基准间隔不变（热改/暂停语义不受影响）。
			delay := cur + periodicJitter(cur, s.periodicJitterFor(false), "bal")
			if delay < 0 {
				delay = 0
			}
			if cur != logged {
				log.Printf("scheduler: 余额后台刷新每 %s（暂停中显示 0s）", cur)
				logged = cur
			}
			if cur <= 0 {
				// 被热改暂停：等重排通知（重新启用时唤醒）或退出。
				select {
				case <-ctx.Done():
					return
				case <-s.rearmBalance:
					continue
				}
			}
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.rearmBalance:
				timer.Stop() // 间隔已变：立刻按新值重算
			case <-timer.C:
				s.RunBalanceRefreshNow()
			}
		}
	}()
}

// StartTaskSweep 后台周期性任务补领清扫（独立 ticker goroutine，ctx 取消即停）。
// 与 StartBalanceRefresh 同款结构；interval<=0 不启动（面板关闭开关时 main 不
// 调用即可），运行期可用 SetTaskSweepInterval 热改间隔（下一轮生效）。
//
// 与成长队列（GrowthHook，小时制）的区别：队列执行的是**行为链路**（真实对话、
// 事件上报）成本高；清扫只做 accept/claim 两条幂等读改请求，分钟级跑也几乎零
// 负担，却能补上「达标的任务没人领奖」这条长期缺失的链路（issue #174）。
func (s *Scheduler) StartTaskSweep(ctx context.Context, interval time.Duration) {
	if interval < 0 {
		interval = 0
	}
	s.sweepInterval.Store(int64(interval))
	// 同 StartBalanceRefresh：关闭态也常驻 goroutine，热启用才有接收者。
	if !s.sweepStarted.CompareAndSwap(false, true) {
		return
	}
	go func() {
		// 启动即跑一轮：升级/重启后立刻补领，不必等满一个间隔。清扫幂等
		//（accept/claim 重复调用无副作用），首轮与后续 ticker 共用同一 hook。
		if time.Duration(s.sweepInterval.Load()) > 0 {
			s.runTaskSweepHook()
		}
		var logged time.Duration
		for {
			cur := time.Duration(s.sweepInterval.Load())
			// 人味化抖动：间隔在 ±frac×interval 内偏移（每轮重取），不再精确固定
			// 间隔打卡。基准间隔不变（热改/暂停语义不受影响）。见 humanize.go。
			delay := cur + periodicJitter(cur, s.periodicJitterFor(true), "sweep")
			if delay < 0 {
				delay = 0
			}
			if cur != logged {
				log.Printf("scheduler: 任务补领清扫每 %s（暂停中显示 0s）", cur)
				logged = cur
			}
			if cur <= 0 {
				// 被热改暂停：等重排通知（重新启用时唤醒）或退出。
				select {
				case <-ctx.Done():
					return
				case <-s.rearmSweep:
					continue
				}
			}
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.rearmSweep:
				timer.Stop() // 间隔已变：立刻按新值重算
			case <-timer.C:
				s.runTaskSweepHook()
			}
		}
	}()
}

// RunTaskSweepNow 立刻跑一轮任务补领清扫（手动触发/测试用）。
func (s *Scheduler) RunTaskSweepNow() {
	s.runTaskSweepHook()
}

// runTaskSweepHook 取当前 hook 并执行；hook 为 nil（panel 尚未接线）时跳过。
// 启动首轮、ticker 每轮与手动触发共用同一入口，避免三处各写一遍加锁逻辑。
func (s *Scheduler) runTaskSweepHook() {
	s.schedMu.Lock()
	hook := s.cfg.TaskSweepHook
	s.schedMu.Unlock()
	if hook != nil {
		hook()
	}
}

// SetTaskSweepHook 挂载/替换任务补领清扫回调（panel 构造晚于 scheduler，事后接线）。
func (s *Scheduler) SetTaskSweepHook(fn func()) {
	s.schedMu.Lock()
	s.cfg.TaskSweepHook = fn
	s.schedMu.Unlock()
}

// SetTaskSweepInterval 热改任务补领清扫间隔；<=0 表示暂停循环（面板关闭该开关时）。
func (s *Scheduler) SetTaskSweepInterval(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.sweepInterval.Store(int64(d))
	poke(s.rearmSweep)
}

// SetBalanceInterval 热改余额刷新间隔；<=0 表示暂停循环（面板关闭该开关时）。
func (s *Scheduler) SetBalanceInterval(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.balanceInterval.Store(int64(d))
	poke(s.rearmBalance)
}

// BalanceInterval 当前余额后台刷新间隔（0=暂停）。面板 overview 据此告诉用户
// 「到期提醒」卡片的数据节奏，而不是让 5 秒界面轮询冒充数据新鲜度。
func (s *Scheduler) BalanceInterval() time.Duration {
	return time.Duration(s.balanceInterval.Load())
}

// BalanceRefreshedAt 最近一次后台余额刷新的完成时刻（零值 = 尚未跑过）。
func (s *Scheduler) BalanceRefreshedAt() time.Time {
	if v := s.lastBalanceRefresh.Load(); v != 0 {
		return time.Unix(0, v)
	}
	return time.Time{}
}
