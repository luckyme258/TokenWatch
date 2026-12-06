package openai

import (
	"encoding/json"
	"strings"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

// wireUsage 是 DeepSeek 的 usage 节点。字段名与 OpenAI 一致，但多了两个缓存字段。
type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`

	// DeepSeek 专有：命中 / 未命中的输入 token。
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`

	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`

	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// parseUsage 把原始 usage 归一成 llm.Usage。
//
// 归约规则（宁可高估，不虚构省钱）：
//   - 有 prompt_cache_hit/miss → 直接用；
//   - 只有 cached_tokens → hit = cached，miss = prompt - cached；
//   - 都没有 → hit = 0，miss = prompt（整段按未命中的贵价算）。
func parseUsage(raw json.RawMessage) (llm.Usage, bool) {
	return parseUsageDialect(raw, DialectDeepSeek)
}

// parseUsageDialect 按方言修正在途口径差异。
//
// Gemini 的兼容层是个已知坑：思考 token 按输出价计费，但 completion_tokens
// 不含它，被算进 total_tokens。所以 total - prompt 才是真实输出量，差额全部
// 记成 Reasoning。DeepSeek 没这个问题（它的 usage 自洽），走原口径。
func parseUsageDialect(raw json.RawMessage, dialect string) (llm.Usage, bool) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return llm.Usage{}, false
	}

	var w wireUsage
	if err := json.Unmarshal(raw, &w); err != nil {
		return llm.Usage{}, false
	}
	if w.PromptTokens == 0 && w.CompletionTokens == 0 && w.PromptCacheHitTokens == 0 && w.PromptCacheMissTokens == 0 {
		return llm.Usage{}, false
	}

	u := llm.Usage{
		Completion: w.CompletionTokens,
		Reported:   true,
	}

	if dialect == DialectGoogle {
		if gap := w.TotalTokens - w.PromptTokens - w.CompletionTokens; gap > 0 {
			u.Completion += gap
			u.Reasoning += gap
		}
	}

	switch {
	case w.PromptCacheHitTokens > 0 || w.PromptCacheMissTokens > 0:
		u.CacheHit = w.PromptCacheHitTokens
		u.CacheMiss = w.PromptCacheMissTokens
	case w.PromptTokensDetails != nil && w.PromptTokensDetails.CachedTokens > 0:
		u.CacheHit = w.PromptTokensDetails.CachedTokens
		u.CacheMiss = maxInt(w.PromptTokens-u.CacheHit, 0)
	default:
		u.CacheHit = 0
		u.CacheMiss = w.PromptTokens
	}
	u.Prompt = u.CacheHit + u.CacheMiss
	if u.Prompt == 0 {
		u.Prompt = w.PromptTokens
	}

	if w.CompletionTokensDetails != nil {
		u.Reasoning = w.CompletionTokensDetails.ReasoningTokens
	}

	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err == nil {
		u.Raw = rawMap
	}
	return u, true
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
