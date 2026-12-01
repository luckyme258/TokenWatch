package ledger

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/luckyme258/tokenwatch/internal/llm"
	"github.com/luckyme258/tokenwatch/internal/pricing"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, pricing.Beijing)
	if err != nil {
		t.Fatalf("解析时间 %q: %v", s, err)
	}
	return v
}

func TestAppendAndSum(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "ledger.jsonl")
	l := Open(path)

	recs := []Record{
		{TS: at(t, "2026-12-01 09:10"), Model: "deepseek-flash", Prompt: 12000, CacheHit: 12000, Completion: 500, Currency: "CNY", Cost: 0.003, Source: "reported", Peak: true},
		{TS: at(t, "2026-12-01 15:30"), Model: "deepseek-flash", Prompt: 14800, Completion: 600, Currency: "CNY", Cost: 0.0172, Source: "estimated", Assumed: true},
		{TS: at(t, "2026-12-01 20:00"), Model: "deepseek-v4-pro", Prompt: 20000, Completion: 800, Currency: "CNY", Cost: 0.042, Source: "mixed", Override: true, Peak: true, Note: "解锁硬上"},
		{TS: at(t, "2026-11-30 20:00"), Model: "deepseek-flash", Prompt: 1000, Completion: 100, Currency: "CNY", Cost: 0.001, Source: "reported"}, // 昨天，不该进今天
		{TS: at(t, "2026-12-01 20:00"), Model: "deepseek-flash", Prompt: 1000, Completion: 100, Currency: "USD", Cost: 0.002, Source: "reported"}, // 另一币种
	}
	for _, r := range recs {
		if err := l.Append(r); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	day := time.Date(2026, 12, 1, 0, 0, 0, 0, pricing.Beijing)
	agg, err := l.Sum(day, "CNY")
	if err != nil {
		t.Fatalf("Sum: %v", err)
	}
	if agg.Turns != 3 {
		t.Fatalf("Turns = %d, 期望 3（跨日与跨币种都要排除）", agg.Turns)
	}
	if got, want := agg.Cost, 0.003+0.0172+0.042; got < want-1e-9 || got > want+1e-9 {
		t.Fatalf("Cost = %v, 期望 %v", got, want)
	}
	if agg.Estimated != 2 {
		t.Fatalf("Estimated = %d, 期望 2（estimated + mixed）", agg.Estimated)
	}
	if agg.OverrideCost < 0.0419 || agg.OverrideCost > 0.0421 {
		t.Fatalf("OverrideCost = %v, 期望 0.042", agg.OverrideCost)
	}
	if agg.PeakCost < 0.0449 || agg.PeakCost > 0.0451 {
		t.Fatalf("PeakCost = %v, 期望 0.045", agg.PeakCost)
	}
	// 时间要按时刻比，不能按结构比：JSON 往返后 Location 指针会换一个
	if !agg.First.Equal(at(t, "2026-12-01 09:10")) || !agg.Last.Equal(at(t, "2026-12-01 20:00")) {
		t.Fatalf("First/Last = %v/%v", agg.First, agg.Last)
	}

	// 只要 USD 那头
	usd, err := l.Sum(time.Time{}, "USD")
	if err != nil {
		t.Fatalf("Sum USD: %v", err)
	}
	if usd.Turns != 1 || usd.Cost != 0.002 {
		t.Fatalf("USD 汇总 = %+v", usd)
	}
}

func TestSumMissingFileIsEmptyNotError(t *testing.T) {
	l := Open(filepath.Join(t.TempDir(), "nope", "ledger.jsonl"))
	agg, err := l.Sum(time.Time{}, "CNY")
	if err != nil {
		t.Fatalf("账本不存在时应返回空汇总，实际报错: %v", err)
	}
	if agg.Turns != 0 || agg.Cost != 0 {
		t.Fatalf("空汇总 = %+v", agg)
	}
}

func TestAppendRejectsNoCurrency(t *testing.T) {
	l := Open(filepath.Join(t.TempDir(), "ledger.jsonl"))
	if err := l.Append(Record{TS: time.Now(), Model: "x", Cost: 1}); err == nil {
		t.Fatal("缺 currency 必须拒绝：否则日额度汇总会跨币种混算")
	}
	if err := l.Append(Record{Model: "x", Currency: "CNY"}); err == nil {
		t.Fatal("缺 ts 必须拒绝：否则无法判断属于哪一天")
	}
}

func TestSumCountsBadLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	good := `{"ts":"2026-12-01T02:00:00Z","model":"deepseek-flash","currency":"CNY","cost":0.01,"source":"reported"}`
	content := good + "\n{坏行\n\n" + good + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	agg, err := Open(path).Sum(time.Time{}, "CNY")
	if err != nil {
		t.Fatalf("Sum: %v", err)
	}
	if agg.Turns != 2 {
		t.Fatalf("Turns = %d, 期望 2", agg.Turns)
	}
	if agg.Bad != 1 {
		t.Fatalf("Bad = %d, 期望 1（坏行要计数而不是静默吞掉）", agg.Bad)
	}
}

func TestSourceOf(t *testing.T) {
	cases := map[string]string{"reported": "reported", "estimated": "estimated", "mixed": "mixed", "": "estimated"}
	for in, want := range cases {
		if got := SourceOf(llm.UsageSource(in)); got != want {
			t.Fatalf("SourceOf(%q) = %q, 期望 %q", in, got, want)
		}
	}
}
