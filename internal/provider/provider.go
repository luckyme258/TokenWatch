// Package provider 定义"一次对话调用"的最小接口。
//
// 上层（session / budget）只依赖这个接口，不关心是 HTTP、SSE 还是假实现；
// 测试里用 fake provider 断言"有没有发出请求"，这是控费验收的关键手段
// （DESIGN §10.5/§10.6：被 Reject 或锁定时必须零请求）。
package provider

import (
	"context"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

// Provider 是一次对话调用的执行者。
type Provider interface {
	// Name 返回 provider 名，用于账本与报错。
	Name() string
	// Chat 发一次非流式请求，返回完整应答。
	Chat(ctx context.Context, req llm.Request) (llm.Response, error)
	// Stream 发一次流式请求，边收边回调；返回的 Response 是累积结果。
	Stream(ctx context.Context, req llm.Request, onDelta func(llm.Delta)) (llm.Response, error)
}
