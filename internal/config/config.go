// Package config 读取 ~/.tokenwatch/config.toml。
//
// 设计要点：默认值先填满，再用 TOML 覆盖，因此缺失键不会把默认值冲成零值
// （典型陷阱：peak_lock 缺省会被误判为 false，高峰锁就静默失效）。
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// 允许的计价币种。DeepSeek 官方同时给出 CNY 与 USD 两套牌价，切换不需要汇率。
const (
	CurrencyCNY = "CNY"
	CurrencyUSD = "USD"
)

// Model 是编辑模型与规划模型的默认选择。
type Model struct {
	Edit string `toml:"edit"`
	Plan string `toml:"plan"`
}

// Provider 是一个 OpenAI 兼容端点。API Key 只从环境变量读，不进配置文件。
type Provider struct {
	BaseURL string `toml:"base_url"`
	EnvKey  string `toml:"env_key"`
	// Dialect 是协议方言：deepseek（显式 thinking）/ google（不发 thinking）。
	// 留空即 deepseek。
	Dialect string `toml:"dialect"`
	// Currency 是这个 provider 的计价币种；留空则用顶层 currency。
	// 不填汇率、不做折算：一家一个币种，账本分开记。
	Currency string `toml:"currency"`
	// Models 是"内部模型名 → 线上模型名"。内部名（deepseek-flash 等）是账本与
	// 牌价的主键，不能随厂商改；换厂商只换这一层映射。
	Models map[string]string `toml:"models"`
}

// Config 是全部运行时配置。
type Config struct {
	// Active 是当前使用的 provider 名，默认 "deepseek"。
	Active           string              `toml:"provider_name"`
	Currency         string              `toml:"currency"`
	MaxCostPerDay    float64             `toml:"max_cost_per_day"`
	MaxTokensPerTurn int                 `toml:"max_tokens_per_turn"`
	MaxTokensPerDay  int                 `toml:"max_tokens_per_day"`
	MaxOutTokens     int                 `toml:"max_out_tokens"`
	MapTokens        int                 `toml:"map_tokens"`
	PeakLock         bool                `toml:"peak_lock"`
	OverridePassword string              `toml:"override_password"`
	AllowFreeTier    bool                `toml:"allow_free_tier"`
	Model            Model               `toml:"model"`
	Provider         map[string]Provider `toml:"provider"`

	// Path 是本次实际加载的配置文件路径；全部走默认值时为保留字段，不回填。
	Path string `toml:"-"`
}

// Default 返回完整的默认配置（对应 DESIGN.md §8.2）。
func Default() Config {
	return Config{
		Active:           "deepseek",
		Currency:         CurrencyCNY,
		MaxCostPerDay:    1.00,
		MaxTokensPerTurn: 16000,
		MaxTokensPerDay:  800000,
		MaxOutTokens:     4000,
		MapTokens:        2000,
		PeakLock:         true,
		OverridePassword: "1111",
		Model: Model{
			Edit: "deepseek-flash",
			Plan: "deepseek-v4-pro",
		},
		Provider: map[string]Provider{
			"deepseek": {
				BaseURL: "https://api.deepseek.com",
				EnvKey:  "DEEPSEEK_API_KEY",
				Dialect: "deepseek",
			},
			"google": {
				BaseURL:  "https://generativelanguage.googleapis.com/v1beta/openai",
				EnvKey:   "GEMINI_API_KEY",
				Dialect:  "google",
				Currency: CurrencyUSD,
				Models: map[string]string{
					"deepseek-flash":  "gemini-3-flash-preview",
					"deepseek-v4-pro": "gemini-3-flash-preview",
				},
			},
		},
	}
}

// Path 返回配置文件路径，可用 TW_CONFIG 覆盖（测试与多环境用）。
func Path() string {
	if p := strings.TrimSpace(os.Getenv("TW_CONFIG")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".tokenwatch", "config.toml")
	}
	return filepath.Join(home, ".tokenwatch", "config.toml")
}

// Load 读取配置；文件不存在时返回默认值且不报错，保证首次运行零准备。
func Load() (Config, error) {
	cfg := Default()
	path := Path()

	fi, err := os.Stat(path)
	switch {
	case err == nil && fi.IsDir():
		return cfg, fmt.Errorf("配置路径 %s 是目录，不是文件", path)
	case err == nil:
		if _, derr := toml.DecodeFile(path, &cfg); derr != nil {
			return cfg, fmt.Errorf("解析配置 %s: %w", path, derr)
		}
		cfg.Path = path
	case errors.Is(err, os.ErrNotExist):
		// 首次运行：全部默认值，Path 留空以便上层提示"尚未创建配置"。
	default:
		return cfg, fmt.Errorf("读取配置 %s: %w", path, err)
	}

	cfg.normalize()
	return cfg, cfg.Validate()
}

// normalize 做无损整形：大小写、空白、空串回退默认。
func (c *Config) normalize() {
	c.Active = strings.ToLower(strings.TrimSpace(c.Active))
	if c.Active == "" {
		c.Active = "deepseek"
	}
	c.Currency = strings.ToUpper(strings.TrimSpace(c.Currency))
	if c.Currency == "" {
		c.Currency = CurrencyCNY
	}
	c.Model.Edit = strings.TrimSpace(c.Model.Edit)
	c.Model.Plan = strings.TrimSpace(c.Model.Plan)
	if c.Model.Edit == "" {
		c.Model.Edit = "deepseek-flash"
	}
	if c.Model.Plan == "" {
		c.Model.Plan = "deepseek-v4-pro"
	}
	for name, p := range c.Provider {
		p.BaseURL = strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
		p.EnvKey = strings.TrimSpace(p.EnvKey)
		p.Dialect = strings.ToLower(strings.TrimSpace(p.Dialect))
		if p.Dialect == "" {
			p.Dialect = "deepseek"
		}
		p.Currency = strings.ToUpper(strings.TrimSpace(p.Currency))
		c.Provider[name] = p
	}
}

// Active 返回当前 provider 的配置，调用前 Validate 已保证它存在。
func (c Config) ActiveProvider() Provider { return c.Provider[c.Active] }

// ActiveCurrency 返回当前 provider 的计价币种：provider 自己声明优先，
// 没声明才落到顶层 currency。不做汇率折算。
func (c Config) ActiveCurrency() string {
	if p, ok := c.Provider[c.Active]; ok && p.Currency != "" {
		return p.Currency
	}
	return c.Currency
}

// WireModel 把内部模型名翻成线上模型名；没有映射就原样发（DeepSeek 用不到映射）。
func (c Config) WireModel(internal string) string {
	p, ok := c.Provider[c.Active]
	if !ok || p.Models == nil {
		return internal
	}
	if m, ok := p.Models[internal]; ok && m != "" {
		return m
	}
	return internal
}

// Validate 拒绝会算错账的配置，而不是带着错的数继续跑。
func (c Config) Validate() error {
	switch c.Currency {
	case CurrencyCNY, CurrencyUSD:
	default:
		return fmt.Errorf("currency 只支持 %s/%s，当前为 %q", CurrencyCNY, CurrencyUSD, c.Currency)
	}
	if c.MaxCostPerDay <= 0 {
		return fmt.Errorf("max_cost_per_day 必须为正数，当前为 %v", c.MaxCostPerDay)
	}
	if c.MaxTokensPerTurn <= 0 {
		return fmt.Errorf("max_tokens_per_turn 必须为正整数，当前为 %d", c.MaxTokensPerTurn)
	}
	if c.MaxTokensPerDay <= 0 {
		return fmt.Errorf("max_tokens_per_day 必须为正整数，当前为 %d", c.MaxTokensPerDay)
	}
	if c.MaxOutTokens <= 0 {
		return fmt.Errorf("max_out_tokens 必须为正整数，当前为 %d", c.MaxOutTokens)
	}
	if c.MapTokens < 0 {
		return fmt.Errorf("map_tokens 不能为负，当前为 %d", c.MapTokens)
	}
	if strings.TrimSpace(c.OverridePassword) == "" {
		return errors.New("override_password 不能为空，否则高峰锁无法解锁")
	}
	if c.Model.Edit == "" || c.Model.Plan == "" {
		return errors.New("model.edit / model.plan 不能为空")
	}
	p, ok := c.Provider[c.Active]
	if !ok {
		return fmt.Errorf("provider_name = %q，但没有对应的 [provider.%s] 配置", c.Active, c.Active)
	}
	if p.BaseURL == "" {
		return fmt.Errorf("provider.%s.base_url 不能为空", c.Active)
	}
	if p.EnvKey == "" {
		return fmt.Errorf("provider.%s.env_key 不能为空", c.Active)
	}
	switch p.Dialect {
	case "deepseek", "google":
	default:
		return fmt.Errorf("provider.%s.dialect 只支持 deepseek/google，当前为 %q", c.Active, p.Dialect)
	}
	if p.Currency != "" && p.Currency != CurrencyCNY && p.Currency != CurrencyUSD {
		return fmt.Errorf("provider.%s.currency 只支持 %s/%s，当前为 %q", c.Active, CurrencyCNY, CurrencyUSD, p.Currency)
	}
	if p.Dialect == "google" && p.Currency != CurrencyUSD {
		return fmt.Errorf("provider.%s 必须用 USD 计价（Google 只出美金牌价），当前 currency = %q", c.Active, p.Currency)
	}
	return nil
}

// UsingDefaultPassword 供启动时提示"默认密码未改"。
func (c Config) UsingDefaultPassword() bool {
	return strings.TrimSpace(c.OverridePassword) == Default().OverridePassword
}
