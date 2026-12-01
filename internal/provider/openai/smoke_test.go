//go:build smoke

// 真实网络冒烟测试（S4 验收）。默认不参与 `go test ./...`，显式开标签才跑：
//
//	$env:DEEPSEEK_API_KEY="sk-..."   # 或先 tw key set
//	go test -tags smoke ./internal/provider/openai -run TestSmoke -v
//
// 它验证的是设计文档里三件"必须实测才知道"的事：
//  1. 流式响应到底给不给 usage（决定 estimated 的比例，也决定账本可信度）；
//  2. stream_options.include_usage 是否被接受；
//  3. 本地 o200k 计数与服务端 prompt_tokens 差多少（决定要不要加 EstimateFactor）。
//
// 这一轮请求走的是空闲价，成本约 ¥0.0002。不要把它塞进日常测试，也不要循环重试：
// 每次重试都是一次真实扣费。
package openai_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/llm"
	"github.com/luckyme258/tokenwatch/internal/provider/openai"
	"github.com/luckyme258/tokenwatch/internal/tokens"
)

func smokeKey(t *testing.T) string {
	t.Helper()
	cfg := config.Default()
	key, source, err := config.ResolveKey(cfg)
	if err != nil {
		t.Skipf("跳过真实冒烟：%v", err)
	}
	t.Logf("key 来源：%s（%s）", source, config.MaskKey(key))
	return key
}

func TestSmokeStreamUsage(t *testing.T) {
	key := smokeKey(t)

	c, err := openai.New(openai.Config{
		BaseURL: "https://api.deepseek.com",
		APIKey:  key,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	system := "你是测试助手，回答必须极短。"
	user := "只回复两个字：收到"

	req := llm.Request{
		Model: "deepseek-flash",
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: system},
			{Role: llm.RoleUser, Content: user},
		},
		MaxTokens: 16,
		// 故意不设 Thinking：默认必须落到 disabled，服务端才不会白算思维链。
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	start := time.Now()
	first := time.Duration(0)
	var chunks int
	resp, err := c.Stream(ctx, req, func(d llm.Delta) {
		if first == 0 {
			first = time.Since(start)
		}
		if d.Content != "" || d.Reasoning != "" {
			chunks++
		}
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	t.Logf("首片 %s，总耗时 %s，分片 %d", first.Round(time.Millisecond), elapsed.Round(time.Millisecond), chunks)
	t.Logf("内容 %q  finish=%q  真实模型=%q", strings.TrimSpace(resp.Content), resp.FinishReason, resp.RawModel)

	u := resp.Usage
	t.Logf("usage: prompt=%d（命中 %d / 未命中 %d）completion=%d reasoning=%d  source=%s",
		u.Prompt, u.CacheHit, u.CacheMiss, u.Completion, u.Reasoning, resp.UsageSource)

	if resp.UsageSource != llm.UsageReported {
		t.Errorf("流式未返回真实 usage（source=%s）。说明 stream_options.include_usage 没被接受，"+
			"账本只能靠估算——要么改用非流式，要么在预算里按最坏情况留余量", resp.UsageSource)
	}
	if u.Prompt <= 0 || u.Completion <= 0 {
		t.Errorf("usage 数值异常：prompt=%d completion=%d", u.Prompt, u.Completion)
	}
	if u.Reasoning != 0 {
		t.Errorf("未请求思考模式却拿到 reasoning=%d，thinking=disabled 可能没生效", u.Reasoning)
	}
	if resp.Content == "" {
		t.Error("正文为空")
	}

	// 本地计数 vs 服务端计数：差值里既有 chat 模板开销，也有编码器偏差。
	enc, err := tokens.Default()
	if err != nil {
		t.Fatalf("加载词表: %v", err)
	}
	local := enc.Count(system) + enc.Count(user)
	delta := u.Prompt - local
	t.Logf("本地 o200k 计数=%d，服务端 prompt_tokens=%d，差 %+d（%.2f%%）",
		local, u.Prompt, delta, float64(delta)/float64(local)*100)
}

func TestSmokeChatAndBalanceShape(t *testing.T) {
	key := smokeKey(t)

	c, err := openai.New(openai.Config{BaseURL: "https://api.deepseek.com", APIKey: key})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	resp, err := c.Chat(ctx, llm.Request{
		Model:     "deepseek-flash",
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: "回复两个字：收到"}},
		MaxTokens: 16,
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	t.Logf("非流式 content=%q usage=%d/%d source=%s",
		strings.TrimSpace(resp.Content), resp.Usage.Prompt, resp.Usage.Completion, resp.UsageSource)
	if resp.UsageSource != llm.UsageReported {
		t.Errorf("非流式也应带 usage，实际 %s", resp.UsageSource)
	}
}

func TestSmokeBalanceErrorIsNotRetryable(t *testing.T) {
	if os.Getenv("TW_SMOKE_BALANCE") == "" {
		t.Skip("需显式设置 TW_SMOKE_BALANCE=1（会用一把无效 key 换一次 401，不会扣费）")
	}

	// 无效 key 一次：验证 401 归为不可重试，避免上层把认证失败当抖动去重试。
	c, err := openai.New(openai.Config{BaseURL: "https://api.deepseek.com", APIKey: "sk-invalid-key-for-smoke"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.Chat(context.Background(), llm.Request{
		Model:     "deepseek-flash",
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: "hi"}},
		MaxTokens: 4,
	})
	if err == nil {
		t.Fatal("无效 key 竟然成功了")
	}
	if openai.IsRetryable(err) {
		t.Fatalf("401 被标成可重试，重试只会把账单拖长：%v", err)
	}
	t.Logf("错误分类正确（不可重试）：%v", err)
}
