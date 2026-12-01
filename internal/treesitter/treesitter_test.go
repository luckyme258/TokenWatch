package treesitter

import (
	"strings"
	"testing"
)

func TestExtractGoSymbols(t *testing.T) {
	src := `package demo

type Config struct {
	Name string
}

type Runner interface {
	Run() error
}

const Version = "1"

func Add(a, b int) int { return a + b }

func (c *Config) Load() error { return nil }
`
	f := Extract("demo.go", "go", []byte(src))
	want := map[string]Kind{
		"Config":      KindClass,
		"Runner":      KindInterface,
		"Version":     KindConst,
		"Add":         KindFunc,
		"Config.Load": KindMethod,
	}
	got := map[string]Kind{}
	for _, tag := range f.Tags {
		got[tag.Name] = tag.Kind
		if tag.Start <= 0 || tag.End < tag.Start {
			t.Fatalf("%s 的行号区间非法: %d-%d", tag.Name, tag.Start, tag.End)
		}
	}
	for name, kind := range want {
		if got[name] != kind {
			t.Fatalf("%s 应为 %s，实际 %q（全部: %v）", name, kind, got[name], got)
		}
	}
	if f.Refs["Add"] == 0 {
		t.Fatal("引用表里应记下 Add")
	}
}

func TestExtractPython(t *testing.T) {
	src := `import os

class Client:
    def send(self, x):
        return os.path.join(x)

def main():
    pass
`
	f := Extract("a.py", "python", []byte(src))
	names := map[string]bool{}
	for _, tag := range f.Tags {
		names[tag.Name] = true
	}
	if !names["Client"] || !names["Client.send"] || !names["main"] {
		t.Fatalf("Python 符号缺失: %v", f.Tags)
	}
}

func TestExtractTypeScript(t *testing.T) {
	src := `export interface Cfg { a: string }
export class Store {
  save(x: string) { return x }
}
export function load(p: string) {
  return p
}
const handler = (e: string) => e
`
	f := Extract("a.ts", "typescript", []byte(src))
	names := map[string]bool{}
	for _, tag := range f.Tags {
		names[tag.Name] = true
	}
	if !names["Cfg"] || !names["Store"] || !names["load"] || !names["handler"] {
		t.Fatalf("TS 符号缺失: %v", f.Tags)
	}
}

func TestLangOf(t *testing.T) {
	cases := map[string]string{
		"a.go": "go", "a.py": "python", "a.ts": "typescript", "a.tsx": "typescript",
		"a.js": "javascript", "a.md": "", "a.exe": "", "A.GO": "go",
	}
	for path, want := range cases {
		if got := LangOf(path); got != want {
			t.Fatalf("LangOf(%q) = %q, 期望 %q", path, got, want)
		}
	}
}

func TestScanSkipsNoise(t *testing.T) {
	idx, err := Scan("../../internal/repomap/testdata/repo_small")
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	for _, f := range idx.Files {
		if strings.Contains(f.Path, "node_modules") || strings.Contains(f.Path, "testdata") {
			t.Fatalf("应跳过 node_modules/testdata，实际收进 %s", f.Path)
		}
	}
	if len(idx.Files) != 4 {
		t.Fatalf("应收进 4 个文件，实际 %d：%+v", len(idx.Files), idx.Files)
	}
	if len(idx.ByName["Login"]) != 1 || idx.ByName["Login"][0].Path != "auth/login.go" {
		t.Fatalf("ByName[Login] = %+v", idx.ByName["Login"])
	}
}

func TestIsExported(t *testing.T) {
	cases := map[string]bool{
		"Login": true, "login": false, "Session.Token": true, "_hidden": false, "": false,
	}
	for name, want := range cases {
		if got := IsExported(name); got != want {
			t.Fatalf("IsExported(%q) = %v, 期望 %v", name, got, want)
		}
	}
}
