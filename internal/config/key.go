// 本文件管 API Key 的落盘与解析。
//
// 三条约定（DESIGN §8.2 的延伸）：
//  1. Key 不进 config.toml。config 会被提交、会同步、会被贴进聊天，key 不该在那里。
//  2. Key 只落一个文件（~/.tokenwatch/key，0600），且**解析顺序是环境变量优先、文件兜底**：
//     临时换 key 用 `$env:DEEPSEEK_API_KEY=...`，长期用 `tw key set`，两者不打架。
//  3. 读不到 key 时只说"没有"，不猜、不造、不回退成任何默认字符串。
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNoKey 表示既没有环境变量、也没有 key 文件。
var ErrNoKey = errors.New("未找到 API Key")

// 最小长度：DeepSeek 的 key 形如 sk- + 32 位，留出格式变化的余量。
const minKeyLen = 20

// KeyPath 返回 key 文件路径；TW_KEY 可覆盖（测试与多环境用）。
func KeyPath() string {
	if p := strings.TrimSpace(os.Getenv("TW_KEY")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".tokenwatch", "key")
	}
	return filepath.Join(home, ".tokenwatch", "key")
}

// CleanKey 校验并整形一个 key。
//
// 它拒绝的东西都是为了"少一类神秘故障"：带空格（复制时误带换行）、
// 带引号（shell 里多打了一对）、过短（多半是示例占位符）、非 ASCII（复制了中文说明）。
func CleanKey(raw string) (string, error) {
	k := strings.TrimSpace(raw)
	k = strings.Trim(k, `"'`)
	k = strings.TrimSpace(k)
	if k == "" {
		return "", errors.New("API Key 为空")
	}
	if len(k) < minKeyLen {
		return "", fmt.Errorf("API Key 只有 %d 字符，短于 %d，像是占位符", len(k), minKeyLen)
	}
	for _, r := range k {
		if r <= ' ' || r > '~' {
			return "", fmt.Errorf("API Key 含非法字符 %q（不应有空格、换行或中文）", r)
		}
	}
	return k, nil
}

// SaveKey 把 key 写到 KeyPath，权限 0600、目录 0700。
//
// 注意：Windows 上 os.Chmod 只影响只读位，0600 不等于 ACL 隔离；
// 文件仍在本用户目录下，与 config.toml 同级的信任假设。
func SaveKey(raw string) (string, error) {
	k, err := CleanKey(raw)
	if err != nil {
		return "", err
	}
	path := KeyPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("创建目录 %s: %w", dir, err)
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", fmt.Errorf("写 %s: %w", path, err)
	}
	if _, err := f.WriteString(k); err != nil {
		f.Close()
		return "", fmt.Errorf("写 %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("写 %s: %w", path, err)
	}
	_ = os.Chmod(path, 0o600)
	return path, nil
}

// LoadKey 读 key 文件；不存在返回 ErrNoKey。
func LoadKey() (string, error) {
	path := KeyPath()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNoKey
	}
	if err != nil {
		return "", fmt.Errorf("读取 %s: %w", path, err)
	}
	k, err := CleanKey(string(b))
	if err != nil {
		return "", fmt.Errorf("%s 内容不合法: %w", path, err)
	}
	return k, nil
}

// ResolveKey 按"环境变量 → 文件"取 key，并返回来源（给 tw key show 用）。
// 环境变量名取自当前 provider，所以换 provider 时不会悄悄沿用上一家的 key。
func ResolveKey(cfg Config) (key, source string, err error) {
	envName := cfg.ActiveProvider().EnvKey
	if envName != "" {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			if k, cerr := CleanKey(v); cerr == nil {
				return k, "环境变量 " + envName, nil
			}
		}
	}
	if k, err := LoadKey(); err == nil {
		return k, "文件 " + KeyPath(), nil
	}
	if envName == "" {
		envName = "DEEPSEEK_API_KEY"
	}
	return "", "", fmt.Errorf("未配置 API Key：设置环境变量 %s，或运行 tw key set（%w）", envName, ErrNoKey)
}

// MaskKey 只露头尾，避免把 key 打进日志、截图和聊天记录。
func MaskKey(k string) string {
	if k == "" {
		return ""
	}
	if len(k) <= 10 {
		return strings.Repeat("*", len(k))
	}
	return k[:3] + "…" + k[len(k)-4:]
}
