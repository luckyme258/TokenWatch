# DeepSeek 适配说明（tokenwatch）

> 配套 `DESIGN.md` 的 §8.4（计价）与 §14（接入细节）。本文只讲"怎么接、怎么踩坑"，不重复定价表。
> 依据均来自 DeepSeek 官方文档（2026-12 抓取），标 ⚠ 的是**必须实测确认**的点。

---

## 0. 结论先行

- **只用 Chat Completions**（`POST /chat/completions`，OpenAI 格式）。不接 Responses API、不接 Anthropic 格式、不接 FIM 补全——它们对本项目没有收益，只是多一套解析。
- 两个模型：`deepseek-flash`（执行 / SEARCH-REPLACE）、`deepseek-v4-pro`（规划 / Architect）。
- 三个必须记住的坑：
  1. **思考模式默认开启**（不传 `thinking` 就是开）；
  2. **思考模式下 `temperature` / `top_p` 全部无效**，传了不报错也没效果；
  3. **流式响应是否带 usage 需实测**，不带就只能本地数 token，账本要标 `estimated`。

---

## 1. 连接参数

| 项 | 值 |
|---|---|
| Base URL | `https://api.deepseek.com` |
| Chat 端点 | `POST https://api.deepseek.com/chat/completions` |
| 鉴权 | `Authorization: Bearer $DEEPSEEK_API_KEY` |
| Content-Type | `application/json` |
| 模型 | `deepseek-flash`（DeepSeek-V4.1-Flash-1017）、`deepseek-v4-pro`（V4-Pro-0813） |
| 上下文 / 最大输出 | 1M / 384K |
| 并发上限 | flash 2500、pro 500 |

补充：`https://api.deepseek.com/v1` 同样可用，官方说明 `v1` 与模型版本无关。**我们用不带 `/v1` 的写法**，少一层歧义。

`deepseek-v4-flash`、`deepseek-v4-flash-vision-exp` 是下线旧名，仍可调但按 Flash 价计费——不写进代码，只做别名识别。

---

## 2. 请求体

最小可用请求（不含密钥）：

```json
{
  "model": "deepseek-flash",
  "messages": [
    {"role": "system", "content": "..."},
    {"role": "user", "content": "..."}
  ],
  "thinking": {"type": "disabled"},
  "max_tokens": 4000,
  "stream": true
}
```

字段取舍：

| 字段 | 我们怎么用 | 理由 |
|---|---|---|
| `model` | 必填，只用两个合法值 | 非法值直接 422 |
| `messages` | 顺序见 §5，禁止在 system 里塞时间戳 | 保缓存前缀 |
| `thinking` | **显式传**，不靠默认 | 默认是 `enabled`，不传会白花 reasoning token |
| `reasoning_effort` | 仅 plan 阶段传 `"high"` | 可选 `none/low/high/max`；`thinking` 一旦显式给出，优先级高于它 |
| `max_tokens` | 默认 4000（`max_out_tokens`） | 上限 384K，但本项目不需要长输出 |
| `stream` | `true` | REPL 要边出边显 |
| `temperature` / `top_p` | **不发** | 思考模式下静默失效；非思考模式我们也用默认 |
| `response_format` | 不发 | JSON 模式对本项目无用，SEARCH/REPLACE 是纯文本块 |
| `tools` | v1 不发 | 工具循环留到后续版本 |

⚠ **不要**因为"想稳一点"就传 `temperature: 0`：思考模式下它被忽略，会让人误以为参数没生效。

---

## 3. 流式解析

响应是 `text/event-stream`，帧格式：

```
data: {"id":"...","choices":[{"index":0,"delta":{"content":"Hello","role":"assistant"},"finish_reason":null}],"model":"deepseek-flash","object":"chat.completion.chunk"}

data: [DONE]
```

思考模式下 delta 里多一个字段：

```json
{"delta": {"reasoning_content": "先看这个函数……", "content": null}}
```

实现要点：

- 逐行读，`data: ` 前缀后 JSON 解码；`[DONE]` 结束。
- **`content` 与 `reasoning_content` 分开累积**：前者进对话历史，后者只在 UI 上灰显（见 §7 的上下文规则）。
- 用 `bufio.Reader` 而不是 `Scanner`（Scanner 默认 64KB 行上限，长 chunk 会截断）；单行设 1MB 防御上限。
- 收到 `ctx.Done()` 要主动关连接，否则继续计费。
- 流式请求里 `usage` 一般在最后一个 chunk（`stream_options.include_usage` 这类参数 ⚠ 需实测）。**拿不到就当估算**。

---

## 4. usage 与计费字段

非流式 / 最后 chunk 的 `usage`：

| 字段 | 含义 |
|---|---|
| `prompt_tokens` | 输入总量 = `prompt_cache_hit_tokens` + `prompt_cache_miss_tokens` |
| `prompt_cache_hit_tokens` | 命中硬盘缓存的输入 token（按低价计） |
| `prompt_cache_miss_tokens` | 未命中的输入 token（按原价计） |
| `completion_tokens` | 输出总量，**含思维链** |
| `completion_tokens_details.reasoning_tokens` | 其中的 reasoning 部分（仅记录，不单独计价） |
| `total_tokens` | 前两者之和 |

适配规则（写进 `UsageAdapter`）：

1. 读到 `prompt_cache_hit_tokens` → `Usage.CacheHit`；`prompt_cache_miss_tokens` → `Usage.CacheMiss`。
2. **一致性校验**：`CacheHit + CacheMiss == Prompt`；不等就以 `Prompt` 为准把差额并入 `CacheMiss`，并标 `Assumed`。
3. 两个字段都缺失 → `CacheHit = 0`，整段按 miss，`Assumed = true`（宁可高估）。
4. `reasoning_tokens` 填进 `Usage.Reasoning`，计费时并入 `Completion`。

---

## 5. 缓存机制与我们这边的义务

官方说明：硬盘缓存默认开启，命中要求**完整匹配一个缓存前缀单元**，且是 best-effort，不保证 100%。命中价与未命中价差 50 倍。

我们唯一能控制的事情是**消息顺序**，所以硬性规定：

```
[1] system prompt        ← 全年不改，无时间戳、无随机数
[2] 项目约定（AGENTS.md）  ← 仅改动时失效
[3] chat files 全文
[4] repo map             ← 每轮重算，缓存分界线
[5] 历史
[6] 本轮问题
```

违反这条（例如把"当前时间 2026-12-01 16:46"写进 system），等于每轮全量按未命中计费——这是最容易犯、也最贵的错误。

---

## 6. 错误码与重试

| 码 | 含义 | 我们的动作 |
|---|---|---|
| 400 | 请求体格式错误 | 不重试，直接报错（大概率是我们的 bug） |
| 401 | 认证失败 | 不重试，提示检查 `DEEPSEEK_API_KEY` |
| 402 | **余额不足** | 不重试，立即停止并提示充值；本会话置为"不可用" |
| 408 / 413 | 上传超时 / 体过大 | 本项目不涉及文件上传，仅记录 |
| 422 | 参数错误 | 不重试（多为模型名或字段非法） |
| 429 | 速率/并发超限 | 指数退避重试，最多 3 次，带 jitter |
| 500 / 503 / 504 | 服务端故障/繁忙/网关超时 | 退避重试，最多 3 次 |

补充规则：

- **已开始输出的流不重试**：重发会重复计费，且用户看到重复内容。中途断开就当作失败一轮，记账时 `Note = "stream_aborted"`。
- 每次重试都是**独立请求**，各自记账（失败的请求是否计费未知，账本按"发出即记"口径，并标 `Note = retry_n`）。
- 402 之后不要继续降级阶梯——钱没了，降级也没用。

---

## 7. 思考模式策略

| 阶段 | `thinking` | `reasoning_effort` | 理由 |
|---|---|---|---|
| Architect 规划（`deepseek-v4-pro`） | `enabled` | `high` | 规划质量优先，值得花 reasoning token |
| SEARCH/REPLACE 执行（`deepseek-flash`） | `disabled` | 不传 | 执行是格式化输出，思考只会让输出 token 翻倍（输出按 4 元/M 计） |
| 闲聊 / 解释 | `disabled` | 不传 | 同上 |

上下文规则（官方明确）：

- 两次 user 消息之间，如果**没有工具调用**，中间 assistant 的 `reasoning_content` **不必回填**，回填了也会被忽略；
- 如果**有工具调用**，`reasoning_content` 必须回填，否则后续轮次报错。

v1 没有工具循环，所以：**`reasoning_content` 只用于 UI 展示，不进历史**。

---

## 8. Go 实现要点

```
internal/provider/provider.go        Provider 接口（见 DESIGN §4）
internal/provider/openai/client.go   HTTP 客户端、请求构造、非流式
internal/provider/openai/sse.go      SSE 读取、delta 累积
internal/provider/openai/usage.go    usage 解析与归一化
```

- **超时**：连接 10s、首字节 60s、整体 300s（`http.Client{Timeout: 0}` + `context.WithTimeout` 控制整体，流式靠首字节判活）。
- **HTTP/2**：默认开启即可，不要禁；SSE 在 HTTP/1.1 下也正常。
- **请求头**：`Accept: text/event-stream`（流式）、`Authorization`、`Content-Type`；User-Agent 带上 `tw/<version>`，出问题便于对账。
- **错误体**：错误也返回 JSON `{"error":{"message","type","code"}}`，解析出来直接给用户看，别只丢状态码。
- **重试**用 `time.After` 而非忙等；jitter 用 `math/rand/v2`。
- **日志**默认不打印 prompt 内容（含代码），只打印 token 数与耗时，避免把代码写进日志。

---

## 9. 验收（M2 结束时逐条过）

1. `curl -N` 手工调一次流式，确认能看到 `delta.content` 与 `[DONE]`。
2. `thinking: disabled` 与 `enabled` 各跑一次，确认 `usage.completion_tokens_details.reasoning_tokens` 一个为 0、一个非 0。
3. 同一长 system + 连续两轮，第二轮 `prompt_cache_hit_tokens > 0`——**验证缓存前缀生效**（这条不过，前面所有省钱设计都是空的）。
4. 故意用错 key → 401 不重试、文案可读。
5. 断网中途 → 流中断、账本有 `stream_aborted`、进程不崩。

---

## 10. 不做与待核

- **不做**：Responses API（流式事件模型完全不同，无 `[DONE]`）、Anthropic 格式（`/anthropic`）、FIM 补全（beta）、对话前缀续写（beta）。
- ⚠ **待实测**：
  - 流式响应里 usage 是否稳定返回（决定 `estimated` 比例）；
  - `stream_options` 是否被接受（官方文档未见明确字段，先不传）；
  - 中文与代码混合文本的 token 数 vs `o200k_base` 的偏差（决定 `EstimateFactor` 是否要调）。
- 这三条实测完，补回本文档对应小节，并把结论写进 `testdata/tokens/` 与 `DESIGN.md §12`。
