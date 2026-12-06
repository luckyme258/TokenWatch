package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/luckyme258/tokenwatch/internal/edit"
)

// 编辑流程（S8）：解析 → 预演 diff → 确认 → 原子写 → 存快照。
//
// 为什么先 DryRun 再真 Apply：diff 要在"落盘前"给用户看，而 Apply 的两阶段设计
// （先算完再统一写）刚好允许先跑一次只算不写的版本。两次计算是纯内存操作，
// 不发请求、不花钱，换来的是"看到的就是将要写下去的"。

// offerEdits 处理模型应答里的 SEARCH/REPLACE 块。没有块就什么都不做。
func (s *Session) offerEdits(ctx context.Context, text string) {
	blocks, err := edit.Parse(text)
	if err != nil {
		fmt.Fprintf(s.errw, "✗ 编辑块不可用：%v（未写盘）\n", err)
		return
	}
	if len(blocks) == 0 {
		return
	}

	root := s.repoRoot()
	res, err := edit.Apply(root, blocks, edit.ApplyOptions{DryRun: true})
	if err != nil {
		fmt.Fprintf(s.errw, "✗ 预演失败：%v（未写盘）\n", err)
		return
	}

	s.lastDiff = joinDiffs(res)
	fmt.Fprintf(s.out, "\n✏ %d 块 / %d 个文件：\n", len(blocks), len(res))
	for _, r := range res {
		tag := ""
		if r.Created {
			tag = "（新建）"
		}
		fmt.Fprintf(s.out, "  %s  改 %d 处%s\n", r.Path, r.Applied, tag)
	}
	fmt.Fprint(s.out, s.lastDiff)

	if s.dryRun {
		fmt.Fprintln(s.out, "dry-run：只预览，不落盘（真跑会问 y/N；/auto on 直接写）")
		return
	}
	if !s.auto && !s.tty {
		// 非交互终端没人能按 y。宁可只留 diff，也不能替用户点头——改文件不可逆。
		fmt.Fprintln(s.out, "非交互终端：已保留 diff（/diff 查看）；确认要写请用 --auto 或 /auto on")
		return
	}
	if !s.auto {
		fmt.Fprint(s.out, "应用以上改动？[y/N] ")
		ans := strings.ToLower(s.readLine())
		if ans != "y" && ans != "yes" {
			fmt.Fprintln(s.out, "已放弃（未写盘），diff 仍在：/diff")
			return
		}
	}
	s.applyBlocks(ctx, root, blocks)
}

func joinDiffs(res []edit.Result) string {
	var b strings.Builder
	for _, r := range res {
		b.WriteString(r.Diff)
	}
	return b.String()
}

// applyBlocks 落盘。写之前先拍快照，/undo 就靠它。
func (s *Session) applyBlocks(ctx context.Context, root string, blocks []edit.Block) {
	snap := make([]editSnapshot, 0, len(blocks))
	seen := map[string]bool{}
	for _, b := range blocks {
		if seen[b.Path] {
			continue
		}
		seen[b.Path] = true
		full := filepath.Join(root, filepath.FromSlash(b.Path))
		data, err := os.ReadFile(full)
		snap = append(snap, editSnapshot{Path: b.Path, Data: data, Existed: err == nil})
	}

	res, err := edit.Apply(root, blocks, edit.ApplyOptions{})
	if err != nil {
		fmt.Fprintf(s.errw, "✗ 落盘失败：%v（未改动任何文件）\n", err)
		return
	}
	s.undo = snap
	changed := 0
	for _, r := range res {
		if r.Applied == 0 {
			continue
		}
		changed++
		fmt.Fprintf(s.out, "✓ %s 已改 %d 处（/undo 回退）\n", r.Path, r.Applied)
	}

	// 落盘后立刻跑一次探针：本地编译不花 token，却是唯一不花钱的"改坏了没有"。
	// 没有探针（无 go.mod/tsconfig/pyproject）就什么都不说——别用噪音填满会话。
	if changed > 0 && s.ensureProbe() != nil {
		s.runProbe(ctx, false)
	}
}

// cmdDiff 显示最近一次的 diff（待应用或已应用都算）。
func (s *Session) cmdDiff() {
	if s.lastDiff == "" {
		fmt.Fprintln(s.out, "没有 diff：等模型给出 SEARCH/REPLACE 块，或上一轮没有改动")
		return
	}
	fmt.Fprint(s.out, s.lastDiff)
}

// cmdUndo 把上一轮应用前的快照写回去。只保留一层：多级 undo 属于版本控制的事。
func (s *Session) cmdUndo() {
	if len(s.undo) == 0 {
		fmt.Fprintln(s.out, "没有可回退的编辑（本会话只记最近一次应用的快照）")
		return
	}
	root := s.repoRoot()
	for _, u := range s.undo {
		full := filepath.Join(root, filepath.FromSlash(u.Path))
		if !u.Existed {
			if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
				fmt.Fprintf(s.errw, "✗ %s 删除失败：%v\n", u.Path, err)
				continue
			}
			fmt.Fprintf(s.out, "↩ %s 已删除（原本不存在）\n", u.Path)
			continue
		}
		if err := os.WriteFile(full, u.Data, 0o644); err != nil {
			fmt.Fprintf(s.errw, "✗ %s 回退失败：%v\n", u.Path, err)
			continue
		}
		fmt.Fprintf(s.out, "↩ %s 已恢复到改动前\n", u.Path)
	}
	s.undo = nil
	s.lastDiff = ""
}

func (s *Session) cmdAuto(args []string) {
	if len(args) == 0 {
		fmt.Fprintf(s.out, "auto：%s（on 时编辑直接落盘、不再问 y/N）\n", onOff(s.auto))
		return
	}
	switch strings.ToLower(args[0]) {
	case "on":
		s.auto = true
		fmt.Fprintln(s.out, "auto：on")
	case "off":
		s.auto = false
		fmt.Fprintln(s.out, "auto：off（每次应用前问 y/N）")
	default:
		fmt.Fprintln(s.errw, "用法: /auto on|off")
	}
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

// repoRoot 惰性解析仓库根：地图扫描用同一个，编辑也必须落在同一个根上。
func (s *Session) repoRoot() string {
	if s.root != "" {
		return s.root
	}
	if wd, err := os.Getwd(); err == nil {
		s.root = wd
	} else {
		s.root = "."
	}
	return s.root
}

// readLine 从与 REPL 共享的读端取一行。Scanner/Reader 各读各的会把后续输入吞掉，
// 所以整个会话只留一个 bufio.Reader。
func (s *Session) readLine() string {
	if s.rd == nil {
		s.rd = bufio.NewReaderSize(s.in, 4<<20)
	}
	line, err := s.rd.ReadString('\n')
	if err != nil && line == "" {
		return ""
	}
	return strings.TrimSpace(line)
}
