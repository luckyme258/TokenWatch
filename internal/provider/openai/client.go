// Package openai 是 OpenAI 兼容协议的客户端。tokenwatch 目前只接 DeepSeek 一家，
// 但协议层按 OpenAI chat/completions 实现，以后接别家不用改结构。
//
// 三条针对 DeepSeek 的硬约定（docs/DEEPSEEK.md）：
//  1. thinking 未显式指定时**显式发 disabled**——DeepSeek 默认 enabled，
//     不显式关闭等于每轮白买一份思维链，而思维链按输出价计费。
//  2. 402（余额不足）归为不可重试；401/403 同样不重试，只有 429/5xx 可重试。
//  3. 流式请求带 stream_options.include_usage，尽量拿到真实 usage；
//     拿不到就标 estimated，绝不让估算冒充实报。
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

// 默认超时。流式不设整体超时，靠 ctx 控制。
const defaultTimeout = 120 * time.Second

// Config 是一个 OpenAI 兼容端点。
type Config struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
	// Name 覆盖 provider 名，默认 "deepseek"。
	ProviderName string
	// Dialect 决定"多出来的字段发不发"。空格与 "deepseek" 走 DeepSeek 口径
	// （显式 thinking）；"google" 不发 thinking——Gemini 的兼容层遇到未知字段直接 400。
	Dialect string
}

// Client 实现 provider.Provider。
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
	name    string
	dialect string
}

// New 构造客户端；缺 base_url 或 key 直接报错，不让它带着空凭据发请求。
func New(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("openai: base_url 不能为空")
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("openai: api key 不能为空")
	}
	name := cfg.ProviderName
	if name == "" {
		name = "deepseek"
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: defaultTimeout}
	}
	dialect := strings.ToLower(strings.TrimSpace(cfg.Dialect))
	if dialect == "" {
		dialect = DialectDeepSeek
	}
	return &Client{baseURL: base, apiKey: cfg.APIKey, http: hc, name: name, dialect: dialect}, nil
}

// 方言常量。只影响"要不要发厂商私有字段"，不影响协议主体。
const (
	DialectDeepSeek = "deepseek"
	DialectGoogle   = "google"
)

// Name 实现 provider.Provider。
func (c *Client) Name() string { return c.name }

// wireMessage 是发给服务端的消息形态。
type wireMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// wireThinking 对应 DeepSeek 的 thinking 字段。
type wireThinking struct {
	Type string `json:"type"`
}

// wireStreamOptions 让流式响应带上 usage。
type wireStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// chatBody 是请求体。用指针区分"没设"与"设成零值"。
type chatBody struct {
	Model           string             `json:"model"`
	Messages        []wireMessage      `json:"messages"`
	MaxTokens       int                `json:"max_tokens,omitempty"`
	Temperature     *float64           `json:"temperature,omitempty"`
	Stop            []string           `json:"stop,omitempty"`
	Stream          bool               `json:"stream,omitempty"`
	StreamOptions   *wireStreamOptions `json:"stream_options,omitempty"`
	Thinking        *wireThinking      `json:"thinking,omitempty"`
	ReasoningEffort string             `json:"reasoning_effort,omitempty"`
}

// buildBody 把 llm.Request 转成线上格式。
func buildBody(req llm.Request, stream bool) chatBody {
	return buildBodyDialect(req, stream, DialectDeepSeek)
}

// buildBodyDialect 与 buildBody 相同，但按方言决定是否发厂商私有字段。
// Gemini 的兼容层对未知字段是"硬拒"（400 INVALID_ARGUMENT），不是忽略，
// 所以 thinking 这一项必须按方言开关，不能指望服务端宽容。
func buildBodyDialect(req llm.Request, stream bool, dialect string) chatBody {
	body := chatBody{
		Model:       req.Model,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		Stop:        req.Stop,
		Stream:      stream,
	}

	body.Messages = make([]wireMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		body.Messages = append(body.Messages, wireMessage{Role: string(m.Role), Content: m.Content})
	}

	if dialect == DialectGoogle {
		// Gemini 默认就思考，且没有 thinking 开关可发；要关只能发 reasoning_effort 之类的
		// 私有字段，先不发，交给上层用 max_tokens 限制总输出。
		if stream {
			body.StreamOptions = &wireStreamOptions{IncludeUsage: true}
		}
		return body
	}

	// thinking：未指定就显式 disabled，别让服务端默认值替你花钱。
	mode := req.Thinking
	if mode == llm.ThinkingUnset {
		mode = llm.ThinkingDisabled
	}
	body.Thinking = &wireThinking{Type: string(mode)}
	if mode == llm.ThinkingEnabled && req.ReasoningEffort != "" {
		body.ReasoningEffort = req.ReasoningEffort
	}

	if stream {
		body.StreamOptions = &wireStreamOptions{IncludeUsage: true}
	}
	return body
}

// httpError 是带状态码的调用错误。
type httpError struct {
	Status int
	Code   string
	Msg    string
}

func (e *httpError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("openai: HTTP %d %s: %s", e.Status, e.Code, e.Msg)
	}
	return fmt.Sprintf("openai: HTTP %d: %s", e.Status, e.Msg)
}

// Retryable 判断这次失败值不值得重试。
// 402（余额不足）/401/403/400 立刻停：重试只会把账单拖长。
func (e *httpError) Retryable() bool {
	switch e.Status {
	case http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// IsRetryable 供上层判断。
func IsRetryable(err error) bool {
	var he *httpError
	if errors.As(err, &he) {
		return he.Retryable()
	}
	return false
}

// IsBalanceError 便于上层给出"充值"而非"重试"的提示。
func IsBalanceError(err error) bool {
	var he *httpError
	return errors.As(err, &he) && he.Status == http.StatusPaymentRequired
}

type errorBody struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
}

// doJSON 发请求并把 2xx 之外的响应转成 httpError。
func (c *Client) do(ctx context.Context, body chatBody, accept string) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("openai: 编码请求体: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("openai: 构造请求: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openai: 发送请求: %w", err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}

	defer resp.Body.Close()
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	var eb errorBody
	_ = json.Unmarshal(rawBody, &eb)
	msg := strings.TrimSpace(eb.Error.Message)
	if msg == "" {
		msg = strings.TrimSpace(string(rawBody))
	}
	return nil, &httpError{Status: resp.StatusCode, Code: eb.Error.Code, Msg: msg}
}
