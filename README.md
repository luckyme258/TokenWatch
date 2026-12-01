# tokenwatch

以 **API 账单控制** 为核心的 AI 编码助手，纯 Go 实现、无 CGo。

当前状态：**M0 骨架**。已能编译、能跑 `tw --version` 与 `tw price`；REPL、仓库地图、SEARCH/REPLACE 编辑、账本在后续里程碑接入。

## 三条设计主线

1. **仓库地图**：tree-sitter 提符号 + personalized PageRank 挑选，按预算裁剪后注入，不把整个代码库塞给模型。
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
```

API Key 只从环境变量读取，**不要**写进配置文件：

```powershell
$env:DEEPSEEK_API_KEY = "sk-..."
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
