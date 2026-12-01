package dryrun

import (
	"context"
	"strings"
	"testing"

	"github.com/luckyme258/tokenwatch/internal/llm"
	"github.com/luckyme258/tokenwatch/internal/tokens"
)

func TestFakeIsHonest(t *testing.T) {
	enc, err := tokens.Default()
	if err != nil {
		t.Fatal(err)
	}
	c := New(enc)
	req := llm.Request{
		Model:    "deepseek-flash",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "帮我改一行代码"}},
		Stream:   true,
	}

	var got strings.Builder
	resp, err := c.Stream(context.Background(), req, func(d llm.Delta) { got.WriteString(d.Content) })
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if got.String() != resp.Content {
		t.Fatalf("流式拼接结果与最终应答不一致")
	}
	if !strings.HasPrefix(resp.Content, "[dry-run]") {
		t.Fatalf("假应答必须在正文第一行自报家门，实际: %.30s", resp.Content)
	}
	if resp.Usage.Reported {
		t.Fatal("假 provider 不许把 usage 标成 reported——假数据不能冒充真的")
	}
	if resp.UsageSource != llm.UsageEstimated {
		t.Fatalf("UsageSource = %q, 期望 estimated", resp.UsageSource)
	}
	if resp.Usage.CacheHit != 0 || resp.Usage.CacheMiss != resp.Usage.Prompt {
		t.Fatal("dry-run 不做缓存假设：全按未命中，别假装省钱")
	}
	if resp.Usage.Prompt <= 0 || resp.Usage.Completion <= 0 {
		t.Fatalf("usage 应为本地计数：%+v", resp.Usage)
	}
}

func TestStreamChunkingCoversWholeAnswer(t *testing.T) {
	enc, err := tokens.Default()
	if err != nil {
		t.Fatal(err)
	}
	c := New(enc)
	c.chunk = 3
	var chunks int
	var got strings.Builder
	_, err = c.Stream(context.Background(), llm.Request{
		Model:    "deepseek-flash",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}},
	}, func(d llm.Delta) {
		chunks++
		got.WriteString(d.Content)
	})
	if err != nil {
		t.Fatal(err)
	}
	if chunks < 5 {
		t.Fatalf("切块太小却只吐出 %d 段，说明没有真的分块", chunks)
	}
	if !strings.HasPrefix(got.String(), "[dry-run]") {
		t.Fatalf("分块后内容被截断: %.30s", got.String())
	}
}
