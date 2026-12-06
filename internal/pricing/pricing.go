// Package pricing 是"时间 × 缓存 × 输出"的唯一计价来源。
//
// 三条硬约束（DESIGN.md §8.4）：
//  1. 只做 DeepSeek：牌价手写在 deepseek.json，不引入生成管线。
//  2. 双币种牌价、零汇率：currency 选一列，账本只记该币种金额。
//  3. 本包只依赖标准库：不 import 任何 internal 包，也不 import llm
//     （token 计数用本地 Tokens 结构，由上层从 llm.Usage 映射过来）。
package pricing

import (
	"embed"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"
)

//go:embed deepseek.json google.json holidays_cn.json
var assets embed.FS

// 牌价单位：每百万 token。
const UnitTokens = 1_000_000

// 允许的计价币种，与 config 包保持一致（这里不 import config，避免循环）。
const (
	CurrencyCNY = "CNY"
	CurrencyUSD = "USD"
)

// 牌价的保鲜期，超过即在 tw cost 上提示核对官方文档。
const StaleAfter = 90 * 24 * time.Hour

// Rate 是一档单价（每百万 token）。
type Rate struct {
	Hit  float64 `json:"hit"`
	Miss float64 `json:"miss"`
	Out  float64 `json:"out"`
}

// Tier 是同一模型的高峰 / 空闲两档。官方定义：空闲价恒为高峰价的一半。
type Tier struct {
	Peak Rate `json:"peak"`
	Off  Rate `json:"off"`
}

// Model 是一个模型的牌价与元信息。
type Model struct {
	Aliases   []string        `json:"aliases,omitempty"`
	Context   int             `json:"context,omitempty"`
	MaxOutput int             `json:"max_output,omitempty"`
	Price     map[string]Tier `json:"price"`
	// Currency 便于遍历时排序输出。
}

// Table 是整张牌价表。加载后视为只读。
type Table struct {
	Source     string           `json:"source"`
	VerifiedAt string           `json:"verified_at"`
	Unit       string           `json:"unit"`
	Note       string           `json:"note,omitempty"`
	Models     map[string]Model `json:"models"`

	alias map[string]string
	names []string
}

var (
	tables   = map[string]*Table{}
	tablesMu sync.Mutex
)

// 内嵌牌价表所在的文件名（不含 .json）。
var embedded = map[string]string{
	"deepseek": "deepseek.json",
	"google":   "google.json",
}

// Default 返回 DeepSeek 内嵌牌价表。数据损坏属于编译期问题，直接 panic 而不是让调用方到处判 err。
func Default() *Table { return For("deepseek") }

// For 按 provider 名返回内嵌牌价表。未知 provider 退回 DeepSeek 表，
// 因为调用方已经在别处校验过 provider 名，这里不制造第二套错误路径。
func For(provider string) *Table {
	tablesMu.Lock()
	defer tablesMu.Unlock()
	if t, ok := tables[provider]; ok {
		return t
	}
	file, ok := embedded[provider]
	if !ok {
		file = embedded["deepseek"]
	}
	b, err := assets.ReadFile(file)
	if err != nil {
		panic("pricing: 读取内嵌牌价失败: " + err.Error())
	}
	t, err := Parse(b)
	if err != nil {
		panic("pricing: 内嵌牌价损坏: " + file + ": " + err.Error())
	}
	tables[provider] = t
	return t
}

// Parse 解析牌价表（测试与 override 用）。
func Parse(data []byte) (*Table, error) {
	var t Table
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("解析牌价: %w", err)
	}
	if len(t.Models) == 0 {
		return nil, fmt.Errorf("牌价表为空")
	}

	t.alias = make(map[string]string, len(t.Models))
	for name, m := range t.Models {
		if len(m.Price) == 0 {
			return nil, fmt.Errorf("模型 %s 没有任何币种的牌价", name)
		}
		for cur, tier := range m.Price {
			if err := tier.Validate(); err != nil {
				return nil, fmt.Errorf("模型 %s 的 %s 牌价非法: %w", name, cur, err)
			}
		}
		t.alias[name] = name
		for _, a := range m.Aliases {
			if a != "" {
				t.alias[a] = name
			}
		}
	}

	t.names = make([]string, 0, len(t.Models))
	for name := range t.Models {
		t.names = append(t.names, name)
	}
	sort.Strings(t.names)
	return &t, nil
}

// Validate 校验同一模型的高峰 / 空闲两档。
//
// 两档相同 = 平价表（Google 这类不分时段的厂商），不做"空闲价必须是高峰价一半"
// 的官方定义校验；两档不同则必须满足该定义，否则就是录错价。
func (t Tier) Validate() error {
	if err := t.Peak.Validate(); err != nil {
		return fmt.Errorf("高峰档: %w", err)
	}
	if err := t.Off.Validate(); err != nil {
		return fmt.Errorf("空闲档: %w", err)
	}
	if t.Flat() {
		return nil
	}
	half := func(off, peak float64) bool {
		return math.Abs(off*2-peak) <= 1e-9*math.Max(1, math.Abs(peak))
	}
	if !half(t.Off.Hit, t.Peak.Hit) || !half(t.Off.Miss, t.Peak.Miss) || !half(t.Off.Out, t.Peak.Out) {
		return fmt.Errorf("空闲价不是高峰价的一半（peak=%+v off=%+v）", t.Peak, t.Off)
	}
	return nil
}

// Flat 表示这档不分时段（峰谷同价）。
func (t Tier) Flat() bool { return t.Peak == t.Off }

// Validate 拒绝会让账单变负或变零的牌价。
func (r Rate) Validate() error {
	if r.Hit < 0 || r.Miss < 0 || r.Out < 0 {
		return fmt.Errorf("单价不能为负（hit=%v miss=%v out=%v）", r.Hit, r.Miss, r.Out)
	}
	if r.Miss == 0 || r.Out == 0 {
		return fmt.Errorf("miss/out 单价不能为 0（hit=%v miss=%v out=%v）", r.Hit, r.Miss, r.Out)
	}
	if r.Hit > r.Miss {
		return fmt.Errorf("缓存命中价高于未命中价（hit=%v miss=%v），会把省钱算成涨价", r.Hit, r.Miss)
	}
	return nil
}

// Names 返回牌价表里的模型名（已排序，不含别名）。
func (t *Table) Names() []string {
	return append([]string(nil), t.names...)
}

// Resolve 把别名归一成正式模型名。
func (t *Table) Resolve(name string) (string, bool) {
	canon, ok := t.alias[name]
	return canon, ok
}

// Rate 取某模型某币种某时段的单价；模型未知时 ok=false。
func (t *Table) Rate(name, currency string, peak bool) (Rate, bool) {
	canon, ok := t.Resolve(name)
	if !ok {
		return Rate{}, false
	}
	tier, ok := t.Models[canon].Price[currency]
	if !ok {
		return Rate{}, false
	}
	if peak {
		return tier.Peak, true
	}
	return tier.Off, true
}

// TimeVarying 表示这个模型的价格随时段变化。平价模型返回 false——
// 高峰锁对它是纯粹的误伤：锁住也省不到一分钱，只是拦人。
func (t *Table) TimeVarying(name, currency string) bool {
	canon, ok := t.Resolve(name)
	if !ok {
		return false
	}
	tier, ok := t.Models[canon].Price[currency]
	if !ok {
		return false
	}
	return !tier.Flat()
}

// Age 返回牌价距离上次核对的时长。
func (t *Table) Age(now time.Time) time.Duration {
	d, err := time.Parse("2006-01-02", t.VerifiedAt)
	if err != nil {
		return 0
	}
	return now.Sub(d)
}

// Stale 表示牌价可能过时（超过 StaleAfter）。
func (t *Table) Stale(now time.Time) bool {
	return t.Age(now) > StaleAfter
}

// Money 按币种格式化金额；小额不四舍五入成 0，避免"看起来免费"。
func Money(currency string, v float64) string {
	sym := "¥"
	if currency == CurrencyUSD {
		sym = "$"
	}
	switch {
	case v == 0:
		return sym + "0"
	case v < 0.0001:
		return sym + "<0.0001"
	case v < 1:
		return fmt.Sprintf("%s%.4f", sym, v)
	case v < 100:
		return fmt.Sprintf("%s%.2f", sym, v)
	default:
		return fmt.Sprintf("%s%.1f", sym, v)
	}
}
