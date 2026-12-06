// Command tw 是 tokenwatch 的命令行入口。
//
// M0 提供 --version / --help / price；S1 之后 price 的时段与牌价全部来自
// internal/pricing（纯函数 + 内嵌牌价表），本文件不再自持有价格数据。
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/ledger"
	"github.com/luckyme258/tokenwatch/internal/pricing"
)

// version 由 build.cmd 通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

const helpText = `tw - 以 API 账单控制为核心的 AI 编码助手

用法:
  tw                     交互会话（REPL）；非终端下打印本帮助
  tw chat                同上，可带参数
  tw chat --dry-run      假 provider：不发网络、不产生费用，账本写 *.dryrun.jsonl
  tw --version           打印版本
  tw --help              打印本帮助
  tw price               打印当前计费时段、锁定状态与牌价
  tw cost                打印今日账单（--all 看全部历史）
  tw balance             查服务端余额，并与本地账本对账（--rebase 重设基线）
  tw key                 查看 API Key 状态（掩码 + 来源）
  tw key set             录入 API Key（从标准输入读，或跟在命令后）
  tw key import          把环境变量里的 Key 转存进文件
  tw key unset           删除已保存的 Key
  tw key path            打印 Key 文件路径

Key 解析顺序：环境变量 DEEPSEEK_API_KEY 优先，其次 ~/.tokenwatch/key。
Key 从不写进 config.toml：config 会被提交和同步，key 不该在那里。

账本 ~/.tokenwatch/ledger.jsonl：一轮一行、只追加；日额度按北京时间的自然日重置。
REPL（/add /map /unlock 等）后续接入。
文档: docs/DESIGN.md（设计与计价）、docs/DEEPSEEK.md（对接细节）、docs/SKELETON.md（目录与进度）
`

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		// 裸 tw：交互终端进 REPL，管道/CI 打帮助。
		// 脚本里误起一个交互循环比看不到帮助糟糕得多。
		if isTTY() {
			if err := cmdChat(nil); err != nil {
				fmt.Fprintf(os.Stderr, "tw: %v\n", err)
				os.Exit(1)
			}
			return
		}
		fmt.Print(helpText)
		return
	}

	var err error
	switch args[0] {
	case "--version", "-v", "version":
		fmt.Printf("tw %s\n", version)
	case "--help", "-h", "help":
		fmt.Print(helpText)
	case "chat":
		err = cmdChat(args[1:])
	case "price":
		err = cmdPrice()
	case "cost":
		err = cmdCost(args[1:])
	case "balance":
		err = cmdBalance(args[1:])
	case "key":
		err = cmdKey(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "未知命令 %q\n\n%s", args[0], helpText)
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "tw: %v\n", err)
		os.Exit(1)
	}
}

func cmdPrice() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	tbl := pricing.For(cfg.Active)
	holidays := pricing.HolidaysDefault()
	now := time.Now()
	w := pricing.At(now, holidays)

	fmt.Printf("tw %s\n\n", version)
	fmt.Printf("时刻  %s（%s，北京时间）\n", w.Now.Format("2006-01-02 15:04"), weekCN(w.Now))

	flat := !tbl.TimeVarying(cfg.Model.Edit, cfg.ActiveCurrency())
	switch {
	case flat:
		fmt.Printf("时段  平价 · %s 不分峰谷，同一轮请求任何时刻同价\n", cfg.Active)
	case w.Peak:
		fmt.Printf("时段  高峰 · %s后转空闲 %s（%s）\n",
			humanDur(w.Next.Sub(w.Now)), w.Next.Format("15:04"), reasonText(w.Reason))
		fmt.Printf("差价  同一轮请求高峰价是空闲的 2 倍，等 %s再跑就省一半\n",
			humanDur(w.Next.Sub(w.Now)))
	default:
		fmt.Printf("时段  空闲 · %s后转%s %s（%s）\n",
			humanDur(w.Next.Sub(w.Now)), peakLabel(w.NextPeak),
			w.Next.Format("01-02 15:04"), reasonText(w.Reason))
	}

	fmt.Printf("模型  编辑 %s / 规划 %s（线上名 %s / %s）\n", cfg.Model.Edit, cfg.Model.Plan,
		cfg.WireModel(cfg.Model.Edit), cfg.WireModel(cfg.Model.Plan))

	switch {
	case flat:
		fmt.Println("锁定  不适用（平价，锁住也省不到钱）")
	case !cfg.PeakLock:
		fmt.Println("锁定  未启用（peak_lock = false，仅提示差价）")
	case w.Peak:
		fmt.Println("锁定  已锁（高峰 + peak_lock），需密码解锁或等空闲")
	default:
		fmt.Println("锁定  未锁（当前非高峰，进入高峰后自动锁住）")
	}

	fmt.Printf("\n费率（%s，每百万 token，%s档）\n", cfg.ActiveCurrency(), tierLabel(flat, w.Peak))
	for _, name := range tbl.Names() {
		rate, ok := tbl.Rate(name, cfg.ActiveCurrency(), w.Peak)
		if !ok {
			continue
		}
		fmt.Printf("  %-16s 缓存命中 %-6g 未命中 %-6g 输出 %g\n", name, rate.Hit, rate.Miss, rate.Out)
	}

	fmt.Printf("\n牌价  核对于 %s（来源 %s）\n", tbl.VerifiedAt, tbl.Source)
	if tbl.Stale(now) {
		fmt.Printf("警告  牌价已核对 %d 天，可能过时，核对官方文档后再信账单\n",
			int(tbl.Age(now).Hours()/24))
	}
	if w.Assumed {
		fmt.Printf("注意  %d 年节假日表缺失，按“非法定节假日”处理，节假日当天可能高估\n", w.Now.Year())
	}

	if cfg.Path == "" {
		fmt.Printf("配置  未找到 %s，全部使用默认值\n", config.Path())
	} else {
		fmt.Printf("配置  %s\n", cfg.Path)
	}
	if key, src, kerr := config.ResolveKey(cfg); kerr == nil {
		fmt.Printf("凭据  %s（%s）\n", config.MaskKey(key), src)
	} else {
		fmt.Println("凭据  未配置，真连 API 前先 tw key set")
	}
	if cfg.UsingDefaultPassword() {
		fmt.Printf("提示  解锁密码仍为默认值，建议改为自己的密码\n")
	}

	return nil
}

// cmdCost 打印账单。默认当天（北京时间零点起），--all 看全部历史。
//
// 只读：不刷新牌价、不发请求、不改账本。它是"我到底花了多少"的唯一入口，
// 所以宁可不给预测，也不许在这里偷偷写入任何东西。
func cmdCost(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	all := false
	for _, a := range args {
		switch strings.TrimSpace(a) {
		case "--all", "-a":
			all = true
		case "":
		default:
			return fmt.Errorf("未知参数 %q\n用法: tw cost [--all]", a)
		}
	}

	led := ledger.Open("")
	now := time.Now()

	var since time.Time
	scope := "全部历史"
	if !all {
		since = bjMidnight(now)
		scope = "今天（" + since.Format("01-02 15:04") + " 起，北京时间）"
	}

	agg, err := led.Sum(since, cfg.ActiveCurrency())
	if err != nil {
		return err
	}

	limit := cfg.MaxCostPerDay
	remain := limit - agg.Cost
	if remain < 0 {
		remain = 0
	}
	pct := 0
	if limit > 0 {
		pct = int(math.Round(agg.Cost / limit * 100))
	}

	fmt.Printf("tw 账单 · %s\n\n", scope)
	fmt.Printf("花费  %s", pricing.Money(cfg.ActiveCurrency(), agg.Cost))
	if !all {
		fmt.Printf(" / %s（%d%%）· 剩 %s", pricing.Money(cfg.ActiveCurrency(), limit), pct,
			pricing.Money(cfg.ActiveCurrency(), remain))
	}
	fmt.Println()
	fmt.Printf("轮次  %d 轮", agg.Turns)
	if agg.Estimated > 0 {
		fmt.Printf("（其中 %d 轮是估算：上游没给 usage 或只给了一部分）", agg.Estimated)
	}
	fmt.Println()
	fmt.Printf("token 输入 %d · 输出 %d\n", agg.Prompt, agg.Completion)

	if agg.PeakCost > 0 || agg.OverrideCost > 0 {
		fmt.Printf("构成  高峰 %s", pricing.Money(cfg.ActiveCurrency(), agg.PeakCost))
		if agg.OverrideCost > 0 {
			fmt.Printf(" · 解锁硬上 %s（这些本可以等空闲省一半）",
				pricing.Money(cfg.ActiveCurrency(), agg.OverrideCost))
		}
		fmt.Println()
	}

	// 按当前时段价估"还能跑几轮"：典型一轮 14.8k 输入 + 600 输出，全未命中（保守）。
	// 只在看当天时有意义——"全部历史"没有额度剩余可言。
	if !all && remain > 0 {
		pe, cerr := pricing.Cost(pricing.For(cfg.Active), pricing.HolidaysDefault(), cfg.Model.Edit,
			cfg.ActiveCurrency(), pricing.Tokens{Miss: 14800, Out: 600}, now)
		if cerr == nil && pe.Cost > 0 {
			fmt.Printf("参考  按当前价，余下额度约还能跑 %d 轮（每轮 14.8k 输入 + 600 输出，全未命中）\n",
				int(remain/pe.Cost))
		}
	}

	if agg.Bad > 0 {
		fmt.Printf("注意  账本有 %d 行读不懂（被外部改过或写坏？），这些记录没算进上面的数\n", agg.Bad)
	}
	if agg.Turns > 0 {
		fmt.Printf("区间  %s → %s\n",
			agg.First.In(pricing.Beijing).Format("01-02 15:04"),
			agg.Last.In(pricing.Beijing).Format("01-02 15:04"))
	} else {
		fmt.Printf("提示  这段时间还没记过账；跑过一轮真请求后才会出现数据\n")
	}
	fmt.Printf("账本  %s\n", led.FilePath())

	w := pricing.At(now, pricing.HolidaysDefault())
	if w.Peak && cfg.PeakLock {
		fmt.Printf("提示  现在是高峰，等 %s再跑就按空闲价（省一半）\n", humanDur(w.Next.Sub(w.Now)))
	}
	return nil
}

// bjMidnight 返回北京时间当天零点：日额度按日历日重置，不按"最近 24 小时"。
func bjMidnight(t time.Time) time.Time {
	bj := t.In(pricing.Beijing)
	return time.Date(bj.Year(), bj.Month(), bj.Day(), 0, 0, 0, 0, pricing.Beijing)
}

func reasonText(r pricing.Reason) string {
	switch r {
	case pricing.ReasonWeekend:
		return "周末"
	case pricing.ReasonHoliday:
		return "法定节假日"
	case pricing.ReasonInPeak:
		return "工作日上午/下午时段"
	default:
		return "工作日非高峰窗口"
	}
}

func weekCN(t time.Time) string {
	switch t.In(pricing.Beijing).Weekday() {
	case time.Monday:
		return "周一"
	case time.Tuesday:
		return "周二"
	case time.Wednesday:
		return "周三"
	case time.Thursday:
		return "周四"
	case time.Friday:
		return "周五"
	case time.Saturday:
		return "周六"
	default:
		return "周日"
	}
}

func peakLabel(peak bool) string {
	if peak {
		return "高峰"
	}
	return "空闲"
}

// tierLabel 给"平价"表一个自己的名字，别把峰谷档位硬套上去。
func tierLabel(flat, peak bool) string {
	if flat {
		return "平价"
	}
	return peakLabel(peak)
}

func humanDur(d time.Duration) string {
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
	default:
		return fmt.Sprintf("%d 天 %d 小时", int(d.Hours())/24, int(d.Hours())%24)
	}
}

// cmdKey 管 API Key 的录入、查看与删除。
//
// 只做三件事：把 key 写进一个 0600 的文件、告诉你它从哪来的、允许你删掉。
// 不做"帮你验证 key 能不能用"——那要发一次真实请求，属于计费行为，不该藏在管理命令里。
func cmdKey(args []string) error {
	sub := "show"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}

	cfg, err := config.Load()
	if err != nil && sub != "path" {
		return err
	}

	switch sub {
	case "path":
		fmt.Println(config.KeyPath())
		return nil

	case "set":
		if len(args) > 1 {
			fmt.Fprintln(os.Stderr, "注意  把 Key 写在命令行会留在 shell 历史里；更稳的是管道：\"sk-...\" | tw key set")
			return saveKey(strings.Join(args[1:], " "))
		}
		raw, err := readKeyInput()
		if err != nil {
			return err
		}
		return saveKey(raw)

	case "import":
		env := cfg.Provider["deepseek"].EnvKey
		v := strings.TrimSpace(os.Getenv(env))
		if v == "" {
			return fmt.Errorf("环境变量 %s 为空，没有可导入的 Key", env)
		}
		fmt.Printf("来源  %s\n", env)
		return saveKey(v)
	case "unset":
		path := config.KeyPath()
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fmt.Printf("Key 文件本就不存在：%s\n", path)
				return nil
			}
			return fmt.Errorf("删除 %s: %w", path, err)
		}
		fmt.Printf("已删除 %s\n", path)
		if env := cfg.Provider["deepseek"].EnvKey; strings.TrimSpace(os.Getenv(env)) != "" {
			fmt.Printf("注意  环境变量 %s 还在，运行期会继续优先用它\n", env)
		}
		return nil

	case "show", "":
		key, source, rerr := config.ResolveKey(cfg)
		if rerr != nil {
			return rerr
		}
		fmt.Printf("状态  %s\n", source)
		fmt.Printf("Key   %s（%d 字符）\n", config.MaskKey(key), len(key))
		fmt.Println("说明  环境变量优先于文件；两者都没有时不会发起任何请求")
		return nil
	}

	return fmt.Errorf("未知子命令 key %s\n用法: tw key [set|show|import|unset|path]", sub)
}

func saveKey(raw string) error {
	path, err := config.SaveKey(raw)
	if err != nil {
		return err
	}
	k, _ := config.CleanKey(raw)
	fmt.Printf("已保存  %s\n", path)
	fmt.Printf("Key     %s\n", config.MaskKey(k))
	fmt.Println("提示  权限 0600；Windows 下 0600 只影响只读位，不构成 ACL 隔离")
	return nil
}

// readKeyInput 在终端里按"回车一行"读；在管道里读到 EOF，两种场景都能用。
func readKeyInput() (string, error) {
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprint(os.Stderr, "粘贴 API Key 后回车（屏幕上会显示明文）: ")
		sc := bufio.NewScanner(os.Stdin)
		if sc.Scan() {
			return sc.Text(), nil
		}
		if err := sc.Err(); err != nil {
			return "", err
		}
		return "", errors.New("没有读到输入")
	}
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", fmt.Errorf("读标准输入: %w", err)
	}
	return string(b), nil
}

