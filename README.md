# tokenwatch

以 **API 账单控制** 为核心的 AI 编码助手，纯 Go 实现、无 CGo。

当前状态：**S9 完成**（S0–S8 + `/run` + Google 通道 + `tw balance`）。已能编译、跑 `tw`（REPL）/ `tw chat --dry-run` / `tw price` / `tw cost` / `tw balance` / `tw key`、录入 API Key；`pricing`（牌价、峰谷与平价表）、`tokens`（纯 Go BPE 计数）、`provider/openai`（Chat + SSE + usage 归一 + 方言开关）、`ledger`（本地账单）、`budget`（预算闸门 + 五级降级 + 高峰锁）、`cli`（REPL 与 dry-run 假 provider）、`treesitter` + `repomap`（仓库地图，`/map` 预览）、`edit`（SEARCH/REPLACE 落盘 + `/diff` `/undo` `/auto`）、`runner`（白名单命令与编译/类型探针，`/run`）已落地并有测试。

已实测打通 Google Gemini（OpenAI 兼容端点）。接它不是一个 base_url 的事：`thinking` 字段会被硬拒、思考 token 不进 `completion_tokens`（少算 20～30 倍）、模型名要映射——细节与实测数据见 [docs/GOOGLE.md](docs/GOOGLE.md)。DeepSeek 仍是主力，Google 定位为难任务的备用通道（贵约 5 倍）。

## 三条设计主线

1. **仓库地图**：Go 用 `go/ast` 精确取符号、TS/JS/Python 用声明行正则兜底（不引 CGo 的 tree-sitter），再按 personalized PageRank 挑选，按 token 预算裁剪后注入，不把整个代码库塞给模型。
2. **结构化编辑**：模型输出 SEARCH/REPLACE 块，不回写整个文件。
3. **账本 + 护栏 + 高峰锁**：每轮请求前预判、请求后记账；DeepSeek 峰谷价按北京时间自动切换，高峰时段默认锁住，需密码放行。

## 关于高峰锁

高峰锁**不是安全机制**，是防手滑的钱包护栏：密码明文存在 `~/.tokenwatch/config.toml`，能改配置文件的人就能改密码。它只解决一件事——别在半价时段前十分钟把钱按双倍价格花掉。

默认密码 `1111`，首次使用请改：`/lock password <新密码>`。

## 快速开始

```powershell
# 构建（产出 tw.exe）
.\build.cmd

# 查看版本与当前计费时段
.\tw.exe --version
.\tw.exe price

# 先不花钱看一眼整条流程：假 provider，不发网络、不产生费用
.\tw.exe chat --dry-run

# 配好 Key 之后，直接进 REPL（交互终端里裸 tw 也是进 REPL）
.\tw.exe

# 查服务端余额，并与本地账本对账（只有 DeepSeek 这类有余额接口的 provider 支持）
.\tw.exe balance
```

REPL 里的命令：`/add` `/drop` `/ls` `/tokens` `/price` `/cost` `/unlock` `/model` `/map` `/diff` `/undo` `/auto` `/run` `/clear` `/exit`，`/help` 看全部。

API Key 有两种放法，**都不要**写进 `config.toml`（config 会被提交和同步）：

```powershell
# 方式一：环境变量（临时、按终端生效，优先级最高）
$env:DEEPSEEK_API_KEY = "sk-..."

# 方式二：存进文件（长期；0600，路径 ~/.tokenwatch/key）
"sk-..." | .\tw.exe key set

.\tw.exe key          # 查看状态：掩码 + 来源（环境变量 / 文件）
.\tw.exe key import   # 把当前环境变量里的 Key 转存进文件
.\tw.exe key unset    # 删除已保存的 Key
```

解析顺序是**环境变量优先、文件兜底**；两者都没有时不会发起任何请求，`tw price` 会提示"凭据 未配置"。

账单存在 `~/.tokenwatch/ledger.jsonl`（一轮一行，只追加，不进仓库），日额度按北京时间的自然日重置：

```powershell
.\tw.exe cost        # 今日花费 / 上限 / 剩余 / 按当前价还能跑几轮
.\tw.exe cost --all  # 全部历史
```

配置文件 `~/.tokenwatch/config.toml`（不存在时全部走默认值）：

```toml
currency            = "CNY"      # 预留切 "USD"
max_cost_per_day    = 1.00
max_tokens_per_turn = 16000
max_tokens_per_day  = 800000
max_out_tokens      = 4000
map_tokens          = 2000
peak_lock           = true
override_password   = "1111"

[model]
edit = "deepseek-flash"
plan = "deepseek-v4-pro"

[provider.deepseek]
base_url = "https://api.deepseek.com"
env_key  = "DEEPSEEK_API_KEY"
```

## 依赖

只用三个：

| 依赖 | 用途 | 说明 |
|---|---|---|
| `github.com/BurntSushi/toml` | 读配置文件 | Go 标准库没有 TOML；手写解析器是纯负债 |
| `github.com/odvcencio/gotreesitter` | 符号提取（M6 起） | 唯一纯 Go 的 tree-sitter 运行时，且只允许出现在 `internal/treesitter` |
| `github.com/peterh/liner` | REPL 行编辑（M5 起） | 历史与补全，自写不值 |

## 文档

- `docs/DESIGN.md` — 设计与验收标准（计价表、时段规则、锁、降级阶梯）
- `docs/DEEPSEEK.md` — 对接细节：思考模式、错误码、usage 字段、缓存前缀义务
- `docs/SKELETON.md` — 目录树、M0 建哪些文件、实施顺序

## 数据来源

DeepSeek 牌价、时段规则、模型名、错误码取自 DeepSeek 官方文档；后续多 provider 会复用 LiteLLM 的 `model_prices_and_context_window.json` 与 models.dev 的公开数据。详见 `docs/DESIGN.md` §8.4、§15。

## 换 provider（Google Gemini）

默认走 DeepSeek。要临时改用 Google：

```toml
provider_name = "google"
allow_free_tier = true    # AI Studio 免费层会用你的输入改进产品，默认拒绝
```

`[provider.google]` 的 base_url / 方言 / 美元计价 / 模型映射都在默认配置里写好了，
切回来只改 `provider_name` 一行。详见 [docs/GOOGLE.md](docs/GOOGLE.md)。
