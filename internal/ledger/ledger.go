// Package ledger 是本地账单：一轮一条，只追加不修改。
//
// 三条硬约束（DESIGN §8.1）：
//  1. 账本不进仓库，放 ~/.tokenwatch/ledger.jsonl（TW_LEDGER 可覆盖，测试用）。
//  2. 只追加。不改写、不压缩、不"修正历史"——账对不上时要能看见原始记录。
//  3. 每条必带 Peak 与 Assumed。缺了这两项，事后无法判断"这一笔按高峰价算的对不对"。
package ledger

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

// Record 是一轮请求的账单（对应 DESIGN §4 的 Record）。
type Record struct {
	TS         time.Time `json:"ts"`
	Repo       string    `json:"repo,omitempty"`
	Session    string    `json:"session,omitempty"`
	Turn       int       `json:"turn,omitempty"`
	Phase      string    `json:"phase,omitempty"` // plan / edit / chat
	Model      string    `json:"model"`
	Prompt     int       `json:"prompt"`
	CacheHit   int       `json:"cache_hit"`
	CacheMiss  int       `json:"cache_miss"`
	Completion int       `json:"completion"`
	Reasoning  int       `json:"reasoning,omitempty"`
	Source     string    `json:"source"` // reported / estimated / mixed
	Peak       bool      `json:"peak"`
	Currency   string    `json:"currency"`
	Cost       float64   `json:"cost"`
	Override   bool      `json:"override,omitempty"`
	Assumed    bool      `json:"assumed,omitempty"`
	Note       string    `json:"note,omitempty"`
}

// Aggregate 是一段时间的汇总。
type Aggregate struct {
	Currency     string
	Turns        int
	Prompt       int
	Completion   int
	Cost         float64
	PeakCost     float64 // 高峰时段的花费（含解锁硬上的）
	OverrideCost float64 // 解锁后硬上的花费
	Estimated    int     // source != reported 的条数，即"账本里有多少是估的"
	Bad          int     // 解析失败被跳过的行数：非零就该报警，说明账本被外力改过
	First        time.Time
	Last         time.Time
}

// SourceOf 把 llm 侧的 usage 来源转成账本字段，避免上层拼字符串。
func SourceOf(s llm.UsageSource) string {
	switch s {
	case llm.UsageReported:
		return "reported"
	case llm.UsageEstimated:
		return "estimated"
	case llm.UsageMixed:
		return "mixed"
	}
	return "estimated"
}

// Ledger 是账本文件句柄。零值不可用，用 Open 构造。
type Ledger struct {
	path string
}

// Path 返回账本路径；TW_LEDGER 可覆盖。
func Path() string {
	if p := strings.TrimSpace(os.Getenv("TW_LEDGER")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".tokenwatch", "ledger.jsonl")
	}
	return filepath.Join(home, ".tokenwatch", "ledger.jsonl")
}

// Open 打开（不存在则等首次 Append 时创建）。
func Open(path string) *Ledger {
	if path == "" {
		path = Path()
	}
	return &Ledger{path: path}
}

// FilePath 返回实际使用的路径，便于提示用户。
func (l *Ledger) FilePath() string { return l.path }

// Append 追加一条记录。
//
// 一次一行、单次 Write，靠 O_APPEND 保证并发进程不会互相截断（多开 tw 也安全）。
func (l *Ledger) Append(r Record) error {
	if r.Currency == "" {
		return errors.New("ledger: record 缺 currency，账本无法按币种汇总")
	}
	if r.TS.IsZero() {
		return errors.New("ledger: record 缺 ts")
	}
	line, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("ledger: 编码记录: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return fmt.Errorf("ledger: 创建目录: %w", err)
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("ledger: 打开 %s: %w", l.path, err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("ledger: 写入 %s: %w", l.path, err)
	}
	return nil
}

// Sum 汇总 since 之后、指定币种的记录。since 为零值表示全部。
//
// 用流式扫描而不是建索引：账本一天几十行、一年几万行，扫描成本远低于维护索引出错的成本。
func (l *Ledger) Sum(since time.Time, currency string) (Aggregate, error) {
	agg := Aggregate{Currency: currency}
	f, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return agg, nil // 还没记过账，返回空汇总而不是报错
	}
	if err != nil {
		return agg, fmt.Errorf("ledger: 打开 %s: %w", l.path, err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r Record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			agg.Bad++
			continue
		}
		if currency != "" && r.Currency != currency {
			continue
		}
		if !since.IsZero() && r.TS.Before(since) {
			continue
		}
		agg.Turns++
		agg.Prompt += r.Prompt
		agg.Completion += r.Completion
		agg.Cost += r.Cost
		if r.Peak {
			agg.PeakCost += r.Cost
		}
		if r.Override {
			agg.OverrideCost += r.Cost
		}
		if r.Source != "" && r.Source != "reported" {
			agg.Estimated++
		}
		if agg.First.IsZero() || r.TS.Before(agg.First) {
			agg.First = r.TS
		}
		if r.TS.After(agg.Last) {
			agg.Last = r.TS
		}
	}
	if err := sc.Err(); err != nil {
		return agg, fmt.Errorf("ledger: 扫描 %s: %w", l.path, err)
	}
	return agg, nil
}
