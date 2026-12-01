// Package dryrun 是假 provider：不发任何网络请求，用本地 BPE 计数编一份 usage。
//
// 存在的理由不是"测试方便"，而是让整条链（锁 → 预检 → 降级 → 请求 → 记账 → 账本）
// 在没有任何 API Key、也不产生一分钱的情况下完整跑通。真实冒烟（S4）要花钱、要网络，
// 这两样都不具备时，dry-run 是唯一能把流程验到底的手段。
//
// 诚实性要求：它必须把自己的 usage 标成 **estimated**（`Reported = false`），
// 并且应答正文第一行就写明"这是假应答"。假的账单可以存在，假的数据不能冒充真的。
package dryrun

import (
	"context"
	"fmt"
	"strings"

	"github.com/luckyme258/tokenwatch/internal/llm"
	"github.com/luckyme258/tokenwatch/internal/provider"
	"github.com/luckyme258/tokenwatch/internal/tokens"
)

// Client 是假 provider。
type Client struct {
	enc   *tokens.O200K
	chunk int // 流式切块大小（字符），默认 32
}

// New 构造假 provider。enc 用于估算 usage。
func New(enc *tokens.O200K) *Client {
	return &Client{enc: enc, chunk: 32}
}

// Name 返回 provider 名，会进账本的 Note 与报错文案。
func (c *Client) Name() string { return "dryrun" }

// Chat 返回整包应答。
func (c *Client) Chat(_ context.Context, req llm.Request) (llm.Response, error) {
	return c.build(req), nil
}

// Stream 按块吐出同一份应答，让上层的流式渲染路径也被真正走一遍。
func (c *Client) Stream(_ context.Context, req llm.Request, onDelta func(llm.Delta)) (llm.Response, error) {
	resp := c.build(req)
	rs := []rune(resp.Content)
	for i := 0; i < len(rs); i += c.chunk {
		j := i + c.chunk
		if j > len(rs) {
			j = len(rs)
		}
		if onDelta != nil {
			onDelta(llm.Delta{Content: string(rs[i:j])})
		}
	}
	return resp, nil
}

func (c *Client) build(req llm.Request) llm.Response {
	answer := c.answer(req)
	prompt := c.enc.CountMessages(req.Messages)
	completion := c.enc.Count(answer)
	return llm.Response{
		Content: answer,
		Usage: llm.Usage{
			Prompt:     prompt,
			CacheHit:   0,
			CacheMiss:  prompt, // 不做缓存假设：dry-run 也不该假装省钱
			Completion: completion,
			Reported:   false,
		},
		UsageSource:  llm.UsageEstimated,
		FinishReason: "stop",
		RawModel:     req.Model,
	}
}

func (c *Client) answer(req llm.Request) string {
	var q string
	for _, m := range req.Messages {
		if m.Role == llm.RoleUser {
			q = m.Content
		}
	}
	q = strings.TrimSpace(q)
	rs := []rune(q)
	if len(rs) > 80 {
		q = string(rs[:80]) + "…"
	}
	return fmt.Sprintf(`[dry-run] 这是假应答，没有经过网络，也没有产生任何费用。
模型=%s，消息=%d 条，你问的是：%s
用途只有一个：证明"锁 → 预检 → 请求 → 记账"这条路是通的。
真实调用请去掉 --dry-run，并先 tw key set。`, req.Model, len(req.Messages), q)
}

// 编译期断言：Client 必须满足 Provider 接口。
var _ provider.Provider = (*Client)(nil)
