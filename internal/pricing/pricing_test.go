package pricing

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type peakCase struct {
	Name   string `json:"name"`
	At     string `json:"at"`
	Peak   bool   `json:"peak"`
	Reason string `json:"reason"`
	Next   string `json:"next"`
}

func loadJSON[T any](t *testing.T, rel string) T {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "pricing", rel))
	if err != nil {
		t.Fatalf("读取 %s: %v", rel, err)
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("解析 %s: %v", rel, err)
	}
	return v
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("时刻 %q 解析失败: %v", s, err)
	}
	return v
}

func TestAt(t *testing.T) {
	h := HolidaysDefault()
	suite := loadJSON[struct {
		Cases []peakCase `json:"cases"`
	}](t, "peak_cases.json")

	if len(suite.Cases) == 0 {
		t.Fatal("peak_cases.json 没有用例")
	}
	for _, c := range suite.Cases {
		t.Run(c.Name, func(t *testing.T) {
			at := mustTime(t, c.At)
			w := At(at, h)

			if w.Peak != c.Peak {
				t.Errorf("Peak = %v，期望 %v（reason=%s）", w.Peak, c.Peak, w.Reason)
			}
			if string(w.Reason) != c.Reason {
				t.Errorf("Reason = %q，期望 %q", w.Reason, c.Reason)
			}
			if want := mustTime(t, c.Next); !w.Next.Equal(want) {
				t.Errorf("Next = %s，期望 %s", w.Next.In(Beijing).Format(time.RFC3339), want.In(Beijing).Format(time.RFC3339))
			}
			if w.NextPeak != IsPeak(w.Next, h) {
				t.Errorf("NextPeak 与 IsPeak(Next) 不一致")
			}
		})
	}
}

func TestAtUncoveredYearAssumesNoHoliday(t *testing.T) {
	h := HolidaysDefault()
	// 2030 年没有节假日数据：工作日窗口内按高峰（可能高估），并标 Assumed。
	at := mustTime(t, "2030-06-05T10:00:00+08:00") // 周三
	w := At(at, h)
	if !w.Peak {
		t.Errorf("未知年份的工作日窗口内应按高峰保守处理，实际 Peak=false")
	}
	if !w.Assumed {
		t.Errorf("未知年份应标 Assumed=true")
	}

	// 已知年份不应凭空标 Assumed。
	if At(mustTime(t, "2026-12-01T10:00:00+08:00"), h).Assumed {
		t.Errorf("2026 已收录节假日，不该标 Assumed")
	}
}

func TestHolidaysCoverage(t *testing.T) {
	years := HolidaysDefault().CoveredYears()
	if len(years) < 2 {
		t.Fatalf("节假日表至少应覆盖 2 年，实际 %v", years)
	}
	for _, y := range years {
		if !HolidaysDefault().CoversYear(y) {
			t.Errorf("CoveredYears 里的 %d 却 CoversYear=false", y)
		}
	}
}

func TestUntilSwitch(t *testing.T) {
	h := HolidaysDefault()
	at := mustTime(t, "2026-12-01T09:30:00+08:00")
	if got, want := UntilSwitch(at, h), 150*time.Minute; got != want {
		t.Errorf("UntilSwitch = %v，期望 %v（09:30 → 12:00）", got, want)
	}
}

// 空闲价恒为高峰价的一半，是官方定义。牌价手改后必须立刻在这里炸出来。
func TestOffIsHalfOfPeak(t *testing.T) {
	tbl := Default()
	for _, name := range tbl.Names() {
		for _, cur := range []string{CurrencyCNY, CurrencyUSD} {
			peak, ok := tbl.Rate(name, cur, true)
			off, _ := tbl.Rate(name, cur, false)
			if !ok {
				t.Fatalf("%s/%s 取不到牌价", name, cur)
			}
			if math.Abs(off.Hit*2-peak.Hit) > 1e-12 ||
				math.Abs(off.Miss*2-peak.Miss) > 1e-12 ||
				math.Abs(off.Out*2-peak.Out) > 1e-12 {
				t.Errorf("%s/%s 空闲价不是高峰价的一半: peak=%+v off=%+v", name, cur, peak, off)
			}
		}
	}
}

func TestResolve(t *testing.T) {
	tbl := Default()
	for _, alias := range []string{"deepseek-v4-flash", "deepseek-v4-flash-vision-exp"} {
		if canon, ok := tbl.Resolve(alias); !ok || canon != "deepseek-flash" {
			t.Errorf("别名 %q 应解析到 deepseek-flash，实际 %q ok=%v", alias, canon, ok)
		}
	}
	if _, ok := tbl.Rate("no-such-model", CurrencyCNY, true); ok {
		t.Errorf("未知模型不该取到牌价")
	}
	if names := tbl.Names(); len(names) != 2 {
		t.Errorf("牌价表应有 2 个模型，实际 %v", names)
	}
}

func TestStale(t *testing.T) {
	tbl := Default()
	verified, err := time.Parse("2006-01-02", tbl.VerifiedAt)
	if err != nil {
		t.Fatalf("VerifiedAt 不是 YYYY-MM-DD: %v", err)
	}
	if tbl.Stale(verified.Add(10 * 24 * time.Hour)) {
		t.Errorf("核对后 10 天不应判过时")
	}
	if !tbl.Stale(verified.Add(StaleAfter + 24*time.Hour)) {
		t.Errorf("超过 %v 应判过时", StaleAfter)
	}
}

func TestMoney(t *testing.T) {
	cases := []struct {
		cur  string
		v    float64
		want string
	}{
		{CurrencyCNY, 0, "¥0"},
		{CurrencyCNY, 0.00001, "¥<0.0001"},
		{CurrencyCNY, 0.00544, "¥0.0054"},
		{CurrencyCNY, 1.0, "¥1.00"},
		{CurrencyUSD, 1.98, "$1.98"},
	}
	for _, c := range cases {
		if got := Money(c.cur, c.v); got != c.want {
			t.Errorf("Money(%s, %v) = %q，期望 %q", c.cur, c.v, got, c.want)
		}
	}
}

// TestFlatTableHasNoPeak 平价表（Google）必须满足三条：
// 峰谷同价、TimeVarying 为 false、按 USD 计出的钱不为零。
func TestFlatTableHasNoPeak(t *testing.T) {
	tbl := For("google")
	if tbl.Names() == nil || len(tbl.Names()) == 0 {
		t.Fatal("Google 牌价表为空")
	}
	if tbl.TimeVarying("gemini-3-flash-preview", CurrencyUSD) {
		t.Fatal("Google 无峰谷，TimeVarying 必须为 false")
	}
	peak, ok1 := tbl.Rate("gemini-3-flash-preview", CurrencyUSD, true)
	off, ok2 := tbl.Rate("gemini-3-flash-preview", CurrencyUSD, false)
	if !ok1 || !ok2 || peak != off {
		t.Fatalf("峰谷必定同价: peak=%+v off=%+v", peak, off)
	}

	est, err := Cost(tbl, HolidaysDefault(), "gemini-flash", CurrencyUSD, Tokens{Miss: 10000, Out: 600}, time.Now())
	if err != nil {
		t.Fatalf("计价: %v", err)
	}
	if est.Cost <= 0 {
		t.Fatalf("成本应大于 0，当前 %v", est.Cost)
	}
	if est.Money()[:1] != "$" {
		t.Fatalf("Google 账必须是美元: %s", est.Money())
	}
}

// TestDeepSeekStillHasPeak 确保放宽平价校验后，DeepSeek 的峰谷差异没被一起放掉。
func TestDeepSeekStillHasPeak(t *testing.T) {
	tbl := Default()
	if !tbl.TimeVarying("deepseek-flash", CurrencyCNY) {
		t.Fatal("DeepSeek 是峰谷定价，TimeVarying 必须为 true")
	}
}
