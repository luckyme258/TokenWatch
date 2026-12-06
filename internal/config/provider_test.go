package config

import (
	"testing"
)

func TestDefaultHasGoogle(t *testing.T) {
	c := Default()
	g, ok := c.Provider["google"]
	if !ok {
		t.Fatal("默认配置应带好 [provider.google]，用户只需切 provider_name")
	}
	if g.Dialect != "google" || g.Currency != "USD" {
		t.Fatalf("google 的方言/币种不对: %+v", g)
	}
	if c.WireModel("deepseek-flash") != "deepseek-flash" {
		t.Fatal("DeepSeek 下内部模型名应原样发出")
	}

	c.Active = "google"
	if c.ActiveCurrency() != "USD" {
		t.Fatalf("切到 google 应记美元，当前 %q", c.ActiveCurrency())
	}
	if got := c.WireModel("deepseek-flash"); got != "gemini-3-flash-preview" {
		t.Fatalf("模型映射没生效: %q", got)
	}
	if got := c.WireModel("deepseek-v4-pro"); got == "" {
		t.Fatal("plan 模型也要有映射，否则会 404")
	}
}

func TestValidateRejectsUnknownProvider(t *testing.T) {
	c := Default()
	c.Active = "openrouter"
	if err := c.Validate(); err == nil {
		t.Fatal("provider_name 指向不存在的 provider 应报错，而不是悄悄退回 deepseek")
	}
}

func TestValidateGoogleRequiresUSD(t *testing.T) {
	c := Default()
	c.Active = "google"
	p := c.Provider["google"]
	p.Currency = "CNY"
	c.Provider["google"] = p
	if err := c.Validate(); err == nil {
		t.Fatal("Google 只出美金牌价，配成 CNY 应直接拒绝")
	}
}
