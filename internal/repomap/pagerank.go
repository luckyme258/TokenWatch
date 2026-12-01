package repomap

import "math"

// PageRank 参数（DESIGN §6.3）。index 里写的是"能跑通的最小值"，
// 这三个数是经验值：damp 0.85 是通用惯例，tol/maxIter 保证小仓库 10 轮内收敛。
const (
	damping   = 0.85
	tolerance = 1e-6
	maxIter   = 100
)

// Rank 跑幂迭代 personalized PageRank，返回每个文件的分数（与 Nodes 同序）。
//
// 自写而不是调库：需要的正是 personalization 向量与 dangling 重分配，
// 通用实现（gonum 的 PageRank）不给这两个参数，接上去等于没法"让当前文件排前面"。
func (g *Graph) Rank() []float64 {
	n := len(g.Nodes)
	if n == 0 {
		return nil
	}
	personal := g.personal
	if len(personal) != n {
		personal = make([]float64, n)
		for i := range personal {
			personal[i] = 1 / float64(n)
		}
	}

	outSum := make([]float64, n)
	for i := 0; i < n; i++ {
		for k := g.offsets[i]; k < g.offsets[i+1]; k++ {
			outSum[i] += float64(g.weights[k])
		}
	}

	rank := append([]float64(nil), personal...)
	for iter := 0; iter < maxIter; iter++ {
		next := make([]float64, n)
		dangling := 0.0
		for i := 0; i < n; i++ {
			if outSum[i] == 0 {
				// 没有出边的文件把分数交回去，按 personalization 再分配——
				// 否则这些分数会凭空消失，小仓库里排名会明显失真。
				dangling += rank[i]
				continue
			}
			for k := g.offsets[i]; k < g.offsets[i+1]; k++ {
				j := g.targets[k]
				next[j] += damping * rank[i] * float64(g.weights[k]) / outSum[i]
			}
		}
		for i := 0; i < n; i++ {
			next[i] += (1-damping)*personal[i] + damping*dangling*personal[i]
		}
		diff := 0.0
		for i := range next {
			diff += math.Abs(next[i] - rank[i])
		}
		rank = next
		if diff < tolerance {
			break
		}
	}
	return rank
}
