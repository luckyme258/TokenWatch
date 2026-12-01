package edit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// copyFixture 把 testdata 下的一个目录拷进临时目录，避免测试改动仓库里的 fixture。
func copyFixture(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("testdata", "edit", name)
	dst := t.TempDir()
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func read(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseBlocks(t *testing.T) {
	text := strings.Join([]string{
		"先说明一下要改什么。",
		"",
		"internal/edit/apply.go",
		"<<<<<<< SEARCH",
		"foo()",
		"=======",
		"bar()",
		">>>>>>> REPLACE",
		"",
		"```go",
		"main.go:",
		"<<<<<<< SEARCH",
		"old",
		"=======",
		"new",
		">>>>>>> REPLACE",
		"```",
	}, "\n")

	blocks, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 {
		t.Fatalf("应解析 2 块，实际 %d", len(blocks))
	}
	if blocks[0].Path != "internal/edit/apply.go" || blocks[0].Search != "foo()\n" || blocks[0].Replace != "bar()\n" {
		t.Fatalf("第 1 块不对：%+v", blocks[0])
	}
	if blocks[1].Path != "main.go" || blocks[1].Search != "old\n" || blocks[1].Replace != "new\n" {
		t.Fatalf("第 2 块不对（围栏里的块也该收）：%+v", blocks[1])
	}
}

func TestParseRejects(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{"没有路径", "<<<<<<< SEARCH\na\n=======\nb\n>>>>>>> REPLACE"},
		{"缺分隔", "main.go\n<<<<<<< SEARCH\na\n>>>>>>> REPLACE"},
		{"缺结束", "main.go\n<<<<<<< SEARCH\na\n=======\nb"},
		{"绝对路径", "/etc/passwd\n<<<<<<< SEARCH\na\n=======\nb\n>>>>>>> REPLACE"},
		{"跳出仓库", "../secret.go\n<<<<<<< SEARCH\na\n=======\nb\n>>>>>>> REPLACE"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Parse(c.text); err == nil {
				t.Fatal("应报错")
			}
		})
	}
}

func TestApplyExact(t *testing.T) {
	dir := copyFixture(t, "multi")
	blocks, err := Parse("main.go\n<<<<<<< SEARCH\nfunc B() int { return 2 }\n=======\nfunc B() int { return 22 }\n>>>>>>> REPLACE")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Apply(dir, blocks, ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Applied != 1 {
		t.Fatalf("应改 1 处，实际 %+v", res)
	}
	got := read(t, dir, "main.go")
	if !strings.Contains(got, "return 22") || strings.Contains(got, "return 2 }") {
		t.Fatalf("内容不对：\n%s", got)
	}
	if res[0].Diff == "" || !strings.Contains(res[0].Diff, "@@ -") {
		t.Fatalf("应生成 hunk，实际:\n%s", res[0].Diff)
	}
}

// TestFuzzyIndent：SEARCH 用 2 空格、目标文件用 Tab，命中后要按文件缩进重建。
func TestFuzzyIndent(t *testing.T) {
	dir := copyFixture(t, "fuzzy_indent")
	blocks, err := Parse("main.go\n<<<<<<< SEARCH\nfunc greet(name string) {\n  println(\"hello\", name)\n}\n=======\nfunc greet(name string) {\n  println(\"hi\", name)\n}\n>>>>>>> REPLACE")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(dir, blocks, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	got := read(t, dir, "main.go")
	if !strings.Contains(got, "\tprintln(\"hi\", name)") {
		t.Fatalf("替换文本应按文件缩进（Tab）重建：\n%q", got)
	}
}

// TestTrailingWS：SEARCH 没带行尾空格，文件里有，第二级匹配应当命中。
func TestTrailingWS(t *testing.T) {
	dir := copyFixture(t, "trailing_ws")
	blocks, err := Parse("notes.go\n<<<<<<< SEARCH\nfunc Add(a, b int) int {\n\treturn a + b\n}\n=======\nfunc Add(a, b int) int {\n\treturn a + b + 0\n}\n>>>>>>> REPLACE")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(dir, blocks, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	got := read(t, dir, "notes.go")
	if !strings.Contains(got, "return a + b + 0") {
		t.Fatalf("应命中忽略行尾空白的块：\n%q", got)
	}
}

// TestAmbiguousNoWrite：命中 2 处必须整批拒绝，文件一个字节都不动。
func TestAmbiguousNoWrite(t *testing.T) {
	dir := copyFixture(t, "ambiguous")
	before := read(t, dir, "main.go")
	blocks, err := Parse("main.go\n<<<<<<< SEARCH\n\treturn 1\n=======\n\treturn 42\n>>>>>>> REPLACE")
	if err != nil {
		t.Fatal(err)
	}
	_, err = Apply(dir, blocks, ApplyOptions{})
	var amb *AmbiguousError
	if !errors.As(err, &amb) {
		t.Fatalf("应是 AmbiguousError，实际 %v", err)
	}
	if read(t, dir, "main.go") != before {
		t.Fatal("歧义时不许写文件")
	}
}

// TestSkipNoWrite：没匹配上的块让整批都不落盘；Partial 才写命中的部分。
func TestSkipNoWrite(t *testing.T) {
	dir := copyFixture(t, "multi")
	before := read(t, dir, "main.go")
	text := strings.Join([]string{
		"main.go",
		"<<<<<<< SEARCH",
		"func A() int { return 1 }",
		"=======",
		"func A() int { return 11 }",
		">>>>>>> REPLACE",
		"",
		"main.go",
		"<<<<<<< SEARCH",
		"根本不存在的一段",
		"=======",
		"随便",
		">>>>>>> REPLACE",
	}, "\n")
	blocks, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(dir, blocks, ApplyOptions{}); err == nil {
		t.Fatal("有 Skipped 时整批应失败")
	}
	if read(t, dir, "main.go") != before {
		t.Fatal("失败时不许写文件")
	}
	if _, err := Apply(dir, blocks, ApplyOptions{Partial: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, dir, "main.go"), "return 11") {
		t.Fatal("Partial 应写入命中的块")
	}
}

// TestOrderSameFile：同文件多块按出现顺序应用，后块基于前块结果。
func TestOrderSameFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "a.go")
	if err := os.WriteFile(target, []byte("package a\n\nvar x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	text := strings.Join([]string{
		"a.go",
		"<<<<<<< SEARCH",
		"var x = 1",
		"=======",
		"var x = 2",
		">>>>>>> REPLACE",
		"",
		"a.go",
		"<<<<<<< SEARCH",
		"var x = 2",
		"=======",
		"var x = 3",
		">>>>>>> REPLACE",
	}, "\n")
	blocks, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(dir, blocks, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir, "a.go"); !strings.Contains(got, "var x = 3") {
		t.Fatalf("后块应基于前块结果：\n%s", got)
	}
}

func TestCreateFile(t *testing.T) {
	dir := t.TempDir()
	blocks, err := Parse("pkg/new.go\n<<<<<<< SEARCH\n=======\npackage pkg\n\nconst Y = 2\n>>>>>>> REPLACE")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Apply(dir, blocks, ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res[0].Created || res[0].Applied != 1 {
		t.Fatalf("应标记为新建：%+v", res[0])
	}
	if got := read(t, dir, "pkg/new.go"); got != "package pkg\n\nconst Y = 2\n" {
		t.Fatalf("新建内容不对：%q", got)
	}
}

func TestDryRunNoWrite(t *testing.T) {
	dir := copyFixture(t, "multi")
	before := read(t, dir, "main.go")
	blocks, err := Parse("main.go\n<<<<<<< SEARCH\nfunc A() int { return 1 }\n=======\nfunc A() int { return 7 }\n>>>>>>> REPLACE")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Apply(dir, blocks, ApplyOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Diff == "" {
		t.Fatal("DryRun 也要给出 diff")
	}
	if read(t, dir, "main.go") != before {
		t.Fatal("DryRun 不许写盘")
	}
}

// TestPreserveCRLFAndBOM：读入探测行尾与 BOM，写回按原风格恢复。
func TestPreserveCRLFAndBOM(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "b.go")
	content := "\ufeffpackage b\r\n\r\nvar y = 1\r\n"
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	blocks, err := Parse("b.go\n<<<<<<< SEARCH\nvar y = 1\n=======\nvar y = 2\n>>>>>>> REPLACE")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(dir, blocks, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	got := read(t, dir, "b.go")
	if !strings.HasPrefix(got, "\ufeff") {
		t.Fatal("BOM 丢了")
	}
	if strings.Contains(got, "\n") && !strings.Contains(got, "\r\n") {
		t.Fatalf("行尾被改成 LF：%q", got)
	}
	if !strings.Contains(got, "var y = 2") {
		t.Fatalf("内容不对：%q", got)
	}
}

func TestUnifiedDiffHunks(t *testing.T) {
	old := strings.Split("a\nb\nc\nd\ne\nf\ng\nh", "\n")
	new := strings.Split("a\nb\nc\nD\ne\nf\ng\nh", "\n")
	diff := unifiedDiff("x.txt", old, new)
	if !strings.HasPrefix(diff, "--- a/x.txt") {
		t.Fatalf("缺文件头：\n%s", diff)
	}
	if !strings.Contains(diff, "-d") || !strings.Contains(diff, "+D") {
		t.Fatalf("hunk 内容不对：\n%s", diff)
	}
	if !strings.Contains(diff, "@@ -1,7 +1,7 @@") {
		t.Fatalf("hunk 头不对（应有 3 行上下文）：\n%s", diff)
	}

	new2 := strings.Split("a\nb\nc\nd\ne\nf\ng\nh\ni", "\n")
	tail := unifiedDiff("x.txt", old, new2)
	if !strings.Contains(tail, "@@ -6,3 +6,4 @@") {
		t.Fatalf("尾部追加的 hunk 头不对：\n%s", tail)
	}
	if unifiedDiff("x.txt", old, old) != "" {
		t.Fatal("无差异应返回空串")
	}
}
