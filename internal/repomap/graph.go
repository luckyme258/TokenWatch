// Package repomap 把符号索引变成"注入模型的那张地图"：
// 按 personalized PageRank 给文件排序，再用 token 预算裁剪。
//
// 设计取舍（DESIGN §6）：
//   - 节点是文件，不是符号：符号级图会大 10 倍，收益却几乎没有——模型需要的是"去哪看"。
//   - 边权 w = multiplier × √(refs)：引用次数用平方根压一压，避免一个工具库文件
//     因为被无数次调用而吃掉整张地图。
//   - PageRank 自写（CSR + 幂迭代），不用 gonum：官方 PageRank 没有 personalization
//     与 dangling 参数，而这两个正是"让当前文件排前面"的全部机制。
package repomap

import (
	"math"
	"sort"
	"strings"

	"github.com/luckyme258/tokenwatch/internal/treesitter"
)

// Options 是建图的全部输入。
type Options struct {
	Index     *treesitter.Index
	ChatFiles []string // 当前 /add 的文件：personalization 高权重 + 作为引用方加权
	Prompt    string   // 本轮问题：提到哪个 ident，就把它的定义方抬高
}

// Graph 是文件级有向图，CSR 存储。
type Graph struct {
	Nodes    []string  // 按路径排序，索引即 id
	offsets  []int32   // len = n+1
	targets  []int32   // 边终点
	weights  []float32 // 边权
	id       map[string]int32
	personal []float64 // 归一化后的 personalization 向量
}

const (
	wPromptMention  = 10.0 // 引用的 ident 出现在本轮问题里
	wChatReferencer = 50.0 // 引用方就是当前在改的文件
	wLongName       = 10.0 // snake/camel/kebab 且长度 ≥ 8
	wPrivate        = 0.1  // 以 _ 开头（私有）
	wAmbiguous      = 0.1  // 同名定义 > 5 处（到处都是，多半不是想找的那个）
)

// Build 根据索引建图。
func Build(o Options) *Graph {
	idx := o.Index
	n := len(idx.Files)
	g := &Graph{
		Nodes:   make([]string, 0, n),
		offsets: make([]int32, n+1),
		id:      make(map[string]int32, n),
	}
	chat := make(map[string]bool, len(o.ChatFiles))
	for _, c := range o.ChatFiles {
		chat[c] = true
	}
	prompt := o.Prompt

	for i, f := range idx.Files {
		g.Nodes = append(g.Nodes, f.Path)
		g.id[f.Path] = int32(i)
	}

	// 每行先攒 float 权重，最后统一转 float32：中途转会把 √ 的精度磨掉。
	acc := make([]map[int32]float64, n)
	for i := range acc {
		acc[i] = map[int32]float64{}
	}

	for i, f := range idx.Files {
		for ident, refs := range f.Refs {
			sites := idx.ByName[ident]
			if len(sites) == 0 {
				continue
			}
			mult := 1.0
			if prompt != "" && strings.Contains(prompt, ident) {
				mult *= wPromptMention
			}
			if chat[f.Path] {
				mult *= wChatReferencer
			}
			if isLongSemanticName(ident) {
				mult *= wLongName
			}
			if strings.HasPrefix(ident, "_") {
				mult *= wPrivate
			}
			if len(sites) > 5 {
				mult *= wAmbiguous
			}
			w := mult * math.Sqrt(float64(refs))
			for _, s := range sites {
				if s.Path == f.Path {
					continue // 自引用不成边
				}
				acc[i][g.id[s.Path]] += w
			}
		}
	}

	// float32 之前先去掉无穷小的边，避免地图里出现"只被模糊提到一次"的噪声文件。
	const minWeight = 1e-4
	for i := 0; i < n; i++ {
		type edge struct {
			to int32
			w  float32
		}
		es := make([]edge, 0, len(acc[i]))
		for to, w := range acc[i] {
			if w >= minWeight {
				es = append(es, edge{to, float32(w)})
			}
		}
		sort.Slice(es, func(a, b int) bool { return es[a].to < es[b].to })
		g.offsets[i] = int32(len(g.targets))
		for _, e := range es {
			g.targets = append(g.targets, e.to)
			g.weights = append(g.weights, e.w)
		}
	}
	g.offsets[n] = int32(len(g.targets))

	g.personal = g.personalVector(o.Index, chat, prompt)
	return g
}

// personalVector 构造 personalization：chat 文件与问题里点名的文件各占一份，
// 其余文件平分剩下的权重。
func (g *Graph) personalVector(idx *treesitter.Index, chat map[string]bool, prompt string) []float64 {
	n := len(g.Nodes)
	p := make([]float64, n)
	if n == 0 {
		return p
	}
	seeds := map[int32]bool{}
	for i, path := range g.Nodes {
		if chat[path] {
			seeds[int32(i)] = true
			continue
		}
		base := path[strings.LastIndex(path, "/")+1:]
		if prompt != "" && base != "" && strings.Contains(prompt, base) {
			seeds[int32(i)] = true
		}
	}
	if len(seeds) == 0 {
		for i := range p {
			p[i] = 1 / float64(n)
		}
		return p
	}
	// 种子文件共占 90%，其余文件平分 10%：既不丢全局结构，也不让"没点名的文件"彻底消失。
	uniform := 0.1 / float64(n-len(seeds))
	if n-len(seeds) == 0 {
		uniform = 0
	}
	for i := range p {
		if seeds[int32(i)] {
			p[i] = 0.9 / float64(len(seeds))
		} else {
			p[i] = uniform
		}
	}
	return p
}

func isLongSemanticName(s string) bool {
	if len(s) < 8 {
		return false
	}
	if strings.ContainsAny(s, "_->") { // snake / kebab
		return true
	}
	// camelCase：至少出现一个小写字母后跟一个大写字母
	for i := 1; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' && s[i-1] >= 'a' && s[i-1] <= 'z' {
			return true
		}
	}
	return false
}
