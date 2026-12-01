// Package cli 是 REPL 与会话：把"用户说一句话"变成"一次经过闸门的请求"。
//
// 一条硬约束（DESIGN §7.3）：**cli 不许直接调 provider 发请求**。
// 所有请求必须走 session → budget.Preflight → provider 这条线，
// 否则高峰锁与预算护栏会被绕过——这是"卖点被自己绕过"的典型死法。
// 本包因此把 Submit 写成唯一出口：命令只改状态（加文件、切模型、解锁），不改流程。
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/luckyme258/tokenwatch/internal/budget"
	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/ledger"
	"github.com/luckyme258/tokenwatch/internal/llm"
	"github.com/luckyme258/tokenwatch/internal/pricing"
	"github.com/luckyme258/tokenwatch/internal/provider"
	"github.com/luckyme258/tokenwatch/internal/tokens"
)

// Options 是构造会话的全部输入。测试靠它注入时钟、假 provider 与非 TTY。
type Options struct {
	Config  config.Config
	Guard   *budget.Guard
	Client  provider.Provider
	Encoder *tokens.O200K
	In      io.Reader
	Out     io.Writer
	Err     io.Writer
	TTY     bool
	DryRun  bool
	Now     func() time.Time
	Session string // 会话标识（写账本用）
	Version string
}

// Session 是一个交互会话的全部状态。
//
// 只存"用户改得动"的东西：chat files、历史、当前模型。账面数据一律从账本读，不在内存里存副本——
// 内存里的累计数一旦与文件不一致，就会变成"看起来省了钱"的假账。
type Session struct {
	cfg    config.Config
	guard  *budget.Guard
	client provider.Provider
	enc    *tokens.O200K
	in     io.Reader
	out    io.Writer
	errw   io.Writer
	tty    bool
	dryRun bool
	now    func() time.Time

	version string
	session string
	model   string
	turn    int

	files   map[string]string
	history []llm.Message

	tbl *pricing.Table
	hol *pricing.Holidays

	last lastTurn
}

type lastTurn struct {
	decision budget.Decision
	stats    tokenStats
	done     bool
}

// tokenStats 是 /tokens 要打印的明细。
type tokenStats struct {
	System   int
	Files    int
	History  int
	Question int
}

func (t tokenStats) Total() int { return t.System + t.Files + t.History + t.Question }

// New 构造会话。
func New(o Options) (*Session, error) {
	if o.Client == nil {
		return nil, fmt.Errorf("cli: 缺少 provider")
	}
	enc := o.Encoder
	if enc == nil {
		var err error
		if enc, err = tokens.Default(); err != nil {
			return nil, err
		}
	}
	s := &Session{
		cfg:     o.Config,
		guard:   o.Guard,
		client:  o.Client,
		enc:     enc,
		in:      o.In,
		out:     o.Out,
		errw:    o.Err,
		tty:     o.TTY,
		dryRun:  o.DryRun,
		now:     o.Now,
		version: o.Version,
		session: o.Session,
		model:   o.Config.Model.Edit,
		files:   map[string]string{},
		tbl:     pricing.Default(),
		hol:     pricing.HolidaysDefault(),
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.guard == nil {
		s.guard = budget.New(budget.Options{Config: o.Config, Now: s.now, TTY: o.TTY})
	}
	if s.session == "" {
		s.session = fmt.Sprintf("%d", os.Getpid())
	}
	return s, nil
}

// systemPrompt 是稳定前缀的第一段。它必须**逐字节稳定**：一旦按轮次拼接时间戳、
// 会话 id 之类会变的东西，缓存命中率立刻归零（DESIGN §5.1）。
const systemPrompt = `你是 tokenwatch 的编码助手。回答用中文，直接给结论与可执行的命令，不写客套话。
用户在一个自带账单的终端里工作：每轮请求都会计价、记账，高峰期会被拦住。所以：
- 不要为了“更稳妥”而建议把一件事拆成多轮请求，那要多付几遍固定成本。
- 不确定就说不确定，并指出需要看哪个文件/命令，而不是猜。
- 代码改动给最小可行的片段，不要重贴整文件。`

// systemMessage 组装 system 段：固定提示 + chat files（按路径排序，保证前缀稳定）。
func (s *Session) systemMessage() string {
	if len(s.files) == 0 {
		return systemPrompt
	}
	paths := make([]string, 0, len(s.files))
	for p := range s.files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b strings.Builder
	b.WriteString(systemPrompt)
	b.WriteString("\n\n当前上下文文件（用户用 /add 指定）：\n")
	for _, p := range paths {
		b.WriteString("\n--- ")
		b.WriteString(p)
		b.WriteString("\n")
		b.WriteString(s.files[p])
		if !strings.HasSuffix(s.files[p], "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}

// buildMessages 组装整轮 payload。keepTurns <= 0 表示历史全带。
func (s *Session) buildMessages(question string, keepTurns int) []llm.Message {
	msgs := []llm.Message{{Role: llm.RoleSystem, Content: s.systemMessage()}}
	hist := s.history
	if keepTurns > 0 && len(hist) > keepTurns*2 {
		hist = hist[len(hist)-keepTurns*2:]
	}
	msgs = append(msgs, hist...)
	msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: question})
	return msgs
}

// count 估算各类 token，供预检与 /tokens 使用。
func (s *Session) count(question string) tokenStats {
	sys := s.enc.Count(systemPrompt)
	var files int
	for _, c := range s.files {
		files += s.enc.Count(c)
	}
	hist := s.enc.CountMessages(s.history)
	return tokenStats{
		System:   sys,
		Files:    files,
		History:  hist,
		Question: s.enc.Count(question),
	}
}

// Submit 是唯一发请求的出口：锁 → 预算 → 降级 → 请求 → 记账。
func (s *Session) Submit(ctx context.Context, question string) {
	question = strings.TrimSpace(question)
	if question == "" {
		return
	}
	now := s.now()
	stats := s.count(question)
	histTokens := stats.History
	est := budget.Estimate{
		Model:   s.model,
		Prompt:  stats.Total(),
		Output:  s.cfg.MaxOutTokens,
		History: histTokens,
		Turns:   len(s.history) / 2,
	}
	d, err := s.guard.Preflight(est)
	if err != nil {
		fmt.Fprintf(s.errw, "✗ 预检失败：%v（未发请求）\n", err)
		return
	}
	s.last = lastTurn{decision: d, stats: stats, done: true}

	if d.Locked {
		s.printLocked(now, d)
		return
	}
	if !d.Allow {
		fmt.Fprintf(s.out, "⛔ %s\n", d.Reason)
		fmt.Fprintln(s.out, "   没发请求、没扣费：/cost 看今日花费，等明天或调 config 的 max_cost_per_day")
		return
	}

	// 降级要落到 payload 上，不能只落在数字上：说砍了历史就必须真的砍。
	keepTurns := 0
	if d.Level >= budget.LevelShrinkHistory {
		keepTurns = 3
	}
	model := s.model
	if d.Level >= budget.LevelSingleModel {
		model = s.cfg.Model.Edit
	}
	msgs := s.buildMessages(question, keepTurns)

	if d.Level != budget.LevelNone {
		fmt.Fprintf(s.out, "↘ 降级 %s：本轮估 %s\n", d.Level, s.money(d.Cost))
	}

	req := llm.Request{
		Model:     model,
		Messages:  msgs,
		MaxTokens: s.cfg.MaxOutTokens,
		Stream:    true,
		Thinking:  llm.ThinkingDisabled, // DeepSeek 默认 enabled，不显式关等于每轮白买思维链
	}

	var content strings.Builder
	reasoning := 0
	resp, err := s.client.Stream(ctx, req, func(dl llm.Delta) {
		if dl.Reasoning != "" {
			reasoning += s.enc.Count(dl.Reasoning)
			if s.tty {
				fmt.Fprintf(s.out, "\x1b[2m%s\x1b[0m", dl.Reasoning)
			}
		}
		if dl.Content != "" {
			content.WriteString(dl.Content)
			fmt.Fprint(s.out, dl.Content)
		}
	})
	fmt.Fprintln(s.out)
	if err != nil {
		// 失败不记账：没有 usage 就没有金额，编一个金额写进账本比不写更糟。
		fmt.Fprintf(s.errw, "✗ 请求失败：%v（未记账）\n", err)
		return
	}

	usage := resp.Usage
	if usage.Prompt <= 0 {
		// provider 没给 usage 时用本地 BPE 计数兜底，并按"全未命中"计价（宁可高估）。
		usage.Prompt = s.enc.CountMessages(msgs)
		usage.CacheMiss = usage.Prompt
		resp.UsageSource = llm.UsageEstimated
	}
	if usage.Completion <= 0 {
		usage.Completion = s.enc.Count(resp.Content)
	}
	if usage.Reasoning == 0 {
		usage.Reasoning = reasoning
	}

	cost, cerr := pricing.Cost(s.tbl, s.hol, model, s.cfg.Currency,
		pricing.Tokens{Hit: usage.CacheHit, Miss: usage.CacheMiss, Out: usage.Completion}, now)
	if cerr != nil {
		// 计价失败不记账：账本里出现一条 0 元的真请求，会让后端所有统计失真。
		fmt.Fprintf(s.errw, "✗ 计价失败：%v（未记账，请联系维护者）\n", cerr)
		s.history = append(s.history, llm.Message{Role: llm.RoleUser, Content: question},
			llm.Message{Role: llm.RoleAssistant, Content: resp.Content})
		return
	}

	s.turn++
	rec := ledger.Record{
		TS:         now,
		Session:    s.session,
		Turn:       s.turn,
		Phase:      "chat",
		Model:      model,
		Prompt:     usage.Prompt,
		CacheHit:   usage.CacheHit,
		CacheMiss:  usage.CacheMiss,
		Completion: usage.Completion,
		Reasoning:  usage.Reasoning,
		Source:     ledger.SourceOf(resp.UsageSource),
		Peak:       d.Peak,
		Currency:   s.cfg.Currency,
		Cost:       cost.Cost,
		Override:   d.Peak && s.guard.Lock().Active(now),
		Assumed:    cost.Assumed,
		Note:       s.note(resp.UsageSource, d.Level),
	}
	if err := s.guard.Commit(rec); err != nil {
		fmt.Fprintf(s.errw, "✗ 记账失败：%v（这轮钱已经花了，账本却没记上，请检查磁盘）\n", err)
	}

	s.history = append(s.history,
		llm.Message{Role: llm.RoleUser, Content: question},
		llm.Message{Role: llm.RoleAssistant, Content: resp.Content},
	)

	fmt.Fprintf(s.out, "  %s · 今日 %s\n\n",
		s.summaryLine(rec, usage, cost), s.todayLine())
}

// note 把"这轮有什么不对"写进账本，事后能看出来。
func (s *Session) note(src llm.UsageSource, lv budget.Level) string {
	var parts []string
	if s.dryRun {
		parts = append(parts, "dry-run 假请求，未连网络")
	}
	if src != llm.UsageReported {
		parts = append(parts, "usage 来自本地估算")
	}
	if lv != budget.LevelNone {
		parts = append(parts, "降级 "+lv.String())
	}
	return strings.Join(parts, "；")
}
