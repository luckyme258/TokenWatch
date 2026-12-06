// Package reconcile 把"服务端余额"与"本地账本"对起来。
//
// 为什么需要它：账本的准确性在 DeepSeek 上是可以被外部验证的（有 /user/balance），
// 在 Google 上是不可验证的（没有余额接口）。所以这个包只做一件事：
// 拿一个基线余额、一个当前余额、本地记账花费，算出"差多少"，并把差额归到一个可解释的原因上。
//
// 它不做推断：差额可能是漏计、可能是牌价变了、也可能是用户刚充过值。包只负责把三种
// 情况分开说清楚，不替人下结论。
package reconcile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luckyme258/tokenwatch/internal/provider"
)

// Snapshot 是一次余额快照，落盘后作为下次对账的基线。
type Snapshot struct {
	Provider string    `json:"provider"`
	Currency string    `json:"currency"`
	TS       time.Time `json:"ts"`
	Total    float64   `json:"total"`
	Granted  float64   `json:"granted,omitempty"`
	ToppedUp float64   `json:"topped_up,omitempty"`
}

// Verdict 是对账结论。
type Verdict int

const (
	// VerdictMatch 差额在容差内：账本可信。
	VerdictMatch Verdict = iota
	// VerdictOver 账本记得比实际花的多（常见于缓存按未命中估算，属于保守）。
	VerdictOver
	// VerdictUnder 账本记得比实际花的少：漏计、涨价，或上游口径变了。
	VerdictUnder
	// VerdictTopUp 余额反而涨了：这段时间充过值/发过赠金，基线失效。
	VerdictTopUp
)

func (v Verdict) String() string {
	switch v {
	case VerdictMatch:
		return "一致"
	case VerdictOver:
		return "账本偏高"
	case VerdictUnder:
		return "账本偏低"
	case VerdictTopUp:
		return "余额增加"
	}
	return "未知"
}

// Result 是一次对账的全部数字。金额单位是快照自己的币种。
type Result struct {
	Baseline Snapshot
	Current  provider.Balance
	// Spent 是本地账本在 (Baseline.TS, now] 区间记下的花费。
	Spent float64
	// Actual 是服务端余额的减少量（基线 − 当前）。负数说明余额涨了。
	Actual float64
	// Diff = Actual − Spent。正数表示实际花得比账本多。
	Diff float64
	// Ratio 是 Diff / Spent；Spent 为 0 时为 0。
	Ratio   float64
	Verdict Verdict
}

// Tolerance 是判定"一致"的相对容差。5% 足够宽：缓存估算、四舍五入、汇率取整都吃得下，
// 而 5% 以上的系统性偏差一定是口径问题，不是噪声。
const Tolerance = 0.05

// Compare 计算一次对账。
func Compare(base Snapshot, cur provider.Balance, spent float64) Result {
	r := Result{
		Baseline: base,
		Current:  cur,
		Spent:    spent,
		Actual:   base.Total - cur.Total,
	}
	r.Diff = r.Actual - r.Spent
	if r.Spent != 0 {
		r.Ratio = r.Diff / r.Spent
	}

	switch {
	case r.Actual < -0.01:
		// 余额涨了：充过值或发了赠金，基线作废。
		r.Verdict = VerdictTopUp
	case r.Spent == 0:
		r.Verdict = VerdictMatch
	case r.Ratio > Tolerance:
		r.Verdict = VerdictUnder
	case r.Ratio < -Tolerance:
		r.Verdict = VerdictOver
	default:
		r.Verdict = VerdictMatch
	}
	return r
}

// Path 返回快照文件路径；TW_BALANCE 可覆盖（测试用）。
func Path() string {
	if p := strings.TrimSpace(os.Getenv("TW_BALANCE")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".tokenwatch", "balance.json")
	}
	return filepath.Join(home, ".tokenwatch", "balance.json")
}

// Load 读快照；不存在时返回 (零值, false, nil)——"没有基线"不是错误。
func Load() (Snapshot, bool, error) {
	b, err := os.ReadFile(Path())
	if errors.Is(err, os.ErrNotExist) {
		return Snapshot{}, false, nil
	}
	if err != nil {
		return Snapshot{}, false, fmt.Errorf("读取余额快照: %w", err)
	}
	var s Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return Snapshot{}, false, fmt.Errorf("解析余额快照 %s: %w", Path(), err)
	}
	return s, true, nil
}

// Save 原子写快照：先写临时文件再改名，避免半个 JSON 让下次启动直接报错。
func Save(s Snapshot) error {
	path := Path()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建目录: %w", err)
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化快照: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("写临时快照: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("替换快照: %w", err)
	}
	return nil
}

// SnapshotOf 把一次查询结果转成快照。
func SnapshotOf(providerName string, b provider.Balance, ts time.Time) Snapshot {
	return Snapshot{
		Provider: providerName,
		Currency: b.Currency,
		TS:       ts,
		Total:    b.Total,
		Granted:  b.Granted,
		ToppedUp: b.ToppedUp,
	}
}
