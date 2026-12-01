# 项目骨架（tokenwatch）

> 配合 `DESIGN.md`（设计与验收）与 `DEEPSEEK.md`（对接细节）。
> 本文只回答三件事：**目录长什么样、先建哪些文件、每一步用什么命令验收**。

---

## 1. 骨架原则

1. **宁缺不空**：没有实现的包不建目录，避免一堆 `doc.go` 空壳。
2. **一文件一职责**：接口定义与实现分文件，便于以后替换 provider 与符号提取层。
3. **单向依赖**：`cli → session → {provider, repomap, edit, budget} → {tokens, ledger, pricing, treesitter} → llm`，`llm` 是叶子，反向 import 一律视为错误。
4. **测试贴源**：`xxx_test.go` 与被测文件同包；跨包 fixture 放 `testdata/`。
5. **零 CGo**：`CGO_ENABLED=0` 必须能构建；`gotreesitter` 只在 `internal/treesitter` 出现。

---

## 2. 目标目录树（终态）

```
E:\codes\TokenWatch
├─ go.mod
├─ go.sum
├─ build.cmd                    构建：-ldflags "-s -w"
├─ .gitignore                   .tokenwatch/、*.exe、dist/
├─ README.md                    定位 + 默认密码说明（防手滑，非安全）
├─ NOTICE                       第三方来源声明（gotreesitter、词表、价目表）
├─ docs/
│  ├─ DESIGN.md
│  ├─ DEEPSEEK.md
│  └─ SKELETON.md
├─ cmd/
│  └─ tw/
│     └─ main.go                参数解析、--version、模式分发
├─ internal/
│  ├─ llm/
│  │  └─ types.go               Message/Request/Response/Usage/Delta，零依赖
│  ├─ config/
│  │  ├─ config.go              TOML 读取、默认值、校验
│  │  └─ config_test.go
│  ├─ pricing/
│  │  ├─ pricing.go             Price 类型、加载内嵌表、覆盖规则
│  │  ├─ peak.go                isPeak / NextSwitch / 节假日
│  │  ├─ cost.go                Cost()：时段 × 缓存 × 输出
│  │  ├─ deepseek.json          两家模型牌价（双币种）
│  │  ├─ holidays_cn.json       按年节假日
│  │  ├─ peak_test.go
│  │  └─ cost_test.go
│  ├─ tokens/
│  │  ├─ encoder.go             Encoder 接口 + CountMessages
│  │  ├─ o200k.go               o200k_base 实现
│  │  └─ data/o200k_base.tiktoken
│  ├─ provider/
│  │  ├─ provider.go            Provider 接口
│  │  └─ openai/
│  │     ├─ client.go           HTTP、请求构造、非流式
│  │     ├─ sse.go              SSE 解析、delta 累积
│  │     ├─ usage.go            usage → llm.Usage（DeepSeek 适配）
│  │     └─ client_test.go      用 httptest 假服务端
│  ├─ ledger/
│  │  ├─ ledger.go              jsonl 追加、聚合查询
│  │  └─ ledger_test.go
│  ├─ budget/
│  │  ├─ guard.go               Preflight / 降级阶梯
│  │  ├─ lock.go                高峰锁状态机（作用域：到时段切换）
│  │  └─ guard_test.go
│  ├─ session/
│  │  └─ session.go             chat files、历史、当前模型、预算累计
│  ├─ cli/
│  │  ├─ repl.go                REPL 循环
│  │  ├─ commands.go            斜杠命令分发
│  │  ├─ lock_prompt.go         锁定时读密码（term.ReadPassword）
│  │  └─ render.go              ANSI、diff 着色、预算行尾
│  ├─ repomap/
│  │  ├─ tags.go                Tag 结构、tag 缓存
│  │  ├─ graph.go               建图（边权 multiplier × √refs）
│  │  ├─ pagerank.go            personalized PageRank（CSR + 幂迭代）
│  │  ├─ render.go              缩进树 + 预算二分
│  │  └─ render_test.go
│  ├─ treesitter/
│  │  ├─ index.go               SymbolIndex 实现（唯一 import gotreesitter 的地方）
│  │  └─ queries/               *.scm（go / ts / python）
│  └─ edit/
│     ├─ parser.go              SEARCH/REPLACE 解析
│     ├─ apply.go               匹配阶梯、顺序应用、原子写
│     ├─ diff.go                unified diff 生成
│     └─ apply_test.go
└─ testdata/
   ├─ repo_small/
   ├─ edit/{multi_block_same_file,fuzzy_indent,crlf_bom,ambiguous,trailing_ws,missing_separator}/
   ├─ tokens/
   ├─ pricing/
   ├─ budget/
   └─ lock/
```

### 2.1 明确不做（理由：范围收窄 + 账单）

做这些不是"没时间"，是"会把账单做贵"，所以写进不做清单：

- **多端 UI / 客户端-服务器架构**：日常编码辅助只需要一个终端。
- **插件系统 / MCP 生态 / 200+ Provider 适配**：v1 只跑 DeepSeek 一家，价格表不是通用网关的活。
- **子 Agent 并行调度、Agent 自主循环**：外部账单复盘给出的量级是单次请求平均触发 4.2 次调用、总 token 3.8 倍。贵的不是单价，是每次调用都要重付 system + history。**控费工具自己不能是账单放大器。**
- **自动补全 / 后台预加载 / 默认全量发送文件**：这些"顺手"行为的共同点是"用户没说话也花钱"，与"最小必要输入"直接冲突。

### 2.2 成本结构（所有默认值由此推导）

**成本大头不是"输入 token 占多少"，而是"未命中缓存的输入 + 输出"。** 同一段 token 在 DeepSeek 的缓存定价下差 50 倍（空闲价：命中 0.02 元/M vs 未命中 1 元/M），于是：

- repo map 从 1000 压到 2000，一轮只差约 **0.001 元**；
- 前缀失效导致整段 system 重算，是 **0.01 元/轮以上**的量级。

结论：**前缀稳定（`DESIGN §5.1`）优先级高于上下文压缩**，力气别花错地方。

`map_tokens = 2000` 的校准依据：外部复盘里"已打开 12 个文件的工作区提问 → input 1843 tokens"是可复现的结构性量级，2000 正好覆盖该档位 → **已校准，可定稿**。

---

## 3. M0 只建这些（7 个文件 + 3 个配置）

不追求目录铺满，先保证"能编译、能跑、能推"：

| # | 文件 | 内容 | 验收 |
|---|---|---|---|
| 1 | `go.mod` | `module github.com/luckyme258/tokenwatch`，`go 1.24.0` | `go mod tidy` 无报错 |
| 2 | `.gitignore` | `.tokenwatch/`、`*.exe`、`dist/`、`*.log` | —— |
| 3 | `build.cmd` | `go build -trimpath -ldflags "-s -w" -o tw.exe ./cmd/tw` | 产出 `tw.exe` |
| 4 | `README.md` | 一句话定位 + 高峰锁"防手滑非安全"声明 + 默认密码 `1111` | —— |
| 5 | `cmd/tw/main.go` | `--version`、`--help`、`price` 子命令（打印当前时段与牌价） | `tw.exe --version` 有输出 |
| 6 | `internal/llm/types.go` | 全部纯类型（`DESIGN §4`） | `go build ./...` 通过 |
| 7 | `internal/config/config.go` | TOML + 默认值（currency=CNY、日限额 1 元、map 2000、peak_lock、密码 1111） | 缺省启动不报错 |

M0 **不建**：`provider`、`repomap`、`treesitter`、`edit`、`cli` —— 它们各自在对应里程碑首次落地时再建目录。

---

## 4. 初始化命令（按序执行）

```powershell
cd E:\codes\TokenWatch

git init -b main
git config core.sshCommand "C:/Windows/System32/OpenSSH/ssh.exe -i D:/keys/github_key"
git remote add origin git@github.com:luckyme258/TokenWatch.git

go mod init github.com/luckyme258/tokenwatch
```

说明：`core.sshCommand` 写在仓库级配置里，不用每次设 `GIT_SSH_COMMAND`；路径用正斜杠，Git 经 shell 执行时反斜杠会被吞（本机实测过）。

`go` 指令必须写成三段式且用空格分隔：`go mod edit "-go" "1.24.0"`；写成 `-go=1.24` 会被新版 Go 拒绝（`invalid -go option`）。

首个提交：

```powershell
git add .
git commit -m "chore: 骨架与设计文档"
git push -u origin main
```

---

## 5. 配置样例（`~/.tokenwatch/config.toml`）

```toml
currency            = "CNY"      # 预留切 "USD"
max_cost_per_day    = 1.00       # 元/天；保持锐度，撞上限先降级、不硬拦（见 §6 S5）
max_tokens_per_turn = 16000
max_tokens_per_day  = 800000
max_out_tokens      = 4000
map_tokens          = 2000       # 已校准：≈12 个文件相关上下文的量级（§2.2）
peak_lock           = true
override_password   = "1111"

[model]
edit = "deepseek-flash"
plan = "deepseek-v4-pro"

[provider.deepseek]
base_url = "https://api.deepseek.com"
env_key  = "DEEPSEEK_API_KEY"
```

API Key 只从环境变量读，**不写进 config**（config 会被提交或同步，key 不该在文件里）。

---

## 6. 实施顺序（每步都可独立验收）

| 步 | 建什么 | 验收命令 | 通过标准 |
|---|---|---|---|
| S0 | §3 的 7 个文件 | `go build ./...` | 无错误；`tw.exe --version` 输出 |
| S1 | `pricing/{pricing,peak,cost}.go` + 两个 json | `go test ./internal/pricing -run TestIsPeak -v` | `testdata/pricing` 全绿 |
| S2 | `tokens/encoder.go` + `o200k.go` + 词表 | `go test ./internal/tokens` | 已知字符串计数对齐 |
| S3 | `provider/openai/{client,sse,usage}.go` | `go test ./internal/provider/openai`（httptest） | 假服务端下解析正确 |
| S4 | 真连 DeepSeek 冒烟 | `tw.exe price` + 手工一轮问答 | 见 `DEEPSEEK.md §9` 五条 |
| S5 | `ledger` + `budget/{guard,lock}.go` | `go test ./internal/budget ./internal/ledger` | `testdata/{budget,lock}` 全绿；**1 元/天撞上限时按 `DropMap → ShrinkHistory → SingleModel → Reject` 逐级降级，Reject 是最后一档而非默认响应** |
| S6 | `cli` REPL（`/add /ls /price /cost /model /unlock`） | 手工：高峰时段启动 | 被锁、输 `1111` 放行、账本记 `Override` |
| S7 | `treesitter` + `repomap` | `go test ./internal/repomap` | `repo_small` golden 通过 |
| S8 | `edit` | `go test ./internal/edit` | `testdata/edit/*` 全绿 |

**S1 提前**：`pricing` 全是纯函数，不依赖网络，能最早拿到确定性反馈；也避免"先连真 API 再回头补计价"的返工。

---

## 7. 四个容易踩的结构性坑

1. **`llm` 包别 import 任何 internal 包**。一旦 `llm` 依赖了 `pricing`，`Provider` 就成了计价的俘虏，以后想换计价口径要动传输层。
2. **`treesitter` 是唯一能出现 `gotreesitter` 字样的包**。上层只能见 `Tag` / `SymbolIndex`。这条用 `go vet` 补不了，靠 code review + 一条 grep 检查（CI 里跑）。
3. **`cli` 不许直接调 `provider`**。所有请求必须经过 `session → budget.Preflight → provider`，否则高峰锁与预算护栏会被绕过——这是"卖点被自己绕过"的典型死法。
4. **不为"上下文干净"而把一次任务拆成多轮请求**。拆成 N 轮就要付 N 遍 system + 项目约定 + repo map + 历史。粗算（flash 空闲价、全未命中）：固定部分 3k token，拆三次多付约 **0.012 元**，而"分步带来的输入精简"最多省约 **0.001 元**——**净亏**。这条与常见聊天经验相反（手动拆步在聊天框里确实更省，但在工具自己组上下文时是反的），实现时最容易做反。

---

## 8. 待定（不影响 M0）

- `/run` 是否首版做（Windows 读命令输出慢，建议推后）。
- 词表选 `o200k_base` 单表内嵌（约 1.7MB）还是同时带 `cl100k_base`；v1 只跑 DeepSeek，单表够。
- `README.md` 是否写英文版（首版只中文，省事）。

---

## 9. 决策记录（外部复盘：采纳与否决）

来自一份"9 天 117 元"的账单复盘。只采纳结构性事实，不搬个案数字。

| 结论 | 处置 | 理由 |
|---|---|---|
| 上下文长度差可达 65 倍（28 vs 1843 tokens） | **采纳** | 可复现的结构性事实，用于校准 `map_tokens` |
| 自主/Agent 循环平均 4.2 次调用、总 token 3.8 倍 | **采纳** | 支撑"不做自主循环"（§2.1），理由从范围升级为账单 |
| CLI 优先，插件只做辅助打字 | **采纳** | 与终端形态一致；但 REPL 本身有长成"插件"的风险，靠前置拦截 + 显式上下文 + 固定前缀对冲 |
| "输入 token 占 60%–75%，是成本大头" | **改写** | 该结论按 token 数算；按钱算大头是"未命中缓存的输入 + 输出"（§2.2） |
| "分步指令比复合指令省钱"（2100 vs 980） | **否决** | 仅在人工在聊天框里拆步成立；工具自己组上下文时拆 N 轮要付 N 遍固定成本，净亏（§7.4） |
| "按任务复杂度自动选模型档位" | **否决** | 判断复杂度本身要额外调用且不稳定，把确定性成本变成不确定性成本；改走显式 plan/edit 两档 |
| "output 超 200 tokens 后每增 50 tokens 采纳率降 7.3%" | **不引用** | 精度不可能有样本支撑；只保留"输出越长越易跑偏"的方向 |
| 9 天 117 元 / 1274 次调用 / 2800→920 | **仅作叙事** | 单一个案，不作为默认值依据 |

对应到默认值的唯一改动：`max_cost_per_day` **保持 1.00 元**（约为该复盘日均 1/13），不改松而是把五级降级阶梯做顺（§6 S5）。
