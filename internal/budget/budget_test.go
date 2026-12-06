package budget

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/ledger"
	"github.com/luckyme258/tokenwatch/internal/pricing"
)

// pt 把"北京时间 yyyy-mm-dd hh:mm"解析成时间点。所有用例都用北京时间，
// 因为时段判定本身就是按北京时间定义的，用 UTC 写会让"10:00 是高峰"这种断言变得不可读。
func pt(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, pricing.Beijing)
	if err != nil {
		t.Fatalf("解析时间 %q: %v", s, err)
	}
	return v
}

type env struct {
	g     *Guard
	l     *ledger.Ledger
	clock time.Time
}

func newEnv(t *testing.T, at string, tty bool, mod func(*config.Config)) *env {
	t.Helper()
	cfg := config.Default()
	if mod != nil {
		mod(&cfg)
	}
	e := &env{clock: pt(t, at)}
	e.l = ledger.Open(filepath.Join(t.TempDir(), "ledger.jsonl"))
	e.g = New(Options{
		Config: cfg,
		Ledger: e.l,
		Now:    func() time.Time { return e.clock },
		TTY:    tty,
	})
	return e
}

// seed 在账本里预置今日已花，用来把预检推到阶梯的某一档。
func (e *env) seed(t *testing.T, cost float64) {
	t.Helper()
	if err := e.l.Append(ledger.Record{
		TS:       e.clock.Add(-time.Hour),
		Model:    "deepseek-flash",
		Currency: "CNY",
		Cost:     cost,
		Source:   "reported",
	}); err != nil {
		t.Fatalf("预置账本: %v", err)
	}
}

var proEst = Estimate{Model: "deepseek-v4-pro", Prompt: 15000, Output: 600, Map: 6000, History: 8000, Turns: 8}

// TestLadder 逐档验证：同样的估算，随着今日已花升高，档位必须逐级下降且不跳档。
func TestLadder(t *testing.T) {
	cases := []struct {
		name    string
		day     float64
		want    Level
		wantTok int // 降级后的 prompt
	}{
		{"额度充足", 0, LevelNone, 15000},
		{"砍地图就够", 0.950, LevelDropMap, 9000},
		{"砍地图不够，再压历史", 0.960, LevelShrinkHistory, 4000},
		{"历史也压了还不够，退单模型", 0.980, LevelSingleModel, 4000},
		{"怎么降都超", 0.9995, LevelReject, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, "2026-12-02 20:00", false, nil) // 周三晚，空闲，避开锁
			if c.day > 0 {
				e.seed(t, c.day)
			}
			d, err := e.g.Preflight(proEst)
			if err != nil {
				t.Fatalf("Preflight: %v", err)
			}
			if d.Level != c.want {
				t.Fatalf("Level = %v, 期望 %v（reason: %s）", d.Level, c.want, d.Reason)
			}
			switch c.want {
			case LevelReject:
				if d.Allow {
					t.Fatal("拒发档位不许 Allow")
				}
				if d.Reason == "" {
					t.Fatal("拒发必须给原因")
				}
			default:
				if !d.Allow {
					t.Fatalf("该放行却拒了: %s", d.Reason)
				}
				if d.Estimate.Prompt != c.wantTok {
					t.Fatalf("降级后 prompt = %d, 期望 %d", d.Estimate.Prompt, c.wantTok)
				}
			}
		})
	}
}

// TestDegradeIsCumulative 确认高档包含低档：单模型档里地图和历史都已砍掉。
func TestDegradeIsCumulative(t *testing.T) {
	cfg := config.Default()
	none := degradeTo(LevelNone, proEst, cfg)
	if none.Map != 6000 || none.History != 8000 || none.Model != "deepseek-v4-pro" {
		t.Fatalf("正常档不该改动估算: %+v", none)
	}
	single := degradeTo(LevelSingleModel, proEst, cfg)
	if single.Map != 0 || single.History != 3000 || single.Model != cfg.Model.Edit {
		t.Fatalf("单模型档 = %+v，应同时砍地图、压历史、换 edit 模型", single)
	}
	if single.Prompt != 15000-6000-5000 {
		t.Fatalf("单模型档 prompt = %d, 期望 4000", single.Prompt)
	}
}

// TestPeakCostsDouble 峰谷差价必须是精确的 2 倍（DESIGN §8.6 的成本量级靠它）。
func TestPeakCostsDouble(t *testing.T) {
	mk := func(at string) Decision {
		e := newEnv(t, at, false, func(c *config.Config) { c.PeakLock = false })
		d, err := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 14000, Output: 600})
		if err != nil {
			t.Fatalf("Preflight: %v", err)
		}
		if !d.Allow || d.Locked {
			t.Fatalf("peak_lock=false 时不该锁: %+v", d)
		}
		return d
	}
	off := mk("2026-12-02 20:00")
	peak := mk("2026-12-02 10:00")
	if !peak.Peak || off.Peak {
		t.Fatalf("时段判定错了: peak=%v off=%v", peak.Peak, off.Peak)
	}
	if r := peak.Cost / off.Cost; r < 1.999 || r > 2.001 {
		t.Fatalf("高峰/空闲 = %.4f, 期望 2", r)
	}
}

// TestRejectLeavesLedgerAlone Preflight 只读账本：拒发时不写、也不该写。
func TestRejectLeavesLedgerAlone(t *testing.T) {
	e := newEnv(t, "2026-12-02 20:00", false, nil)
	e.seed(t, 1.0)
	before, err := e.l.Sum(time.Time{}, "CNY")
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.g.Preflight(proEst)
	if err != nil {
		t.Fatal(err)
	}
	if d.Allow {
		t.Fatalf("今日额度已满，不该放行: %+v", d)
	}
	after, err := e.l.Sum(time.Time{}, "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if after.Turns != before.Turns {
		t.Fatalf("预检写了账本：%d → %d 条", before.Turns, after.Turns)
	}
}

// TestTurnCapRejected 单轮上限不该被降级绕过：没东西可降时只能拒。
func TestTurnCapRejected(t *testing.T) {
	e := newEnv(t, "2026-12-02 20:00", false, nil)
	d, err := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 20000, Output: 600})
	if err != nil {
		t.Fatal(err)
	}
	if d.Level != LevelReject || d.Allow {
		t.Fatalf("超单轮上限应拒发: %+v", d)
	}
	if !strings.Contains(d.Reason, "单轮上限") {
		t.Fatalf("原因该指向单轮上限，实际: %s", d.Reason)
	}
}

// TestOutputClampedToMaxOut 估算输出超上限时按上限算，别把 1 万输出当正常。
func TestOutputClampedToMaxOut(t *testing.T) {
	e := newEnv(t, "2026-12-02 20:00", false, nil)
	d, err := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 1000, Output: 99999})
	if err != nil {
		t.Fatal(err)
	}
	if d.Estimate.Output != e.g.Config().MaxOutTokens {
		t.Fatalf("输出 = %d, 期望被压到 %d", d.Estimate.Output, e.g.Config().MaxOutTokens)
	}
}

func TestPeakLockedByDefault(t *testing.T) {
	e := newEnv(t, "2026-12-02 10:00", true, nil)
	d, err := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 1000, Output: 100})
	if err != nil {
		t.Fatal(err)
	}
	if d.Allow || !d.Locked || d.Level != LevelLocked {
		t.Fatalf("高峰未解锁必须拦住: %+v", d)
	}
	if d.Cost <= 0 {
		t.Fatal("锁定文案要能显示这轮多少钱，Cost 不该为 0")
	}
	if !strings.Contains(d.Reason, "空闲") {
		t.Fatalf("原因该提示何时恢复空闲价: %s", d.Reason)
	}
}

// TestUnlockScopeIsWindow 解锁有效期到当前高峰窗口结束，不是到当天结束。
func TestUnlockScopeIsWindow(t *testing.T) {
	e := newEnv(t, "2026-12-02 09:30", true, nil)
	res, w := e.g.Unlock("1111")
	if res != UnlockOK {
		t.Fatalf("密码 1111 应放行，实际 %v", res)
	}
	if !w.Next.Equal(pt(t, "2026-12-02 12:00")) {
		t.Fatalf("解锁窗口结束 = %v, 期望 12:00", w.Next)
	}
	if !e.g.Lock().Until().Equal(pt(t, "2026-12-02 12:00")) {
		t.Fatalf("锁的到期 = %v, 期望 12:00", e.g.Lock().Until())
	}

	d, _ := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 1000, Output: 100})
	if !d.Allow || d.Locked || !d.Peak {
		t.Fatalf("解锁后同一窗口内应放行且仍标高峰: %+v", d)
	}

	e.clock = pt(t, "2026-12-02 12:01")
	if d, _ := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 1000, Output: 100}); d.Locked {
		t.Fatal("12:00 之后是空闲，不该锁")
	}

	e.clock = pt(t, "2026-12-02 14:00")
	d, _ = e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 1000, Output: 100})
	if !d.Locked {
		t.Fatal("跨到 14:00 的新高峰必须重新上锁，09:30 的解锁不该继承")
	}
}

func TestThreeWrongAttemptsBlockSession(t *testing.T) {
	e := newEnv(t, "2026-12-02 10:00", true, nil)
	for i := 1; i <= MaxUnlockAttempts; i++ {
		res, _ := e.g.Unlock("0000")
		if i < MaxUnlockAttempts && res != UnlockWrong {
			t.Fatalf("第 %d 次应为密码错，实际 %v", i, res)
		}
		if i == MaxUnlockAttempts && res != UnlockBlocked {
			t.Fatalf("第 %d 次应封住，实际 %v", i, res)
		}
	}
	if res, _ := e.g.Unlock("1111"); res != UnlockBlocked {
		t.Fatalf("封住后即使密码正确也不该放行，实际 %v", res)
	}
	if !e.g.Lock().Blocked() || e.g.Lock().Fails() != MaxUnlockAttempts {
		t.Fatal("状态应为 blocked 且记满次数（要能写进账本 Note）")
	}
}

func TestWrongThenRightClearsFails(t *testing.T) {
	e := newEnv(t, "2026-12-02 10:00", true, nil)
	if res, _ := e.g.Unlock("0000"); res != UnlockWrong {
		t.Fatalf("第一次应错: %v", res)
	}
	if res, _ := e.g.Unlock("1111"); res != UnlockOK {
		t.Fatalf("猜对一次就该放行: %v", res)
	}
	if e.g.Lock().Fails() != 0 {
		t.Fatal("放行后错误次数应清零")
	}
}

func TestNoTTYHasNoUnlockEntry(t *testing.T) {
	e := newEnv(t, "2026-12-02 10:00", false, nil)
	if res, _ := e.g.Unlock("1111"); res != UnlockNoTTY {
		t.Fatalf("非 TTY 必须拒绝解锁，实际 %v", res)
	}
	if d, _ := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 1000, Output: 100}); !d.Locked {
		t.Fatal("非 TTY 又没 --peak-override 时应保持锁定")
	}
	if res, _ := e.g.ForceUnlock("1111"); res != UnlockOK {
		t.Fatalf("--peak-override 走 ForceUnlock，应可用: %v", res)
	}
	if d, _ := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 1000, Output: 100}); !d.Allow {
		t.Fatalf("强制解锁后应放行: %s", d.Reason)
	}
}

func TestForceUnlockStillChecksPassword(t *testing.T) {
	e := newEnv(t, "2026-12-02 10:00", false, nil)
	if res, _ := e.g.ForceUnlock("bad"); res != UnlockWrong {
		t.Fatalf("--peak-override 不能变成万能钥匙，密码错要拒: %v", res)
	}
}

func TestPeakLockDisabledWarnsButAllows(t *testing.T) {
	e := newEnv(t, "2026-12-02 10:00", true, func(c *config.Config) { c.PeakLock = false })
	d, err := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 1000, Output: 100})
	if err != nil {
		t.Fatal(err)
	}
	if d.Locked || !d.Allow {
		t.Fatalf("peak_lock=false 时不该锁: %+v", d)
	}
	if !d.Peak {
		t.Fatal("仍要标出高峰，让上层能提示差价")
	}
}

func TestCommitFillsDefaults(t *testing.T) {
	e := newEnv(t, "2026-12-02 20:00", false, nil)
	if err := e.g.Commit(ledger.Record{Model: "deepseek-flash", Prompt: 10, Cost: 0.001}); err != nil {
		t.Fatal(err)
	}
	agg, err := e.l.Sum(pt(t, "2026-12-02 00:00"), "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if agg.Turns != 1 || agg.Cost != 0.001 {
		t.Fatalf("Commit 该落一条 CNY 记录: %+v", agg)
	}
}

// TestFlatProviderSkipsPeakLock 平价 provider 在高峰时段不该被锁：
// 锁它省不到钱，只会把人挡在外面。
func TestFlatProviderSkipsPeakLock(t *testing.T) {
	e := newEnv(t, "2026-12-02 10:00", true, func(c *config.Config) {
		c.Active = "google"
		c.AllowFreeTier = true
		c.MaxCostPerDay = 1.00 // 美元
	})
	d, err := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 14000, Output: 600})
	if err != nil {
		t.Fatal(err)
	}
	if d.Locked {
		t.Fatalf("平价 provider 不该被高峰锁: %+v", d)
	}
	if !d.Allow {
		t.Fatalf("应放行: %+v", d)
	}
	if d.Currency != "USD" {
		t.Fatalf("Google 必须记美元，当前 %q", d.Currency)
	}
}

// TestDeepSeekStillLocksAtPeak 确认换 provider 后 DeepSeek 的锁没被一起豁免。
func TestDeepSeekStillLocksAtPeak(t *testing.T) {
	e := newEnv(t, "2026-12-02 10:00", true, nil)
	d, err := e.g.Preflight(Estimate{Model: "deepseek-flash", Prompt: 14000, Output: 600})
	if err != nil {
		t.Fatal(err)
	}
	if !d.Locked {
		t.Fatalf("DeepSeek 高峰必须仍然锁: %+v", d)
	}
}
