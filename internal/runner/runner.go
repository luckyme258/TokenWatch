// Package runner 在仓库里执行"校验探针"与白名单命令。
//
// 它存在的理由很具体：模型改完代码后，能不能自动判断"改坏了没有"决定了要不要坚持逐轮人工确认。
// 编译/类型检查几乎总能跑起来（有 go.mod 或 tsconfig 就够），它抓的是符号、签名、类型这类
// 模型最常犯的错；抓不到的部分（界面、需求理解）才交给人的眼睛。
//
// 安全口径：不经过 shell。命令按空白拆成 argv 直接 exec，首 token 必须在白名单里，
// 参数里出现 ; | & > < ` $ ( ) 这类 shell 元字符一律拒绝——否则"白名单"就是自欺欺人。
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Result 是一次命令执行的结果。
type Result struct {
	Command   string
	Output    string
	Exit      int
	Err       error
	Duration  time.Duration
	Truncated bool
}

// OK 表示命令成功。
func (r Result) OK() bool { return r.Err == nil && r.Exit == 0 }

// Probe 是一组"改完就能跑"的校验命令（按顺序执行，前者失败就停）。
type Probe struct {
	Level    string // build+vet / typecheck / compileall
	Commands []string
}

// allowedBins 是白名单。只放编译器、包管理器、测试器——不放 rm/mv/git push 这类会动仓库外状态的命令。
var allowedBins = map[string]bool{
	"go": true, "npm": true, "pnpm": true, "yarn": true, "npx": true, "node": true,
	"tsc": true, "python": true, "python3": true, "pytest": true, "cargo": true,
	"make": true, "dotnet": true,
}

// shellMeta 是必须拒绝的字符：没有 shell 时它们本来也只是普通字符，但放进来会诱导用户
// 以为"管道能用"，不如直接报错，边界清楚。
const shellMeta = ";|&><`$(){}\n\r"

// Allowed 检查命令能否执行。返回 nil 表示放行。
func Allowed(cmdline string) error {
	fields := strings.Fields(cmdline)
	if len(fields) == 0 {
		return errors.New("命令为空")
	}
	if strings.ContainsAny(cmdline, shellMeta) {
		return fmt.Errorf("不允许 shell 元字符（%s）；请直接给一条简单命令", strings.TrimSpace(shellMeta))
	}
	base := strings.ToLower(filepath.Base(fields[0]))
	base = strings.TrimSuffix(base, ".exe")
	if !allowedBins[base] {
		return fmt.Errorf("%s 不在白名单（允许：go/npm/pnpm/yarn/npx/node/tsc/python/pytest/cargo/make/dotnet）", fields[0])
	}
	return nil
}

// DefaultTimeout 与输出上限：编译超时就当"没通过"，输出太长反而把上下文吃掉。
const (
	DefaultTimeout = 120 * time.Second
	DefaultMaxOut  = 8 << 10 // 8KB ≈ 2k token
)

// Run 在 root 下执行一条白名单命令。退出码非 0 不算 error——那是"校验没通过"的正常结果。
func Run(ctx context.Context, root, cmdline string, timeout time.Duration, maxOut int) (Result, error) {
	if err := Allowed(cmdline); err != nil {
		return Result{Command: cmdline, Err: err}, err
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if maxOut <= 0 {
		maxOut = DefaultMaxOut
	}
	fields := strings.Fields(cmdline)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	cmd := exec.CommandContext(cctx, fields[0], fields[1:]...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	res := Result{Command: cmdline, Duration: time.Since(start)}

	if len(out) > maxOut {
		res.Output, res.Truncated = truncate(out, maxOut)
	} else {
		res.Output = string(out)
	}

	var exitErr *exec.ExitError
	switch {
	case err == nil:
		res.Exit = 0
	case errors.As(err, &exitErr):
		res.Exit = exitErr.ExitCode()
		res.Err = fmt.Errorf("退出码 %d", res.Exit)
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		res.Exit = -1
		res.Err = fmt.Errorf("超时 %s", timeout)
	default:
		res.Exit = -1
		res.Err = err
	}
	return res, nil
}

// truncate 保留头部 1/3 与尾部 2/3：编译错误的行号与原因通常在尾部，
// 头部留一点是为了看清是哪个包先崩的。
func truncate(b []byte, max int) (string, bool) {
	if len(b) <= max {
		return string(b), false
	}
	head := max / 3
	tail := max - head
	return string(b[:head]) + "\n…（输出过长，已截断）…\n" + string(b[len(b)-tail:]), true
}

// Detect 探测仓库能跑什么校验。没有信号返回 nil——那就老老实实逐轮人工确认。
func Detect(root string) *Probe {
	if exists(root, "go.mod") {
		return &Probe{Level: "build+vet", Commands: []string{"go build ./...", "go vet ./..."}}
	}
	if exists(root, "tsconfig.json") {
		return &Probe{Level: "typecheck", Commands: []string{"npx --no-install tsc --noEmit"}}
	}
	if scripts := npmScripts(root); scripts != nil {
		if scripts["typecheck"] != "" {
			return &Probe{Level: "typecheck", Commands: []string{"npm run typecheck"}}
		}
		if scripts["test"] != "" {
			return &Probe{Level: "test", Commands: []string{"npm test --silent"}}
		}
	}
	if exists(root, "pyproject.toml") || exists(root, "setup.py") {
		return &Probe{Level: "compileall", Commands: []string{"python -m compileall -q ."}}
	}
	return nil
}

// Check 顺序执行探针，遇到第一个失败就停（后面的错误多半是前一个的连锁反应）。
func Check(ctx context.Context, root string, p *Probe, timeout time.Duration, maxOut int) []Result {
	if p == nil {
		return nil
	}
	var out []Result
	for _, c := range p.Commands {
		r, _ := Run(ctx, root, c, timeout, maxOut)
		out = append(out, r)
		if !r.OK() {
			break
		}
	}
	return out
}

// Passed 汇总探针结果：全部成功才算通过。
func Passed(results []Result) bool {
	if len(results) == 0 {
		return false
	}
	for _, r := range results {
		if !r.OK() {
			return false
		}
	}
	return true
}

// Report 把探针结果压成一段可回填给模型的文字（只包含出错的那些）。
func Report(results []Result) string {
	var b strings.Builder
	for _, r := range results {
		if r.OK() {
			continue
		}
		fmt.Fprintf(&b, "$ %s\n%s\n", r.Command, strings.TrimRight(r.Output, "\n"))
	}
	return strings.TrimSpace(b.String())
}

func exists(root, name string) bool {
	_, err := os.Stat(filepath.Join(root, name))
	return err == nil
}

func npmScripts(root string) map[string]string {
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return nil
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return nil
	}
	return pkg.Scripts
}
