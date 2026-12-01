package edit

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ApplyOptions 控制整批应用。Partial 允许"部分命中就写"，DryRun 只算不写。
type ApplyOptions struct {
	Partial bool
	DryRun  bool
}

// Apply 应用一批块。返回的 Result 一定包含 diff（DryRun 下也有），便于先看后写。
//
// 两阶段：先把所有文件算完，再统一落盘。任一文件有 Skipped 且未 Partial，
// 直接返回 SkipError，一个字节都不写——半截改动比不改更糟。
func Apply(root string, blocks []Block, opt ApplyOptions) ([]Result, error) {
	if len(blocks) == 0 {
		return nil, nil
	}

	// 按文件分组，保持块的原始顺序（同文件后块基于前块结果）。
	var order []string
	groups := map[string][]Block{}
	for _, b := range blocks {
		if _, ok := groups[b.Path]; !ok {
			order = append(order, b.Path)
		}
		groups[b.Path] = append(groups[b.Path], b)
	}

	type pending struct {
		res   Result
		lines []string
		style fileStyle
	}
	var files []pending
	var skips []string

	for _, rel := range order {
		full, err := rootPath(root, rel)
		if err != nil {
			return nil, err
		}
		orig, style, err := readStyled(full)
		if err != nil {
			return nil, err
		}
		lines := orig
		created := false
		var applied int
		var skipped []string

		for _, b := range groups[rel] {
			if len(splitLines(b.Search)) == 0 {
				// 空 SEARCH 只允许用于新建文件；否则等于"往已有文件尾部瞎塞"。
				if len(lines) == 0 && !created {
					lines = splitLines(b.Replace)
					created = true
					applied++
					continue
				}
				skipped = append(skipped, fmt.Sprintf("块 %d：SEARCH 为空（只支持新建文件）", b.Index))
				continue
			}
			next, ok, err := applyBlock(lines, b)
			if err != nil {
				return nil, err
			}
			if !ok {
				skipped = append(skipped, fmt.Sprintf("块 %d：SEARCH 未匹配", b.Index))
				continue
			}
			lines = next
			applied++
		}

		skips = append(skips, skipped...)
		files = append(files, pending{
			res: Result{
				Path:    rel,
				Diff:    unifiedDiff(rel, orig, lines),
				Applied: applied,
				Skipped: skipped,
				Created: created,
			},
			lines: lines,
			style: style,
		})
	}

	if len(skips) > 0 && !opt.Partial {
		return nil, &SkipError{Reasons: skips}
	}

	if !opt.DryRun {
		for _, f := range files {
			if f.res.Applied == 0 {
				continue
			}
			full, err := rootPath(root, f.res.Path)
			if err != nil {
				return nil, err
			}
			if err := writeStyled(full, f.lines, f.style); err != nil {
				return nil, err
			}
		}
	}

	out := make([]Result, len(files))
	for i, f := range files {
		out[i] = f.res
	}
	return out, nil
}

// applyBlock 逐级放宽地找 SEARCH，命中即停。
func applyBlock(lines []string, b Block) ([]string, bool, error) {
	search := splitLines(b.Search)
	if len(search) == 0 {
		return nil, false, nil
	}

	type mode struct {
		name string
		eq   func(a, b string) bool
	}
	modes := []mode{
		{"exact", func(a, b string) bool { return a == b }},
		{"trailing-ws", func(a, b string) bool { return strings.TrimRight(a, " \t") == strings.TrimRight(b, " \t") }},
		// 只忽略"行首缩进"，内容必须逐字相同；这不是模糊匹配。
		{"indent", func(a, b string) bool { return strings.TrimLeft(a, " \t") == strings.TrimLeft(b, " \t") }},
	}

	for _, m := range modes {
		starts := matchStarts(lines, search, m.eq)
		if len(starts) == 0 {
			continue
		}
		if len(starts) > 1 {
			return nil, false, &AmbiguousError{Path: b.Path, Index: b.Index, Count: len(starts)}
		}
		start := starts[0]
		repl := splitLines(b.Replace)
		if m.name == "indent" {
			repl = reindent(repl, search, lines[start:start+len(search)])
		}
		next := make([]string, 0, len(lines)-len(search)+len(repl))
		next = append(next, lines[:start]...)
		next = append(next, repl...)
		next = append(next, lines[start+len(search):]...)
		return next, true, nil
	}
	return nil, false, nil
}

func matchStarts(lines, search []string, eq func(a, b string) bool) []int {
	var out []int
	for i := 0; i+len(search) <= len(lines); i++ {
		ok := true
		for j := range search {
			if !eq(lines[i+j], search[j]) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, i)
		}
	}
	return out
}

// reindent 处理"搜索块 4 空格、目标文件 2 空格"这类缩进差异。
//
// 逐行对齐搜索块与文件里命中的那几行，建立"搜索缩进 → 文件缩进"的映射
// （空行与首个非空行以外的行取同缩进即同一层），再把替换文本按映射平移。
// 这样"搜索块整体缩进一致但更深层用别的方式缩进"也能对上——只比空白，不比内容。
func reindent(repl, search, fileLines []string) []string {
	pairs := map[string]string{}
	for j, sl := range search {
		if j >= len(fileLines) || strings.TrimSpace(sl) == "" {
			continue
		}
		ind := indentOf(sl)
		if _, seen := pairs[ind]; !seen {
			pairs[ind] = indentOf(fileLines[j])
		}
	}
	out := make([]string, len(repl))
	for i, line := range repl {
		if strings.TrimSpace(line) == "" {
			out[i] = line
			continue
		}
		ind := indentOf(line)
		if want, ok := pairs[ind]; ok {
			out[i] = want + strings.TrimPrefix(line, ind)
		} else {
			out[i] = line
		}
	}
	return out
}

func indentOf(line string) string {
	return line[:len(line)-len(strings.TrimLeft(line, " \t"))]
}

// ---- 文件读写：保住 BOM、行尾与"末尾有没有换行" ----

type fileStyle struct {
	bom     bool
	crlf    bool
	finalNL bool
	exists  bool
}

// readStyled 读入并归一成 LF 行。文件不存在时返回空内容（供新建）。
func readStyled(path string) (lines []string, style fileStyle, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fileStyle{finalNL: true}, nil
		}
		return nil, fileStyle{}, err
	}
	style.exists = true
	text := string(data)
	if strings.HasPrefix(text, "\ufeff") {
		style.bom = true
		text = strings.TrimPrefix(text, "\ufeff")
	}
	if strings.Contains(text, "\r\n") {
		style.crlf = true
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	style.finalNL = strings.HasSuffix(text, "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil, style, nil
	}
	return strings.Split(text, "\n"), style, nil
}

// writeStyled 原子替换：同目录临时文件 + rename。
func writeStyled(path string, lines []string, style fileStyle) error {
	text := strings.Join(lines, "\n")
	if style.finalNL || !style.exists {
		text += "\n"
	}
	if style.crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if style.bom {
		text = "\ufeff" + text
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	perm := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		perm = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".tw-edit-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // rename 成功后这里是空操作
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, perm); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// Paths 返回结果里涉及的文件，按路径排序（给 /diff 汇总用）。
func Paths(results []Result) []string {
	out := make([]string, 0, len(results))
	for _, r := range results {
		out = append(out, r.Path)
	}
	sort.Strings(out)
	return out
}
