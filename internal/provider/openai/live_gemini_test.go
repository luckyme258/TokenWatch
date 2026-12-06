//go:build live

// 真连 Google AI Studio（Gemini）的连通性探针：验证我们这套 OpenAI 兼容客户端
// 能不能打另一家厂商的端点，以及 usage 归一在"思考 token 算输出但不进 completion"
// 这种差异下会算错多少。
//
//	go test -tags live -run TestGemini -v ./internal/provider/openai
//	GEMINI_API_KEY=xxx [GEMINI_MODEL=gemini-3-flash-preview]
package openai

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

func geminiClient(t *testing.T) *Client {
	t.Helper()
	key := os.Getenv("GEMINI_API_KEY")
	if key == "" {
		t.Skip("未设 GEMINI_API_KEY")
	}
	base := os.Getenv("GEMINI_BASE_URL")
	if base == "" {
		base = "https://generativelanguage.googleapis.com/v1beta/openai"
	}
	c, err := New(Config{BaseURL: base, APIKey: key, ProviderName: "google", Dialect: DialectGoogle})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func geminiModel() string {
	if m := os.Getenv("GEMINI_MODEL"); m != "" {
		return m
	}
	return "gemini-3-flash-preview"
}

func TestGeminiChat(t *testing.T) {
	c := geminiClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	resp, err := c.Chat(ctx, llm.Request{
		Model:     geminiModel(),
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: "只回复两个字：收到"}},
		MaxTokens: 64,
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if strings.TrimSpace(resp.Content) == "" {
		t.Fatal("应答为空")
	}
	if resp.Usage.Prompt <= 0 {
		t.Fatalf("没拿到 usage：%+v", resp.Usage)
	}
	t.Logf("content=%q usage=%+v raw=%v", resp.Content, resp.Usage, resp.Usage.Raw)
}

func TestGeminiStream(t *testing.T) {
	c := geminiClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	var b strings.Builder
	resp, err := c.Stream(ctx, llm.Request{
		Model:     geminiModel(),
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: "用一句话说明什么是 token"}},
		MaxTokens: 300,
		Stream:    true,
	}, func(d llm.Delta) { b.WriteString(d.Content) })
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if b.Len() == 0 {
		t.Fatal("没有流式内容")
	}
	t.Logf("content=%q", b.String())
	t.Logf("usage=%+v", resp.Usage)
	if resp.Usage.Prompt <= 0 {
		t.Errorf("流式没拿到 usage")
	}
	reportThinkingGap(t, resp.Usage)
}

// reportThinkingGap 量出"被漏掉的思考 token"：total 里减去 prompt 与 completion 的差额。
// 这个差额就是按兼容层 usage 记账会少算的输出量。
func reportThinkingGap(t *testing.T, u llm.Usage) {
	t.Helper()
	total, ok := numOf(u.Raw["total_tokens"])
	if !ok {
		return
	}
	gap := total - u.Prompt - u.Completion
	if gap > 0 {
		t.Logf("思考 token 未计入 completion：%d（占输出的 %.1f%%）",
			gap, 100*float64(gap)/float64(u.Completion+gap))
	}
}

func numOf(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	}
	return 0, false
}

// TestGeminiCache 连打三次同一段长前缀，看兼容层会不会把隐式缓存报进 usage。
// 我们需要它报 prompt_tokens_details.cached_tokens，否则命中率永远是 0，
// 价格按全未命中算（只会高估，不会少收，但不准）。
func TestGeminiCache(t *testing.T) {
	c := geminiClient(t)
	big := strings.Repeat("这是一段用于填充前缀缓存的长文本，内容无意义，只为占位。\n", 300)
	for i := 1; i <= 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		resp, err := c.Stream(ctx, llm.Request{
			Model: geminiModel(),
			Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: big},
				{Role: llm.RoleUser, Content: "回复一个字：好"},
			},
			MaxTokens: 32,
			Stream:    true,
		}, func(llm.Delta) {})
		cancel()
		if err != nil {
			t.Fatalf("第 %d 次: %v", i, err)
		}
		t.Logf("第 %d 次 usage=%+v", i, resp.Usage)
	}
}
