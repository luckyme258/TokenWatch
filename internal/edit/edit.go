// Package edit 把模型输出的 SEARCH/REPLACE 块变成磁盘上的改动。
//
// 三条口径（DESIGN §7）：
//   - 块前最近的一行"像路径"的文字决定归属；判不出来就整批拒绝，不猜。
//   - 匹配逐级放宽（精确 → 忽略行尾空白 → 忽略缩进），但**绝不找相似段落**；
//     一块命中 ≥2 处按歧义报错，要求模型补上下文。
//   - 整批先算完再落盘，任一文件有 Skipped 就整体不写（除非显式 --partial）。
//
// 本包不认 provider、不认账本，只认字符串与文件。
package edit

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Block 是一个 SEARCH/REPLACE 块。Index 从 1 开始，只用于报错定位。
type Block struct {
	Path    string
	Search  string
	Replace string
	Index   int
}

// Result 是一个文件的处理结果。Applied 是成功应用的块数，Skipped 记下没命中的块。
type Result struct {
	Path    string
	Diff    string
	Applied int
	Skipped []string
	Created bool
}

// ParseError 说明解析在哪一块失败。
type ParseError struct {
	Index  int
	Reason string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("第 %d 块：%s", e.Index, e.Reason)
}

// AmbiguousError 表示 SEARCH 命中多处。这是"要求补上下文"的唯一正确信号。
type AmbiguousError struct {
	Path  string
	Index int
	Count int
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%s：第 %d 块的 SEARCH 命中 %d 处，请补上下文（不猜）", e.Path, e.Index, e.Count)
}

// SkipError 表示有块没匹配上，整批因此没有落盘。
type SkipError struct {
	Reasons []string
}

func (e *SkipError) Error() string {
	return "有块没匹配上，整批未落盘：" + strings.Join(e.Reasons, "；")
}

const (
	markerSearch  = "<<<<<<< SEARCH"
	markerDivider = "======="
	markerReplace = ">>>>>>> REPLACE"
)

// Parse 从模型应答里抽出所有块。
//
// 代码围栏（```）会被去掉：模型很爱把块包在围栏里，这不该导致整批失败。
func Parse(text string) ([]Block, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")

	var (
		blocks   []Block
		lastPath string
	)
	for i := 0; i < len(lines); i++ {
		if !isMarker(lines[i], markerSearch, "SEARCH") {
			if p, ok := pathCandidate(lines[i]); ok {
				lastPath = p
			}
			continue
		}

		idx := len(blocks) + 1
		var search, replace []string
		j := i + 1
		for ; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == markerDivider {
				break
			}
			search = append(search, lines[j])
		}
		if j >= len(lines) {
			return nil, &ParseError{Index: idx, Reason: "缺少 ======= 分隔行"}
		}
		k := j + 1
		for ; k < len(lines); k++ {
			if isMarker(lines[k], markerReplace, "REPLACE") {
				break
			}
			replace = append(replace, lines[k])
		}
		if k >= len(lines) {
			return nil, &ParseError{Index: idx, Reason: "缺少 >>>>>>> REPLACE 结束行"}
		}

		search = trimFence(search)
		replace = trimFence(replace)

		if lastPath == "" {
			return nil, &ParseError{Index: idx, Reason: "块前找不到文件路径（模型应在块前单独写一行相对路径）"}
		}
		if err := checkRelPath(lastPath); err != nil {
			return nil, &ParseError{Index: idx, Reason: err.Error()}
		}
		blocks = append(blocks, Block{
			Path:    lastPath,
			Search:  joinLines(search),
			Replace: joinLines(replace),
			Index:   idx,
		})
		i = k
	}
	return blocks, nil
}

// isMarker 匹配三种标记行，允许前后有空白；SEARCH/REPLACE 允许标记与关键字之间缺空格。
func isMarker(line, exact, word string) bool {
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, exact) {
		return true
	}
	arrow := strings.TrimSpace(strings.TrimSuffix(exact, word))
	return strings.HasPrefix(t, arrow) && strings.HasSuffix(t, word) && arrow != ""
}

// trimFence 去掉块首尾的代码围栏行。
func trimFence(lines []string) []string {
	for len(lines) > 0 && isFence(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && isFence(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func isFence(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "```")
}

// joinLines 把行拼回字符串。末尾补一个换行：块里的行天然是"整行"，
// 补换行后 splitLines 拆回来的行数与原文一致。
func joinLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// splitLines 是 joinLines 的逆操作：结尾的单个换行不算一行。
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
}

// allowedExt 只认这些扩展名。宁可漏认一个路径（整批拒绝、提示补路径），
// 也不要把一句普通说明当文件名写进仓库。
var allowedExt = map[string]bool{
	".go": true, ".py": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
	".mjs": true, ".cjs": true, ".md": true, ".json": true, ".toml": true, ".yaml": true,
	".yml": true, ".txt": true, ".sql": true, ".html": true, ".css": true, ".sh": true,
	".ps1": true, ".rs": true, ".java": true, ".kt": true, ".c": true, ".h": true,
	".cpp": true, ".hpp": true, ".rb": true, ".php": true, ".swift": true, ".lua": true,
	".vue": true, ".svelte": true,
}

// pathCandidate 判断一行是不是"文件路径"。规则刻意保守：
// 不含空白、含已知扩展名、不是 URL、不以 - 或 / 开头。
func pathCandidate(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if t == "" || len(t) > 200 {
		return "", false
	}
	// 常见写法："### file.go"、"`file.go`"、"file.go:"
	t = strings.TrimLeft(t, "#")
	t = strings.TrimSpace(t)
	t = strings.Trim(t, "`")
	t = strings.TrimSpace(strings.TrimSuffix(t, ":"))
	if t == "" || strings.HasPrefix(t, "-") || strings.HasPrefix(t, "/") {
		return "", false
	}
	if strings.ContainsAny(t, " \t\"'*?<>|") || strings.Contains(t, "://") {
		return "", false
	}
	if !allowedExt[strings.ToLower(filepath.Ext(t))] {
		return "", false
	}
	return filepath.ToSlash(t), true
}

// checkRelPath 拒绝绝对路径与 ../：编辑只能落在仓库内。
func checkRelPath(p string) error {
	if p == "" {
		return fmt.Errorf("路径为空")
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return fmt.Errorf("路径必须相对仓库：%s", p)
	}
	clean := filepath.ToSlash(filepath.Clean(p))
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return fmt.Errorf("路径不能跳出仓库：%s", p)
	}
	return nil
}

// Root 把相对路径约束在 root 内，并返回绝对路径。
func rootPath(root, rel string) (string, error) {
	if err := checkRelPath(rel); err != nil {
		return "", err
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	if !strings.HasPrefix(full, root+string(filepath.Separator)) && full != root {
		return "", fmt.Errorf("路径跳出仓库：%s", rel)
	}
	return full, nil
}
