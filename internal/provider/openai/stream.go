package openai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

// wireChunk 是流式分片。DeepSeek 的思维链走 delta.reasoning_content，与正文分开。
type wireChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
}

// Stream 发一次流式请求，边收边回调，返回累积结果。
//
// usage 只在最后一个分片出现（部分服务端放在 choices 为空的那个分片里），
// 拿不到就标 estimated——绝不让估算冒充实报。
func (c *Client) Stream(ctx context.Context, req llm.Request, onDelta func(llm.Delta)) (llm.Response, error) {
	resp, err := c.do(ctx, buildBodyDialect(req, true, c.dialect), "text/event-stream")
	if err != nil {
		return llm.Response{}, err
	}
	defer resp.Body.Close()

	var (
		content, reasoning strings.Builder
		model, finish      string
		usageRaw           json.RawMessage
	)

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" || strings.HasPrefix(line, ":") {
			continue // 空行与心跳注释
		}
		if !strings.HasPrefix(line, "data:") {
			continue // event: / id: 之类的其他字段
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			break
		}

		var ch wireChunk
		if err := json.Unmarshal([]byte(payload), &ch); err != nil {
			return llm.Response{}, fmt.Errorf("openai: 解析流式分片: %w", err)
		}
		if ch.Model != "" {
			model = ch.Model
		}
		if len(ch.Usage) > 0 {
			usageRaw = ch.Usage
		}
		for _, cs := range ch.Choices {
			if cs.Delta.ReasoningContent != "" {
				reasoning.WriteString(cs.Delta.ReasoningContent)
				if onDelta != nil {
					onDelta(llm.Delta{Reasoning: cs.Delta.ReasoningContent})
				}
			}
			if cs.Delta.Content != "" {
				content.WriteString(cs.Delta.Content)
				if onDelta != nil {
					onDelta(llm.Delta{Content: cs.Delta.Content})
				}
			}
			if cs.FinishReason != "" {
				finish = cs.FinishReason
			}
		}
	}
	if err := sc.Err(); err != nil {
		return llm.Response{}, fmt.Errorf("openai: 读取流: %w", err)
	}

	out := llm.Response{
		Content:      content.String(),
		FinishReason: finish,
		RawModel:     model,
		UsageSource:  llm.UsageEstimated,
	}
	if u, ok := parseUsageDialect(usageRaw, c.dialect); ok {
		out.Usage = u
		out.UsageSource = llm.UsageReported
	}
	return out, nil
}
