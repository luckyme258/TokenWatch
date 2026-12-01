package edit

import "fmt"

// diffContext 是 unified diff 的上下文行数，与 `diff -u` 默认一致。
const diffContext = 3

// maxDiffCells 是 LCS 表的上限。超过就退化成"整段删 + 整段加"：
// 输出仍然是合法的 unified diff，只是粒度粗一点——总比为了细节把内存吃光好。
const maxDiffCells = 4 << 20

type diffOp struct {
	kind byte // ' ' 相同，'-' 删除，'+' 新增
	line string
	old  int // 旧文件行号（1-based，仅 ' ' 与 '-'）
	new  int // 新文件行号（1-based，仅 ' ' 与 '+'）
}

// unifiedDiff 生成 a/rel → b/rel 的 unified diff。内容相同返回空串。
func unifiedDiff(rel string, oldLines, newLines []string) string {
	if equalLines(oldLines, newLines) {
		return ""
	}
	ops := diffOps(oldLines, newLines)

	// 用 diffContext 行上下文把改动聚成 hunk。
	var b []byte
	header := false
	i := 0
	for i < len(ops) {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		// 找到本 hunk 的起点：往前回退 diffContext 行相同内容
		start := i
		for start > 0 && ops[start-1].kind == ' ' && i-start < diffContext {
			start--
		}
		// 往后延伸，直到"改动后跟 >= 2*diffContext 行相同内容"
		end := i
		for end < len(ops) {
			if ops[end].kind != ' ' {
				end++
				continue
			}
			// 数后面连续相同行
			j := end
			for j < len(ops) && ops[j].kind == ' ' {
				j++
			}
			if j-end >= 2*diffContext || j >= len(ops) {
				end = end + min(diffContext, j-end)
				break
			}
			end = j
		}
		if end >= len(ops) {
			end = len(ops)
		}

		if !header {
			b = append(b, fmt.Sprintf("--- a/%s\n+++ b/%s\n", rel, rel)...)
			header = true
		}
		oldStart, newStart := ops[start].old, ops[start].new
		if oldStart == 0 {
			oldStart = 1
		}
		if newStart == 0 {
			newStart = 1
		}
		oldCount, newCount := 0, 0
		for _, op := range ops[start:end] {
			switch op.kind {
			case ' ':
				oldCount++
				newCount++
			case '-':
				oldCount++
			case '+':
				newCount++
			}
		}
		b = append(b, fmt.Sprintf("@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)...)
		for _, op := range ops[start:end] {
			b = append(b, op.kind)
			b = append(b, op.line...)
			b = append(b, '\n')
		}
		i = end
	}
	return string(b)
}

func equalLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// diffOps 用 LCS 生成逐行操作序列。表太大时退化为"前缀 + 整段替换 + 后缀"。
func diffOps(a, b []string) []diffOp {
	// 掐掉公共前后缀，缩小 LCS 规模（也是常见的加速手段）。
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix &&
		a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]

	var ops []diffOp
	old, new := 1, 1
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{' ', a[i], old, new})
		old++
		new++
	}

	if len(midA)*len(midB) > maxDiffCells {
		for _, line := range midA {
			ops = append(ops, diffOp{'-', line, old, new})
			old++
		}
		for _, line := range midB {
			ops = append(ops, diffOp{'+', line, old, new})
			new++
		}
	} else {
		ops = append(ops, lcsOps(midA, midB, old, new)...)
	}

	old = len(a) - suffix + 1
	new = len(b) - suffix + 1
	for i := len(a) - suffix; i < len(a); i++ {
		ops = append(ops, diffOp{' ', a[i], old, new})
		old++
		new++
	}
	return ops
}

// lcsOps 是最朴素的 O(n*m) LCS。源码文件量级（几千行）足够快；
// 超过 maxDiffCells 的极端情况在 diffOps 里已被挡掉。
func lcsOps(a, b []string, oldStart, newStart int) []diffOp {
	n, m := len(a), len(b)
	// dp[i][j] = a[i:] 与 b[j:] 的 LCS 长度
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var ops []diffOp
	old, new := oldStart, newStart
	for i, j := 0, 0; i < n || j < m; {
		switch {
		case i < n && j < m && a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i], old, new})
			i++
			j++
			old++
			new++
		case j >= m || (i < n && dp[i+1][j] >= dp[i][j+1]):
			ops = append(ops, diffOp{'-', a[i], old, new})
			i++
			old++
		default:
			ops = append(ops, diffOp{'+', b[j], old, new})
			j++
			new++
		}
	}
	return ops
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
