// Package treesitter 从源码里抽"符号"（函数、类型、类）与"提到的标识符"。
//
// 为什么不是真的 tree-sitter：build.cmd 固定 CGO_ENABLED=0，而主流 Go 绑定
// （smacker/go-tree-sitter、go-sitter-forest）都靠 C 库。引入它们等于放弃
// "一个二进制、无外部依赖"这条基线（SKELETON §7.2）。
//
// 因此这里做**最小版**：Go 用标准库 go/ast（精确、零依赖），TS/JS/Python 用
// 声明行的正则 + 缩进/括号配平（够画出地图，不追求完整语法）。
// 对外只暴露 Tag / File / Index；将来换成真 tree-sitter 时，改这一层即可，
// repomap 与 cli 不用动。
package treesitter

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Kind 是符号类型。
type Kind string

const (
	KindFunc      Kind = "func"
	KindMethod    Kind = "method"
	KindType      Kind = "type"
	KindClass     Kind = "class"
	KindInterface Kind = "interface"
	KindConst     Kind = "const"
	KindVar       Kind = "var"
	KindEnum      Kind = "enum"
)

// Tag 是一个符号定义。
type Tag struct {
	Path  string // 相对 root 的路径，统一正斜杠
	Name  string // 符号名（方法为 Type.Method）
	Kind  Kind
	Start int // 起始行（1 起）
	End   int // 结束行
}

// File 是一个文件的抽取结果。
type File struct {
	Path string
	Lang string
	Tags []Tag
	Refs map[string]int // 文件里出现过的标识符 → 次数（用于建图）
}

// Site 是某个符号的定义位置。
type Site struct {
	Path string
	Tag  Tag
}

// Index 是整个仓库的符号索引。
type Index struct {
	Root   string
	Files  []File // 按路径排序，保证输出稳定
	ByName map[string][]Site
	byPath map[string]int
}

// MaxFileBytes 是单个文件的解析上限。超过这个大小的文件（生成物、数据文件）
// 加进地图只会烧 token，不会帮上忙。
const MaxFileBytes = 512 << 10

// MaxFiles 是扫描上限。超过就只取前 N 个（按路径序），并标记 Truncated。
const MaxFiles = 3000

// skipDirs 是不进目录的名单：全是"放进去也没用、还会拖慢扫描"的东西。
var skipDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true,
	"node_modules": true, "vendor": true, "dist": true, "build": true,
	".venv": true, "venv": true, "__pycache__": true, ".idea": true, ".vscode": true,
	".tokenwatch": true, "testdata": true,
}

// LangOf 按扩展名判断语言；空字符串表示"不支持"。
func LangOf(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return "go"
	case ".py":
		return "python"
	case ".ts", ".tsx":
		return "typescript"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	}
	return ""
}

// Scan 递归扫描 root 下的源码文件并抽取符号。
//
// 不跟随符号链接（避免环），不读二进制与超大文件，目录按 skipDirs 剪枝。
func Scan(root string) (*Index, error) {
	idx := &Index{Root: root, ByName: map[string][]Site{}, byPath: map[string]int{}}
	if root == "" {
		root = "."
	}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // 读不动的目录跳过，不要让一棵坏子树毁掉整次扫描
		}
		if d.IsDir() {
			if p != root && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if len(idx.Files) >= MaxFiles {
			return filepath.SkipAll
		}
		lang := LangOf(p)
		if lang == "" {
			return nil
		}
		// 测试文件不进地图：它们天然是"引用大户"（一个 TestX 会摸遍被测包的符号），
		// 排名会异常靠前，把 2000 token 的预算整块吃掉，而对"去哪改代码"几乎没帮助。
		// 真需要看测试时，用 /add 把它显式加进上下文。
		if strings.HasSuffix(p, "_test.go") {
			return nil
		}
		fi, ierr := d.Info()
		if ierr != nil || fi.Size() > MaxFileBytes || !fi.Mode().IsRegular() {
			return nil
		}
		src, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		f := Extract(filepath.ToSlash(rel), lang, src)
		if len(f.Tags) == 0 && len(f.Refs) == 0 {
			return nil // 空文件（或只有一个 package 声明）进地图没有意义
		}
		idx.add(f)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(idx.Files, func(i, j int) bool { return idx.Files[i].Path < idx.Files[j].Path })
	for _, f := range idx.Files {
		for _, t := range f.Tags {
			idx.ByName[t.Name] = append(idx.ByName[t.Name], Site{Path: f.Path, Tag: t})
		}
	}
	return idx, nil
}

func (idx *Index) add(f File) {
	if _, ok := idx.byPath[f.Path]; ok {
		return
	}
	idx.byPath[f.Path] = len(idx.Files)
	idx.Files = append(idx.Files, f)
}

// Lookup 返回某个路径的文件结果。
func (idx *Index) Lookup(path string) (File, bool) {
	i, ok := idx.byPath[filepath.ToSlash(path)]
	if !ok {
		return File{}, false
	}
	return idx.Files[i], true
}

// Extract 抽一个文件的符号与引用。lang 由 LangOf 给出。
func Extract(path, lang string, src []byte) File {
	f := File{Path: filepath.ToSlash(path), Lang: lang, Refs: map[string]int{}}
	switch lang {
	case "go":
		extractGo(&f, src)
	case "python":
		extractPython(&f, src)
	case "typescript", "javascript":
		extractJS(&f, src)
	}
	return f
}

// ---------- Go：标准库 AST ----------

func extractGo(f *File, src []byte) {
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, f.Path, src, parser.SkipObjectResolution)
	if err != nil && af == nil {
		return // 语法错误的文件不进地图：它本来也编译不过
	}

	add := func(name string, kind Kind, start, end token.Pos) {
		if name == "" || !start.IsValid() || !end.IsValid() {
			return
		}
		f.Tags = append(f.Tags, Tag{
			Path: f.Path, Name: name, Kind: kind,
			Start: fset.Position(start).Line,
			End:   fset.Position(end).Line,
		})
	}

	for _, d := range af.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			kind := KindFunc
			if d.Recv != nil && len(d.Recv.List) > 0 {
				kind = KindMethod
				name = recvName(d.Recv.List[0].Type) + "." + name
			}
			add(name, kind, d.Pos(), d.End())
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch sp := spec.(type) {
				case *ast.TypeSpec:
					kind := KindType
					switch sp.Type.(type) {
					case *ast.InterfaceType:
						kind = KindInterface
					case *ast.StructType:
						kind = KindClass // struct 当地图里的"类"，便于跨语言统一
					}
					add(sp.Name.Name, kind, sp.Pos(), sp.End())
				case *ast.ValueSpec:
					kind := KindVar
					if d.Tok == token.CONST {
						kind = KindConst
					}
					for _, n := range sp.Names {
						add(n.Name, kind, n.Pos(), n.End())
					}
				}
			}
		}
	}

	if af != nil {
		ast.Inspect(af, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			if id.Name != "_" && id.Name != "" {
				f.Refs[id.Name]++
			}
			return true
		})
	}
}

func recvName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recvName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr: // 泛型接收者 T[K]
		return recvName(t.X)
	case *ast.IndexListExpr:
		return recvName(t.X)
	}
	return "?"
}

// ---------- Python：声明行 + 缩进 ----------

var pyDecl = regexp.MustCompile(`^\s*(?:async\s+)?(class|def)\s+([A-Za-z_]\w*)`)

func extractPython(f *File, src []byte) {
	lines := strings.Split(string(src), "\n")

	for i, line := range lines {
		m := pyDecl.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		kind := KindFunc
		if m[1] == "class" {
			kind = KindClass
		}
		base := indentOf(line)
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "" {
				continue
			}
			if indentOf(lines[j]) <= base {
				end = j
				break
			}
		}
		if end == len(lines) {
			end = len(lines)
		}
		name := m[2]
		if kind == KindFunc {
			// 方法按 Class.method 记，与 Go 的接收者形式对齐
			name = pyOwner(lines, i, base, name)
		}
		f.Tags = append(f.Tags, Tag{Path: f.Path, Name: name, Kind: kind, Start: i + 1, End: end})
	}

	for _, w := range identRe.FindAllString(string(src), -1) {
		if len(w) >= 3 {
			f.Refs[w]++
		}
	}
}

// indentOf 算行首缩进宽度（Tab 按 4 空格计）。Python 的块边界全靠它。
func indentOf(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 4
		default:
			return n
		}
	}
	return n
}

// pyOwner 往上找最近的 class，给方法加上 Class. 前缀。
func pyOwner(lines []string, idx, base int, name string) string {
	for j := idx - 1; j >= 0; j-- {
		l := lines[j]
		if strings.TrimSpace(l) == "" {
			continue
		}
		if m := pyDecl.FindStringSubmatch(l); m != nil && m[1] == "class" && indentOf(l) < base {
			return m[2] + "." + name
		}
		if indentOf(l) < base && !strings.HasPrefix(strings.TrimSpace(l), "@") {
			// 缩进已经退到 class 之外，别再无意义地往上找
			if indentOf(l) == 0 {
				break
			}
		}
	}
	return name
}

// ---------- TS/JS：声明行 + 花括号配平 ----------

var jsDecls = []struct {
	re   *regexp.Regexp
	kind Kind
}{
	{regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s*\*?\s*([A-Za-z_$][\w$]*)`), KindFunc},
	{regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:abstract\s+)?class\s+([A-Za-z_$][\w$]*)`), KindClass},
	{regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?interface\s+([A-Za-z_$][\w$]*)`), KindInterface},
	{regexp.MustCompile(`^\s*(?:export\s+)?type\s+([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*=`), KindType},
	{regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s*)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*=>`), KindFunc},
	{regexp.MustCompile(`^\s*(?:export\s+)?enum\s+([A-Za-z_$][\w$]*)`), KindEnum},
}

var identRe = regexp.MustCompile(`[A-Za-z_][\w$]*`)

func extractJS(f *File, src []byte) {
	lines := strings.Split(string(src), "\n")
	type scope struct {
		name string
		end  int // 1-based 结束行
	}
	var classStack []scope

	for i, line := range lines {
		// 先把已经结束的 class 弹掉：否则类后面的顶层函数会被误挂到类名上。
		for len(classStack) > 0 && classStack[len(classStack)-1].end <= i+1 {
			classStack = classStack[:len(classStack)-1]
		}
		for _, d := range jsDecls {
			m := d.re.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			name := m[1]
			if d.kind == KindFunc && len(classStack) > 0 {
				// 类里的方法：类名.方法名
				name = classStack[len(classStack)-1].name + "." + name
			}
			end := blockEnd(lines, i)
			if d.kind == KindClass {
				classStack = append(classStack, scope{name: m[1], end: end})
			}
			f.Tags = append(f.Tags, Tag{Path: f.Path, Name: name, Kind: d.kind, Start: i + 1, End: end})
			break
		}
	}

	for _, w := range identRe.FindAllString(string(src), -1) {
		if len(w) >= 3 {
			f.Refs[w]++
		}
	}
}

// blockEnd 从声明行起按花括号配平算结束行；没有花括号（单表达式箭头函数）
// 就只算这一行。
func blockEnd(lines []string, start int) int {
	depth := 0
	seen := false
	for i := start; i < len(lines); i++ {
		for _, r := range lines[i] {
			switch r {
			case '{':
				depth++
				seen = true
			case '}':
				depth--
			}
		}
		if seen && depth <= 0 {
			return i + 1
		}
	}
	if !seen {
		return start + 1
	}
	return len(lines)
}

// IsExported 判断符号名是否"对外"（Go 大写 / 其他语言不以 _ 开头）。
func IsExported(name string) bool {
	if name == "" {
		return false
	}
	base := name
	if i := strings.LastIndex(name, "."); i >= 0 {
		base = name[i+1:]
	}
	r := []rune(base)[0]
	return unicode.IsUpper(r)
}

// String 便于调试输出。
func (t Tag) String() string {
	return fmt.Sprintf("%s:%s %s :%d-%d", t.Path, t.Name, t.Kind, t.Start, t.End)
}
