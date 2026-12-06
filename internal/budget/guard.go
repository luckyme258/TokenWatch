// Package budget 是请求发出前的闸门：先看锁，再看钱，最后才决定降不降级。
//
// 降级阶梯（DESIGN §8.3，顺序固定、不许越级）：
//
//	-1 LockedPeak     高峰锁定：请求根本不进预算判定，先要密码
//	 0 None           正常发
//	 1 DropMap        repo map 预算 → 0
//	 2 ShrinkHistory  历史压到最近 3 轮
//	 3 SingleModel    双模型退化为单次 edit 调用（plan 那笔省掉）
//	 4 Reject         仍超限 → 不发请求
//
// 三个设计取舍：
//  1. **估算是保守的**：预检时还不知道缓存命中率，输入一律按"未命中"计价，
//     宁可提前降级，也不让账单在请求发出后才超限。
//  2. **降级是累积的**：L2 包含 L1 的效果，L3 包含 L1+L2。逐档叠加才叫"按序尝试"，
//     否则从 L1 跳到 L3 等于跳过了两级。
//  3. **锁优先于预算**：锁是人的决定（我这轮要不要花钱），预算是钱的限制（还能花多少）。
//     锁住了就不该再去算降级方案——那会给出一个"降级后就能发"的错误暗示。
package budget

import (
	"fmt"
	"time"

	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/ledger"
	"github.com/luckyme258/tokenwatch/internal/pricing"
)

// Level 是降级阶梯的档位。
type Level int

const (
	LevelLocked        Level = -1
	LevelNone          Level = 0
	LevelDropMap       Level = 1
	LevelShrinkHistory Level = 2
	LevelSingleModel   Level = 3
	LevelReject        Level = 4
)

func (l Level) String() string {
	switch l {
	case LevelLocked:
		return "高峰锁"
	case LevelNone:
		return "正常"
	case LevelDropMap:
		return "砍地图"
	case LevelShrinkHistory:
		return "压历史"
	case LevelSingleModel:
		return "单模型"
	case LevelReject:
		return "拒发"
	}
	return "未知"
}

// ladder 是固定顺序。加档只能往中间插，不能改已有顺序——顺序变了，用户的行为预期就变了。
var ladder = []Level{LevelNone, LevelDropMap, LevelShrinkHistory, LevelSingleModel}

// Estimate 是本轮请求发出前的估算（token 维度）。
type Estimate struct {
	Model   string
	Prompt  int // 全部输入 token
	Output  int // 预计输出
	Map     int // 其中来自 repo map 的部分（第 1 档砍它）
	History int // 其中来自历史对话的部分（第 2 档压它）
	Turns   int // 历史轮数，用于"压到最近 3 轮"
}

// Decision 是闸门的结论。
type Decision struct {
	Allow    bool
	Locked   bool
	Level    Level
	Estimate Estimate // 降级后的估算；上层应按它去组上下文
	Cost     float64  // 本轮预计花费（降级后）
	DayCost  float64  // 今日已花（不含本轮）
	DayRatio float64  // (今日已花 + 本轮) / 日上限
	Currency string
	Peak     bool
	Assumed  bool // 时段判定是否因缺当年节假日表而降级为"假定"
	Reason   string
}

// Options 是构造 Guard 的全部输入。
type Options struct {
	Config   config.Config
	Table    *pricing.Table    // 为空用 pricing.Default()
	Holidays *pricing.Holidays // 为空用 pricing.HolidaysDefault()
	Ledger   *ledger.Ledger    // 为空用 ledger.Open("")
	Now      func() time.Time  // 为空用 time.Now（测试注入时钟）
	TTY      bool              // 是否交互终端；false 时不给解锁入口
}

// Guard 是"先锁后钱"的闸门。它不持有 provider，所以天然无法自己发请求。
type Guard struct {
	cfg      config.Config
	tbl      *pricing.Table
	holidays *pricing.Holidays
	led      *ledger.Ledger
	now      func() time.Time
	tty      bool
	lock     *Lock
}

// New 构造闸门，缺省项填默认值。
func New(o Options) *Guard {
	g := &Guard{
		cfg:      o.Config,
		tbl:      o.Table,
		holidays: o.Holidays,
		led:      o.Ledger,
		now:      o.Now,
		tty:      o.TTY,
	}
	if g.tbl == nil {
		g.tbl = pricing.For(g.cfg.Active)
	}
	if g.holidays == nil {
		g.holidays = pricing.HolidaysDefault()
	}
	if g.led == nil {
		g.led = ledger.Open("")
	}
	if g.now == nil {
		g.now = time.Now
	}
	g.lock = NewLock(g.cfg.OverridePassword)
	return g
}

// Lock 暴露锁状态（文案与测试用）。
func (g *Guard) Lock() *Lock { return g.lock }

// Ledger 暴露账本（/cost 用）。
func (g *Guard) Ledger() *ledger.Ledger { return g.led }

// Config 返回生效配置。
func (g *Guard) Config() config.Config { return g.cfg }

// Now 返回闸门使用的时钟。
func (g *Guard) Now() time.Time { return g.now() }

// Window 返回当前时段判定。
func (g *Guard) Window() pricing.Window { return pricing.At(g.now(), g.holidays) }

// Preflight 判定这轮能不能发、以哪一档发。
//
// 顺序是硬约定：锁 → 预算逐档 → 拒发。任何一步都不许跳过。
func (g *Guard) Preflight(est Estimate) (Decision, error) {
	now := g.now()
	w := pricing.At(now, g.holidays)

	agg, err := g.led.Sum(dayStart(now), g.currency())
	if err != nil {
		return Decision{}, err
	}

	d := Decision{Currency: g.currency(), Peak: w.Peak, DayCost: agg.Cost, Assumed: w.Assumed}

	// 锁在最前面：锁住时不算降级方案，避免"降级后就能发"的误导。
	// 平价模型（峰谷同价）跳过锁：锁它不是省钱，是白拦人。
	model := est.Model
	if model == "" {
		model = g.cfg.Model.Edit
	}
	if w.Peak && g.cfg.PeakLock && g.tbl.TimeVarying(model, g.currency()) && !g.lock.Active(now) {
		d.Locked = true
		d.Level = LevelLocked
		if pe, cerr := g.cost(est, now); cerr == nil {
			d.Cost = pe.Cost
		}
		d.Reason = fmt.Sprintf("高峰时段，%s 恢复空闲价", humanShort(w.Next.Sub(now)))
		if g.lock.Blocked() {
			d.Reason += "；本会话解锁次数已用尽"
		}
		return d, nil
	}

	if est.Model == "" {
		est.Model = g.cfg.Model.Edit
	}
	if est.Output > g.cfg.MaxOutTokens {
		est.Output = g.cfg.MaxOutTokens
	}

	var last pricing.Estimate
	var why string
	for _, lv := range ladder {
		cur := degradeTo(lv, est, g.cfg)
		pe, cerr := g.cost(cur, now)
		if cerr != nil {
			return d, cerr
		}
		last = pe
		ok, reason := g.check(cur, pe.Cost, agg)
		if ok {
			d.Allow = true
			d.Level = lv
			d.Estimate = cur
			d.Cost = pe.Cost
			d.Assumed = pe.Assumed
			d.DayRatio = ratio(agg.Cost+pe.Cost, g.cfg.MaxCostPerDay)
			d.Reason = fmt.Sprintf("%s档，本轮约 %s", levelLabel(lv), g.money(pe.Cost))
			return d, nil
		}
		why = reason
	}

	d.Allow = false
	d.Level = LevelReject
	d.Cost = last.Cost
	d.DayRatio = ratio(agg.Cost+last.Cost, g.cfg.MaxCostPerDay)
	d.Reason = why
	return d, nil
}

// Unlock 在交互终端里用密码解锁，有效期到当前时段切换。
func (g *Guard) Unlock(password string) (UnlockResult, pricing.Window) {
	now := g.now()
	w := pricing.At(now, g.holidays)
	if !g.tty {
		return UnlockNoTTY, w
	}
	return g.lock.TryUnlock(now, password, w.Next), w
}

// ForceUnlock 给 --peak-override 用：不需要 TTY，但密码与次数限制照旧。
func (g *Guard) ForceUnlock(password string) (UnlockResult, pricing.Window) {
	now := g.now()
	w := pricing.At(now, g.holidays)
	return g.lock.TryUnlock(now, password, w.Next), w
}

// Commit 记一笔账。这是"发完请求之后"的唯一写入口。
func (g *Guard) Commit(r ledger.Record) error {
	if r.Currency == "" {
		r.Currency = g.currency()
	}
	if r.TS.IsZero() {
		r.TS = g.now()
	}
	return g.led.Append(r)
}

// cost 估算一轮费用。预检阶段一律按"输入全未命中"算：宁可高估，也不让账单在事后超限。
func (g *Guard) cost(est Estimate, now time.Time) (pricing.Estimate, error) {
	return pricing.Cost(g.tbl, g.holidays, est.Model, g.currency(), pricing.Tokens{
		Miss: est.Prompt,
		Out:  est.Output,
	}, now)
}

// check 判断某一档是否同时满足单轮、日费用、日 token 三个限制；
// 不满足时返回一句能直接给人看的原因（拒发文案要用它，而不是笼统说"超了"）。
func (g *Guard) check(est Estimate, cost float64, agg ledger.Aggregate) (bool, string) {
	if est.Prompt+est.Output > g.cfg.MaxTokensPerTurn {
		return false, fmt.Sprintf("即使降到最后，单轮也要 %d token，超出单轮上限 %d",
			est.Prompt+est.Output, g.cfg.MaxTokensPerTurn)
	}
	if agg.Cost+cost > g.cfg.MaxCostPerDay {
		return false, fmt.Sprintf("今日已花 %s（%d%%），本轮最省也要 %s，超出 %s/天",
			g.money(agg.Cost), int(ratio(agg.Cost, g.cfg.MaxCostPerDay)*100),
			g.money(cost), g.money(g.cfg.MaxCostPerDay))
	}
	if used := agg.Prompt + agg.Completion + est.Prompt + est.Output; used > g.cfg.MaxTokensPerDay {
		return false, fmt.Sprintf("今日已用 %d token，本轮再加 %d 会超出 %d/天",
			agg.Prompt+agg.Completion, est.Prompt+est.Output, g.cfg.MaxTokensPerDay)
	}
	return true, ""
}

// degradeTo 返回降到 lv 档之后的估算。**累积**：高档包含低档的全部效果。
func degradeTo(lv Level, est Estimate, cfg config.Config) Estimate {
	out := est
	cut := func(n int) {
		out.Prompt -= n
		if out.Prompt < 0 {
			out.Prompt = 0
		}
	}

	if lv >= LevelDropMap {
		cut(out.Map)
		out.Map = 0
	}
	if lv >= LevelShrinkHistory {
		keep := est.History
		if est.Turns > 3 {
			keep = est.History / est.Turns * 3
		}
		cut(est.History - keep)
		out.History = keep
	}
	if lv >= LevelSingleModel {
		// 双模型退化为单次 edit 调用：省掉 plan 那一笔，且 edit 模型更便宜。
		out.Model = cfg.Model.Edit
	}
	return out
}

func levelLabel(l Level) string {
	switch l {
	case LevelNone:
		return "正常"
	case LevelDropMap:
		return "已砍地图的"
	case LevelShrinkHistory:
		return "已压历史的"
	case LevelSingleModel:
		return "单模型的"
	}
	return "拒发"
}

// dayStart 返回北京时间当天零点。日额度按"北京时间的自然日"重置，
// 而不是按 UTC 或按"最近 24 小时"——用户看的是日历。
func dayStart(t time.Time) time.Time {
	bj := t.In(pricing.Beijing)
	return time.Date(bj.Year(), bj.Month(), bj.Day(), 0, 0, 0, 0, pricing.Beijing)
}

// currency 是当前生效的计价币种（按 provider 决定，不做汇率折算）。
func (g *Guard) currency() string { return g.cfg.ActiveCurrency() }

func (g *Guard) money(v float64) string { return pricing.Money(g.currency(), v) }

func ratio(v, max float64) float64 {
	if max <= 0 {
		return 0
	}
	return v / max
}

func humanShort(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	switch {
	case d < time.Minute:
		return "不到 1 分钟"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时 %d 分钟", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d 天 %d 小时", int(d.Hours())/24, int(d.Hours())%24)
}
