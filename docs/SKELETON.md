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
| S5 | `ledger` + `budget/{guard,lock}.go` + `tw cost` | `go test ./internal/budget ./internal/ledger` | 全绿；**1 元/天撞上限时按 `DropMap → ShrinkHistory → SingleModel → Reject` 逐级降级，Reject 是最后一档而非默认响应**；`tw cost` 能打印当日账单 |
| S6 | `cli` REPL + `tw chat` + dry-run 假 provider | `go test ./internal/cli` + `tw chat --dry-run` | 锁/拒发时**零请求**（测试断言 provider 调用数）；解锁后账本 `Override=true`；dry-run 全链跑通且账本写 `*.dryrun.jsonl` |
| S7 | `treesitter` + `repomap` + `/map` | `go test ./internal/repomap ./internal/treesitter ./internal/cli` | `repo_small` golden 逐字通过；地图进 system 尾部；`DropMap` 档 payload 里真的没有地图 |
| S8 | `edit` + `/diff` `/undo` `/auto` | `go test ./internal/edit ./internal/cli` | `testdata/edit/*` 全绿；歧义/未命中一个字节都不写；CRLF/BOM 原样保住；`--auto` 落盘后 `/undo` 能恢复 |
| S9 | provider 方言 + Google 通道 + 平价牌价 | `go test ./internal/pricing ./internal/config ./internal/budget`；`go test -tags live -run TestGemini ./internal/provider/openai` | google 方言不发 `thinking`；`out = total − prompt`（思考 token 不漏）；平价表 `TimeVarying=false` 且高峰锁不误锁；DeepSeek 行为不变（详见 `docs/GOOGLE.md`） |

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

---

## 10. 牌价库（SQL，非运行期）

`docs/pricing/schema.sql` + `docs/pricing/volcengine-ark.sql`，sqlite3 3.8+ 可直接 `.read` 执行；两文件都幂等，重复灌入后 `model_pricing` 仍是 28 行 / 15 个模型。

**定位**：v1 运行期牌价仍是 `internal/pricing/deepseek.json`（go:embed，零依赖）。SQL 库只服务三件事——多 provider 比价、抓取快照与价格变动追踪、生成 JSON 的中间真相来源。将来真要进运行期，走**构建期导出 JSON**，不在二进制里带 SQLite 驱动（会破零依赖与体积承诺，`modernc.org/sqlite` 一进来就是几 MB）。

三条编码约定：

1. **价格列全是 INTEGER，单位「微元 / 百万 token」**（1 元/M = 1_000_000），与 `internal/pricing` 的 int64 微元口径一致。不用 REAL：`0.017` 这类价格在浮点里不可精确表示，比大小、求和都会抖。
2. **长度分段用闭区间 `[min_k, max_k]`**，`max_k = -1` 表示无上限，不分段写 `(0, -1)`。K token 是整数，原表的 `(32, 128]` 等价于 `33–128`；整数边界更干净，也让唯一键不出现 NULL。
3. **唯一键涉及的列全部 NOT NULL + 哨兵默认值**。SQLite 的 UNIQUE 把 NULL 当作互不相同，`time_band` / `model_variant` / `effective_from` 一旦可空，"同一档位插两遍"会被放行——实测原始草案下插两行，`count = 2`。

与外部草案的三处实质性修正：

| 草案写法 | 修正为 | 理由 |
|---|---|---|
| `input_price_per_m REAL` | `input_micro_per_m INTEGER` | 钱不能用浮点；本仓已有 int64 微元口径，SQL 里再起一套 REAL 等于埋一个对账误差源 |
| UNIQUE 含可空列 | 全部 NOT NULL + `''` / `'all'` / `-1` / `'9999-12-31'` | 见上，NULL 语义会让唯一约束静默失效 |
| `price_change.model_pricing_id`（注释称"新增时为 NULL"） | 拆成 `old_pricing_id` / `new_pricing_id` | 单字段无法自洽：新增时新行有 id、删除时旧行有 id，一个字段必然语义冲突 |

**已知缺口（不要当成已核事实）**：

- **音频价未建模**。原页有「输入(音频)」「缓存命中(音频)」两列（`2.1-lite` 12.00/2.40、`2.0-lite` 9.0/1.8 等），tokenwatch 不做音频输入，直接省略；若将来要收，加两个可空列即可，不动唯一键。
- **方舟的峰谷以「请求完成时间」为准**（原页原文），与 `DESIGN §8.4` 我们采用的「请求发起时刻」不同。若将来真的切到方舟，计价口径要单独对齐，不能直接复用 `pricing.Cost`。
- `deepseek-v4-1-flash` 的「经济版」、`glm-5.x`、`kimi-k3.1-pro`、`doubao-seed-translation` 本轮未能在抓取到的页面片段中确认，数值按录入稿填入并在 `note` 标记；`doubao-seed-character` 两段缓存命中价均为 0.16（反常）、低优 `v4-1-flash 标准版` 的 1.00/4.00 与"低优=常规 50%"自述矛盾，同样标 `note` 待核。
- **低优推理的 `doubao` 系列未录**：原表有价（如 `2.1-turbo` 1.50/0.60/7.50、`2.0-lite` 0.30/0.12/1.80），但表格数字与常规列交错，需人工逐行对齐后补。

已核对（原页 2026-12-01 抓取）：`doubao-seed-evolving` 6.00/1.20/30.00、`2.1-pro` 6.00/1.20/30.00、`2.1-lite` 0.80/0.16/2.70、`2.1-turbo` 3.00/0.60/15.00（上限 256k）、`2.0-pro` 三段 3.2/4.8/9.6、`2.0-lite` 三段 0.6/0.9/1.8、`2.0-mini` 三段 0.2/0.4/0.8（标准表片段未完整取到，由低延迟表 0.4/0.8 的 2 倍关系反推）与 `character` 首段 0.80/0.16/2.00 一致；峰谷时段表述（周一至周五 09:00–12:00、14:00–18:00）与 `pricing` 一致。

---

## 11. 牌价自动核对（`tools/priceupdate`）

抓 DeepSeek 官方两个价格页（人民币页 + 美元页），与 `internal/pricing/deepseek.json` 逐项比对，只在**真有差异**时写回。

```powershell
go run ./tools/priceupdate        # 只核对；有差异退出码 1，可直接挂定时任务/CI
go run ./tools/priceupdate -write # 有差异才落盘，同时刷新 verified_at
go run ./tools/priceupdate -dump  # 打印抓到的 12 个数，排查解析问题
```

四条设计约束：

1. **只改价格，不改元信息**。`aliases` / `context` / `max_output` / `note` 一律沿用文件里的人工值，避免脚本把"官方页没有的字段"抹掉。
2. **写盘前过 `pricing.Parse`**。用的是运行期同一套校验（峰谷减半、命中价不得高于未命中价），校验不过直接拒绝落盘——宁可报错，也不能让一张会算错账的表进二进制。
3. **三道守卫，任一不过就 exit 2**：官方页必须正好 6 个时段行（3 项价格 × 峰谷）；`flash` 的未命中价必须低于 `pro`（防列序抓反，抓反了会静默把两家的价格对调）；CNY/USD 比值必须落在 5–9（防某一页换了口径，比如美元页被换成别的币种）。实测把美元页当人民币页喂进去，会被最后一条当场拦下。
4. **解析失败就退出，不做"尽力猜"**。官方页改版时报 `预期 6 个时段行，实际 N 个`，交给人改解析，而不是写一张似是而非的表。

两个已知的细节：

- 无差异时**不写盘**，否则每次跑都产生一条只改 `verified_at` 的无意义提交。代价是 `verified_at` 只在真调价那天前进，与 `pricing.StaleAfter`（90 天）配合时，语义是"上次确认价格变动的时间"而不是"上次跑脚本的时间"。
- 写回会做一次数字规范化（`0.30` → `0.3`），语义相同；因此真出现调价时，diff 里除了价格行还会有这一处一个字符的整形。
- 页面快照可存 `testdata/pricing/`，用 `-url-cny file:///...` 离线跑，CI 里不必联网。

---

## 12. API Key 管理（`tw key`）

```powershell
"sk-..." | tw key set   # 写 ~/.tokenwatch/key（0600），不写进 config.toml
tw key                  # 掩码 + 来源（环境变量 / 文件）
tw key import           # 把 DEEPSEEK_API_KEY 转存进文件
tw key unset            # 删除文件（环境变量仍在时会提醒）
tw key path             # 打印路径（TW_KEY 可覆盖，测试用）
```

---

## 12b. 余额对账（`tw balance`）

账本的准确性需要外部数据源校验，否则"算得对不对"永远只是自说自话。

```powershell
tw balance            # 没有基线时记一条，有基线时对账
tw balance --rebase   # 充值/赠金到账后重置基线
```

对账是三方相减：`实际减少 = 基线余额 − 当前余额`，`差额 = 实际减少 − 账本花费`，
相对容差 5%（`internal/reconcile`）。

四种结论各有归因，不混着说：

| 结论 | 含义 | 常见原因 |
|---|---|---|
| 一致 | 差额在容差内 | 口径对上 |
| 账本偏高 | 记的比实际多 | 缓存按未命中保守估算、牌价旧了 |
| 账本偏低 | 记的比实际少 | 漏记思考 token、上游涨价、同一把 Key 被别的客户端用了 |
| 余额增加 | 余额涨了 | 充过值或发了赠金，基线失效 |

能力前提：只有实现 `provider.Balancer` 的 provider 能查。DeepSeek 有
`GET /user/balance`，Google **没有任何余额或额度接口**（`/v1beta/quota`、`/usage`
等均 404，响应头也无 rate-limit 字段），所以 Google 通道只能靠本地记账，无法被外部校验。

三条约定：

1. **解析顺序**：环境变量 `provider.deepseek.env_key` 优先，`~/.tokenwatch/key` 兜底。两者都没有时任何请求都不该被发出，`tw price` 会直接显示「凭据 未配置」。
2. **校验在写入前**：去掉首尾空白与包裹引号，拒绝 <20 字符、含空格、含非 ASCII 的输入——这三类正好对应"复制时多带了一个换行""shell 里多打了一对引号""粘进了中文说明"三种真实手滑。
3. **不做在线验证**。`tw key show` 不验证 key 是否有效，因为验证本身要发一次计费请求；有效性由 S4 冒烟或第一次真实调用暴露。

真实冒烟（S4 验收）不挂在 `go test ./...` 上，要显式开标签，避免日常测试顺手扣费：

```powershell
go test -tags smoke ./internal/provider/openai -run TestSmoke -v
```

它验证 `DEEPSEEK.md §9` 里三件必须实测才知道的事：流式是否带真实 usage、`stream_options.include_usage` 是否被接受、本地 o200k 计数与服务端 `prompt_tokens` 的偏差。

---

## 13. 账本与预算闸门（`ledger` + `budget`）

```powershell
tw cost        # 今天（北京时间自然日）
tw cost --all  # 全部历史
```

输出口径：花费/上限/百分比、轮次（其中几轮是估的）、token 输入输出、高峰与"解锁硬上"各花了多少、按当前价还能跑几轮、账本路径。**只读**：不刷牌价、不发请求、不改账本。

### 13.1 账本（`internal/ledger`）

1. `~/.tokenwatch/ledger.jsonl`（`TW_LEDGER` 可覆盖，测试用），一轮一行，`O_APPEND` 单次写入——多开 `tw` 也不会互相截断。
2. **只追加**。不改、不压缩、不"修正历史"：账对不上时要能看见原始记录。
3. 汇总按**币种**过滤 + 按 `since` 过滤；缺 `currency` 的记录拒绝写入（否则日额度会跨币种混算），缺 `ts` 同理。
4. 坏行**不报错、只计数**（`Aggregate.Bad`）。报错会让人打不开账本，静默吞掉会让人以为数据完整——所以计数，并由 `tw cost` 显式提示"有 N 行读不懂"。
5. `Record` 沿用 `DESIGN §4` 字段；`SourceOf(llm.UsageSource)` 负责把传输层的三态映射成账本的 `reported/estimated/mixed`，不让上层拼字符串。

### 13.2 闸门（`internal/budget`）

`Guard.Preflight(Estimate)` 的顺序是硬约定：**锁 → 预算逐档 → 拒发**。

- **`Preflight` 只读**：不写账本、不碰 provider。`Guard` 没有 provider 字段，结构上就发不出请求；拒发时账本条数不变（有测试守着）。
- **保守估算**：预检时还不知道缓存命中率，输入一律按"全未命中"计价。宁可高估提前降级，也不让账单在请求发出后才超限。
- **降级累积**：L2 含 L1、L3 含 L1+L2。跳档等于跳过两级，所以 `degradeTo(lv, est, cfg)` 一次算出"降到第 N 档"的结果，而不是每档只做自己的减量。
- **单轮上限降不掉**：无地图可砍、无历史可压时只能 Reject，且拒发原因直接指向 `max_tokens_per_turn`，不说"额度不够"这种误导话。
- **Reject 是最后一档，不是默认响应**：默认路径是 `None`。
- **日界按北京时间自然日**（`00:00` 重置），不是 UTC、也不是"最近 24 小时"——用户看的是日历。
- `Commit` 是唯一写入口：补齐 `currency` / `ts` 后追加。

### 13.3 高峰锁（`budget.Lock`）

- 作用域 = **当前时段**，不是当天：09:30 解锁到 12:00；14:00 再进高峰重新上锁。
- 输错 3 次本会话封住（`MaxUnlockAttempts`），之后**即使密码正确也不放行**；次数留在 `Lock.Fails()`，供写进账本 `Note`。
- 密码比较用 `crypto/subtle.ConstantTimeCompare`。
- **非 TTY 不给入口**（`UnlockNoTTY`）：脚本里一个回车就能绕过的东西不叫护栏。唯一例外是 `--peak-override` 走 `ForceUnlock`——同样校验密码与次数，只跳过 TTY 检查，"万能钥匙"这条路堵死。
- 锁状态只活在进程内存：重启 `tw` 要重新解锁，避免"昨天解过一次"被无意识继承。
- **锁优先于预算**：锁定时刻不算降级方案，只给"这轮多少钱"和"多久后恢复空闲价"；否则等于暗示"降级一下就能发"。

### 13.4 测试形态

`budget` / `ledger` 用**表驱动 Go 测试**，没有 JSON fixture。断言的是一串行为（档位、prompt 减到多少、账本有没有被写、跨 12:00 与 14:00 分别什么状态），用 Go 写比 JSON 少一层翻译，也更难"改 fixture 让它变绿"。覆盖：五级阶梯各一例（含"额度充足"的对照例）、峰谷精确 2 倍、拒发不动账本、单轮上限不可降级、输出按上限截断、锁的六种行为、账本跨日/跨币种/坏行。

---

## 14. REPL 与 dry-run（S6）

```powershell
tw                     # TTY 进 REPL；非 TTY（管道/CI）打印帮助
tw chat                # 同上，可带参数
tw chat --dry-run      # 假 provider：不发网络、不产生费用
tw chat --model pro    # 起始模型（不改 config）
tw chat --peak-override=<密码>
```

已实现命令：`/add` `/drop` `/ls` `/tokens` `/map` `/price` `/cost` `/diff` `/undo` `/auto` `/run` `/unlock` `/model` `/clear` `/help` `/exit`。

### 14.1 流程只有一条

`Session.Submit` 是唯一发请求的出口：**锁 → 预检 → 按档位重建 payload → provider.Stream → Commit**。命令只改状态（加文件、切模型、解锁），不改流程——否则就是"卖点被自己绕过"（§7.3）。

四条实现口径：

1. **降级要落到 payload 上**：说压历史就必须真的只带最近 3 轮（测试断言消息条数 = system + 6 + 问题），只调小估算数字等于骗自己。
2. **失败不记账**：请求报错、计价报错都不写账本。没有 usage 就没有金额，编一个金额进账本会让后面所有统计失真。
3. **usage 缺失时兜底**：`prompt` 为 0 时用本地 BPE 计数、按全未命中计价，`Source=estimated`，`Note` 里写明。
4. **system 是稳定前缀**：chat files 按路径排序后拼进 system，保证前缀逐字节稳定（缓存命中率靠它，§5.1）。

### 14.2 dry-run

`internal/provider/dryrun` 实现 `provider.Provider`：应答第一行就写明"这是假应答"，usage 由本地 o200k 计数估算且 `Reported=false`。它让"锁 → 预检 → 请求 → 记账 → `/cost`"整条链在无 Key、无网络、零花费的条件下跑通。

账本写到 `<ledger>.dryrun.jsonl`：假账与真账必须分开，混在一起日额度统计立刻失真；每条 `Note` 记"dry-run 假请求，未连网络"。

### 14.3 尚未实现（S6b）

`/architect`（双模型编排）、`/lock on|off` 与 `/lock password`（要写回 `config.toml`，属于配置写盘，单独做且要保留注释）。未知命令按编辑距离给相近建议，并指向 `/help`。

---

## 15. 仓库地图（S7）

```powershell
/map                  # 按配置的 map_tokens 预览
/map --budget 4000    # 只影响这次预览，不改配置
```

地图是"去哪看代码"的索引，不是上下文全文：每轮按当前问题重渲染，追加在 system 的**最尾部**。

### 15.1 不引 CGo 的 tree-sitter

`build.cmd` 固定 `CGO_ENABLED=0`，而 `smacker/go-tree-sitter`、`go-sitter-forest` 都要 C 库。所以 `internal/treesitter` 做最小实现：Go 走标准库 `go/ast`（精确），TS/JS/Python 用声明行正则 + 缩进/花括号配平——够画地图，不求完整语法。对外只暴露 `Tag`/`File`/`Index`，将来换引擎只改这一层。

扫描规则：`WalkDir` + 跳过 `.git` `node_modules` `vendor` `dist` `build` `.venv` `__pycache__` `testdata` 等目录与所有 `.` 开头目录；单文件上限 512KB、文件数上限 3000；**`*_test.go` 不进地图**（测试天然是引用大户，会把预算整块吃掉却对"去哪改代码"没帮助，要看就用 `/add`）。

### 15.2 排名：自写 PageRank

页图里节点是文件、边是"引用者 → 定义者"，权重 `multiplier × √(引用次数)`。multiplier：chat 文件 ×50、问题里提到 basename ×10、名字长 ×10、私有符号 ×0.1、同名定义过多 ×0.1。PageRank 自写（CSR + 幂迭代，`damp=0.85`、`tol=1e-6`、`maxIter=100`），原因是 gonum 的 PageRank 没有 personalization 与 dangling 重分配参数。

personalization：chat 文件与问题里点到的文件共占 0.9，其余文件平分 0.1；没有种子时全均匀——"我提了这个文件，它的邻居就值得多看两眼"。

### 15.3 渲染

每文件最多 12 个符号，按"对外优先 → 类型/函数优先于常量 → 名字长优先 → 行号小优先"。整块放不下时先退成"文件头 + 首符号"，再不行就截断；渲染出的节点少于 3 个则放宽到 100% 重渲染一次。排序按 rank 降序、同分按路径，保证两次渲染逐字节一致（可做 golden 测试）。

### 15.4 和预算闸门的接缝

地图的 token 记进 `Estimate.Map`，因此预检把它算进这一轮的钱；`LevelDropMap` 档真的把地图从 payload 摘掉（不是只减数字）。system 顺序是**固定提示 → chat files → 地图**：缓存按前缀命中，变化最快的地图放最尾，前面照样命中。

实际效果（本仓库自测）：23 个源码文件、预算 2000，地图 1886 token，`/tokens` 会单列一行"仓库地图 ≈1886（23 个文件，预算 2000）"。



---

## 16. SEARCH/REPLACE 编辑（S8）

```powershell
tw chat --auto        # 模型给出块就直接落盘，不问 y/N
```

会话内：`/auto on|off` 开关、`/diff` 看最近一次 diff、`/undo` 回退最近一次应用（只留一层快照）。

### 16.1 解析：路径判不出来就整批拒绝

块标记 `<<<<<<< SEARCH` / `=======` / `>>>>>>> REPLACE`，块前最近一行"像路径"的文字作为归属。路径判定刻意保守：不含空白、含已知扩展名、不是 URL、不是绝对路径、不能 `..`；模型把块包在 ``` 围栏里也照样收。

判不出路径、缺分隔行、缺结束行、路径跳出仓库——一律 `ParseError`，**一块都不应用**。模型写错归属的代价是"重发一次"，写错文件的代价是不可逆的，这两者不该等价。

### 16.2 匹配阶梯：只放宽空白，不放宽内容

1. 精确（含行尾空白）
2. 忽略行尾空白
3. 忽略行首缩进（内容仍逐字相同），命中后按"搜索缩进 → 文件缩进"的逐行映射重建替换文本

一块命中 ≥2 处直接 `AmbiguousError`，不猜"大概是第一处"。全部失败则该块 `Skipped`；只要有一个 `Skipped`，**整批不落盘**（`--partial` 才写命中的部分）。

### 16.3 落盘：两阶段 + 原子替换

先把所有文件算完，再统一写。每个文件：同目录临时文件 + `os.Rename`，权限沿用原文件；读入时探测 CRLF/LF 与 BOM、以及"末尾有没有换行"，写回按原风格恢复——编辑一个文件顺手把整个仓库的行尾翻新，是最容易被骂的那种"顺手"。

### 16.4 确认与回退

默认先打 diff + 逐文件统计，再问 `y/N`；`--auto` / `/auto on` 跳过。非 TTY 且没开 auto 时**只留 diff 不写盘**——管道里没人能按 y，替他点头不叫自动化。

应用前把原文按文件拍快照，`/undo` 直接写回（新建的文件则删掉）。只留一层：多级撤销是版本控制的事，不是 REPL 的事。

dry-run 下永远只预览：假 provider 的应答可以带块、diff 照常打印，但一个字节都不写。

### 16.5 diff

自写 unified diff（LCS，3 行上下文）。改动周边掐掉公共前后缀再算 LCS，表超过 4M 格就退化成"整段删 + 整段加"，输出仍是合法 unified diff，只是粒度粗——比为了细节把内存吃光强。

---

## 17. `/run` 与校验探针（S6b 起）

```powershell
/run                     # 跑探针：按项目类型选编译/类型检查
/run go test ./internal/runner
/run --fix               # 把上次探针的失败报告作为问题发给模型（会花钱）
```

### 17.1 探针：改完到底坏没坏

`internal/runner` 按仓库信号选一条最便宜的校验：

| 信号 | 探针 | 抓什么 |
|---|---|---|
| `go.mod` | `go build ./...` → `go vet ./...` | 符号、签名、类型、未使用变量 |
| `tsconfig.json` | `npx --no-install tsc --noEmit` | 类型错、引用不存在 |
| `package.json` 有 `typecheck`/`test` 脚本 | `npm run typecheck` / `npm test --silent` | 类型、测试 |
| `pyproject.toml` / `setup.py` | `python -m compileall -q .` | 语法错 |

一个都没有 → 探针返回 `nil`，`/run` 直接说"没有可自动校验的信号，建议逐轮人工确认"。**不假装能验**：假装比没有更危险。

### 17.2 什么时候跑

- **落盘成功后自动跑一次**（`applyBlocks` 末尾）：本地编译不花 token，是唯一零成本的"改坏了没有"；没有探针就闭嘴，不拿噪音填会话。
- 探针失败**不自动发请求**：只打印第一行错误并提示 `/run --fix`。自动重试等于隐形自主循环，会绕开"你推一下它动一下"的定位。
- `/run --fix` 必须显式敲，之后才走 `Submit`（锁 → 预检 → 记账），与普通对话同一条闸门。

### 17.3 安全与输出

- **不经过 shell**：命令按空白拆成 argv 直接 `exec`；首 token 必须是白名单（go/npm/pnpm/yarn/npx/node/tsc/python/python3/pytest/cargo/make/dotnet）；参数里出现 `; | & > < ` ` $ ( )` 一律拒绝——"白名单 + shell"等于没有白名单。
- 超时 120s，输出截断到 8KB（头 1/3 + 尾 2/3）：编译错误的重点在尾部，头部只留"哪个包先崩"。
- 退出码非 0 不算框架错误，是"校验没通过"的正常结果；只有启动失败才是 error。

### 17.4 它怎么改变节奏

探针通过 → 后续几轮可以放心 `/auto on`；探针不存在 → 自动退回逐轮确认。判断依据不是"这个项目有没有测试"的猜测，而是会话里第一次 `/run` 的实际结果。

实测（本仓库，冷缓存）：`go build ./...` 19s + `go vet ./...` 23s，全部通过；`/run go vet ./internal/runner` 7s。
