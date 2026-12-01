package repomap

import (
	"strings"
	"testing"

	"github.com/luckyme258/tokenwatch/internal/tokens"
	"github.com/luckyme258/tokenwatch/internal/treesitter"
)

func mustIndex(t *testing.T) *treesitter.Index {
	t.Helper()
	idx, err := treesitter.Scan("testdata/repo_small")
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return idx
}

func mustEnc(t *testing.T) *tokens.O200K {
	t.Helper()
	enc, err := tokens.Default()
	if err != nil {
		t.Fatalf("加载词表: %v", err)
	}
	return enc
}

func TestRenderGolden(t *testing.T) {
	idx := mustIndex(t)
	enc := mustEnc(t)
	m := Build(Options{Index: idx}).Render(idx, enc, 400)

	want := `auth/user.go:
  FindUser :9-11
  User :4-6
auth/login.go:
  Session.TokenString :17-17
  Session :4-7
  Login :10-12
  hash :14-14
main.go:
  main :5-12
web/handler.go:
  Handler :6-10
`
	if m.Text != want {
		t.Fatalf("golden 不匹配。实际输出：\n%s\n（nodes=%d tokens=%d/%d）", m.Text, m.Nodes, m.Tokens, m.Budget)
	}
	if m.Tokens > m.Budget {
		t.Fatalf("超预算：%d > %d", m.Tokens, m.Budget)
	}
}

func TestChatFileRanksFirst(t *testing.T) {
	idx := mustIndex(t)
	enc := mustEnc(t)
	m := Build(Options{Index: idx, ChatFiles: []string{"web/handler.go"}}).Render(idx, enc, 400)
	if m.Ranked[0] != "web/handler.go" {
		t.Fatalf("当前在改的文件应排第一，实际: %v", m.Ranked)
	}
}

func TestPromptMentionPromotesDefiner(t *testing.T) {
	idx := mustIndex(t)
	enc := mustEnc(t)
	g := Build(Options{Index: idx, Prompt: "Login 为什么失败"})
	m := g.Render(idx, enc, 400)
	pos := -1
	for i, p := range m.Ranked {
		if p == "auth/login.go" {
			pos = i
		}
	}
	if pos < 0 {
		t.Fatalf("login.go 不在排名里: %v", m.Ranked)
	}
	if pos > 1 {
		t.Fatalf("问题点名 Login，定义方应在最前两名，实际第 %d: %v", pos+1, m.Ranked)
	}
}

func TestBudgetTrims(t *testing.T) {
	idx := mustIndex(t)
	enc := mustEnc(t)
	small := Build(Options{Index: idx}).Render(idx, enc, 40)
	big := Build(Options{Index: idx}).Render(idx, enc, 400)
	if small.Tokens > 40 {
		t.Fatalf("小预算超了：%d > 40", small.Tokens)
	}
	if small.Nodes >= big.Nodes && big.Nodes > 1 {
		t.Fatalf("预算加大没装进更多文件：%d vs %d", small.Nodes, big.Nodes)
	}
	if !strings.Contains(small.Text, ":") {
		t.Fatalf("裁剪后不该是空地图:\n%s", small.Text)
	}
}

func TestDeterministic(t *testing.T) {
	idx := mustIndex(t)
	enc := mustEnc(t)
	a := Build(Options{Index: idx, Prompt: "FindUser"}).Render(idx, enc, 400)
	b := Build(Options{Index: idx, Prompt: "FindUser"}).Render(idx, enc, 400)
	if a.Text != b.Text {
		t.Fatal("同一输入两次渲染不一致；这会让缓存前缀失效、golden 也没法用")
	}
}

func TestEmptyGraph(t *testing.T) {
	enc := mustEnc(t)
	idx, err := treesitter.Scan("testdata/does-not-exist")
	if err != nil {
		// WalkDir 对不存在的根返回错误；Generate 会透传，这里确认不会 panic
		return
	}
	m := Build(Options{Index: idx}).Render(idx, enc, 400)
	if m.Text != "" || m.Nodes != 0 {
		t.Fatalf("空图应给出空地图: %+v", m)
	}
}
