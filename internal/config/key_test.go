package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withKeyPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key")
	t.Setenv("TW_KEY", path)
	return path
}

func TestSaveAndLoadKeyRoundTrip(t *testing.T) {
	path := withKeyPath(t)

	const raw = "  sk-0123456789abcdef0123456789abcdef \n"
	saved, err := SaveKey(raw)
	if err != nil {
		t.Fatalf("SaveKey: %v", err)
	}
	if saved != path {
		t.Fatalf("落盘路径 = %q，期望 %q", saved, path)
	}

	got, err := LoadKey()
	if err != nil {
		t.Fatalf("LoadKey: %v", err)
	}
	if got != strings.TrimSpace(raw) {
		t.Fatalf("读回 = %q，期望去掉首尾空白后的原值", got)
	}

	// 文件里不能残留换行，否则每次调用都会带上一个非法字符。
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读文件: %v", err)
	}
	if strings.ContainsAny(string(body), " \n\r\t") {
		t.Fatalf("文件内容含空白字符: %q", string(body))
	}
}

func TestLoadKeyMissing(t *testing.T) {
	withKeyPath(t)
	if _, err := LoadKey(); !errors.Is(err, ErrNoKey) {
		t.Fatalf("缺文件时应返回 ErrNoKey，实际 %v", err)
	}
}

func TestCleanKeyRejects(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"空", ""},
		{"只有空白", "   \n\t"},
		{"太短", "sk-123"},
		{"中间有空格", "sk-0123456789 abcdef0123456789"},
		{"含中文", "sk-0123456789abcdef中文"},
		{"含制表符", "sk-0123456789abcdef\t0123"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := CleanKey(c.in); err == nil {
				t.Fatalf("应当拒绝 %q", c.in)
			}
		})
	}
}

func TestCleanKeyAccepts(t *testing.T) {
	// 带引号是常见粘贴残留，应当被容忍并剥掉。
	got, err := CleanKey(`"sk-0123456789abcdef0123456789abcdef"`)
	if err != nil {
		t.Fatalf("应当接受带引号的 key: %v", err)
	}
	if strings.HasPrefix(got, `"`) || strings.HasSuffix(got, `"`) {
		t.Fatalf("引号未被剥掉: %q", got)
	}
}

func TestResolveKeyPrefersEnv(t *testing.T) {
	withKeyPath(t)
	if _, err := SaveKey("sk-file-file-file-file-file"); err != nil {
		t.Fatalf("SaveKey: %v", err)
	}
	t.Setenv("DEEPSEEK_API_KEY", "sk-env-env-env-env-env-env")

	cfg := Default()
	key, source, err := ResolveKey(cfg)
	if err != nil {
		t.Fatalf("ResolveKey: %v", err)
	}
	if !strings.HasPrefix(key, "sk-env") {
		t.Fatalf("环境变量应优先，实际取到 %q（来源 %s）", MaskKey(key), source)
	}
	if !strings.Contains(source, "DEEPSEEK_API_KEY") {
		t.Fatalf("来源应为环境变量，实际 %q", source)
	}
}

func TestResolveKeyFallsBackToFile(t *testing.T) {
	withKeyPath(t)
	if _, err := SaveKey("sk-file-file-file-file-file"); err != nil {
		t.Fatalf("SaveKey: %v", err)
	}
	t.Setenv("DEEPSEEK_API_KEY", "")

	key, source, err := ResolveKey(Default())
	if err != nil {
		t.Fatalf("ResolveKey: %v", err)
	}
	if !strings.HasPrefix(key, "sk-file") {
		t.Fatalf("应回退到文件，实际 %q", MaskKey(key))
	}
	if !strings.Contains(source, "文件") {
		t.Fatalf("来源应为文件，实际 %q", source)
	}
}

func TestResolveKeyNone(t *testing.T) {
	withKeyPath(t)
	t.Setenv("DEEPSEEK_API_KEY", "")
	if _, _, err := ResolveKey(Default()); err == nil {
		t.Fatal("没有任何 key 时应报错")
	}
}

func TestMaskKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"short", "*****"},
		{"sk-0123456789abcdef", "sk-…cdef"},
	}
	for _, c := range cases {
		if got := MaskKey(c.in); got != c.want {
			t.Fatalf("MaskKey(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}
