package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAllowed(t *testing.T) {
	ok := []string{"go build ./...", "go vet ./...", "npm test --silent", "python -m compileall -q ."}
	for _, c := range ok {
		if err := Allowed(c); err != nil {
			t.Errorf("%q 应放行：%v", c, err)
		}
	}
	bad := []string{"rm -rf /", "git push", "go build ./...; rm -rf .", "go test && rm x", "cat go.mod > x", "curl http://x"}
	for _, c := range bad {
		if err := Allowed(c); err == nil {
			t.Errorf("%q 应拒绝", c)
		}
	}
}

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	if p := Detect(dir); p != nil {
		t.Fatalf("空目录不该有探针：%+v", p)
	}

	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module t\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := Detect(dir)
	if p == nil || p.Level != "build+vet" || len(p.Commands) != 2 {
		t.Fatalf("go 探针不对：%+v", p)
	}

	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "package.json"),
		[]byte(`{"scripts":{"typecheck":"tsc --noEmit"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := Detect(dir2); p == nil || p.Level != "typecheck" {
		t.Fatalf("node 探针不对：%+v", p)
	}

	dir3 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir3, "pyproject.toml"), []byte("[project]\nname='t'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := Detect(dir3); p == nil || p.Level != "compileall" {
		t.Fatalf("python 探针不对：%+v", p)
	}
}

// TestProbeCatchesBrokenCode 是这套东西的核心验收：坏代码必须被判红，改好必须转绿。
func TestProbeCatchesBrokenCode(t *testing.T) {
	dir := t.TempDir()
	must(t, filepath.Join(dir, "go.mod"), "module t\n\ngo 1.21\n")
	bad := filepath.Join(dir, "main.go")
	must(t, bad, "package main\n\nfunc main() {\n\tx := \n}\n")

	p := Detect(dir)
	if p == nil {
		t.Fatal("应探测到 go 探针")
	}
	res := Check(context.Background(), dir, p, 60*time.Second, DefaultMaxOut)
	if Passed(res) {
		t.Fatalf("坏代码应判红：%+v", res)
	}
	if Report(res) == "" {
		t.Fatal("失败时应给出可回填的报告")
	}

	must(t, bad, "package main\n\nfunc main() {\n\tx := 1\n\t_ = x\n}\n")
	res = Check(context.Background(), dir, p, 60*time.Second, DefaultMaxOut)
	if !Passed(res) {
		t.Fatalf("改好后应转绿：%+v", res)
	}
}

func TestRunRejects(t *testing.T) {
	if _, err := Run(context.Background(), ".", "rm -rf .", time.Second, 0); err == nil {
		t.Fatal("白名单外命令应报错")
	}
}

func TestTruncate(t *testing.T) {
	long := []byte(strings.Repeat("x", 100) + "ERROR: 尾部原因")
	out, cut := truncate(long, 60)
	if !cut || !strings.Contains(out, "尾部原因") || !strings.Contains(out, "已截断") {
		t.Fatalf("截断应保留尾部原因：cut=%v out=%q", cut, out)
	}
}

func must(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
