// Package llm 只承载消息、请求、响应等纯数据类型。
//
// 约束：本包不得 import 任何 internal 包，也不得 import 第三方包。
// 它是依赖图的叶子，换传输层或换计价口径都不应该牵动这里。
package llm

// Role 是消息角色。
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message 是一条对话消息。v1 只支持纯文本。
type Message struct {
	Role    Role
	Content string
}

// ThinkingMode 对应 DeepSeek 的 thinking.type。
// 空值表示不发送该字段；注意 DeepSeek 的默认值是 enabled。
type ThinkingMode string

const (
	ThinkingUnset    ThinkingMode = ""
	ThinkingEnabled  ThinkingMode = "enabled"
	ThinkingDisabled ThinkingMode = "disabled"
)

// Request 是一次对话请求。
//
// Temperature 用指针是为了区分"没设"与"设成 0"：DeepSeek 思考模式下
// temperature / top_p 会被静默忽略，所谓"设成 0 求稳定"是假象。
type Request struct {
	Model           string
	Messages        []Message
	MaxTokens       int
	Temperature     *float64
	Stop            []string
	Stream          bool
	Thinking        ThinkingMode
	ReasoningEffort string // 仅 "high" / "max" 有意义
}

// Usage 是归一化后的 token 用量。
//
// Prompt 恒等于 CacheHit + CacheMiss。provider 没返回缓存字段时，
// 整段降级为 CacheMiss（宁可高估金额，不虚构省钱）。
type Usage struct {
	Prompt     int
	CacheHit   int
	CacheMiss  int
	Completion int
	Reasoning  int
	Reported   bool
	Raw        map[string]any
}

// UsageSource 标记一笔金额的来源可信度，账本按它分列统计。
type UsageSource string

const (
	UsageReported  UsageSource = "reported"
	UsageEstimated UsageSource = "estimated"
	UsageMixed     UsageSource = "mixed"
)

// Delta 是流式增量：正文与思维链分开累积，前者进历史，后者只做展示。
type Delta struct {
	Content   string
	Reasoning string
}

// Response 是一次完整应答。
type Response struct {
	Content      string
	Usage        Usage
	UsageSource  UsageSource
	FinishReason string
	RawModel     string // provider 回填的真实模型名，用于牌价匹配
}
