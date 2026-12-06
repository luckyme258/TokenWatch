package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luckyme258/tokenwatch/internal/budget"
	"github.com/luckyme258/tokenwatch/internal/config"
	"github.com/luckyme258/tokenwatch/internal/ledger"
	"github.com/luckyme258/tokenwatch/internal/llm"
	"github.com/luckyme258/tokenwatch/internal/pricing"
	"github.com/luckyme258/tokenwatch/internal/tokens"
)

// fakeProvider 记账"发了几次请求"，这是控费验收的关键（被锁或被拒时必须 0 次）。
type fakeProvider struct {
	calls int
	reqs  []llm.Request
	text  string // 非空则用它做应答正文（模拟带 SEARCH/REPLACE 块的回答）
}

func (f *fakeProvider) Name() string { return "fake" }

func (f *fakeProvider) Chat(_ context.Context, req llm.Request) (llm.Response, error) {
	f.calls++
	f.reqs = append(f.reqs, req)
	return f.resp(req), nil
}

func (f *fakeProvider) Stream(_ context.Context, req llm.Request, onDelta func(llm.Delta)) (llm.Response, error) {
	f.calls++
	f.reqs = append(f.reqs, req)
	if onDelta != nil {
		onDelta(llm.Delta{Content: f.content()})
	}
	return f.resp(req), nil
}

func (f *fakeProvider) content() string {
	if f.text != "" {
		return f.text
	}
	return "好的"
}

func (f *fakeProvider) resp(req llm.Request) llm.Response {
	return llm.Response{
		Content: f.content(),
		Usage: llm.Usage{
			Prompt:     1200,
			CacheHit:   1000,
			CacheMiss:  200,
			Completion: 12,
			Reported:   true,
		},
		UsageSource: llm.UsageReported,
		RawModel:    req.Model,
	}
}

type harness struct {
	sess *Session
	led  *ledger.Ledger
	out  *bytes.Buffer
	errw *bytes.Buffer
	fp   *fakeProvider
	cfg  config.Config
}

func pt(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, pricing.Beijing)
	if err != nil {
		t.Fatalf("解析时间 %q: %v", s, err)
	}
	return v
}

func newHarness(t *testing.T, at string, tty bool, mod func(*config.Config)) *harness {
	t.Helper()
	cfg := config.Default()
	if mod != nil {
		mod(&cfg)
	}
	enc, err := tokens.Default()
	if err != nil {
		t.Fatalf("加载词表: %v", err)
	}
	clock := pt(t, at)
	led := ledger.Open(filepath.Join(t.TempDir(), "ledger.jsonl"))
	guard := budget.New(budget.Options{Config: cfg, Ledger: led, Now: func() time.Time { return clock }, TTY: tty})
	fp := &fakeProvider{}
	out, errw := &bytes.Buffer{}, &bytes.Buffer{}
	sess, err := New(Options{
		Config:  cfg,
		Guard:   guard,
		Client:  fp,
		Encoder: enc,
		Out:     out,
		Err:     errw,
		TTY:     tty,
		Now:     func() time.Time { return clock },
		Session: "test",
		Version: "test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// 让地图扫描落在空目录上：测试不该依赖仓库本身的文件数量，
	// 否则以后往 internal/cli 里加个文件，用例的 token 就变了。
	sess.root = t.TempDir()
	return &harness{sess: sess, led: led, out: out, errw: errw, fp: fp, cfg: cfg}
}

func TestSubmitHappyPath(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil) // 空闲
	h.sess.Submit(context.Background(), "帮我看看 main.go")

	if h.fp.calls != 1 {
		t.Fatalf("应发 1 次请求，实际 %d", h.fp.calls)
	}
	req := h.fp.reqs[0]
	if !req.Stream {
		t.Fatal("REPL 应当走流式")
	}
	if req.Thinking != llm.ThinkingDisabled {
		t.Fatalf("thinking 必须显式 disabled（DeepSeek 默认 enabled），实际 %q", req.Thinking)
	}

	agg, err := h.led.Sum(time.Time{}, "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if agg.Turns != 1 {
		t.Fatalf("应记 1 条账，实际 %d", agg.Turns)
	}
	// 1200 输入（1000 命中）+ 12 输出，flash 空闲价：1000*0.02/M + 200*1/M + 12*4/M
	want := 1000*0.02/1e6 + 200*1/1e6 + 12*4/1e6
	if agg.Cost < want-1e-9 || agg.Cost > want+1e-9 {
		t.Fatalf("Cost = %v, 期望 %v", agg.Cost, want)
	}
	if len(h.sess.history) != 2 {
		t.Fatalf("历史应有 user+assistant 两条，实际 %d", len(h.sess.history))
	}
	if !strings.Contains(h.out.String(), "本轮") || !strings.Contains(h.out.String(), "今日") {
		t.Fatalf("应打印本轮与今日，实际:\n%s", h.out.String())
	}
}

func TestLockedMakesZeroRequests(t *testing.T) {
	h := newHarness(t, "2026-12-02 10:00", true, nil) // 高峰 + 默认 peak_lock
	h.sess.Submit(context.Background(), "改一下这行")
	if h.fp.calls != 0 {
		t.Fatalf("锁定时必须零请求，实际 %d 次", h.fp.calls)
	}
	out := h.out.String()
	if !strings.Contains(out, "⏸") || !strings.Contains(out, "/unlock") {
		t.Fatalf("应打印锁与出路，实际:\n%s", out)
	}
	if agg, _ := h.led.Sum(time.Time{}, "CNY"); agg.Turns != 0 {
		t.Fatalf("没发请求就不该有账，实际 %d 条", agg.Turns)
	}
}

func TestUnlockThenSubmitMarksOverride(t *testing.T) {
	h := newHarness(t, "2026-12-02 10:00", true, nil)
	if res, _ := h.sess.guard.Unlock("1111"); res != budget.UnlockOK {
		t.Fatalf("解锁失败: %v", res)
	}
	h.sess.Submit(context.Background(), "高峰也发")
	if h.fp.calls != 1 {
		t.Fatalf("解锁后应发 1 次，实际 %d", h.fp.calls)
	}
	agg, _ := h.led.Sum(time.Time{}, "CNY")
	if agg.OverrideCost == 0 {
		t.Fatal("解锁后的请求必须记 Override=true，否则 /cost 里看不到手滑成本")
	}
	if agg.PeakCost == 0 {
		t.Fatal("高峰时段应记 Peak=true")
	}
}

func TestRejectedMakesZeroRequests(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	if err := h.led.Append(ledger.Record{TS: pt(t, "2026-12-02 19:00"), Currency: "CNY", Cost: 1.0, Model: "deepseek-flash", Source: "reported"}); err != nil {
		t.Fatal(err)
	}
	h.sess.Submit(context.Background(), "再来一轮")
	if h.fp.calls != 0 {
		t.Fatalf("额度已满必须零请求，实际 %d", h.fp.calls)
	}
	if !strings.Contains(h.out.String(), "⛔") {
		t.Fatalf("应给出拒发原因，实际:\n%s", h.out.String())
	}
}

// TestShrinkHistoryActuallyTrimsPayload 验证"降级真的落到了 payload 上"，
// 而不只是把预估数字调小——说压了历史，就必须真的少发几条。
func TestShrinkHistoryActuallyTrimsPayload(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, func(c *config.Config) { c.MaxOutTokens = 2000 })
	if err := h.sess.SetModel("pro"); err != nil {
		t.Fatal(err)
	}

	// 10 条历史消息（5 轮），每条约 1000 token。
	filler := func(i int) string {
		var b strings.Builder
		for j := 0; j < 30; j++ {
			fmt.Fprintf(&b, "第 %d 轮第 %d 行：把上下文撑大，用来验证压历史是否落到了 payload 上。\n", i, j)
		}
		return b.String()
	}
	for i := 0; i < 5; i++ {
		h.sess.history = append(h.sess.history,
			llm.Message{Role: llm.RoleUser, Content: filler(i)},
			llm.Message{Role: llm.RoleAssistant, Content: filler(i)})
	}

	stats := h.sess.count("这一轮的问题", true)
	kept := h.sess.enc.CountMessages(h.sess.history[len(h.sess.history)-6:])
	shrunkPrompt := stats.System + stats.Files + kept + stats.Question

	tbl, hol := pricing.Default(), pricing.HolidaysDefault()
	now := pt(t, "2026-12-02 20:00")
	fullCost, err := pricing.Cost(tbl, hol, "deepseek-v4-pro", "CNY",
		pricing.Tokens{Miss: stats.Total(), Out: h.cfg.MaxOutTokens}, now)
	if err != nil {
		t.Fatal(err)
	}
	shrinkCost, err := pricing.Cost(tbl, hol, "deepseek-v4-pro", "CNY",
		pricing.Tokens{Miss: shrunkPrompt, Out: h.cfg.MaxOutTokens}, now)
	if err != nil {
		t.Fatal(err)
	}
	if shrinkCost.Cost >= fullCost.Cost {
		t.Fatalf("用例前提不成立：压历史后反而更贵（%.4f vs %.4f）", shrinkCost.Cost, fullCost.Cost)
	}

	// 把日上限设在全量档"放不下"、压历史档"放得下"的中间。
	h.sess.cfg.MaxCostPerDay = (fullCost.Cost + shrinkCost.Cost) / 2
	h.sess.guard = budget.New(budget.Options{
		Config: h.sess.cfg, Ledger: h.led, Now: h.sess.now, TTY: false,
	})

	h.sess.Submit(context.Background(), "这一轮的问题")
	if h.fp.calls != 1 {
		t.Fatalf("应发 1 次，实际 %d", h.fp.calls)
	}
	req := h.fp.reqs[0]
	if got := len(req.Messages); got != 1+6+1 {
		t.Fatalf("payload 有 %d 条消息，期望 system + 最近 3 轮(6 条) + 本次问题 = 8", got)
	}
	if req.Model != h.cfg.Model.Plan {
		t.Fatalf("压历史档不该换模型，实际 %s", req.Model)
	}
	if !strings.Contains(h.out.String(), "降级") {
		t.Fatalf("降级必须显式告知用户，实际:\n%s", h.out.String())
	}
}

func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

// makeRepo 造一个最小仓库：两个文件、每个文件几个符号。
func makeRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(dir, "pkg", "core.go"),
		"package pkg\n\ntype Engine struct{ ID string }\n\nfunc StartEngine(id string) *Engine { return &Engine{ID: id} }\n\nfunc (e *Engine) Stop() error { return nil }\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(dir, "main.go"),
		"package main\n\nfunc main() {\n\t_ = pkg.StartEngine(\"x\")\n}\n"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestMapInjectedIntoSystemPrompt(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	h.sess.root = makeRepo(t)
	h.sess.Submit(context.Background(), "StartEngine 在哪")

	if h.fp.calls != 1 {
		t.Fatalf("应发 1 次，实际 %d", h.fp.calls)
	}
	sys := h.fp.reqs[0].Messages[0]
	if sys.Role != llm.RoleSystem {
		t.Fatalf("首条应为 system，实际 %s", sys.Role)
	}
	if !strings.Contains(sys.Content, "仓库地图") || !strings.Contains(sys.Content, "pkg/core.go") {
		t.Fatalf("system 里没有仓库地图:\n%s", sys.Content)
	}
	if !strings.Contains(sys.Content, "StartEngine") {
		t.Fatalf("地图里应出现 StartEngine:\n%s", sys.Content)
	}
	if h.sess.last.decision.Estimate.Map == 0 {
		t.Fatal("Estimate.Map 应等于地图 token，否则预检没法把它算进预算")
	}
}

// TestDropMapRemovesMapFromPayload：降级到 DropMap 时，地图必须从 system 里消失，
// 而不是只在估算数字里减掉。
func TestDropMapRemovesMapFromPayload(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	h.sess.root = makeRepo(t)
	h.sess.buildMap("", h.cfg.MapTokens)

	withMap := h.sess.count("问题", true)
	noMap := h.sess.count("问题", false)
	if withMap.Map == 0 || withMap.Total() <= noMap.Total() {
		t.Fatalf("用例前提不成立：地图没进 token 统计（%d vs %d）", withMap.Total(), noMap.Total())
	}

	now := pt(t, "2026-12-02 20:00")
	tbl, hol := pricing.Default(), pricing.HolidaysDefault()
	full, err := pricing.Cost(tbl, hol, h.cfg.Model.Edit, "CNY",
		pricing.Tokens{Miss: withMap.Total(), Out: h.cfg.MaxOutTokens}, now)
	if err != nil {
		t.Fatal(err)
	}
	cut, err := pricing.Cost(tbl, hol, h.cfg.Model.Edit, "CNY",
		pricing.Tokens{Miss: noMap.Total(), Out: h.cfg.MaxOutTokens}, now)
	if err != nil {
		t.Fatal(err)
	}
	h.sess.cfg.MaxCostPerDay = (full.Cost + cut.Cost) / 2
	h.sess.guard = budget.New(budget.Options{Config: h.sess.cfg, Ledger: h.led, Now: h.sess.now, TTY: false})

	h.sess.Submit(context.Background(), "问题")
	if h.fp.calls != 1 {
		t.Fatalf("应发 1 次，实际 %d", h.fp.calls)
	}
	if got := h.sess.last.decision.Level; got != budget.LevelDropMap {
		t.Fatalf("应判为 DropMap，实际 %v", got)
	}
	if strings.Contains(h.fp.reqs[0].Messages[0].Content, "仓库地图") {
		t.Fatal("DropMap 档的 payload 里不该还有地图")
	}
}

func TestMapCommandReportsBudget(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	h.sess.root = makeRepo(t)
	h.sess.command(context.Background(), "/map --budget 100")
	out := h.out.String()
	if !strings.Contains(out, "token") || !strings.Contains(out, "pkg/core.go") {
		t.Fatalf("/map 输出不对:\n%s", out)
	}
	if !strings.Contains(out, "/ 100") {
		t.Fatalf("/map 应显示 --budget 指定的预算:\n%s", out)
	}
}

func TestUnknownCommandSuggests(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	h.sess.command(context.Background(), "/lsit")
	if !strings.Contains(h.errw.String(), "/ls") {
		t.Fatalf("应提示相近命令，实际: %s", h.errw.String())
	}
}

func TestAddAndLS(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.go")
	if err := writeFile(path, "package demo\n\nfunc Add(a, b int) int { return a + b }\n"); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	h.sess.command(context.Background(), "/add "+path)
	if _, ok := h.sess.files[path]; !ok {
		t.Fatalf("/add 未生效: %v", h.sess.files)
	}
	h.out.Reset()
	h.sess.command(context.Background(), "/ls")
	if !strings.Contains(h.out.String(), path) || !strings.Contains(h.out.String(), "token") {
		t.Fatalf("/ls 输出不对:\n%s", h.out.String())
	}
	h.sess.command(context.Background(), "/drop "+path)
	if _, ok := h.sess.files[path]; ok {
		t.Fatal("/drop 未生效")
	}
}

func TestReduceWriterBlocksRejecting(t *testing.T) {
	// 非 TTY 且未启用 peak_lock=false：锁仍然生效，验证"非交互一律锁定"没有后门。
	h := newHarness(t, "2026-12-02 10:00", false, nil)
	h.sess.Submit(context.Background(), "发一下试试")
	if h.fp.calls != 0 {
		t.Fatalf("非 TTY 高峰必须零请求，实际 %d", h.fp.calls)
	}
	if !strings.Contains(h.out.String(), "非交互") && !strings.Contains(h.out.String(), "⏸") {
		t.Fatalf("应说明被锁，实际:\n%s", h.out.String())
	}
}
func editRepo(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "a.go"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestApplyEditsAndUndo(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	dir := editRepo(t, "package pkg\n\nvar X = 1\n")
	h.sess.root = dir
	h.sess.auto = true
	h.fp.text = "pkg/a.go\n<<<<<<< SEARCH\nvar X = 1\n=======\nvar X = 2\n>>>>>>> REPLACE\n"

	h.sess.Submit(context.Background(), "把 X 改成 2")

	b, err := os.ReadFile(filepath.Join(dir, "pkg", "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "var X = 2") {
		t.Fatalf("--auto 应已落盘：\n%s", b)
	}
	if !strings.Contains(h.out.String(), "✓ pkg/a.go") {
		t.Fatalf("应打印落盘结果：\n%s", h.out.String())
	}
	if !strings.Contains(h.out.String(), "@@ -") {
		t.Fatalf("应展示 diff：\n%s", h.out.String())
	}

	h.out.Reset()
	h.sess.command(context.Background(), "/undo")
	b, _ = os.ReadFile(filepath.Join(dir, "pkg", "a.go"))
	if !strings.Contains(string(b), "var X = 1") {
		t.Fatalf("/undo 应恢复原文：\n%s", b)
	}
}

func TestAmbiguousEditNoWrite(t *testing.T) {
	body := "package pkg\n\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 1\n}\n"
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	dir := editRepo(t, body)
	h.sess.root = dir
	h.sess.auto = true
	h.fp.text = "pkg/a.go\n<<<<<<< SEARCH\n\treturn 1\n=======\n\treturn 2\n>>>>>>> REPLACE\n"

	h.sess.Submit(context.Background(), "改 return")

	b, _ := os.ReadFile(filepath.Join(dir, "pkg", "a.go"))
	if string(b) != body {
		t.Fatalf("歧义时一个字节都不许改：\n%s", b)
	}
	if !strings.Contains(h.errw.String(), "命中 2 处") {
		t.Fatalf("应报歧义：\n%s", h.errw.String())
	}
}

func TestDryRunEditsPreviewOnly(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	dir := editRepo(t, "package pkg\n\nvar X = 1\n")
	h.sess.root = dir
	h.sess.dryRun = true
	h.sess.auto = true
	h.fp.text = "pkg/a.go\n<<<<<<< SEARCH\nvar X = 1\n=======\nvar X = 3\n>>>>>>> REPLACE\n"

	h.sess.Submit(context.Background(), "改")

	b, _ := os.ReadFile(filepath.Join(dir, "pkg", "a.go"))
	if strings.Contains(string(b), "var X = 3") {
		t.Fatal("dry-run 不许写盘")
	}
	if !strings.Contains(h.out.String(), "只预览") {
		t.Fatalf("应说明 dry-run 只预览：\n%s", h.out.String())
	}
}

func TestNonTTYWithoutAutoKeepsDiff(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	dir := editRepo(t, "package pkg\n\nvar X = 1\n")
	h.sess.root = dir
	h.fp.text = "pkg/a.go\n<<<<<<< SEARCH\nvar X = 1\n=======\nvar X = 9\n>>>>>>> REPLACE\n"

	h.sess.Submit(context.Background(), "改")

	b, _ := os.ReadFile(filepath.Join(dir, "pkg", "a.go"))
	if strings.Contains(string(b), "var X = 9") {
		t.Fatal("非 TTY 且没 --auto 时不该写稿")
	}
	if !strings.Contains(h.out.String(), "非交互终端") {
		t.Fatalf("应提示如何处理：\n%s", h.out.String())
	}
	h.out.Reset()
	h.sess.command(context.Background(), "/diff")
	if !strings.Contains(h.out.String(), "+++ b/pkg/a.go") {
		t.Fatalf("/diff 应还能看到 diff：\n%s", h.out.String())
	}
}

func TestPlainAnswerHasNoEditOutput(t *testing.T) {
	h := newHarness(t, "2026-12-02 20:00", false, nil)
	h.sess.Submit(context.Background(), "你好")
	if strings.Contains(h.out.String(), "✏") {
		t.Fatal("没有块时不该出现编辑流程")
	}
}

func goRepo(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module t\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunProbeCatchesBrokenAndFixSendsReport(t *testing.T) {
	h := newHarness(t, "2026-12-06 20:00", false, nil)
	h.sess.root = goRepo(t, "package main\n\nfunc main() {\n\tx := \n}\n")

	h.sess.command(context.Background(), "/run")
	if !strings.Contains(h.out.String(), "✗ go build ./...") {
		t.Fatalf("坏代码应判红：\n%s", h.out.String())
	}
	if len(h.sess.probeResults) == 0 {
		t.Fatal("探针结果应被记住，供 /run --fix 用")
	}

	h.sess.command(context.Background(), "/run --fix")
	if h.fp.calls != 1 {
		t.Fatalf("--fix 应发一次请求，实际 %d", h.fp.calls)
	}
	msgs := h.fp.reqs[0].Messages
	if !strings.Contains(msgs[len(msgs)-1].Content, "失败报告") {
		t.Fatalf("--fix 应把报告作为问题发出去：\n%s", msgs[len(msgs)-1].Content)
	}
}

func TestRunWithoutProbeSaysSo(t *testing.T) {
	h := newHarness(t, "2026-12-06 20:00", false, nil)
	h.sess.root = t.TempDir()
	h.sess.command(context.Background(), "/run")
	if !strings.Contains(h.out.String(), "没有可自动校验的信号") {
		t.Fatalf("应说明本项目无自动校验：\n%s", h.out.String())
	}
}

func TestRunRejectsWhitelist(t *testing.T) {
	h := newHarness(t, "2026-12-06 20:00", false, nil)
	h.sess.command(context.Background(), "/run rm -rf .")
	if !strings.Contains(h.errw.String(), "白名单") {
		t.Fatalf("应拒绝白名单外命令：\n%s", h.errw.String())
	}
}

func TestProbeRunsAfterEdit(t *testing.T) {
	h := newHarness(t, "2026-12-06 20:00", false, nil)
	dir := goRepo(t, "package main\n\nfunc main() {}\n")
	h.sess.root = dir
	h.sess.auto = true
	h.fp.text = "main.go\n<<<<<<< SEARCH\nfunc main() {}\n=======\nfunc main() { x := }\n>>>>>>> REPLACE\n"

	h.sess.Submit(context.Background(), "改坏它")

	if !strings.Contains(h.out.String(), "校验：✗") {
		t.Fatalf("落盘后应自动跑探针并判红：\n%s", h.out.String())
	}
}
