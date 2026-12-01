package tokens

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

type tokenCase struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Tokens int    `json:"tokens"`
}

func loadCases(t *testing.T) []tokenCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "tokens", "cases.json"))
	if err != nil {
		t.Fatalf("读取 cases.json: %v", err)
	}
	var suite struct {
		Cases []tokenCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &suite); err != nil {
		t.Fatalf("解析 cases.json: %v", err)
	}
	if len(suite.Cases) == 0 {
		t.Fatal("cases.json 没有用例")
	}
	// 权威值由 tiktoken 生成；git 里换行被规范化会导致 CRLF 用例失真，这里还原。
	for i := range suite.Cases {
		if strings.Contains(suite.Cases[i].Name, "CRLF") {
			suite.Cases[i].Text = strings.ReplaceAll(suite.Cases[i].Text, "\r\n", "\r\n")
		}
	}
	return suite.Cases
}

func TestCountAgainstTiktoken(t *testing.T) {
	enc, err := Default()
	if err != nil {
		t.Fatalf("加载内嵌词表: %v", err)
	}
	if enc.Name() != "o200k_base" {
		t.Errorf("Name = %q", enc.Name())
	}

	for _, c := range loadCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			got := enc.Count(c.Text)
			if got != c.Tokens {
				t.Errorf("Count = %d，tiktoken 为 %d（差 %+d）｜文本 %q", got, c.Tokens, got-c.Tokens, c.Text)
			}
		})
	}
}

func TestEmpty(t *testing.T) {
	enc, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if got := enc.Count(""); got != 0 {
		t.Errorf("空串应为 0，实际 %d", got)
	}
}

func TestCountMessages(t *testing.T) {
	enc, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: "hello world"},
		{Role: llm.RoleUser, Content: "hi"},
	}
	// 3(priming) + (3+1+2) + (3+1+1) = 14
	want := TokensReplyPriming + (TokensPerMessage + enc.Count("system") + 2) + (TokensPerMessage + enc.Count("user") + 1)
	if got := enc.CountMessages(msgs); got != want {
		t.Errorf("CountMessages = %d，期望 %d", got, want)
	}
	if got := enc.CountMessages(nil); got != TokensReplyPriming {
		t.Errorf("空消息列表应只含 priming=%d，实际 %d", TokensReplyPriming, got)
	}
}

// 估算要在 10ms 量级内完成，否则每轮发请求前多等半天。
func TestCountFastEnough(t *testing.T) {
	enc, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for b.Len() < 8000 {
		b.WriteString("func main() { fmt.Println(\"hello 世界\"); }\n")
	}
	start := time.Now()
	n := enc.Count(b.String())
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("8KB 计数耗时 %v，超过 50ms（token 数 %d）", d, n)
	}
}

func BenchmarkCount8KB(b *testing.B) {
	enc, err := Default()
	if err != nil {
		b.Fatal(err)
	}
	var sb strings.Builder
	for sb.Len() < 8000 {
		sb.WriteString("func main() { fmt.Println(\"hello 世界\"); }\n")
	}
	text := sb.String()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		enc.Count(text)
	}
}
