package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/luckyme258/tokenwatch/internal/runner"
)

// /run 的两副面孔：
//   - `/run` 无参数 = 跑校验探针（编译/类型检查），这是"改完能不能自动判红"的答案；
//   - `/run <命令>` = 跑一条白名单命令（go test、npm run build 之类）；
//   - `/run --fix` = 把上次探针的失败报告交给模型再改一轮（会花钱，走完整闸门）。
//
// 探针不改变"半自主"的定位：它只负责"这一轮改坏了没有"，不负责自己反复重试。

// ensureProbe 惰性探测一次。没有 go.mod / tsconfig / pyproject 时 probe 为 nil，
// 之后一律按"无自动校验"处理（人工节奏）。
func (s *Session) ensureProbe() *runner.Probe {
	if s.probeChecked {
		return s.probe
	}
	s.probe = runner.Detect(s.repoRoot())
	s.probeChecked = true
	return s.probe
}

func (s *Session) cmdRun(ctx context.Context, args []string) {
	if len(args) > 0 && args[0] == "--fix" {
		s.cmdRunFix(ctx)
		return
	}

	if len(args) == 0 {
		s.runProbe(ctx, true)
		return
	}

	cmdline := strings.Join(args, " ")
	res, err := runner.Run(ctx, s.repoRoot(), cmdline, runner.DefaultTimeout, runner.DefaultMaxOut)
	if err != nil {
		fmt.Fprintf(s.errw, "✗ %v\n", err)
		return
	}
	printResult(s, res)
	if !res.OK() {
		fmt.Fprintln(s.out, "（输出已截断到 8KB；需要模型来修就用 /run --fix）")
	}
}

// runProbe 执行探针并打印。verbose=false 时只打一行状态（改完自动调用那次用）。
func (s *Session) runProbe(ctx context.Context, verbose bool) bool {
	p := s.ensureProbe()
	if p == nil {
		if verbose {
			fmt.Fprintln(s.out, "没有可自动校验的信号（go.mod / tsconfig / package.json / pyproject 都没有）")
			fmt.Fprintln(s.out, "→ 建议保持逐轮人工确认（/auto off），改动只靠 diff 验收")
		}
		return false
	}

	s.probeResults = runner.Check(ctx, s.repoRoot(), p, runner.DefaultTimeout, runner.DefaultMaxOut)
	ok := runner.Passed(s.probeResults)

	if !verbose {
		if ok {
			fmt.Fprintf(s.out, "校验：✓ %s\n", p.Level)
			return true
		}
		bad := firstFailure(s.probeResults)
		fmt.Fprintf(s.out, "校验：✗ %s\n", bad.Command)
		fmt.Fprintf(s.out, "  %s（/run 看输出，/run --fix 让它按报错改一轮）\n", strings.SplitN(strings.TrimSpace(bad.Output), "\n", 2)[0])
		return false
	}

	for _, r := range s.probeResults {
		printResult(s, r)
	}
	if ok {
		fmt.Fprintf(s.out, "校验通过（%s）\n", p.Level)
		return true
	}
	fmt.Fprintln(s.out, "→ 把失败报告交给模型：/run --fix（会走一遍预检与记账）")
	return false
}

// cmdRunFix 把上次失败的探针输出作为下一轮问题发出去。
// 这是唯一"自动把错误喂回模型"的入口，而且必须用户显式敲，避免变成隐形自主循环。
func (s *Session) cmdRunFix(ctx context.Context) {
	report := runner.Report(s.probeResults)
	if report == "" {
		if len(s.probeResults) == 0 {
			fmt.Fprintln(s.out, "没有探针结果：先跑 /run")
			return
		}
		fmt.Fprintln(s.out, "上次校验是通过的，没什么可修")
		return
	}
	p := s.ensureProbe()
	level := "校验"
	if p != nil {
		level = p.Level
	}
	q := fmt.Sprintf("上一轮改动后 %s 没通过，按要求修到通过为止。只改必要的文件，改完用 SEARCH/REPLACE 给块。\n\n失败报告：\n%s", level, report)
	s.Submit(ctx, q)
}

func firstFailure(results []runner.Result) runner.Result {
	for _, r := range results {
		if !r.OK() {
			return r
		}
	}
	return runner.Result{}
}

func printResult(s *Session, r runner.Result) {
	if r.OK() {
		fmt.Fprintf(s.out, "✓ %s（%s）\n", r.Command, r.Duration.Round(time.Second))
	} else {
		fmt.Fprintf(s.out, "✗ %s（%s）\n", r.Command, r.Duration.Round(time.Second))
	}
	if out := strings.TrimRight(r.Output, "\n"); out != "" {
		for _, line := range strings.Split(out, "\n") {
			fmt.Fprintf(s.out, "  %s\n", line)
		}
	}
}
