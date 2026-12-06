// Package provider 定义"一次对话调用"的最小接口。
//
// 上层（session / budget）只依赖这个接口，不关心是 HTTP、SSE 还是假实现；
// 测试里用 fake provider 断言"有没有发出请求"，这是控费验收的关键手段
// （DESIGN §10.5/§10.6：被 Reject 或锁定时必须零请求）。
package provider

import (
	"context"
	"errors"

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

// ErrNoBalance 表示这家厂商没有可查询的余额接口。
// 它不是故障，是能力缺失：Google 就只能事后从 429 里知道限额。
var ErrNoBalance = errors.New("该 provider 没有余额查询接口")

// Balance 是账号某一币种的余额快照。
type Balance struct {
	Currency string
	// Total 是可用总额（含赠金）；Granted / ToppedUp 拆开便于核对"用掉的是不是赠金"。
	Total    float64
	Granted  float64
	ToppedUp float64
	// Available 表示账号当前是否可用（余额是否够下一次调用）。
	Available bool
}

// Balancer 是可选能力：能查余额的 provider 实现它，不能的不实现。
// 上层用类型断言探测，不把它塞进 Provider 接口——塞进去就得给 Google 编一个假实现。
// currency 为空表示"取第一条"，用于多币种账号。
type Balancer interface {
	Balance(ctx context.Context, currency string) (Balance, error)
}
