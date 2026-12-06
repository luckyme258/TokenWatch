// tw balance：查服务端余额，并与本地账本对账。
//
// 这个命令存在的理由不是"看余额"，是"验证账本算得对不对"：
// 余额接口是唯一能独立校验 tokenwatch 计价的外部数据源。
package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/ledger"
	"github.com/luckyme258/tokenwatch/internal/pricing"
	"github.com/luckyme258/tokenwatch/internal/provider"
	"github.com/luckyme258/tokenwatch/internal/reconcile"
)

const balanceHelpText = `tw balance - 查服务端余额，并与本地账本对账

用法:
  tw balance              查余额并对账（没有基线时先记一条基线）
  tw balance --rebase     用当前余额重置基线（充值、赠金到账后用）
  tw balance --help       打印本帮助

前提:
  只有实现了余额接口的 provider 能用（DeepSeek 有，Google 没有）。
  对账读的是本地账本在"基线时刻 → 现在"这个区间的记录。
`

func cmdBalance(args []string) error {
	var rebase bool
	for _, a := range args {
		switch a {
		case "--rebase", "-r":
			rebase = true
		case "--help", "-h":
			fmt.Print(balanceHelpText)
			return nil
		default:
			return fmt.Errorf("未知参数 %q\n用法: tw balance [--rebase]", a)
		}
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	client, _, err := newProvider(cfg, false, nil)
	if err != nil {
		return err
	}
	bal, ok := client.(provider.Balancer)
	if !ok {
		return noBalanceError(cfg.Active)
	}

	fmt.Printf("tw %s · provider %s\n\n", version, cfg.Active)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cur, err := bal.Balance(ctx, cfg.ActiveCurrency())
	if errors.Is(err, provider.ErrNoBalance) {
		return noBalanceError(cfg.Active)
	}
	if err != nil {
		return err
	}
	fmt.Printf("余额  %s（赠金 %s · 充值 %s）%s\n",
		pricing.Money(cur.Currency, cur.Total),
		pricing.Money(cur.Currency, cur.Granted),
		pricing.Money(cur.Currency, cur.ToppedUp),
		availableText(cur.Available))

	// 币种对不上时立刻说清楚：拿人民币余额去核美元账本，差额毫无意义。
	if cur.Currency != cfg.ActiveCurrency() {
		fmt.Printf("注意  余额是 %s，账本是 %s，无法对账；请把 provider.%s.currency 改成 %s\n",
			cur.Currency, cfg.ActiveCurrency(), cfg.Active, cur.Currency)
		return nil
	}

	now := time.Now()
	base, hasBase, err := reconcile.Load()
	if err != nil {
		return err
	}

	if !hasBase || rebase || base.Provider != cfg.Active || base.Currency != cur.Currency {
		if hasBase && !rebase {
			fmt.Printf("基线  旧基线属于 %s/%s，与本 provider 不匹配，已重设\n", base.Provider, base.Currency)
		}
		snap := reconcile.SnapshotOf(cfg.Active, cur, now)
		if err := reconcile.Save(snap); err != nil {
			return err
		}
		fmt.Printf("基线  已记录 %s %s（%s）\n\n", snap.Currency, pricing.Money(snap.Currency, snap.Total),
			snap.TS.In(pricing.Beijing).Format("01-02 15:04"))
		fmt.Println("下次再跑 tw balance 就能对账。想马上看差额，先正常用几轮再来。")
		return nil
	}

	led := ledger.Open(ledger.Path())
	agg, err := led.Sum(base.TS, cur.Currency)
	if err != nil {
		return err
	}

	r := reconcile.Compare(base, cur, agg.Cost)
	fmt.Printf("基线  %s %s（%s）\n",
		base.Currency, pricing.Money(base.Currency, base.Total),
		base.TS.In(pricing.Beijing).Format("01-02 15:04"))
	fmt.Printf("账本  区间 %d 轮 · 记下 %s\n", agg.Turns, pricing.Money(cur.Currency, r.Spent))
	fmt.Printf("实际  余额减少 %s\n", pricing.Money(cur.Currency, r.Actual))
	fmt.Printf("差额  %s（%+.1f%%）\n", signedMoney(cur.Currency, r.Diff), r.Ratio*100)

	switch r.Verdict {
	case reconcile.VerdictMatch:
		fmt.Println("结论  一致：账本的计价口径与厂商扣费对得上。")
	case reconcile.VerdictOver:
		fmt.Println("结论  账本偏高：通常是缓存按未命中保守估算，或牌价旧了。宁可高估，不会少算。")
	case reconcile.VerdictUnder:
		fmt.Println("结论  账本偏低，这是要查的问题：")
		fmt.Println("      · 上游多算了我们没记的 token（思考 token 是典型，DeepSeek 不会，Google 会）")
		fmt.Println("      · 牌价涨了而本地表没更新（跑 go run ./tools/priceupdate 核对）")
		fmt.Println("      · 账本被外部改过，或有其它客户端在用同一把 Key")
	case reconcile.VerdictTopUp:
		fmt.Println("结论  余额反而涨了：这段时间充过值或发了赠金，基线失效。")
		fmt.Println("      充值/赠金到账后请跑 tw balance --rebase 重置基线。")
	}

	if agg.Estimated > 0 {
		fmt.Printf("注意  区间内有 %d 轮 usage 是本地估算的，差额里含这部分误差\n", agg.Estimated)
	}
	return nil
}

func availableText(ok bool) string {
	if ok {
		return ""
	}
	return " · 不可用（余额不足以发起调用）"
}

// noBalanceError 是"这家查不了余额"的固定说法。它不是故障，是能力缺失，
// 所以要把替代路径说清楚，而不是只说一句"不支持"。
func noBalanceError(providerName string) error {
	if providerName == "google" {
		return fmt.Errorf("google 没有余额接口，也没有额度查询接口：\n" +
			"  · 余额/账单只能到 AI Studio 或 Google Cloud 后台看\n" +
			"  · 免费层限额也只能撞上才知道（429 里带 quotaValue 与 retryDelay）\n" +
			"  · 所以 Google 通道的账本无法被外部校验，只能靠本地记账")
	}
	return fmt.Errorf("%s 没有余额查询接口：余额只能到厂商后台看", providerName)
}

// signedMoney 保留正负号：差额的正负是结论的核心，不能靠"少了/多了"去猜。
func signedMoney(currency string, v float64) string {
	s := pricing.Money(currency, abs(v))
	if v > 0 {
		return "+" + s
	}
	if v < 0 {
		return "-" + s
	}
	return s
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

