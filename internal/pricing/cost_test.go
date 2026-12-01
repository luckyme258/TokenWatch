package pricing

import (
	"errors"
	"math"
	"testing"
)

type costCase struct {
	Name     string  `json:"name"`
	Model    string  `json:"model"`
	Currency string  `json:"currency"`
	At       string  `json:"at"`
	Want     float64 `json:"want"`
	Assumed  bool    `json:"assumed"`
	Tokens   struct {
		Hit     int  `json:"hit"`
		Miss    int  `json:"miss"`
		Out     int  `json:"out"`
		NoCache bool `json:"nocache"`
	} `json:"tokens"`
}

func TestCost(t *testing.T) {
	tbl := Default()
	h := HolidaysDefault()
	suite := loadJSON[struct {
		Cases []costCase `json:"cases"`
	}](t, "cost_cases.json")

	if len(suite.Cases) == 0 {
		t.Fatal("cost_cases.json 没有用例")
	}
	for _, c := range suite.Cases {
		t.Run(c.Name, func(t *testing.T) {
			tok := Tokens{
				Hit:         c.Tokens.Hit,
				Miss:        c.Tokens.Miss,
				Out:         c.Tokens.Out,
				NoCacheInfo: c.Tokens.NoCache,
			}
			est, err := Cost(tbl, h, c.Model, c.Currency, tok, mustTime(t, c.At))
			if err != nil {
				t.Fatalf("Cost 报错: %v", err)
			}
			if math.Abs(est.Cost-c.Want) > 1e-9 {
				t.Errorf("Cost = %.9f，期望 %.9f（rate=%+v peak=%v）", est.Cost, c.Want, est.Rate, est.Peak)
			}
			if est.Assumed != c.Assumed {
				t.Errorf("Assumed = %v，期望 %v", est.Assumed, c.Assumed)
			}
			if est.Model != "deepseek-flash" && est.Model != "deepseek-v4-pro" {
				t.Errorf("Model 未归一成正式名: %q", est.Model)
			}
		})
	}
}

// 同一份 usage 跑峰/谷，金额恰好差一倍——这是整套"等一会儿省一半"文案的算术基础。
func TestPeakCostsDouble(t *testing.T) {
	tbl := Default()
	h := HolidaysDefault()
	tok := Tokens{Hit: 5000, Miss: 5000, Out: 600}

	off, err := Cost(tbl, h, "deepseek-flash", CurrencyCNY, tok, mustTime(t, "2026-12-05T10:00:00+08:00"))
	if err != nil {
		t.Fatal(err)
	}
	peak, err := Cost(tbl, h, "deepseek-flash", CurrencyCNY, tok, mustTime(t, "2026-12-01T10:00:00+08:00"))
	if err != nil {
		t.Fatal(err)
	}
	if off.Peak {
		t.Fatalf("空闲时刻被判成高峰")
	}
	if !peak.Peak {
		t.Fatalf("高峰时刻被判成空闲")
	}
	if math.Abs(peak.Cost-2*off.Cost) > 1e-12 {
		t.Errorf("峰价 %.9f 不是谷价 %.9f 的两倍", peak.Cost, off.Cost)
	}
}

func TestCostRejects(t *testing.T) {
	tbl := Default()
	h := HolidaysDefault()
	at := mustTime(t, "2026-12-05T10:00:00+08:00")

	_, err := Cost(tbl, h, "no-such-model", CurrencyCNY, Tokens{Miss: 1}, at)
	if !errors.Is(err, ErrUnknownModel) {
		t.Errorf("未知模型应返回 ErrUnknownModel，实际 %v", err)
	}

	_, err = Cost(tbl, h, "deepseek-flash", "EUR", Tokens{Miss: 1}, at)
	if !errors.Is(err, ErrUnknownCurrency) {
		t.Errorf("未知币种应返回 ErrUnknownCurrency，实际 %v", err)
	}

	_, err = Cost(tbl, h, "deepseek-flash", CurrencyCNY, Tokens{Miss: -1}, at)
	if !errors.Is(err, ErrNegativeTokens) {
		t.Errorf("负数 token 应返回 ErrNegativeTokens，实际 %v", err)
	}
}

func TestCostZeroIsZero(t *testing.T) {
	tbl := Default()
	h := HolidaysDefault()
	est, err := Cost(tbl, h, "deepseek-flash", CurrencyCNY, Tokens{}, mustTime(t, "2026-12-05T10:00:00+08:00"))
	if err != nil {
		t.Fatal(err)
	}
	if est.Cost != 0 {
		t.Errorf("零用量应为 0，实际 %v", est.Cost)
	}
	if got := est.Money(); got != "¥0" {
		t.Errorf("零金额格式化 = %q，期望 ¥0", got)
	}
}

// 1 元日额度能跑多少轮——把 DESIGN §8.6 的量级钉成测试，避免牌价改了没人发现。
func TestDailyBudgetMagnitude(t *testing.T) {
	tbl := Default()
	h := HolidaysDefault()
	// 空闲价、全未命中、典型一轮 14.8k 输入 + 600 输出 ≈ 0.0172 元
	perTurn, err := Cost(tbl, h, "deepseek-flash", CurrencyCNY,
		Tokens{Miss: 14800, Out: 600}, mustTime(t, "2026-12-05T10:00:00+08:00"))
	if err != nil {
		t.Fatal(err)
	}
	turns := 1.0 / perTurn.Cost
	if turns < 55 || turns > 60 {
		t.Errorf("1 元在空闲价下应约 58 轮，实际 %.1f 轮（单轮 %.6f 元）", turns, perTurn.Cost)
	}
}
