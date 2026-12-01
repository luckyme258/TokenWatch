package repomap

import (
	"fmt"
	"sort"
	"strings"

	"github.com/luckyme258/tokenwatch/internal/tokens"
	"github.com/luckyme258/tokenwatch/internal/treesitter"
)

// Map 是一次渲染的结果。
type Map struct {
	Text   string
	Nodes  int      // 实际收进地图的文件数
	Tokens int      // 实际 token（按 o200k 计）
	Budget int      // 预算
	Ranked []string // 排名（调试与 /map 用）
}

// maxTagsPerFile 是单文件最多带几个符号。
// 没有这个上限，一个大文件（几十个函数）会把 2000 token 的预算一口吃掉，
// 地图退化成"一个文件 + 一堆无关函数"。
const maxTagsPerFile = 12

// softBudget 是"先按 95% 装"的收缩系数：留一点余量给行尾与格式微调，
// 免得刚好卡在预算边界上被截断。
const softBudget = 0.95

// Render 按预算裁剪出地图文本。
//
// 规则（DESIGN §6.4）：按 rank 降序装文件；到 95% 停止；若装进来的文件 < 3，
// 放宽到 100% 再试一次——"只有一两个文件的地图"对模型几乎没有导航价值，
// 值得为它多花 5% 的预算。
func (g *Graph) Render(idx *treesitter.Index, enc *tokens.O200K, budget int) Map {
	m := Map{Budget: budget}
	if enc == nil || budget <= 0 || len(g.Nodes) == 0 {
		return m
	}
	rank := g.Rank()
	order := make([]int, len(g.Nodes))
	for i := range order {
		order[i] = i
	}
	// 同分按路径排序：保证同一仓库、同一输入的地图逐字节稳定（缓存与 golden 都靠它）。
	sort.SliceStable(order, func(a, b int) bool {
		if rank[order[a]] != rank[order[b]] {
			return rank[order[a]] > rank[order[b]]
		}
		return g.Nodes[order[a]] < g.Nodes[order[b]]
	})

	m.Ranked = make([]string, 0, len(order))
	for _, id := range order {
		m.Ranked = append(m.Ranked, g.Nodes[id])
	}

	limit := float64(budget) * softBudget
	m.Text, m.Nodes, m.Tokens = g.render(order, idx, enc, limit)
	if m.Nodes < 3 {
		m.Text, m.Nodes, m.Tokens = g.render(order, idx, enc, float64(budget))
	}
	return m
}

func (g *Graph) render(order []int, idx *treesitter.Index, enc *tokens.O200K, limit float64) (string, int, int) {
	var b strings.Builder
	nodes, tokens := 0, 0
	for _, id := range order {
		f, ok := idx.Lookup(g.Nodes[id])
		if !ok || len(f.Tags) == 0 {
			continue
		}
		tags := importantTags(f.Tags)

		var block strings.Builder
		block.WriteString(f.Path)
		block.WriteString(":\n")
		for _, t := range tags {
			fmt.Fprintf(&block, "  %s :%d-%d\n", t.Name, t.Start, t.End)
		}

		if tokens+enc.Count(block.String()) <= int(limit) {
			b.WriteString(block.String())
			nodes++
			tokens = enc.Count(b.String()) // 以整包为准，避免"分段相加"的误差累积
			continue
		}

		// 整块放不下，但"文件头 + 首个符号"可能是读者最需要的一行。
		head := fmt.Sprintf("%s:\n  %s :%d-%d\n", f.Path, tags[0].Name, tags[0].Start, tags[0].End)
		if tokens+enc.Count(head) <= int(limit) {
			b.WriteString(head)
			nodes++
			tokens = enc.Count(b.String())
			continue
		}
		break // 连一行都放不下，后面 rank 更低的更放不下
	}
	return b.String(), nodes, tokens
}

// importantTags 决定同一文件里先露谁：对外符号优先、类型与函数优先于常量、
// 名字长的优先、行号小的优先。
//
// 为什么常量排最后：地图的用途是"去哪看代码"，而 `CurrencyCNY = "CNY"` 这种行
// 被列出来除了占 token 没有别的效果。这是没有调用图时最便宜且稳定的"重要度"代理。
func importantTags(tags []treesitter.Tag) []treesitter.Tag {
	out := append([]treesitter.Tag(nil), tags...)
	sort.SliceStable(out, func(i, j int) bool {
		ei, ej := treesitter.IsExported(out[i].Name), treesitter.IsExported(out[j].Name)
		if ei != ej {
			return ei
		}
		ki, kj := kindRank(out[i].Kind), kindRank(out[j].Kind)
		if ki != kj {
			return ki > kj
		}
		if len(out[i].Name) != len(out[j].Name) {
			return len(out[i].Name) > len(out[j].Name)
		}
		return out[i].Start < out[j].Start
	})
	if len(out) > maxTagsPerFile {
		out = out[:maxTagsPerFile]
	}
	return out
}

func kindRank(k treesitter.Kind) int {
	switch k {
	case treesitter.KindType, treesitter.KindClass, treesitter.KindInterface,
		treesitter.KindFunc, treesitter.KindMethod:
		return 3
	case treesitter.KindEnum:
		return 2
	}
	return 0 // const / var
}

// Generate 是给一次性调用（/map、测试）用的便捷入口：扫仓库 → 建图 → 渲染。
func Generate(root string, chatFiles []string, prompt string, budget int, enc *tokens.O200K) (Map, *treesitter.Index, error) {
	idx, err := treesitter.Scan(root)
	if err != nil {
		return Map{}, nil, err
	}
	g := Build(Options{Index: idx, ChatFiles: chatFiles, Prompt: prompt})
	return g.Render(idx, enc, budget), idx, nil
}
