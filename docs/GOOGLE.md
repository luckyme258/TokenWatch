# Google（Gemini）通道

本文件记录"为什么接、怎么接、接完哪里会算错"这三件事。实测时间为 2026-12-06，
所有数字都来自当场请求，不是文档抄写。

## 1. 一句话结论

Gemini 的 OpenAI 兼容端点可以被现有客户端打通，但**不能原样打通**：
有三个坑必须先修，其中"思考 token 不进 completion"会让账单少算 20～30 倍。

## 2. 三个必须修的坑

### 2.1 `thinking` 字段会被硬拒

`buildBody` 原来无条件发 `thinking: {"type":"disabled"}`（DeepSeek 口径）。Google
的兼容层对未知字段不是忽略，而是直接拒绝：

```
HTTP 400 INVALID_ARGUMENT
Invalid JSON payload received. Unknown name "thinking": Cannot find field.
```

修法：给 client 加方言位 `Dialect`（`deepseek` / `google`），google 方言不发 `thinking`。
见 `internal/provider/openai/client.go`。

### 2.2 思考 token 不进 `completion_tokens`

Gemini 3 强制思考，思考 token **按输出价收费**，但兼容层把它从 `completion_tokens`
里扣掉，只体现在 `total_tokens`。实测三组：

| 请求 | 报的 completion | total − prompt | 漏掉比例 |
|---|---|---|---|
| "只回复两个字：收到" | 1 | 58 | 98% |
| "用一句话说明什么是 token" | 10 | 296 | 96.6% |
| 填充前缀 + "回复一个字：好" | 0～1 | 28 | 96%以上 |

若按 `completion_tokens` 计费，一轮的账会少算 20～30 倍。对一个"账单控制"工具来说这是
根本性错误，不是精度问题。

修法：google 方言下 `out = total − prompt`，差额全部记 `Reasoning`。见
`internal/provider/openai/usage.go` 的 `parseUsageDialect`。账本 `note` 里会标注
"输出含思考 token（按 total-prompt 修正）"，让人一眼看出这行不是原报。

### 2.3 模型名不通用，直接发会 404

内部模型名（`deepseek-flash` / `deepseek-v4-pro`）是**账本与牌价的主键**，不能随厂商改。
线上一侧另起一层映射：`config.Provider.Models` + `Config.WireModel`。翻译放在
`cmd/tw/chat.go` 的 `alias` 包装里，不改 client。

另外：`gemini-2.5-flash` 已对新用户下线，报 `no longer available to new users`。现在用
`gemini-3-flash-preview`。

## 3. 计价上的两处结构变化

- **平价表**：Google 没有峰谷，`Tier.Peak == Tier.Off`。`pricing` 允许这种"平价"表，
  并且 `Table.TimeVarying` 返回 false。DeepSeek 的"空闲价必须是高峰价一半"校验照旧，
  只是对平价表不适用。
- **高峰锁自动失效**：锁的前提是"等到空闲能省钱"。平价模型锁住只拦人、不省钱，
  所以 `Preflight` 对 `TimeVarying == false` 的模型直接跳过锁。DeepSeek 的锁行为未变。

## 4. 币种：一家一个，不折算

Google 只出美金牌价。`provider.google.currency = "USD"`，账本按 provider 记币种，
`max_cost_per_day` 也在该币种下解释。**不做汇率、不混算**：今天的美元额度和人民币额度
分别统计，`/cost` 只统计当前 provider 的币种。

## 5. 免费层：默认拒绝

AI Studio 免费层会把请求用于改进产品——写代码场景等于把源码交出去。因此：

- 默认 `allow_free_tier = false`，激活 Google 时启动即报错；
- 只有显式写 `allow_free_tier = true` 才放行；
- 免费层还有硬限额，实测 `gemini-3-flash` 是 **20 次/天**，用完后返回：

```
HTTP 429 RESOURCE_EXHAUSTED
Quota exceeded for metric: ..._free_tier_requests, limit: 20, model: gemini-3-flash
Please retry in 19h15m
```

跑一轮编码任务就可能撞穿这个限额。要正经用必须开通付费。

## 6. 切换方式

`~/.tokenwatch/config.toml`：

```toml
provider_name = "google"
allow_free_tier = true          # 只有确认已付费或接受条款才写

[provider.google]
base_url = "https://generativelanguage.googleapis.com/v1beta/openai"
env_key  = "GEMINI_API_KEY"
dialect  = "google"
currency = "USD"

[provider.google.models]
"deepseek-flash"  = "gemini-3-flash-preview"
"deepseek-v4-pro" = "gemini-3-flash-preview"
```

切回 DeepSeek 只要把 `provider_name` 改回 `"deepseek"`，其余不用动。

## 7. 成本对照（同一标准轮次：14.8k 输入 + 600 输出）

| 通道 | 成本 | 备注 |
|---|---|---|
| DeepSeek flash（空闲，12k 命中） | ≈ ¥0.0054 | 有峰谷，可等空闲省一半 |
| Gemini 3 flash | ≈ $0.0038 ≈ ¥0.027 | 无峰谷；思考 token 按输出价，实际更高 |

结论：**贵约 5 倍**，且成本随思考量浮动、不可预期。定位是"难任务的备用通道"，
不适合当日常主力。

## 8. 没做的部分

- pro 档"超过 200k 输入翻倍"的分档计价：现有 `Tier` 装不下长度分档，需要时才加。
- `batch` / `flex` / `priority` 服务层：属于另一套调度，不在本期。
- 实时汇率：已明确否决。

## 9. 验收

```powershell
# 单元测试（平价表、锁豁免、模型映射）
go test ./internal/pricing ./internal/config ./internal/budget

# 真连（会花钱/吃免费额度）
$env:GEMINI_API_KEY = "..."
go test -tags live -run TestGemini -v ./internal/provider/openai

# 端到端
$env:TW_CONFIG = "...\config.toml"
echo "用一句话说明 tokenwatch 的 Google 通道能干什么" | tw chat
```
