package openai

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

// wireResponse 是非流式应答。
type wireResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
}

// Chat 发一次非流式请求。
func (c *Client) Chat(ctx context.Context, req llm.Request) (llm.Response, error) {
	resp, err := c.do(ctx, buildBody(req, false), "application/json")
	if err != nil {
		return llm.Response{}, err
	}
	defer resp.Body.Close()

	var wr wireResponse
	if err := json.NewDecoder(resp.Body).Decode(&wr); err != nil {
		return llm.Response{}, fmt.Errorf("openai: 解析应答: %w", err)
	}
	if len(wr.Choices) == 0 {
		return llm.Response{}, fmt.Errorf("openai: 应答没有 choices")
	}

	out := llm.Response{
		Content:      wr.Choices[0].Message.Content,
		FinishReason: wr.Choices[0].FinishReason,
		RawModel:     wr.Model,
		UsageSource:  llm.UsageEstimated,
	}
	if u, ok := parseUsage(wr.Usage); ok {
		out.Usage = u
		out.UsageSource = llm.UsageReported
	}
	return out, nil
}
