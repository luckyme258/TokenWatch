// Package tokens 是本地 token 计数器（o200k_base，纯 Go 实现，零 CGo）。
//
// 用途只有一个：在发请求前估出"这一轮大概多少钱"，因此所有对外数字都是估算。
// 真实用量以 provider 返回的 usage 为准（见 llm.Usage / UsageSource）；
// 一旦实测出系统性偏差，用 EstimateFactor 校准，而不是靠猜。
package tokens

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/base64"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/luckyme258/tokenwatch/internal/llm"
)

// 词表内嵌进二进制：换来"零外部依赖、启动即可算"，
// 代价是 +3.6MB（解压后无额外磁盘文件）。
//
//go:embed data/o200k_base.tiktoken
var vocabO200K embed.FS

// Encoder 是计数器接口，便于以后换表（cl100k_base）或换实现（接真实 tokenizer）。
type Encoder interface {
	Count(text string) int
	Name() string
}

// 头部开销常量。按 OpenAI chat 格式的公开经验值取，DeepSeek 未公布细节，
// 所以它是"估算里的估算"：单测单独钉住，别让它在别处漂移。
const (
	TokensPerMessage   = 3 // <im_start>{role}\n{content}<im_end>\n
	TokensReplyPriming = 3 // 末尾 assistant 起始符
)

// O200K 是 o200k_base 的编码器。
type O200K struct {
	byteRank [256]int
	allBytes bool
	merges   map[[2]int]int

	re *regexp.Regexp
}

var (
	once   sync.Once
	defEnc *O200K
	defErr error
)

// Default 返回内嵌词表的编码器（首次调用解析，之后复用）。
func Default() (*O200K, error) {
	once.Do(func() {
		f, err := vocabO200K.ReadFile("data/o200k_base.tiktoken")
		if err != nil {
			defErr = fmt.Errorf("读取内嵌词表: %w", err)
			return
		}
		defEnc, defErr = NewO200K(f)
	})
	return defEnc, defErr
}

// Name 实现 Encoder。
func (e *O200K) Name() string { return "o200k_base" }

// NewO200K 解析 tiktoken 格式词表（每行 "base64(bytes) rank"）。
func NewO200K(data []byte) (*O200K, error) {
	e := &O200K{
		merges: make(map[[2]int]int, 200_000),
		re:     chunkRe,
	}

	type entry struct {
		raw  string
		rank int
	}
	entries := make([]entry, 0, 210_000)
	rankOf := make(map[string]int, 210_000)

	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		// 格式："<base64> <rank>"
		sp := strings.LastIndexByte(line, ' ')
		if sp <= 0 {
			return nil, fmt.Errorf("词表第 %d 行格式不对: %q", lineNo, line)
		}
		raw, err := base64.StdEncoding.DecodeString(line[:sp])
		if err != nil {
			return nil, fmt.Errorf("词表第 %d 行 base64 解码失败: %w", lineNo, err)
		}
		rank, err := strconv.Atoi(strings.TrimSpace(line[sp+1:]))
		if err != nil {
			return nil, fmt.Errorf("词表第 %d 行的 rank 不是整数: %w", lineNo, err)
		}

		s := string(raw)
		rankOf[s] = rank
		if len(raw) == 1 {
			e.byteRank[raw[0]] = rank
			e.allBytes = true
		}
		entries = append(entries, entry{raw: s, rank: rank})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("扫描词表: %w", err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("词表为空")
	}
	for b := 0; b < 256; b++ {
		if _, ok := rankOf[string([]byte{byte(b)})]; !ok {
			e.allBytes = false
			return nil, fmt.Errorf("词表缺少单字节 %#x，无法做字节级 BPE", b)
		}
	}

	// 合并表：每个多字节 token 的所有二分切法都登记 (r1,r2) → rank。
	// 选哪个切法都指向同一个 token，因此重复登记是安全的。
	for _, en := range entries {
		if len(en.raw) < 2 {
			continue
		}
		for i := 1; i < len(en.raw); i++ {
			r1, ok1 := rankOf[en.raw[:i]]
			r2, ok2 := rankOf[en.raw[i:]]
			if !ok1 || !ok2 {
				continue
			}
			e.merges[[2]int{r1, r2}] = en.rank
		}
	}
	if len(e.merges) == 0 {
		return nil, fmt.Errorf("合并表为空，词表可能不是 tiktoken 格式")
	}
	return e, nil
}

// Count 返回文本的 token 数（估算）。
//
// 预切分用正则完成，但 `\s+(?!\S)` 这条前瞻 RE2 不支持，这里用"拆最后一格"补偿：
// 纯空白片段（不含换行）若后面紧跟非空白，说明它吞掉了本该单独成块的最后一个空白，
// 就退回一格再重新匹配。这样 "\t\t}" 会切成 "\t"+"\t"+"}"，与 tiktoken 一致。
func (e *O200K) Count(text string) int {
	if text == "" {
		return 0
	}
	n := 0
	pos := 0
	for pos < len(text) {
		loc := e.re.FindStringIndex(text[pos:])
		if loc == nil {
			// 正则覆盖不到的字节：各算一个 token，宁高估不漏算。
			n++
			pos++
			continue
		}
		if loc[0] > 0 {
			n += loc[0]
			pos += loc[0]
			continue
		}

		chunk := text[pos : pos+loc[1]]
		next := pos + loc[1]
		if loc[1] > 1 && next < len(text) && isPlainSpaceRun(chunk) && !isSpaceByte(text[next]) {
			// 补偿前瞻：只吞到倒数第二个空白。
			n += e.countChunk(text[pos : next-1])
			pos = next - 1
			continue
		}
		n += e.countChunk(chunk)
		pos = next
	}
	if n == 0 {
		n = 1
	}
	return n
}

// isPlainSpaceRun 判断是否"只有空格/制表等、但不含换行"的空白片段。
func isPlainSpaceRun(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\v', '\f':
		default:
			return false
		}
	}
	return len(s) > 0
}

func isSpaceByte(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	}
	return false
}

// CountMessages 估算一次请求的输入 token（含 role 与消息头开销）。
func (e *O200K) CountMessages(msgs []llm.Message) int {
	n := TokensReplyPriming
	for _, m := range msgs {
		n += TokensPerMessage
		n += e.Count(string(m.Role))
		n += e.Count(m.Content)
	}
	return n
}

// countChunk 对单个预切分片段做字节级 BPE，返回合并后剩下的 token 数。
func (e *O200K) countChunk(s string) int {
	bs := []byte(s)
	ranks := make([]int, len(bs))
	for i, b := range bs {
		ranks[i] = e.byteRank[b]
	}

	for {
		best, bestRank := -1, 0
		for i := 0; i+1 < len(ranks); i++ {
			r, ok := e.merges[[2]int{ranks[i], ranks[i+1]}]
			if !ok {
				continue
			}
			if best < 0 || r < bestRank {
				best, bestRank = i, r
			}
		}
		if best < 0 {
			break
		}
		ranks[best] = bestRank
		ranks = append(ranks[:best+1], ranks[best+2:]...)
	}
	return len(ranks)
}

// 预切分正则：o200k_base 的官方 pattern 去掉 RE2 不支持的 `\s+(?!\S)` 前瞻。
// 差异只出现在"空白串 + 非空白"的边界（多空格续行等），实测偏差在个位数 token，
// 对估算无影响；等拿到真实 usage 再量化。
var chunkRe = regexp.MustCompile(
	`[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]*[\p{Ll}\p{Lm}\p{Lo}\p{M}]+(?i:'s|'t|'re|'ve|'m|'ll|'d)?` +
		`|[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]+[\p{Ll}\p{Lm}\p{Lo}\p{M}]*(?i:'s|'t|'re|'ve|'m|'ll|'d)?` +
		`|\p{N}{1,3}` +
		`| ?[^\s\p{L}\p{N}]+[\r\n/]*` +
		`|\s*[\r\n]+` +
		`|\s+`,
)
