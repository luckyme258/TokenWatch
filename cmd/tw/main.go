// Command tw 是 tokenwatch 的命令行入口。
//
// M0 只提供 --version / --help / price 三个入口；REPL、仓库地图、编辑、
// 账本在 S1 之后的里程碑接入（见 docs/SKELETON.md §6）。
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/luckyme258/tokenwatch/internal/config"
)

// version 由 build.cmd 通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

// beijing 固定 UTC+8，不跟随系统时区：峰谷规则本身就以北京时间为准，
// 换一台在 UTC 的机器不应该把"高峰"算错。
var beijing = time.FixedZone("CST", 8*60*60)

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

// rate 是一档单价（每百万 token）。
type rate struct {
	hit  float64 // 输入·缓存命中
	miss float64 // 输入·未命中
	out  float64 // 输出（含思维链）
}

// tier 是同一模型的高峰 / 空闲两档。
type tier struct {
	peak rate
	off  rate
}

// TODO(S1): 迁移到 internal/pricing，改为内嵌 deepseek.json + 节假日表，
// 并补 testdata/pricing 的纯函数测试。此处先作为 M0 的临时数据源。
var priceCNY = map[string]tier{
	"deepseek-flash":  {peak: rate{0.04, 2, 8}, off: rate{0.02, 1, 4}},
	"deepseek-v4-pro": {peak: rate{0.30, 9, 27}, off: rate{0.15, 4.5, 13.5}},
}

var priceUSD = map[string]tier{
	"deepseek-flash":  {peak: rate{0.006, 0.3, 1.2}, off: rate{0.003, 0.15, 0.6}},
	"deepseek-v4-pro": {peak: rate{0.044, 1.32, 3.96}, off: rate{0.022, 0.66, 1.98}},
}

func cmdPrice() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	now := time.Now()
	peak := isPeak(now)
	next := nextBoundary(now)
	nextIsPeak := isPeak(next)

	fmt.Printf("tw %s\n\n", version)
	fmt.Printf("时刻  %s（%s）\n", now.In(beijing).Format("2006-01-02 15:04"), weekCN(now))

	if peak {
		fmt.Printf("时段  高峰 · %s后转空闲 %s\n", humanDur(next.Sub(now)), next.In(beijing).Format("15:04"))
	} else {
		fmt.Printf("时段  空闲 · %s后转%s %s\n",
			humanDur(next.Sub(now)), peakLabel(nextIsPeak), next.In(beijing).Format("01-02 15:04"))
	}

	fmt.Printf("模型  编辑 %s / 规划 %s\n", cfg.Model.Edit, cfg.Model.Plan)

	switch {
	case !cfg.PeakLock:
		fmt.Println("锁定  未启用（peak_lock = false，仅提示差价）")
	case peak:
		fmt.Println("锁定  已锁（高峰 + peak_lock），需密码解锁或等空闲")
	default:
		fmt.Println("锁定  未锁（当前非高峰，进入高峰后自动锁住）")
	}

	table, unit, err := priceTable(cfg.Currency)
	if err != nil {
		return err
	}

	fmt.Printf("\n费率（%s，每百万 token，当前时段）\n", unit)
	for _, name := range []string{"deepseek-flash", "deepseek-v4-pro"} {
		t, ok := table[name]
		if !ok {
			continue
		}
		r := t.off
		if peak {
			r = t.peak
		}
		fmt.Printf("  %-16s 缓存命中 %-6g 未命中 %-6g 输出 %g\n", name, r.hit, r.miss, r.out)
	}

	fmt.Printf("\n备注  节假日未纳入（S1 补齐），当前仅按“周一至周五 09-12、14-18”判断\n")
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

func priceTable(currency string) (map[string]tier, string, error) {
	switch currency {
	case config.CurrencyCNY:
		return priceCNY, "CNY", nil
	case config.CurrencyUSD:
		return priceUSD, "USD", nil
	default:
		return nil, "", fmt.Errorf("未知币种 %q", currency)
	}
}

// isPeak 是唯一的时段真相：北京时间、周一至周五、09:00-12:00 与 14:00-18:00。
// 周末一律空闲；法定节假日由 S1 的节假日表接入，此处暂未纳入。
func isPeak(t time.Time) bool {
	bj := t.In(beijing)
	if !isWeekday(bj) {
		return false
	}
	h := bj.Hour()
	return (h >= 9 && h < 12) || (h >= 14 && h < 18)
}

func isWeekday(t time.Time) bool {
	wd := t.In(beijing).Weekday()
	return wd != time.Saturday && wd != time.Sunday
}

// nextBoundary 返回下一次时段切换的时刻：09:00 / 12:00 / 14:00 / 18:00，
// 当天用尽则跳到下一个工作日的 09:00。
func nextBoundary(t time.Time) time.Time {
	bj := t.In(beijing)
	y, m, d := bj.Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, beijing)

	at := func(day time.Time, hh, mm int) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), hh, mm, 0, 0, beijing)
	}

	for _, c := range []time.Time{
		at(day, 9, 0), at(day, 12, 0), at(day, 14, 0), at(day, 18, 0),
	} {
		if c.After(bj) && isWeekday(c) {
			return c
		}
	}

	for i := 1; i <= 7; i++ {
		next := day.AddDate(0, 0, i)
		if isWeekday(next) {
			return at(next, 9, 0)
		}
	}
	return bj.Add(24 * time.Hour)
}

func weekCN(t time.Time) string {
	switch t.In(beijing).Weekday() {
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
