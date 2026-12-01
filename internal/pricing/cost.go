package pricing

import (
	"errors"
	"fmt"
	"time"
)

var (
	// ErrUnknownModel 表示牌价表里没有这个模型（含别名）。
	ErrUnknownModel = errors.New("pricing: 未知模型")
	// ErrUnknownCurrency 表示该模型没有这个币种的牌价。
	ErrUnknownCurrency = errors.New("pricing: 未知币种")
	// ErrNegativeTokens 表示调用方算出了负数，宁可报错也不要记一笔负账。
	ErrNegativeTokens = errors.New("pricing: token 数不能为负")
)

// Tokens 是一次请求的用量，单位是 token（不是百万）。
//
// Out 已包含思维链（reasoning）token：DeepSeek 对两者同价，分开记没有意义，
// 但账本里仍可另存 Reasoning 供复盘。
type Tokens struct {
	Hit  int // 输入·缓存命中
	Miss int // 输入·未命中
	Out  int // 输出（含思维链）
	// NoCacheInfo 表示上游没给缓存字段。此时整段输入按未命中价计——宁可高估。
	NoCacheInfo bool
}

// Estimate 是一笔账的计算结果。Cost 单位是币种本身（元 / 美元）。
type Estimate struct {
	Model    string
	Currency string
	Cost     float64
	Rate     Rate
	Peak     bool
	Reason   Reason
	// Assumed 表示这笔账里有"估算"成分：缓存字段缺失，或当年节假日表缺失。
	// 展示时必须标 ≈，不能让用户以为是精确账单。
	Assumed bool
}

// Money 按币种格式化，方便直接写进文案。
func (e Estimate) Money() string { return Money(e.Currency, e.Cost) }

// Cost 按 DESIGN.md §8.4.3 的顺序计费：
//
//	时段 → 命中部分 × hit 价 → 未命中部分 × miss 价 → 输出 × out 价。
func Cost(t *Table, h *Holidays, name, currency string, tok Tokens, at time.Time) (Estimate, error) {
	if t == nil {
		t = Default()
	}
	canon, ok := t.Resolve(name)
	if !ok {
		return Estimate{}, fmt.Errorf("%w: %q", ErrUnknownModel, name)
	}
	if _, ok := t.Models[canon].Price[currency]; !ok {
		return Estimate{}, fmt.Errorf("%w: %q（模型 %s）", ErrUnknownCurrency, currency, canon)
	}
	if tok.Hit < 0 || tok.Miss < 0 || tok.Out < 0 {
		return Estimate{}, fmt.Errorf("%w（hit=%d miss=%d out=%d）", ErrNegativeTokens, tok.Hit, tok.Miss, tok.Out)
	}

	w := At(at, h)
	rate, _ := t.Rate(canon, currency, w.Peak)

	hit, miss := tok.Hit, tok.Miss
	assumed := w.Assumed
	if tok.NoCacheInfo {
		// 没给缓存字段：整段输入按未命中价，宁可高估。
		miss += hit
		hit = 0
		assumed = true
	}

	cost := (float64(hit)*rate.Hit + float64(miss)*rate.Miss + float64(tok.Out)*rate.Out) / float64(UnitTokens)

	return Estimate{
		Model:    canon,
		Currency: currency,
		Cost:     cost,
		Rate:     rate,
		Peak:     w.Peak,
		Reason:   w.Reason,
		Assumed:  assumed,
	}, nil
}
