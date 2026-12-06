// tw chat：REPL 入口。这里是"进程级"的一次性接线（读配置、选 provider、开账本），
// 交互逻辑全部在 internal/cli，命令与流程的边界不在这里。
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luckyme258/tokenwatch/internal/budget"
	"github.com/luckyme258/tokenwatch/internal/cli"
	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/ledger"
	"github.com/luckyme258/tokenwatch/internal/llm"
	"github.com/luckyme258/tokenwatch/internal/pricing"
	"github.com/luckyme258/tokenwatch/internal/provider"
	"github.com/luckyme258/tokenwatch/internal/provider/dryrun"
	"github.com/luckyme258/tokenwatch/internal/provider/openai"
	"github.com/luckyme258/tokenwatch/internal/tokens"
)

type chatFlags struct {
	dryRun       bool
	model        string
	peakOverride string
	auto         bool
}

func cmdChat(args []string) error {
	var f chatFlags
	for _, a := range args {
		switch {
		case a == "--dry-run" || a == "-n":
			f.dryRun = true
		case a == "--auto":
			f.auto = true
		case a == "--help" || a == "-h":
			fmt.Print(chatHelpText)
			return nil
		case strings.HasPrefix(a, "--peak-override="):
			f.peakOverride = strings.TrimPrefix(a, "--peak-override=")
		case strings.HasPrefix(a, "--model="):
			f.model = strings.TrimPrefix(a, "--model=")
		default:
			return fmt.Errorf("未知参数 %q\n用法: tw chat [--dry-run] [--model flash|pro] [--peak-override=<密码>] [--auto]", a)
		}
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	enc, err := tokens.Default()
	if err != nil {
		return fmt.Errorf("加载词表: %w", err)
	}

	client, src, err := newProvider(cfg, f.dryRun, enc)
	if err != nil {
		return err
	}
	if src != "" {
		fmt.Printf("凭据  %s\n", src)
	}

	// dry-run 的账必须与真账分开：混在一起，日额度统计立刻失真。
	path := ledger.Path()
	if f.dryRun {
		path = strings.TrimSuffix(path, ".jsonl") + ".dryrun.jsonl"
	}
	led := ledger.Open(path)

	tty := isTTY()
	guard := budget.New(budget.Options{Config: cfg, Ledger: led, TTY: tty, Now: time.Now})

	if f.peakOverride != "" {
		res, w := guard.ForceUnlock(f.peakOverride)
		if res != budget.UnlockOK {
			return fmt.Errorf("--peak-override 未通过：%s", res)
		}
		fmt.Printf("--peak-override 已生效，有效到 %s\n", w.Next.In(pricing.Beijing).Format("15:04"))
	}

	sess, err := cli.New(cli.Options{
		Config:  cfg,
		Guard:   guard,
		Client:  client,
		Encoder: enc,
		In:      os.Stdin,
		Out:     os.Stdout,
		Err:     os.Stderr,
		TTY:     tty,
		DryRun:  f.dryRun,
		Auto:    f.auto,
		Now:     time.Now,
		Session: shortSessionID(),
		Version: version,
	})
	if err != nil {
		return err
	}

	// --model 只影响起始模型，不覆盖 config：一次临时选择不该改用户长期配置。
	if f.model != "" {
		if err := sess.SetModel(f.model); err != nil {
			return err
		}
	}
	return sess.Run(context.Background())
}

func newProvider(cfg config.Config, dry bool, enc *tokens.O200K) (provider.Provider, string, error) {
	if dry {
		return dryrun.New(enc), "dry-run（假 provider，不联网）", nil
	}
	p := cfg.ActiveProvider()
	if p.Dialect == "google" && !cfg.AllowFreeTier {
		return nil, "", fmt.Errorf("provider %s 默认拒绝：AI Studio 免费层会把输入用于改进产品，代码等于外流。\n"+
			"确认这把你已开通付费（或接受该条款）后，在配置里写 allow_free_tier = true", cfg.Active)
	}
	key, src, err := config.ResolveKey(cfg)
	if err != nil {
		return nil, "", fmt.Errorf("未配置 API Key：先 tw key set，或设 %s；想先看流程可以 tw chat --dry-run", p.EnvKey)
	}
	c, err := openai.New(openai.Config{
		BaseURL:      p.BaseURL,
		APIKey:       key,
		ProviderName: cfg.Active,
		Dialect:      p.Dialect,
	})
	if err != nil {
		return nil, "", fmt.Errorf("构造 provider: %w", err)
	}
	// 内部模型名是账本与牌价的主键，线上名字只在这一层翻译。
	return alias{c: c, cfg: cfg}, src, nil
}

// alias 把内部模型名（deepseek-flash 等）翻成线上模型名再发。
// 放在 provider 外面而不是 client 里面：client 只认识"一条请求"，翻译是配置层的事。
type alias struct {
	c   provider.Provider
	cfg config.Config
}

func (a alias) Name() string { return a.c.Name() }

func (a alias) Chat(ctx context.Context, req llm.Request) (llm.Response, error) {
	req.Model = a.cfg.WireModel(req.Model)
	return a.c.Chat(ctx, req)
}

func (a alias) Stream(ctx context.Context, req llm.Request, onDelta func(llm.Delta)) (llm.Response, error) {
	req.Model = a.cfg.WireModel(req.Model)
	return a.c.Stream(ctx, req, onDelta)
}

// Balance 透传可选能力。包装层不能把能力吞掉：吞掉了，tw balance 在 DeepSeek 上会
// 明明支持却被判成"没有接口"。
func (a alias) Balance(ctx context.Context, currency string) (provider.Balance, error) {
	if b, ok := a.c.(provider.Balancer); ok {
		return b.Balance(ctx, currency)
	}
	return provider.Balance{}, fmt.Errorf("%w（%s）", provider.ErrNoBalance, a.c.Name())
}

// shortSessionID 给这次进程一个短标识，把同一会话的账本行串起来。
// 不追求全局唯一：同一天内不撞就够，账本里还有 TS 可以精确到纳秒。
func shortSessionID() string {
	now := time.Now()
	exe := filepath.Base(os.Args[0])
	return fmt.Sprintf("%s-%02d%02d%02d", strings.TrimSuffix(exe, ".exe"),
		now.Hour(), now.Minute(), now.Second())
}

// isTTY 判断标准输入是不是交互终端。非 TTY 时锁一律生效（DESIGN §8.5.5），
// 并且裸 tw 不启动 REPL，避免管道里误起一个交互循环。
func isTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

const chatHelpText = `tw chat - 交互会话（REPL）

用法:
  tw chat                              接真实 API（需先 tw key set 或设 DEEPSEEK_API_KEY）
  tw chat --dry-run                    假 provider：不发网络、不产生费用，账本写 *.dryrun.jsonl
  tw chat --model pro                  起始模型用 deepseek-v4-pro
  tw chat --peak-override=<密码>       高峰时段显式放行（密码错了直接退出）
  tw chat --auto                       模型给出 SEARCH/REPLACE 块时直接落盘，不再问 y/N

每轮请求都走「锁 → 预算预检 → 请求 → 记账」；/help 看会话内命令。
`
