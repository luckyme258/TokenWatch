// Command tw 是 tokenwatch 的命令行入口。
//
// M0 提供 --version / --help / price；S1 之后 price 的时段与牌价全部来自
// internal/pricing（纯函数 + 内嵌牌价表），本文件不再自持有价格数据。
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/pricing"
)

// version 由 build.cmd 通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

const helpText = `tw - 以 API 账单控制为核心的 AI 编码助手

用法:
  tw --version           打印版本
  tw --help              打印本帮助
  tw price               打印当前计费时段、锁定状态与牌价

M0 阶段仅以上入口可用；REPL（/add /map /cost /unlock 等）后续接入。
文档: docs/DESIGN.md（设计与计价）、docs/DEEPSEEK.md（对接细节）、docs/SKELETON.md（目录与进度）
`

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Print(helpText)
		return
	}

	var err error
	switch args[0] {
	case "--version", "-v", "version":
		fmt.Printf("tw %s\n", version)
	case "--help", "-h", "help":
		fmt.Print(helpText)
	case "price":
		err = cmdPrice()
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

	tbl := pricing.Default()
	holidays := pricing.HolidaysDefault()
	now := time.Now()
	w := pricing.At(now, holidays)

	fmt.Printf("tw %s\n\n", version)
	fmt.Printf("时刻  %s（%s，北京时间）\n", w.Now.Format("2006-01-02 15:04"), weekCN(w.Now))

	if w.Peak {
		fmt.Printf("时段  高峰 · %s后转空闲 %s（%s）\n",
			humanDur(w.Next.Sub(w.Now)), w.Next.Format("15:04"), reasonText(w.Reason))
		fmt.Printf("差价  同一轮请求高峰价是空闲的 2 倍，等 %s再跑就省一半\n",
			humanDur(w.Next.Sub(w.Now)))
	} else {
		fmt.Printf("时段  空闲 · %s后转%s %s（%s）\n",
			humanDur(w.Next.Sub(w.Now)), peakLabel(w.NextPeak),
			w.Next.Format("01-02 15:04"), reasonText(w.Reason))
	}

	fmt.Printf("模型  编辑 %s / 规划 %s\n", cfg.Model.Edit, cfg.Model.Plan)

	switch {
	case !cfg.PeakLock:
		fmt.Println("锁定  未启用（peak_lock = false，仅提示差价）")
	case w.Peak:
		fmt.Println("锁定  已锁（高峰 + peak_lock），需密码解锁或等空闲")
	default:
		fmt.Println("锁定  未锁（当前非高峰，进入高峰后自动锁住）")
	}

	fmt.Printf("\n费率（%s，每百万 token，%s档）\n", cfg.Currency, peakLabel(w.Peak))
	for _, name := range tbl.Names() {
		rate, ok := tbl.Rate(name, cfg.Currency, w.Peak)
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
	if cfg.UsingDefaultPassword() {
		fmt.Printf("提示  解锁密码仍为默认值，建议改为自己的密码\n")
	}

	return nil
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
