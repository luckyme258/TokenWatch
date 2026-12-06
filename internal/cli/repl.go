package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/luckyme258/tokenwatch/internal/budget"
	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/ledger"
	"github.com/luckyme258/tokenwatch/internal/llm"
	"github.com/luckyme258/tokenwatch/internal/pricing"
)

// maxFileBytes 是单个 chat file 的上限。1MiB 文本约 25 万 token，
// 已经超过整个日额度能买的量；再加就是让用户一轮撞上限。
const maxFileBytes = 1 << 20

var commandList = []string{
	"/add", "/drop", "/ls", "/tokens", "/map", "/price", "/cost",
	"/diff", "/undo", "/auto", "/run", "/unlock", "/model", "/clear", "/help", "/exit",
}

// Run 跑 REPL 主循环。EOF 与 /exit 都算正常退出。
func (s *Session) Run(ctx context.Context) error {
	s.banner()
	if s.rd == nil {
		s.rd = bufio.NewReaderSize(s.in, 4<<20)
	}
	for {
		if s.tty {
			fmt.Fprint(s.out, "› ")
		}
		raw, err := s.rd.ReadString('\n')
		if err != nil && raw == "" {
			fmt.Fprintln(s.out)
			return nil
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			if err != nil {
				return nil
			}
			continue
		}
		if strings.HasPrefix(line, "/") {
			if quit := s.command(ctx, line); quit {
				return nil
			}
			continue
		}
		s.Submit(ctx, line)
	}
}

func (s *Session) banner() {
	mode := "真实请求"
	if s.dryRun {
		mode = "dry-run 假 provider（不发任何网络请求，账本写 " + s.guard.Ledger().FilePath() + "）"
	}
	fmt.Fprintf(s.out, "tw %s · %s\n", s.version, mode)
	fmt.Fprintf(s.out, "会话 %s · 模型 %s · 密码 %s\n", s.session, s.model, maskPassword(s.cfg))
	fmt.Fprintln(s.out, "直接输入问题；/help 看命令，/exit 退出")
	if s.cfg.UsingDefaultPassword() {
		fmt.Fprintln(s.out, "提示  解锁密码仍是默认 1111，建议改掉（config.toml 的 override_password）")
	}
	fmt.Fprintln(s.out)
}

// command 处理一条 / 开头的命令，返回 true 表示退出。
func (s *Session) command(ctx context.Context, line string) bool {
	fields := strings.Fields(line)
	name := strings.ToLower(fields[0])
	args := fields[1:]

	switch name {
	case "/help", "/?":
		s.help()
	case "/exit", "/quit", "/q":
		fmt.Fprintln(s.out, "再见。")
		return true
	case "/add":
		s.cmdAdd(args)
	case "/drop":
		s.cmdDrop(args)
	case "/ls":
		s.cmdLS()
	case "/tokens":
		s.cmdTokens()
	case "/map":
		s.cmdMap(args)
	case "/diff":
		s.cmdDiff()
	case "/undo":
		s.cmdUndo()
	case "/auto":
		s.cmdAuto(args)
	case "/run":
		s.cmdRun(ctx, args)
	case "/price":
		s.cmdPrice()
	case "/cost":
		s.cmdCost(args)
	case "/unlock":
		s.cmdUnlock(args)
	case "/model":
		s.cmdModel(args)
	case "/clear":
		s.history = nil
		s.files = map[string]string{}
		s.turn = 0
		fmt.Fprintln(s.out, "会话已清空（历史与 chat files 都丢了；账本不动）")
	default:
		fmt.Fprintf(s.errw, "未知命令 %s%s\n", name, suggest(name))
	}
	return false
}

func (s *Session) help() {
	fmt.Fprintln(s.out, `可用命令：
  /add <path...>      加入 chat files（支持 glob，单文件 ≤1MiB）
  /drop <path...>     移出 chat files
  /ls                 列出 chat files 与各自 token
  /tokens             本轮待发消息的 token 明细
  /map [--budget N]   当前仓库地图与它实际占的 token
  /diff               最近一次的改动 diff（待应用或已应用）
  /undo               回退最近一次应用的编辑（只留一层快照）
  /auto [on|off]      编辑是否跳过 y/N 确认（默认 off）
  /run                跑校验探针（编译/类型检查），判断改动坏没坏
  /run <命令>         跑白名单命令（go / npm / python / cargo / make…）
  /run --fix          把上次校验失败的输出交给模型再改一轮
  /price              当前时段、牌价、锁定状态
  /cost [--all]       账本汇总（今日 / 全部）
  /unlock <密码>      高峰解锁（有效到当前时段切换；输错 3 次本会话放弃）
  /model flash|pro    切换当前模型
  /clear              清空会话（历史 + chat files）
  /exit               退出`)
}

func (s *Session) cmdAdd(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(s.errw, "用法: /add <path...>（支持 glob，如 src/*.go）")
		return
	}
	for _, pat := range args {
		matches, err := filepath.Glob(pat)
		if err != nil {
			fmt.Fprintf(s.errw, "✗ %s: %v\n", pat, err)
			continue
		}
		if len(matches) == 0 {
			if _, serr := os.Stat(pat); serr != nil {
				fmt.Fprintf(s.errw, "✗ 没有匹配的文件：%s\n", pat)
				continue
			}
			matches = []string{pat}
		}
		for _, m := range matches {
			fi, serr := os.Stat(m)
			if serr != nil {
				fmt.Fprintf(s.errw, "✗ %s: %v\n", m, serr)
				continue
			}
			if fi.IsDir() {
				fmt.Fprintf(s.errw, "✗ %s 是目录，暂不支持递归（自己用 glob）\n", m)
				continue
			}
			if fi.Size() > maxFileBytes {
				fmt.Fprintf(s.errw, "✗ %s 有 %d 字节，超过 1MiB 上限：加进去一轮就撞预算\n", m, fi.Size())
				continue
			}
			data, rerr := os.ReadFile(m)
			if rerr != nil {
				fmt.Fprintf(s.errw, "✗ %s: %v\n", m, rerr)
				continue
			}
			s.files[m] = string(data)
			fmt.Fprintf(s.out, "＋ %s（%d token）\n", m, s.enc.Count(string(data)))
		}
	}
}

func (s *Session) cmdDrop(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(s.errw, "用法: /drop <path...>")
		return
	}
	for _, pat := range args {
		matches, _ := filepath.Glob(pat)
		if len(matches) == 0 {
			matches = []string{pat}
		}
		for _, m := range matches {
			if _, ok := s.files[m]; ok {
				delete(s.files, m)
				fmt.Fprintf(s.out, "－ %s\n", m)
				continue
			}
			fmt.Fprintf(s.errw, "✗ 不在 chat files 里：%s\n", m)
		}
	}
}

func (s *Session) cmdLS() {
	if len(s.files) == 0 {
		fmt.Fprintln(s.out, "还没有 /add 任何文件")
		return
	}
	paths := make([]string, 0, len(s.files))
	total := 0
	for p, c := range s.files {
		paths = append(paths, p)
		total += s.enc.Count(c)
	}
	sort.Strings(paths)
	for _, p := range paths {
		fmt.Fprintf(s.out, "  %-48s %6d token\n", p, s.enc.Count(s.files[p]))
	}
	fmt.Fprintf(s.out, "  合计 %d token\n", total)
}

func (s *Session) cmdTokens() {
	// 永远按当前状态重算：用户刚 /add 了文件，看到的就该是加完之后的数量，
	// 而不是上一轮开工前的快照。
	stats := s.count("", true)
	prefix := "≈" // 分段计数之和不等于整包计数（每条消息有固定开销），所以标"约"
	fmt.Fprintln(s.out, "本轮待发消息的 token 明细：")
	fmt.Fprintf(s.out, "  system 提示   %s%d\n", prefix, stats.System)
	fmt.Fprintf(s.out, "  chat files    %s%d（%d 个文件）\n", prefix, stats.Files, len(s.files))
	fmt.Fprintf(s.out, "  仓库地图      %s%d（%d 个文件，预算 %d）\n", prefix, stats.Map, s.mapNodes, s.cfg.MapTokens)
	// 空历史下 CountMessages 仍会给出固定开销的几 token，写成 0 更不容易让人误会
	histTok := stats.History
	if len(s.history) == 0 {
		histTok = 0
	}
	fmt.Fprintf(s.out, "  历史          %s%d（%d 轮）\n", prefix, histTok, len(s.history)/2)
	fmt.Fprintf(s.out, "  本轮问题      %s%d\n", prefix, stats.Question)
	if s.last.done {
		fmt.Fprintf(s.out, "  上一轮整包    %d（预检判档：%s）\n", s.last.decision.Estimate.Prompt, s.last.decision.Level)
	}
}

// cmdMap 打印仓库地图。--budget 只影响这次预览，不改配置——
// 试算"预算加大能多看到多少"应该是免费且无副作用的。
func (s *Session) cmdMap(args []string) {
	budget := s.cfg.MapTokens
	for i := 0; i < len(args); i++ {
		if args[i] == "--budget" {
			if i+1 >= len(args) {
				fmt.Fprintln(s.errw, "用法: /map [--budget N]")
				return
			}
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n <= 0 {
				fmt.Fprintf(s.errw, "✗ --budget 要正整数，收到 %q\n", args[i+1])
				return
			}
			budget = n
			i++
			continue
		}
		fmt.Fprintf(s.errw, "✗ 未知参数 %q（用法 /map [--budget N]）\n", args[i])
		return
	}

	s.buildMap("", budget)
	text, tokens, nodes, note := s.MapInfo()
	if note != "" && text == "" {
		fmt.Fprintln(s.out, note)
		return
	}
	if text == "" {
		fmt.Fprintf(s.out, "地图为空（预算 %d）\n", budget)
		return
	}
	fmt.Fprintf(s.out, "仓库 %s · %d 个文件 · %d / %d token\n\n", s.root, nodes, tokens, budget)
	fmt.Fprint(s.out, text)
}

func (s *Session) cmdPrice() {
	now := s.now()
	w := pricing.At(now, s.hol)
	fmt.Fprintf(s.out, "时刻  %s（北京时间）\n", w.Now.Format("2006-01-02 15:04"))
	// 平价 provider 没有峰谷，别把 DeepSeek 的时段概念套到它头上。
	flat := !s.tbl.TimeVarying(s.model, s.cfg.ActiveCurrency())
	if flat {
		fmt.Fprintf(s.out, "时段  平价（%s 不分峰谷，高峰锁不生效）\n", s.cfg.Active)
	} else if w.Peak {
		fmt.Fprintf(s.out, "时段  高峰 · %s后转空闲（%s）\n", humanShort(w.Next.Sub(w.Now)), w.Next.Format("15:04"))
	} else {
		fmt.Fprintf(s.out, "时段  空闲 · %s后转高峰（%s）\n", humanShort(w.Next.Sub(w.Now)), w.Next.Format("01-02 15:04"))
	}
	switch {
	case flat:
		fmt.Fprintln(s.out, "锁定  不适用（平价，锁住也省不到钱）")
	case !s.cfg.PeakLock:
		fmt.Fprintln(s.out, "锁定  未启用（peak_lock=false，只提示差价）")
	case w.Peak && s.guard.Lock().Active(now):
		fmt.Fprintf(s.out, "锁定  已解锁，有效到 %s\n", s.guard.Lock().Until().In(pricing.Beijing).Format("15:04"))
	case w.Peak:
		fmt.Fprintln(s.out, "锁定  已锁（/unlock <密码> 放行）")
	default:
		fmt.Fprintln(s.out, "锁定  未锁（进高峰后自动锁）")
	}
	prefixed := "空闲"
	if w.Peak {
		prefixed = "高峰"
	}
	if flat {
		prefixed = "平价"
	}
	fmt.Fprintf(s.out, "费率（%s，%s档，每百万 token）\n", s.cfg.ActiveCurrency(), prefixed)
	for _, name := range s.tbl.Names() {
		rate, ok := s.tbl.Rate(name, s.cfg.ActiveCurrency(), w.Peak)
		if !ok {
			continue
		}
		fmt.Fprintf(s.out, "  %-16s 命中 %-6g 未命中 %-6g 输出 %g\n", name, rate.Hit, rate.Miss, rate.Out)
	}
	if s.tbl.Stale(now) {
		fmt.Fprintf(s.out, "注意  牌价已 %d 天没核对\n", int(s.tbl.Age(now).Hours()/24))
	}
}

func (s *Session) cmdCost(args []string) {
	all := false
	for _, a := range args {
		switch a {
		case "--all", "-a":
			all = true
		case "today":
		default:
			fmt.Fprintf(s.errw, "✗ 未知参数 %q（用法 /cost [today|--all]）\n", a)
			return
		}
	}
	var since time.Time
	if !all {
		since = dayStart(s.now())
	}
	agg, err := s.guard.Ledger().Sum(since, s.cfg.ActiveCurrency())
	if err != nil {
		fmt.Fprintf(s.errw, "✗ 读账本失败：%v\n", err)
		return
	}
	scope := "今天"
	if all {
		scope = "全部"
	}
	pct := 0
	if s.cfg.MaxCostPerDay > 0 {
		pct = int(agg.Cost / s.cfg.MaxCostPerDay * 100)
	}
	if all {
		// 全部历史没有"今日额度"可言，别拿日上限去比总量。
		fmt.Fprintf(s.out, "%s花费  %s\n", scope, s.money(agg.Cost))
	} else {
		fmt.Fprintf(s.out, "%s花费  %s / %s（%d%%）\n", scope,
			s.money(agg.Cost), s.money(s.cfg.MaxCostPerDay), pct)
	}
	fmt.Fprintf(s.out, "轮次    %d（其中 %d 是估算）\n", agg.Turns, agg.Estimated)
	if agg.PeakCost > 0 {
		fmt.Fprintf(s.out, "高峰    %s\n", s.money(agg.PeakCost))
	}
	if agg.OverrideCost > 0 {
		fmt.Fprintf(s.out, "强行    %s（解锁后硬上，本可等空闲省一半）\n", s.money(agg.OverrideCost))
	}
	fmt.Fprintf(s.out, "token   输入 %d · 输出 %d\n", agg.Prompt, agg.Completion)
	if agg.Bad > 0 {
		fmt.Fprintf(s.out, "注意    账本有 %d 行读不懂\n", agg.Bad)
	}
	fmt.Fprintf(s.out, "账本    %s\n", s.guard.Ledger().FilePath())
}

func (s *Session) cmdUnlock(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(s.errw, "用法: /unlock <密码>（当前密码在 config.toml 的 override_password）")
		return
	}
	res, w := s.guard.Unlock(strings.Join(args, " "))
	switch res {
	case budget.UnlockOK:
		fmt.Fprintf(s.out, "🔓 已解锁，有效到 %s（时段切换后自动重新上锁）\n", w.Next.In(pricing.Beijing).Format("15:04"))
	case budget.UnlockWrong:
		fmt.Fprintf(s.out, "✗ 密码不对，还剩 %d 次机会\n", budget.MaxUnlockAttempts-s.guard.Lock().Fails())
	case budget.UnlockBlocked:
		fmt.Fprintln(s.errw, "✗ 本会话的解锁次数已用尽，只能等空闲（账单里会记下这次尝试）")
	case budget.UnlockNoTTY:
		fmt.Fprintln(s.errw, "✗ 非交互环境不给解锁入口；脚本请用 --peak-override")
	}
}

func (s *Session) cmdModel(args []string) {
	if len(args) != 1 {
		fmt.Fprintln(s.errw, "用法: /model flash|pro")
		return
	}
	if err := s.SetModel(args[0]); err != nil {
		fmt.Fprintf(s.errw, "✗ %v\n", err)
		return
	}
	fmt.Fprintf(s.out, "模型已切到 %s\n", s.model)
}

// SetModel 按别名切换当前模型（只影响本会话，不动 config）。
func (s *Session) SetModel(v string) error {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "flash", "edit":
		s.model = s.cfg.Model.Edit
	case "pro", "plan":
		s.model = s.cfg.Model.Plan
	default:
		return fmt.Errorf("只支持 flash（%s）或 pro（%s）", s.cfg.Model.Edit, s.cfg.Model.Plan)
	}
	return nil
}

// printLocked 打一行锁提示 + 一行出路（DESIGN §8.5.2）。不刷屏。
func (s *Session) printLocked(now time.Time, d budget.Decision) {
	w := s.guard.Window()
	rate, _ := s.tbl.Rate(s.model, s.cfg.ActiveCurrency(), true)
	fmt.Fprintf(s.out, "⏸ 高峰时段（输出 %s/M）｜空闲还有 %s｜本轮估 %s → %s\n",
		pricing.Money(s.cfg.ActiveCurrency(), rate.Out), humanShort(w.Next.Sub(now)), s.money(d.Cost), s.money(d.Cost/2))
	if s.guard.Lock().Blocked() {
		fmt.Fprintf(s.out, "   解锁次数已用尽，只能等 %s 空闲价自动恢复\n\n", w.Next.In(pricing.Beijing).Format("15:04"))
		return
	}
	fmt.Fprintf(s.out, "   输密码解锁（/unlock <密码>，剩 %d 次） · /price 查时段 · 等 %s 自动恢复\n\n",
		budget.MaxUnlockAttempts-s.guard.Lock().Fails(), w.Next.In(pricing.Beijing).Format("15:04"))
}

func (s *Session) summaryLine(rec ledger.Record, usage llm.Usage, pe pricing.Estimate) string {
	model := strings.TrimPrefix(rec.Model, "deepseek-")
	// 平价 provider（峰谷同价）不写"空闲/高峰"：那两档对它没有区别，写了是误导。
	if !s.tbl.TimeVarying(rec.Model, s.cfg.ActiveCurrency()) {
		return fmt.Sprintf("本轮 %s（%s）· 输入 %d（命中 %d）· 输出 %d",
			s.money(pe.Cost), model, usage.Prompt, usage.CacheHit, usage.Completion)
	}
	peak := "空闲"
	if rec.Peak {
		peak = "高峰"
	}
	return fmt.Sprintf("本轮 %s（%s %s）· 输入 %d（命中 %d）· 输出 %d",
		s.money(pe.Cost), model, peak, usage.Prompt, usage.CacheHit, usage.Completion)
}

func (s *Session) todayLine() string {
	agg, err := s.guard.Ledger().Sum(dayStart(s.now()), s.cfg.ActiveCurrency())
	if err != nil {
		return "今日账本读取失败"
	}
	pct := 0
	if s.cfg.MaxCostPerDay > 0 {
		pct = int(agg.Cost / s.cfg.MaxCostPerDay * 100)
	}
	return fmt.Sprintf("%s / %s（%d%%）", s.money(agg.Cost), s.money(s.cfg.MaxCostPerDay), pct)
}

func (s *Session) money(v float64) string { return pricing.Money(s.cfg.ActiveCurrency(), v) }

func maskPassword(cfg config.Config) string {
	if cfg.UsingDefaultPassword() {
		return "默认 1111（建议改）"
	}
	return "已自定义"
}

// suggest 给未知命令一个"你是不是想打"的建议。
// 名称短（<8 字符）时编辑距离 ≤2 就够用；不做完整拼写纠正，避免越猜越离谱。
func suggest(name string) string {
	best, bestDist := "", 3
	for _, c := range commandList {
		if d := editDistance(name, c); d < bestDist {
			best, bestDist = c, d
		}
	}
	if best == "" {
		return ""
	}
	return "（是想打 " + best + " 吗？/help 看全部命令）"
}

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}

func min3(a, b, c int) int {
	if a < b {
		if a < c {
			return a
		}
		return c
	}
	if b < c {
		return b
	}
	return c
}

func dayStart(t time.Time) time.Time {
	bj := t.In(pricing.Beijing)
	return time.Date(bj.Year(), bj.Month(), bj.Day(), 0, 0, 0, 0, pricing.Beijing)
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

