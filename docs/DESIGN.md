# tokenwatch 设计稿 v0.3

> 状态：设计阶段，未落地代码。本文只定义边界、接口与验收标准，不含实现。
>
> 已对齐的决策：
> 1. 本轮只出设计
> 2. Provider 以 **OpenAI 兼容协议**为主（`base_url` + `api_key` + `model` 可配）
> 3. 交互形态为 **aider 式 REPL**（`tw` 进会话，斜杠命令驱动）
> 4. "watch" 落到 **本地账本 + 预算护栏**（不是只控上下文预算）
> 5. **v1 只实现 DeepSeek 一家**，其他 provider 只留扩展点，不做（见 §15）
> 6. 计价**按时间运行**：DeepSeek 峰谷价 × 缓存命中/未命中，四档 × 双币种（见 §8.4）
> 7. 默认口径：`currency = CNY`（预留切 USD）、`max_cost_per_day = 1.00 元`、`map_tokens = 2000`（依据见 §8.6）
> 8. **高峰锁**：高峰时段默认拦住请求，输密码（默认 `1111`，可改）才放行；解锁有效到当前时段切换（见 §8.5）
>
> 配套文档：`DEEPSEEK.md`（对接细节、错误码、思考模式、待实测项）、`SKELETON.md`（目录树、M0 建哪几个文件、实施顺序与验收命令）。

---

## 1. 定位与非目标

**一句话**：以"每轮注入给模型的 token 都记在账上、上限到了就拦、还能挑便宜时段"为核心卖点的 Go 原生编码助手。

**做成**：
- `tw` 单文件二进制，无 CGo，`go install` 直接可用
- 仓库地图按预算裁剪，不是把代码库全塞进去
- 每轮请求前预判、请求后记账，超限按阶梯降级
- **时段感知**：知道现在是不是高峰、这一轮比一小时后贵多少
- SEARCH/REPLACE 精准编辑，不回写整个文件

**不做（v1 明确排除）**：
- 多 provider 网关（只落 DeepSeek，OpenAI 兼容层是接口，不铺量）
- 价目表生成管线（DeepSeek 两家模型，手写表足够，见 §8.4）
- 文件监听、语音输入、沙箱执行、多用户
- 自动提交 git（只提示，不代做）
- 实时汇率（不需要，见 §8.4.4）

---

## 2. 仓库与工程基线

| 项 | 决定 |
|---|---|
| module | `github.com/luckyme258/tokenwatch` |
| 二进制名 | `tw` |
| Go 版本 | 1.24+（用 `slices`/`maps`/`min`/`max` 内建） |
| CGo | 全局禁止，`CGO_ENABLED=0` 下必须能 `go build` 全平台 |
| 依赖白名单 | 见 §2.1，超出需在 PR 里写理由 |
| 构建发布 | `build.cmd`：`-ldflags "-s -w"`，不做 UPX |
| 目录 | `cmd/` + `internal/`，无 `pkg/` 公共 API（v1 不承诺库化） |

### 2.1 依赖白名单

| 依赖 | 用途 | 为什么必须 |
|---|---|---|
| `github.com/odvcencio/gotreesitter` | 符号提取 | 唯一纯 Go 且兼容 tree-sitter 解析表的运行时 |
| `github.com/peterh/liner` | REPL 行编辑 | 历史、补全、方向键；自写不值 |
| `golang.org/x/term` | 终端尺寸/密码输入 | 标准扩展库 |
| `//go:embed` 内嵌资源 | 语法查询 `.scm`、BPE 词表、价目表、节假日表 | 免运行时外部文件 |

**明确不用**：`gonum`（PPR 需要 personalization，它的 `PageRank` 签名给不了）、`go-sitter-forest`（CGo）、`cobra`（一个二进制一套命令，手写解析更省）、`lipgloss`（渲染自写 ANSI）。

### 2.2 逃生门：符号提取必须可替换

`gotreesitter` 是 2026 年才出现的单人项目，风险集中在"作者停更 / 某语言语法有坑"。因此：

- `internal/treesitter` 是**唯一**允许 import `gotreesitter` 的包
- 对外只暴露 `SymbolIndex` 接口；上层（repomap、edit）不得出现该库的任何类型
- 备选实现：官方 `go-tree-sitter`（CGo，仅作应急分支）、`tmc/lib/treesitter`（purego 运行时加载 `.so`）
- 切换成本上限：一个文件、一个 `go.mod` 依赖变更

> **S7 落地时的差异（2026-12）**：`gotreesitter` 最终没有引入。`build.cmd` 固定 `CGO_ENABLED=0`，而这条链上能用的纯 Go 运行时要么不成熟、要么实际带 CGo（`go-sitter-forest` 已实测排除）。
> 于是 `internal/treesitter` 做**最小实现**：Go 用标准库 `go/ast`（精确，符号表与引用都在编译期结构上取），TS/JS/Python 用声明行正则 + 缩进/花括号配平（够画地图，不求完整语法）。
> 对外仍是 `Tag`/`File`/`Index` 三个类型，`repomap` 与未来的 `edit` 不感知引擎——**换引擎只改这一个包**，与本节承诺的"可替换"一致，且依赖表少一项。

---

## 3. 包结构与职责

```
cmd/tw/main.go            参数解析、模式分发（REPL / one-shot 预留）

internal/cli/             REPL 循环、斜杠命令、ANSI 渲染、确认交互
internal/session/         会话状态：chat files、历史、当前模型、本轮预算
internal/llm/             Message/Request/Response/Usage 等纯数据类型（无依赖）
internal/provider/        Provider 接口
  └── openai/             唯一的实现：DeepSeek 走 OpenAI 兼容端点
internal/tokens/          BPE 编码器 + //go:embed 词表 + 计数接口
internal/repomap/         符号图、personalized PageRank、预算裁剪、渲染
internal/treesitter/      gotreesitter 适配层（唯一隔离点）
internal/edit/            SEARCH/REPLACE 解析与应用、diff 生成、原子写
internal/ledger/          jsonl 追加、按日/按会话汇总
internal/budget/          护栏判定、降级阶梯、预估与校正
internal/pricing/         牌价表 + 峰谷判定 + 节假日表 + 费用计算
internal/config/          TOML 读取（~/.tokenwatch/config.toml）
```

**依赖方向（单向，禁止反向）**：
`cli → session → {provider, repomap, edit, budget} → {tokens, ledger, pricing, treesitter} → llm`

`llm` 是叶子包，只放类型，不 import 任何 internal 包。

---

## 4. 核心接口签名（草案）

```go
// ---- provider ----
type Provider interface {
    Name() string
    Chat(ctx context.Context, req llm.Request) (llm.Response, error)
    Stream(ctx context.Context, req llm.Request, onDelta func(llm.Delta)) (llm.Response, error)
}

// llm 包内
type Request struct {
    Model       string
    Messages    []Message
    MaxTokens   int
    Temperature float64
    Stop        []string
    Stream      bool
}
type Response struct {
    Content      string
    Usage        Usage
    UsageSource  UsageSource // reported / estimated / mixed
    FinishReason string
    RawModel     string // provider 回填的真实模型名
}
type Usage struct {
    Prompt     int            // = CacheHit + CacheMiss
    CacheHit   int            // 命中前缀缓存的输入 token
    CacheMiss  int            // 未命中的输入 token
    Completion int            // 输出 token（含思维链）
    Reasoning  int            // reasoning token，计入输出计费
    Reported   bool
    Raw        map[string]any // 原始 usage 节点，留作排错
}
```

```go
// ---- tokens ----
type Encoder interface {
    Name() string // "o200k_base"
    Count(string) int
    CountMessages([]llm.Message) int
}
```

```go
// ---- 符号提取（隔离点）----
type SymbolIndex interface {
    Extract(ctx context.Context, files []string, changed map[string]FileState) (map[string][]Tag, error)
    Languages() []string
}
type Tag struct {
    File      string
    Kind      string // func / type / method / field / const ...
    Name      string
    Parent    string // 限定名，如 "Client.Do"；顶层为空
    StartLine int
    EndLine   int
}
```

```go
// ---- 仓库地图 ----
type MapRequest struct {
    Root         string
    ChatFiles    []string // personalization 50x
    Mentioned    []string
    BudgetTokens int
    Encoder      Encoder
}
type MapResult struct {
    Text     string
    Tokens   int
    Nodes    int
    CacheHit bool
}
type Mapper interface{ Build(ctx context.Context, req MapRequest) (MapResult, error) }
```

```go
// ---- 编辑 ----
type ParsedBlock struct {
    Path, Search, Replace string
    Index                 int
}
type EditResult struct {
    Path    string
    Diff    string
    Applied int
    Skipped []string
}
type Editor interface {
    Parse(text string) ([]ParsedBlock, error)
    Apply(root string, blocks []ParsedBlock) ([]EditResult, error) // 全有或全无
}
```

```go
// ---- 计价（按时段）----
type Rate struct{ In, Out, CacheRead float64 } // per 1M

type Tier struct{ Peak, OffPeak Rate }         // 峰 / 谷

type Price struct {
    Model     string // deepseek-flash / deepseek-v4-pro
    CNY, USD  Tier
    MaxInput  int
    MaxOutput int
    UpdatedAt string // 抄自官方文档的日期
}

type Pricing interface {
    Price(model string) (Price, bool)
    // At 返回该时刻的时段判定
    At(t time.Time) Window
    // Cost 按 usage + 时刻算钱
    Cost(model string, u llm.Usage, at time.Time) (Money, Peak bool, Assumed bool)
}

type Window struct {
    Peak        bool
    Label       string // "高峰" / "空闲"
    NextSwitch  time.Time
    NextIsPeak  bool
}

type Money struct {
    Amount   float64
    Currency string // CNY / USD
}
```

```go
// ---- 账本与护栏 ----
type Record struct {
    TS         time.Time
    Repo       string
    Session    string
    Turn       int
    Phase      string // plan / edit / chat
    Model      string
    Prompt     int
    CacheHit   int
    CacheMiss  int
    Completion int
    Reasoning  int
    Source     UsageSource
    Peak       bool    // 计费时按哪个时段算的
    Currency   string
    Cost       float64
    Override   bool // 是否高峰解锁后强行发送
    Assumed    bool
    Note       string
}
type Ledger interface {
    Append(Record) error
    Sum(since time.Time, filter Filter) (Aggregate, error)
}
type Guard interface {
    Preflight(req llm.Request, est CostEstimate) (Decision, error)
    Commit(rec Record) error
}
type Decision struct {
    Allow   bool
    Locked  bool         // 高峰锁定：需密码解锁，优先级高于降级
    Degrade DegradeLevel // None / DropMap / ShrinkHistory / SingleModel
    Reason  string
}
```

> **S5 落地时的签名差异**（上面这段是最初草案，以代码为准）：`Guard` 从接口改成具体类型 `budget.Guard`（构造输入是 `Options{Config, Table, Holidays, Ledger, Now, TTY}`，`Now` 供测试注入时钟、`TTY` 供锁判断）；`Preflight(est budget.Estimate)` 不再收 `llm.Request`——闸门不该看懂请求体，只需要 token 量与"其中地图/历史各占多少"；`Decision.Degrade` 改名 `Level`（`LevelLocked=-1` 与 `LevelReject=4` 也在档位里，`Locked` 布尔保留给文案）；`Ledger.Sum(since, currency)` 用币种字符串而不是 `Filter` 结构体；`Record.Source` 用 `string`（`reported/estimated/mixed`）并配 `ledger.SourceOf(llm.UsageSource)` 做映射，避免账本包反向依赖 `llm`。详见 `SKELETON §13`。

---

## 5. 一轮对话的数据流（含检查点）

```
用户输入
  → [CP1] 解析意图：是否 /cmd、是否涉及文件
  → session 组装候选消息：system + history + chat files + repo map
  → [CP2] tokens.CountMessages 估算 prompt（本地 BPE）
       ├─ pricing.At(now)：高峰？
       │    └─ 高峰且 peak_lock → 锁定 → 密码解锁 / 等空闲 / 拒绝（见 §8.5）
       └─ Guard.Preflight：按当前时段估价 → 允许 / 降级 / 拒绝
  → provider.Chat（流式渲染）
  → 解析响应：文本 or SEARCH/REPLACE 块
  → 有块：edit.Parse → edit.Apply（全有或全无）→ 展示 diff → 等确认/--auto
  → [CP3] Ledger.Append（DeepSeek 返回 usage 则用，否则本地估计并标 estimated）
  → Architect 双模型：两笔记录，Phase 分别 plan/edit
```

**CP2 是护栏的关键**：只有请求前的预判能真正拦住钱。因为价格随时段变，CP2 必须**先取时段再估价**，顺序不能反。

### 5.1 消息排布与缓存前缀（比省 map 更重要的省钱杠杆）

DeepSeek 的硬盘缓存只匹配**前缀**，命中价与未命中价差极大（flash：0.02 元/M 命中 vs 1 元/M 未命中，**50 倍**）。而 repo map 每轮都变，一旦它排在前面，后面的全部变成未命中。

因此消息顺序固定为：

```
[1] system prompt            全年不变，强缓存
[2] 项目约定（AGENTS.md 等）   半稳定，仅改动时失效
[3] chat files 全文           用户 /add 才变
[4] repo map                  每轮重算 —— 缓存的分界线
[5] 对话历史
[6] 本轮用户问题
```

**硬约束**：动态内容（map、新问题）一律排在稳定内容之后，禁止把时间戳、随机数、当前时间写进 system prompt——这是把 50 倍差价打水漂的最常见低级错误。

### 5.2 半自主：建议与闸门（借鉴 OpenCode 的权限机制，不做它的自主循环）

**总原则**：工具可以**建议**，只有人能**批准**。任何"工具自己决定要不要多读一个文件、多跑一轮"的设计，都会把确定性成本变成不确定成本，直接违背 §7.4。

#### 5.2.1 四类建议，按依赖与成本排序

| 建议类型 | 触发 | 成本 | 是否默认开 | 依赖 |
|---|---|---|---|---|
| `/add` 模糊匹配 | 用户敲 `/add <关键字>` | 零（本地索引） | 开 | 无 |
| 减少类建议（先 DropMap / 裁历史 / 等空闲） | 预检发现会撞预算或正处高峰 | 负（省钱） | 开 | `budget`（S5） |
| `--dry-run` 只读预览 | 用户显式加参数 | 一次完整调用 | 关 | S6 |
| 扩充上下文建议 | 请求中出现**显式标识符** | 零请求、增输入 | 开 | 符号索引：S6 最小版 / S7 完整版 |

**顺序是有意的**：越靠前越便宜、依赖越浅。`/add` 模糊匹配解决的是"记不住路径"，比"AI 猜你要哪个文件再弹窗"成本低两个数量级、结果也更确定。

**依赖不写死**：预检建议真正需要的只是"符号 → 定义 / 引用位置"的索引，不是完整的 PageRank repo map。S6 做 `/add` 模糊匹配时顺手建一张轻量符号表，即可支撑最小可用版；S7 的完整 repo map 到位后再升级，不做硬阻塞。

#### 5.2.2 建议必须带价

任何"是否加入上下文"的建议，必须把代价写在提示里，否则等于在用户不知情时推高账单：

```
缺 internal/auth/session.go（被 ./repo/... 引用 3 处，约 2.1k token ≈ +¥0.0002 空闲 / ¥0.0004 高峰）加入？(y/n)
```

不带价的建议 = 把"请求前可见"这个卖点自己拆掉。

#### 5.2.3 扩充建议只对显式标识符触发

自然语言里没有符号，本地无法做语义匹配。触发条件收紧为：**请求文本中出现明确的符号名或文件名**（`Cost` / `isPeak` / `session` / `pricing.go`），才去 repo map 查定义与引用方。

**宁愿漏、不要滥**：漏是常态，命中率低是特性而不是缺陷。没有标识符的请求（"这个测试为什么挂了"）一条建议都不弹——否则会变成另一种心智负担，用户最终学会无脑按 y，建议就等于没有。

#### 5.2.4 `--dry-run` 不是免费预览

`--dry-run`：只读、只出修改方案、不写文件。它明确标注**"这是一次独立花费"**，并在预算行显示已花多少。

命名理由：`plan` 已被 Architect 模式占用（规划用 pro、执行用 flash），再叫 `--plan` 会让用户误以为"plan 只调一次"。

反直觉提醒：dry-run 后再执行 = 把一次任务拆成两轮，固定成本（system + 约定 + map + 历史）付两遍。所以它只是"改错比省钱更贵"时的选项，不是默认路径。

**dry-run 的花费必须是"预付"，不是"重复付"**：dry-run 输出结构化方案（目标文件 + 改动意图 + 涉及的符号），用户确认后，执行阶段直接基于该方案生成 SEARCH/REPLACE，**不再重新规划**。否则 dry-run 那笔钱就白花了，且正好撞上 §7.4。

#### 5.2.5 工具权限按"可逆性"分层，不按"是否花钱"

| 工具 | 权限 | 理由 |
|---|---|---|
| `grep` / `glob` | allow | 便宜、只读、不回写 |
| `read` | 阈值制：≤1k token 直接放行，超过才 ask | 小文件不值得打断 |
| `edit` | **ask**（默认） | 不花 token，但不可逆；回写失败的成本远高于一次确认 |
| `bash` / `/run` | deny（v1 不做） | 见 §2.1 |

**反面教材**："read=ask、edit=allow" 把贵和危险混为一谈：每个文件弹一次会烦死用户，而静默改文件恰好是"防手滑"的反面。

#### 5.2.6 不做的部分

OpenCode 的子 Agent 并行、自动任务拆解（Planner / Investigator / Worker 流水线）**不复刻**：每多一个子 Agent 就多一份 system + repo map 的固定成本，与 §7.4 和 §8.6 的量级结论直接冲突。

---

## 6. 仓库地图（repo map）设计

### 6.1 图构建

- 节点 = 文件（相对路径）
- 边 = `referencer → definer`，每 ident 一条；同 ident 多引用合并，累加次数
- 边权 `w = multiplier × √(refs)`

### 6.2 multiplier 表（配置化）

| 条件 | 系数 | 目的 |
|---|---|---|
| 引用的 ident 出现在 prompt 中 | 10 | 让"auth 逻辑在哪"这类提问命中 |
| 文件已在 chat 中（referencer） | 50 | 当前要改的文件优先 |
| ident 为 snake/camel/kebab 且长度 ≥ 8 | 10 | 长名更有语义 |
| ident 以 `_` 开头（私有） | 0.1 | 降噪 |
| 同名定义数 > 5 | 0.1 | 降噪 |

### 6.3 Personalized PageRank（自写，不用 gonum）

- 幂迭代，`damp = 0.85`，`tol = 1e-6`，`maxIter = 100`
- **personalization 向量**：chat 文件与 prompt 提及文件高权重，其余 `1/numNodes`；`dangling` 按同一向量重分配
- 数据结构：CSR 邻接（`offsets []int32` + `targets []int32` + `weights []float32`）
- 不用 `gonum`：`PageRank(g, damp, tol)` 没有 personalization/dangling 参数

### 6.4 预算裁剪

1. 按 rank 降序取 tag（同文件内按 tag 重要度）
2. 渲染缩进树，边累积 `Encoder.Count`
3. 到 95% 预算停止；剩余够"文件头 + 首个符号"则补上
4. `Nodes` < 3 时放宽到 100% 预算再试一次
5. 格式：`relpath:` + 两空格缩进符号行（含行号区间）

### 6.5 缓存

- `Tag` 缓存键：`path + mtime(ns) + size`
- 位置：`<repo>/.tokenwatch/cache/`，JSON，按 `root hash` 分目录
- `.gitignore` 追加 `.tokenwatch/`
- 地图结果不落盘（依赖 personalization，每轮重建）

---

## 7. SEARCH/REPLACE 应用规则

### 7.1 解析

- 块标记：`<<<<<<< SEARCH` / `=======` / `>>>>>>> REPLACE`
- 块前最近出现的文件路径作为归属；无法判定 → 整批拒绝并回问
- 代码围栏里的块也接受，去掉围栏

### 7.2 匹配阶梯（逐级放宽，命中即停）

1. 精确匹配（含行尾空白）
2. 忽略行尾空白
3. 去公共缩进后匹配，命中后按目标文件缩进重建替换文本
4. 全部失败 → 该块 `Skipped`

**绝不模糊到"找相似段落"**：一块命中 ≥2 处报歧义，要求补上下文，不猜。

### 7.3 顺序与原子性

- 同文件多块按出现顺序应用，后块基于前块结果
- 整批计算完再落盘：任一文件有 `Skipped` 就整体不写（除 `--partial`）
- `file.tmp` + `os.Rename` 原子替换
- 行尾：读入探测（CRLF/LF/BOM），写回恢复原风格

### 7.4 确认

- 默认展示 unified diff + 逐文件统计，等 `y/n/e`
- `--auto` / `/auto on` 跳过
- 每轮存"应用前快照"，支持 `/undo`

> **S8 落地时的差异（2026-12）**：确认提示做成 `y/N` 二选一，`e`（打开编辑器）没做——本项目的定位是"控制账单的终端"，把编辑体验交给外部编辑器不属于首版。
> 口径补充两条：① 非 TTY 且没开 `--auto` 时**只打印 diff、不落盘**（没人能按 y）；② dry-run 下永远只预览、一个字节都不写，哪怕开了 auto。
> `/undo` 只保留一层快照，"多级撤销"留给版本控制。匹配阶梯的第 3 级落实为"忽略行首缩进 + 按行映射重建缩进"，内容仍要求逐字相同，不引入相似度匹配。

---

## 8. 账本与预算护栏

### 8.1 账本

- 位置：`~/.tokenwatch/ledger.jsonl`（不放仓库内）
- 每条一行 JSON，字段即 §4 `Record`；`Repo` 存绝对路径
- 只追加不修改；查询靠流式扫描聚合
- `Source` 三态：`reported` / `estimated` / `mixed`
- 每条必带 `Peak` 与 `Assumed`，否则对不上账

### 8.2 护栏限额（`config.toml`）

| 键 | 默认 | 语义 |
|---|---|---|
| `currency` | `CNY` | 计价币种，取官方双币种牌价中的一列。**预留切换**：改这一行即可切 USD，账本按币种分开汇总，历史记录不重算 |
| `max_tokens_per_turn` | 16000 | 单轮 prompt+completion |
| `max_tokens_per_day` | 800000 | 单日累计 |
| `max_cost_per_day` | 1.00 | 单日费用上限（按 `currency` 计价） |
| `max_out_tokens` | 4000 | 单次 completion 上限 |
| `map_tokens` | 2000 | repo map 预算（依据见 §8.6） |
| `peak_lock` | true | **高峰时段默认锁定**，需密码解锁（见 §8.5） |
| `override_password` | `1111` | 解锁密码，`/lock password <新>` 可改 |

### 8.3 降级阶梯（顺序固定）

```
-1. LockedPeak   高峰锁定：请求根本不进入预算判定，先要密码（见 §8.5）
 0. None          正常发请求
 1. DropMap       repo map 预算 → 0，只留 chat files 全文
 2. ShrinkHistory 历史压到最近 3 轮 + 一句摘要
 3. SingleModel   architect 双模型退化为单次调用
 4. Reject        仍超限 → 不发请求，提示"今日额度已用 X%，tw cost 查看明细"
```

越级不允许（必须按序尝试），保证行为可预期。锁在预算之前：锁是人的决定，预算是钱的限制。

### 8.4 牌价表：只做 DeepSeek，按时间跑

#### 8.4.1 牌价（官方文档，单位：元 / 美元 每百万 tokens）

**人民币牌价（`currency = CNY` 时使用）**

| 模型 | 输入·缓存命中 空闲/高峰 | 输入·未命中 空闲/高峰 | 输出 空闲/高峰 |
|---|---|---|---|
| `deepseek-flash` | 0.02 / 0.04 | 1 / 2 | 4 / 8 |
| `deepseek-v4-pro` | 0.15 / 0.30 | 4.5 / 9.0 | 13.5 / 27.0 |

**美元牌价（`currency = USD` 时使用）**

| 模型 | 输入·缓存命中 空闲/高峰 | 输入·未命中 空闲/高峰 | 输出 空闲/高峰 |
|---|---|---|---|
| `deepseek-flash` | 0.003 / 0.006 | 0.15 / 0.3 | 0.6 / 1.2 |
| `deepseek-v4-pro` | 0.022 / 0.044 | 0.66 / 1.32 | 1.98 / 3.96 |

约束：上下文 1M、最大输出 384K（两模型同）。

#### 8.4.2 时段规则（这是"按时间运行"的全部实现）

- **高峰**：北京时间（UTC+8）**周一至周五 09:00–12:00、14:00–18:00**，且当天不是中国法定节假日
- **空闲**：其余全部时段，含周末、法定节假日全天
- **空闲价 = 高峰价的一半**（官方定义，不是我们打折）
- 周末即使调休上班也按空闲处理——官方只写"周一至周五"，我们按字面实现，不做调休推断
- 内嵌 `holidays_cn.json`（按年份），缺失当年数据时**一律按高峰保守估算**并提示；`~/.tokenwatch/holidays.json` 可覆盖
- 时段判定用**请求发起时刻**（不是完成时刻），跨境请求不拆分；账本记 `Peak` 与 `Assumed`，事后可核对

```go
// pricing.At 的核心就是一个纯函数，必须可单测
func isPeak(t time.Time, holidays map[date]bool) bool {
    bj := t.In(time.FixedZone("CST", 8*3600))
    wd := bj.Weekday()
    if wd == time.Saturday || wd == time.Sunday { return false }
    if holidays[dateOf(bj)] { return false }
    h := bj.Hour()
    return h >= 9 && h < 12 || h >= 14 && h < 18
}
```

#### 8.4.3 计费顺序

`Cost(model, usage, at)`：

1. `At(at)` 判定高峰/空闲 → 选 `Tier.Peak` 或 `Tier.OffPeak`
2. `CacheHit × CacheRead` 单价（命中部分）
3. `CacheMiss × In` 单价（未命中部分）；若 `usage` 没给缓存字段 → 整段按 `CacheMiss` 算（宁可高估）
4. `Completion × Out` 单价（含 `Reasoning`）
5. 返回 `Money` + `Peak` + `Assumed`

#### 8.4.4 币种：双币种牌价，零汇率

DeepSeek 官方同时公布 CNY 与 USD 两套牌价，所以：

- `config.currency` 选一列，账本只记该币种金额
- 日限额、`tw cost`、`tw price` 全部单币种，**不引入汇率**
- 用户实际按人民币扣费就选 `CNY`（默认）

这是"只做 DeepSeek"带来的直接收益：上一稿的静态汇率问题被消掉了。

#### 8.4.5 牌价维护

- 文件：`internal/pricing/deepseek.json`（`//go:embed`），手写，两家模型十几行
- 每行带 `updated_at`（抄自官方文档的日期）；`tw price` 显示该日期
- 超过 90 天时 `tw cost` 提示"牌价可能过时，核对官方文档"
- `[[override]]` 可覆盖单条价（官方调整后的应急手段）
- **不做 `pricinggen`**：为两家模型写生成器不划算；等真要铺多家 provider 时再上 §15 那条路

### 8.5 时段锁：高峰默认锁定，密码解锁

**定位说明（必须写在 README 顶部）**：这不是安全机制，是防手滑的钱包护栏。密码明文存在 `config.toml`，能改配置文件的人就能改密码。它要解决的问题只有一个：**别在半价时段前十分钟把钱按双倍价格花掉**。不做"加密""防篡改"之类的包装。

#### 8.5.1 规则表

| 情形 | 行为 |
|---|---|
| 空闲时段 | 不锁，正常发 |
| 高峰 + `peak_lock = true` | **默认锁定，请求不发** |
| 高峰 + 本会话已解锁 | 正常发，账本记 `Override = true` |
| 高峰 + `peak_lock = false` | 不锁，只在预算行尾提示差价 |
| 非 TTY（脚本/管道/CI） | 一律视为锁定，不给交互入口 |

#### 8.5.2 锁定时的文案（一行，不刷屏）

```
⏸ 高峰时段（输出 8 元/M）｜空闲还有 37 分钟｜本轮估 0.42 元 → 0.21 元
   输密码解锁（3 次机会） · /price 查时段 · 等空闲自动恢复
```

#### 8.5.3 解锁作用域：**有效到当前时段切换**

- 09:30 输密码解锁 → 一直用到 12:00（转空闲，锁自然解除，无需再放开）
- 14:00 再进高峰 → **重新上锁**，要再输一次
- 18:00 之后 → 空闲，不锁

理由：一次解锁覆盖一整个工作段，不折腾；但不会变成"今天解过一次就全天放行"。

#### 8.5.4 密码

- 默认 `1111`，存 `config.toml` 的 `override_password`
- 改密码：`/lock password <新密码>`，写回配置文件并即时生效
- 校验用 `crypto/subtle.ConstantTimeCompare`，避免长度/前缀侧信道（顺手做，成本为零）
- **输错 3 次** → 本会话拒绝解锁，只能等空闲、`--wait-offpeak` 或 Ctrl-C；错误次数写入账本 `Note`
- 密码为空或未配置时：视为 `1111`，并在启动时提示一次"默认密码未改"

#### 8.5.5 非交互与自动化

- 非 TTY 一律锁定，**不给交互解锁**（否则脚本一个回车就绕过了）
- 唯一显式绕过：`--peak-override=<密码>`，值匹配才放行，并写 `Override = true`
- 不提供"环境变量默认放行"后门——定时任务、CI 不该悄悄按高峰价烧钱

#### 8.5.6 记账与复盘

`Record.Override = true` 标记"这轮是解锁后硬上的"。`tw cost` 里单列一行：

```
高峰强行 ¥0.83（占当日 62%）
```

把"手滑成本"直接摆出来，比任何倒计时提示都管用。

#### 8.5.7 设计取舍

- **锁在降级阶梯之前判**：先判锁（人的决定），再判预算（钱的限制），最后才 Reject
- **锁不看单轮金额**：再便宜的高峰请求也要过密码。一旦"金额小就放过"，锁就形同虚设
- 等待能力保留：`--wait-offpeak` 或 `/cost --wait` 等到 `NextSwitch` 再发，倒计时可 Ctrl-C 取消；Architect 规划调用与大仓库首次建图默认倾向等空闲

### 8.6 成本量级：钱花在哪，2000 比 1000 省不省

按 `deepseek-flash` + 空闲价 + CNY 算（输入未命中 1 元/M、命中 0.02 元/M、输出 4 元/M）：

**一轮典型请求**（system 500 + 文件 8000 + 历史 4000 + map 2000 + 问题 300 ≈ 14.8k 输入，输出 600）

| 场景 | 输入 | 输出 | 合计 |
|---|---|---|---|
| 全部未命中 | 0.0148 元 | 0.0024 元 | **0.0172 元** |
| 前 12k 命中缓存、2.8k 未命中 | 0.0030 元 | 0.0024 元 | **0.0054 元** |

**因此三条量级结论**：

1. **缓存命中比什么都值钱**：同一轮请求，命中与否差 3 倍以上（单价差 50 倍）。所以省钱的优先级是"稳定前缀 > 砍 map > 砍历史"。
2. **map 从 1000 加到 2000，只多 0.001 元/轮**（1000 token × 1 元/M）。跑 1000 轮才多 1 元。
3. **一轮白跑的代价是 0.017 元**，约等于 map 增量的 **14 倍**。只要加大地图能让"改错文件 / 反复追问"少发生 1 次，就已经回本。

**结论**：`map_tokens = 2000` 是划算的，不是奢侈。真正该抠的是每轮的一次命中/未命中，不是地图那 1000 token。

**`max_cost_per_day = 1.00` 元能跑多少**：按上表，全命中约 180 轮，全未命中约 58 轮。日常够用；一天连着做大重构可能会撞线，撞线后按 §8.3 降级，不会静默超支。

---

## 9. REPL 命令表

| 命令 | 语义 |
|---|---|
| `/add <path>` | 加入 chat files（支持 glob） |
| `/drop <path>` | 移出 |
| `/ls` | 列出 chat files 与各自 token 数 |
| `/map [--budget N]` | 打印当前 repo map 与实际 token |
| `/tokens` | 本轮待发消息的 token 明细（system/history/map/files），近似项标 `≈` |
| `/price` | 当前时段、生效牌价、下次切换时间、锁定状态 |
| `/cost [today\|--all]` | 账本汇总（含峰值/空闲分布、高峰强行花费） |
| `/lock on\|off` | 开关高峰锁（off 后高峰不再挡，只提示差价） |
| `/lock password <新>` | 改解锁密码，写回 config 并即时生效 |
| `/unlock` | 高峰手动解锁（输密码，有效到当前时段切换；失败 3 次本会话放弃） |
| `/diff` | 显示上一轮待应用的 diff |
| `/undo` | 回退上一轮已应用的编辑 |
| `/model flash\|pro` | 在 `deepseek-flash` / `deepseek-v4-pro` 间切 |
| `/run [cmd]` | 执行命令并回填输出（超时 + 截断） |
| `/auto on\|off` | 免确认写盘 |
| `/architect on\|off` | 双模型模式 |
| `/clear` `/exit` | 会话重置 / 退出 |

未知输入 = 普通对话；`/` 开头未匹配 = 报错并提示相近命令。

> **S6 落地范围**：上表里 `/add /drop /ls /tokens /price /cost /unlock /model /clear /exit` 已实现；`/map /diff /undo /run /auto /architect` 依赖 S7/S8 的能力，`/lock on|off` 与 `/lock password` 需要写回 `config.toml`（要保留注释，单独做），一并排到 S6b。裸 `tw` 在交互终端进 REPL、非 TTY 打帮助——脚本里误起一个交互循环比看不到帮助糟糕得多。
>
> **S7/S8 之后（2026-12）**：`/map`（S7）、`/diff` `/undo` `/auto`（S8）、`/run`（S6b，白名单命令 + 编译/类型探针）已实现；仍欠 `/architect` 与 `/lock on|off` `/lock password`。`/diff` 只看"最近一次"，`/undo` 只回退"最近一次应用"（一层快照）。

---

## 10. Golden fixture 清单

### 10.1 `testdata/repo_small/`
- 3 语言混合（Go / TS / Python），约 20 文件、40+ 符号
- 覆盖：跨语言同名符号、`_` 私有函数、重载 >5 处的 `String()`、被 8 文件引用的 core 包
- 期望产物 `map_expected.txt`（固定 tokenizer、budget=1000 的确定性输出）
- 断言：逐字节一致 + `Tokens <= budget + 容差`

### 10.2 `testdata/edit/`
- `multi_block_same_file`：同文件 3 块，块 2 依赖块 1 结果
- `fuzzy_indent`：SEARCH 4 空格缩进，目标 2 空格
- `crlf_bom`：CRLF + BOM，写回必须保持
- `ambiguous`：片段出现 2 处 → 报歧义、零写入
- `trailing_ws`：SEARCH 行尾带空格
- `missing_separator`：缺 `=======` → 解析报错、零写入

### 10.3 `testdata/tokens/`
- 已知字符串 × token 数（含中文、emoji、代码缩进）
- `CountMessages` 头部开销常量单独断言

### 10.4 `testdata/pricing/`（这组是本轮新增的重点）

用固定 `holidays_cn.json` + 固定时刻表驱动，全部纯函数测试：

| 用例 | 断言 |
|---|---|
| `2026-12-01 09:30 +08:00`（周二） | `Peak = true` |
| `2026-12-01 12:00 +08:00` | `Peak = false`（12:00 起属空闲） |
| `2026-12-01 14:00 +08:00` | `Peak = true` |
| `2026-12-01 18:00 +08:00` | `Peak = false` |
| `2026-12-05 10:00 +08:00`（周六） | `Peak = false` |
| `2026-10-01 10:00 +08:00`（国庆） | `Peak = false` |
| `2026-12-01 01:30 UTC` | 等价于 `09:30 +08:00`，`Peak = true` |
| 同一 usage 跑峰/谷 | 谷价恰为峰价一半（误差 < 1e-9） |
| `CacheHit = 0` | 整段按 miss 计，`Assumed = false`（数据齐全） |
| usage 缺缓存字段 | 整段按 miss，`Assumed = true` |
| `NextSwitch` 计算 | 09:30 时下一次切换 = 当日 12:00 |

### 10.5 `testdata/budget/`
- 超限估算 → 降级顺序必须为 `DropMap → ShrinkHistory → SingleModel → Reject`
- 被 `Reject` 时用假 provider 计数，断言**零 HTTP 请求**
- 高峰时段估价用 Peak 档、空闲用 OffPeak 档，同一输入两档金额差一倍

### 10.6 `testdata/lock/`（高峰锁）

全部用假 provider + 注入时钟，断言"有没有发出请求"：

| 用例 | 断言 |
|---|---|
| 高峰 + 未解锁 | 零 HTTP 请求；输出含"空闲还有 N 分钟" |
| 高峰 + 密码 `1111` | 放行 1 次，账本 `Override = true` |
| 密码错误 3 次 | 第 3 次后本会话拒绝；仍零请求 |
| 09:30 解锁后走到 12:00 | 跨过边界后锁定状态自动解除（不再要求密码） |
| 09:30 解锁后到 14:00 | 重新进入高峰 → 重新上锁 |
| 非 TTY 调用 | 直接锁定，无交互入口 |
| `--peak-override` 正确/错误 | 正确放行且记 `Override`；错误视为锁定 |
| `peak_lock = false` | 高峰不锁，但预算行尾仍显示差价提示 |

---

## 11. 里程碑与验收

| 里程碑 | 内容 | 验收 |
|---|---|---|
| M0 | go mod + 包骨架 + 接口空实现 + `tw --version` | `CGO_ENABLED=0 go build ./...` 通过；`go vet` 干净 |
| M1 | repomap（符号提取 + PPR + 预算裁剪） | `repo_small` golden 通过；20 文件建图 < 200ms |
| M2 | `pricing` 纯函数 + `provider/openai` 打通 DeepSeek | `testdata/pricing/*` 全绿；与 DeepSeek 完成一轮真实问答 |
| M3 | REPL 单轮对话 + `/tokens` `/price` | 明细正确；`/price` 与会话外核对一致 |
| M4 | SEARCH/REPLACE 应用 + diff 确认 + undo | `testdata/edit/*` 全绿；畸形/歧义零写入 |
| M5 | 账本 + 护栏 + 降级阶梯 + 高峰锁（含密码解锁） | `testdata/budget/*` 与 `testdata/lock/*` 全绿；`tw cost today` 与真实 usage 一致 |
| M6 | architect 双模型 | plan/edit 两笔独立记录，各自带 `Peak` |

**M2 提前到 M2 位置（原本的 provider 验收）**，因为它现在只连一家，成本最低；`pricing` 是纯函数，可以和 provider 并行做完。

---

## 12. 已知风险与对策

| 风险 | 影响 | 对策 |
|---|---|---|
| `gotreesitter` 停更/语法缺陷 | 符号提取失效 | §2.2 接口隔离 + 备选实现 |
| 节假日表不准/未覆盖当年 | 时段判错，账算偏 | 内嵌按年表；缺失时按高峰保守算并提示；可外部覆盖 |
| 请求跨越峰谷边界 | 计费口径争议 | 取请求发起时刻，记 `Peak` + `Assumed`；不拆分 |
| DeepSeek 不返回 usage 的异常响应 | 账本失真 | `estimated` 标记 + 本地 BPE；`tw cost` 分两列 |
| tokenizer 与 DeepSeek 不一致 | 预算口径偏差 | `o200k_base` 近似 + `EstimateFactor`；`Preflight` 加 1.08 安全系数 |
| 牌价调整未跟进 | 金额偏 | `updated_at` + 90 天提示 + `[[override]]` |
| 大仓库建图慢 | 首轮卡顿 | tag 缓存；`.tokenwatch/cache`；`--subtree-only` |
| Windows 读命令输出慢 | `/run` 卡死 | 输出上限 + 超时 + 流式截断 |
| 块归属判错 | 写错文件 | 归属不明整批拒绝；默认必确认；原子写 + undo |
| 密码是明文、改 config 即可绕过 | 误以为它是安全机制 | README 明确"防手滑，不是安全"；不提供环境变量放行后门；账本把 `Override` 花费单列出来复盘 |
| 脚本/CI 绕过锁 | 自动任务按高峰价烧钱 | 非 TTY 一律锁定；只留 `--peak-override=<密码>` 一个显式口子并记账 |
| 默认密码 `1111` 一直不改 | 锁形同虚设 | 启动时若仍为默认值，提示一次"建议 `/lock password` 改掉" |

---

## 13. 待确认的默认值（写代码前需你拍板）

1. `/run` 是否首版就做（Windows 读命令输出慢是已知坑，可推到 M5 之后）？

> 已定：`currency = CNY`（预留切 USD）、`max_cost_per_day = 1.00 元`、`map_tokens = 2000`（依据 §8.6）、`peak_lock = true` + `override_password = 1111`（依据 §8.5）。

---

## 14. DeepSeek 接入细节

| 项 | 值 |
|---|---|
| Base URL（OpenAI 格式） | `https://api.deepseek.com` |
| Base URL（Anthropic 格式） | `https://api.deepseek.com/anthropic`（v1 不用） |
| 模型名 | `deepseek-flash`（旧名 `deepseek-v4-flash` 仍可用但已下线，按 Flash 价计费）、`deepseek-v4-pro` |
| 上下文 / 输出 | 1M / 最大 384K |
| 缓存命中字段 | `usage.prompt_cache_hit_tokens`、`usage.prompt_cache_miss_tokens`；`prompt_tokens` = 两者之和 |
| 缓存机制 | 硬盘前缀缓存，默认开启；命中要求完整匹配前缀单元，不保证 100% |
| 思考模式 | 两模型都支持思考/非思考模式切换，思考 token 计入输出计费 |
| 并发限制 | flash 2500 / pro 500 |

`UsageAdapter`（DeepSeek 版）：读 `prompt_cache_hit_tokens` / `prompt_cache_miss_tokens`，缺失则整段按 miss。

---

## 15. 附录：其他 provider 扩展预留（v1 不实现）

只记录结论，避免以后重新调研。这些**当前不写代码**。

**关键点**：谷歌和 OpenAI 都不需要单独接 SDK。Gemini 官方提供 OpenAI 兼容端点 `https://generativelanguage.googleapis.com/v1beta/openai/`，改 `base_url` + `api_key` + `model` 即可复用同一套 Chat Completions 代码。

| 服务 | base_url | 协议 | 备注 |
|---|---|---|---|
| OpenAI | `https://api.openai.com/v1` | openai | 编码器 o200k_base |
| Google Gemini | `https://generativelanguage.googleapis.com/v1beta/openai/` | openai（官方兼容端点） | 不必接 google SDK |
| 智谱 GLM | `https://open.bigmodel.cn/api/paas/v4/` | openai | 另有 Anthropic 兼容端点 |
| 阿里百炼 Qwen | `https://dashscope.aliyuncs.com/compatible-mode/v1` | openai | 新版工作空间域名可配 |
| 火山方舟 Doubao | `https://ark.cn-beijing.volces.com/api/v3` | openai | `model` 用 Model ID |
| 硅基流动 | `https://api.siliconflow.cn/v1` | openai | 聚合层 |
| MiniMax / Moonshot | 待核 | openai | 未实测，不写死 |

**真要铺多家时再上价目表管线**：拉 LiteLLM 的 `model_prices_and_context_window.json`（7000+ 条目，含 cache 读写价、`*_above_200k_tokens` 分档、`aliases`）与 models.dev 的 `api.json` 交叉校验，写个 stdlib 生成器产出内嵌表。那时才需要 `pricinggen`，现在不需要。

**usage 字段各家不同**（铺量时必须做适配层）：

| provider | 缓存命中字段 |
|---|---|
| DeepSeek | `prompt_cache_hit_tokens` / `prompt_cache_miss_tokens` |
| 百炼 | `prompt_tokens_details.cached_tokens` |
| 火山方舟 | `input_tokens_details.cached_tokens` |
| Anthropic 系 | `cache_read_input_tokens` |
