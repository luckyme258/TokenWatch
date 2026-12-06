package reconcile

import (
	"testing"
	"time"

	"github.com/luckyme258/tokenwatch/internal/provider"
)

func snap(total float64) Snapshot {
	return Snapshot{Provider: "deepseek", Currency: "CNY", TS: time.Unix(0, 0), Total: total}
}

func cur(total float64) provider.Balance {
	return provider.Balance{Currency: "CNY", Total: total, Available: true}
}

func TestCompare(t *testing.T) {
	cases := []struct {
		name    string
		base    float64
		now     float64
		spent   float64
		verdict Verdict
		diff    float64
	}{
		{"完全一致", 100, 97.5, 2.5, VerdictMatch, 0},
		{"账本偏高 10%（缓存估保守）", 100, 97.5, 2.75, VerdictOver, -0.25},
		{"账本偏低 20%（漏计思考 token）", 100, 96.0, 3.2, VerdictUnder, 0.8},
		{"区间内没花过钱", 100, 100, 0, VerdictMatch, 0},
		{"充过值，余额反而涨", 100, 150, 1.0, VerdictTopUp, -51},
	}
	for _, c := range cases {
		r := Compare(snap(c.base), cur(c.now), c.spent)
		if r.Verdict != c.verdict {
			t.Errorf("%s: verdict = %v，期望 %v（diff=%v）", c.name, r.Verdict, c.verdict, r.Diff)
		}
		if d := r.Diff - c.diff; d > 1e-9 || d < -1e-9 {
			t.Errorf("%s: diff = %v，期望 %v", c.name, r.Diff, c.diff)
		}
	}
}

func TestCompareZeroSpentHasNoRatio(t *testing.T) {
	r := Compare(snap(100), cur(100), 0)
	if r.Ratio != 0 {
		t.Fatalf("花费为 0 时不该算出比例，当前 %v", r.Ratio)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	t.Setenv("TW_BALANCE", t.TempDir()+"/balance.json")

	if _, ok, err := Load(); err != nil || ok {
		t.Fatalf("没有快照时应返回 (false, nil)，实际 ok=%v err=%v", ok, err)
	}

	want := sampleSnapshot()
	if err := Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, ok, err := Load()
	if err != nil || !ok {
		t.Fatalf("Load: ok=%v err=%v", ok, err)
	}
	if got.Total != want.Total || got.Currency != want.Currency || !got.TS.Equal(want.TS) {
		t.Fatalf("往返不一致: got=%+v want=%+v", got, want)
	}
}

func sampleSnapshot() Snapshot {
	return SnapshotOf("deepseek", provider.Balance{
		Currency: "CNY", Total: 12.34, Granted: 2, ToppedUp: 10.34, Available: true,
	}, time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC))
}

