package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, APIKey: "sk-test"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, srv
}

func TestNewRequiresCredentials(t *testing.T) {
	if _, err := New(Config{BaseURL: "https://api.deepseek.com"}); err == nil {
		t.Error("缺 api key 应报错")
	}
	if _, err := New(Config{APIKey: "sk"}); err == nil {
		t.Error("缺 base_url 应报错")
	}
}

func TestChatRequestBody(t *testing.T) {
	var got map[string]any
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer sk-test" {
			t.Errorf("Authorization = %q", auth)
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("请求体不是 JSON: %v", err)
		}
		fmt.Fprint(w, `{"model":"deepseek-flash","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	})

	resp, err := c.Chat(context.Background(), llm.Request{
		Model:     "deepseek-flash",
		MaxTokens: 1200,
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "你是助手"},
			{Role: llm.RoleUser, Content: "改一下这个函数"},
		},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Content != "ok" || resp.FinishReason != "stop" {
		t.Errorf("应答 = %+v", resp)
	}

	if got["model"] != "deepseek-flash" {
		t.Errorf("model = %v", got["model"])
	}
	if got["max_tokens"] != float64(1200) {
		t.Errorf("max_tokens = %v", got["max_tokens"])
	}
	if _, ok := got["stream"]; ok {
		t.Errorf("非流式不该带 stream 字段: %v", got["stream"])
	}
	if _, ok := got["stream_options"]; ok {
		t.Errorf("非流式不该带 stream_options")
	}

	msgs, _ := got["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages 长度 = %d", len(msgs))
	}
	first, _ := msgs[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "你是助手" {
		t.Errorf("第一条消息 = %v", first)
	}

	// 关键：未显式指定 thinking 时必须发 disabled，不能吃服务端默认的 enabled。
	th, _ := got["thinking"].(map[string]any)
	if th["type"] != "disabled" {
		t.Errorf("thinking.type = %v，期望 disabled（否则白买思维链）", th["type"])
	}
}

func TestChatThinkingEnabled(t *testing.T) {
	var got map[string]any
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	})

	if _, err := c.Chat(context.Background(), llm.Request{
		Model:           "deepseek-v4-pro",
		Thinking:        llm.ThinkingEnabled,
		ReasoningEffort: "high",
		Messages:        []llm.Message{{Role: llm.RoleUser, Content: "规划"}},
	}); err != nil {
		t.Fatalf("Chat: %v", err)
	}

	th, _ := got["thinking"].(map[string]any)
	if th["type"] != "enabled" {
		t.Errorf("thinking.type = %v，期望 enabled", th["type"])
	}
	if got["reasoning_effort"] != "high" {
		t.Errorf("reasoning_effort = %v", got["reasoning_effort"])
	}
}

func TestChatUsage(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"deepseek-flash","choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":15000,"completion_tokens":600,"total_tokens":15600,
		"prompt_cache_hit_tokens":12000,"prompt_cache_miss_tokens":3000,
		"completion_tokens_details":{"reasoning_tokens":100}}}`)
	})

	resp, err := c.Chat(context.Background(), llm.Request{
		Model:    "deepseek-flash",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	u := resp.Usage
	if !u.Reported || resp.UsageSource != llm.UsageReported {
		t.Errorf("应标记为 reported，实际 %v / %v", u.Reported, resp.UsageSource)
	}
	if u.CacheHit != 12000 || u.CacheMiss != 3000 {
		t.Errorf("缓存字段 = hit %d / miss %d", u.CacheHit, u.CacheMiss)
	}
	if u.Prompt != 15000 {
		t.Errorf("Prompt = %d，期望 hit+miss = 15000", u.Prompt)
	}
	if u.Completion != 600 || u.Reasoning != 100 {
		t.Errorf("输出 = %d / reasoning = %d", u.Completion, u.Reasoning)
	}
	if u.Raw["prompt_cache_hit_tokens"] != float64(12000) {
		t.Errorf("Raw 未保留原始 usage")
	}
}

func TestChatUsageWithoutCacheFields(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"hi"}}],
		"usage":{"prompt_tokens":800,"completion_tokens":20,"total_tokens":820}}`)
	})

	resp, err := c.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Content: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Usage.CacheHit != 0 {
		t.Errorf("没有缓存字段时 CacheHit 应为 0，实际 %d", resp.Usage.CacheHit)
	}
	if resp.Usage.CacheMiss != 800 {
		t.Errorf("没有缓存字段时应整段按未命中，实际 %d", resp.Usage.CacheMiss)
	}
}

func TestChatErrors(t *testing.T) {
	cases := []struct {
		status    int
		wantRetry bool
		wantBal   bool
	}{
		{http.StatusPaymentRequired, false, true}, // 402 余额不足
		{http.StatusUnauthorized, false, false},   // 401
		{http.StatusTooManyRequests, true, false}, // 429
		{http.StatusServiceUnavailable, true, false},
		{http.StatusBadRequest, false, false},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("HTTP %d", tc.status), func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, `{"error":{"message":"boom","type":"x","code":"y"}}`)
			})
			_, err := c.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Content: "x"}}})
			if err == nil {
				t.Fatal("应返回错误")
			}
			if IsRetryable(err) != tc.wantRetry {
				t.Errorf("IsRetryable = %v，期望 %v（err=%v）", IsRetryable(err), tc.wantRetry, err)
			}
			if IsBalanceError(err) != tc.wantBal {
				t.Errorf("IsBalanceError = %v，期望 %v", IsBalanceError(err), tc.wantBal)
			}
			var he *httpError
			if !errors.As(err, &he) {
				t.Errorf("错误类型不是 *httpError: %T", err)
			}
			if !strings.Contains(err.Error(), "boom") {
				t.Errorf("错误信息应带上服务端 message: %v", err)
			}
		})
	}
}

func TestStream(t *testing.T) {
	var got map[string]any
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		lines := []string{
			`data: {"model":"deepseek-flash","choices":[{"delta":{"reasoning_content":"先想一下"}}]}`,
			``,
			`: heartbeat`,
			`data: {"choices":[{"delta":{"content":"你好"}}]}`,
			`data: {"choices":[{"delta":{"content":"，世界"},"finish_reason":"stop"}]}`,
			`data: {"choices":[],"usage":{"prompt_tokens":5000,"completion_tokens":120,"total_tokens":5120,"prompt_cache_hit_tokens":4000,"prompt_cache_miss_tokens":1000,"completion_tokens_details":{"reasoning_tokens":30}}}`,
			`data: [DONE]`,
		}
		for _, l := range lines {
			fmt.Fprintf(w, "%s\n", l)
			if flusher != nil {
				flusher.Flush()
			}
		}
	})

	var deltas []llm.Delta
	resp, err := c.Stream(context.Background(), llm.Request{
		Model:    "deepseek-flash",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}},
	}, func(d llm.Delta) {
		deltas = append(deltas, d)
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	if resp.Content != "你好，世界" {
		t.Errorf("累积正文 = %q", resp.Content)
	}
	if resp.FinishReason != "stop" {
		t.Errorf("finish_reason = %q", resp.FinishReason)
	}
	if resp.Usage.CacheHit != 4000 || resp.Usage.CacheMiss != 1000 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	if resp.UsageSource != llm.UsageReported {
		t.Errorf("UsageSource = %v，期望 reported", resp.UsageSource)
	}
	if len(deltas) != 3 {
		t.Fatalf("回调次数 = %d，期望 3（1 reasoning + 2 content），实际 %+v", len(deltas), deltas)
	}
	if deltas[0].Reasoning != "先想一下" || deltas[0].Content != "" {
		t.Errorf("第一段应是思维链: %+v", deltas[0])
	}
	if deltas[1].Content != "你好" {
		t.Errorf("第二段 = %+v", deltas[1])
	}

	// 流式必须带 stream=true 与 include_usage，否则拿不到真实账单。
	if got["stream"] != true {
		t.Errorf("stream = %v", got["stream"])
	}
	so, _ := got["stream_options"].(map[string]any)
	if so["include_usage"] != true {
		t.Errorf("stream_options.include_usage = %v", so["include_usage"])
	}
}

func TestStreamWithoutUsage(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})

	resp, err := c.Stream(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Content: "x"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.UsageSource != llm.UsageEstimated {
		t.Errorf("没有 usage 时应标 estimated，实际 %v", resp.UsageSource)
	}
	if resp.Usage.Reported {
		t.Errorf("没有 usage 时不该 Reported=true")
	}
}
