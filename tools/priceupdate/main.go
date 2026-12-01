// priceupdate 从 DeepSeek 官方文档抓取牌价，与内嵌的 deepseek.json 逐项比对。
//
// 用法（在仓库根目录）：
//
//	go run ./tools/priceupdate             # 只核对，有差异退出码 1（可进 CI / 定时任务）
//	go run ./tools/priceupdate -write      # 有差异才写回 deepseek.json，并刷新 verified_at
//	go run ./tools/priceupdate -dump       # 打印抓取明细，排查解析问题用
//
// 设计取舍：
//   - 只做「比对 + 写回」，不做「在线取价」。运行期牌价永远来自 go:embed 的 deepseek.json，
//     抓取失败不影响 tw 的计价，最坏情况只是错过一次调价。
//   - 写回前必须过一遍 pricing.Parse（与运行期同一套校验：峰谷减半、命中价不得高于未命中价）。
//     校验不过就拒绝落盘——宁可报错，也不能把一张会让账单算错的表写进去。
//   - 解析只认官方页那两行固定结构（band + 两个数字格）。页面一改版就报错退出，
//     绝不「尽力猜」：猜错的方向是把 flash 和 pro 的价格对调，那是静默事故。
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/luckyme258/tokenwatch/internal/pricing"
)

const (
	urlCNY    = "https://api-docs.deepseek.com/zh-cn/quick_start/pricing/"
	urlUSD    = "https://api-docs.deepseek.com/quick_start/pricing"
	userAgent = "tokenwatch-priceupdate/1.0 (+https://github.com/luckyme258/TokenWatch)"
)

// 官方页的两列固定是 Flash / Pro；顺序不写死在解析里，靠后面的「flash 必须比 pro 便宜」兜底。
var columnModels = [2]string{"deepseek-flash", "deepseek-v4-pro"}

var (
	reLinkTag = regexp.MustCompile(`<link[^>]*>`)
	reHTMLTag = regexp.MustCompile(`<[^>]*>`)
	reTR      = regexp.MustCompile(`(?is)<tr[^>]*>(.*?)</tr>`)
	reTD      = regexp.MustCompile(`(?is)<t[dh][^>]*>(.*?)</t[dh]>`)
)

type set struct {
	off, peak pricing.Rate
	filled    int
}

func (s *set) put(kind string, peak bool, v float64) {
	var r *pricing.Rate
	if peak {
		r = &s.peak
	} else {
		r = &s.off
	}
	switch kind {
	case "hit":
		r.Hit = v
	case "miss":
		r.Miss = v
	case "out":
		r.Out = v
	}
	s.filled++
}

func main() {
	jsonPath := flag.String("json", "internal/pricing/deepseek.json", "内嵌牌价文件路径")
	cnyURL := flag.String("url-cny", urlCNY, "人民币价格页（可用本地 file:// 或 http 夹具测试解析）")
	usdURL := flag.String("url-usd", urlUSD, "美元价格页")
	write := flag.Bool("write", false, "有差异时写回文件")
	dump := flag.Bool("dump", false, "打印抓取到的原始数值")
	flag.Parse()

	scraped, stats, err := scrapeAll(*cnyURL, *usdURL)
	if err != nil {
		fail(err)
	}

	oldBytes, err := os.ReadFile(*jsonPath)
	if err != nil {
		fail(fmt.Errorf("读取 %s: %w", *jsonPath, err))
	}
	tbl, err := pricing.Parse(oldBytes)
	if err != nil {
		fail(fmt.Errorf("现有牌价本身就不合法，先修文件再谈自动更新: %w", err))
	}

	if *dump {
		for cur, perModel := range scraped {
			for name, s := range perModel {
				fmt.Printf("%-6s %-16s off(hit/miss/out)=%v/%v/%v  peak=%v/%v/%v\n",
					cur, name, s.off.Hit, s.off.Miss, s.off.Out, s.peak.Hit, s.peak.Miss, s.peak.Out)
			}
		}
	}

	diffs := compare(tbl, scraped)
	fmt.Printf("抓取：%s\n", stats)

	if len(diffs) == 0 {
		fmt.Printf("结论：与官方页一致（文件 verified_at = %s）\n", tbl.VerifiedAt)
		if *write {
			fmt.Println("（-write 模式：无差异，不落盘——避免每次跑都产生一条无意义的提交）")
		}
		return
	}

	fmt.Printf("结论：发现 %d 处差异\n", len(diffs))
	for _, d := range diffs {
		fmt.Printf("  %-16s %-4s %-3s %-4s  文件 %-8s 官方 %-8s\n",
			d.model, d.currency, d.band, d.field, d.old, d.new)
	}

	if !*write {
		fmt.Println("未写回（加 -write 才会落盘）")
		os.Exit(1)
	}

	next, err := merge(tbl, scraped)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(*jsonPath, []byte(next), 0o644); err != nil {
		fail(fmt.Errorf("写回 %s: %w", *jsonPath, err))
	}
	fmt.Printf("已写回 %s（%d 处），verified_at 更新为 %s\n", *jsonPath, len(diffs), today())
}

func today() string { return time.Now().Format("2006-01-02") }

func fail(err error) {
	fmt.Fprintf(os.Stderr, "priceupdate: %v\n", err)
	os.Exit(2)
}

// scrapeAll 抓两个页面（人民币页 + 美元页），合成「币种 → 模型 → 峰谷两档」。
func scrapeAll(cnyURL, usdURL string) (map[string]map[string]*set, string, error) {
	cny, err := fetch(cnyURL)
	if err != nil {
		return nil, "", fmt.Errorf("抓取人民币页: %w", err)
	}
	usd, err := fetch(usdURL)
	if err != nil {
		return nil, "", fmt.Errorf("抓取美元页: %w", err)
	}

	out := map[string]map[string]*set{}
	for _, page := range []struct {
		cur, body string
	}{
		{pricing.CurrencyCNY, cny},
		{pricing.CurrencyUSD, usd},
	} {
		sets, err := parsePage(page.body)
		if err != nil {
			return nil, "", fmt.Errorf("%s 页解析失败: %w", page.cur, err)
		}
		out[page.cur] = sets
	}

	if err := sanity(out); err != nil {
		return nil, "", err
	}

	var sb strings.Builder
	for _, cur := range []string{pricing.CurrencyCNY, pricing.CurrencyUSD} {
		fmt.Fprintf(&sb, "%s=%d 项 ", cur, len(out[cur])*6)
	}
	sb.WriteString("；列序已由「flash 更便宜」与 CNY/USD 比值校验")
	return out, sb.String(), nil
}

func fetch(url string) (string, error) {
	// 本地夹具：CI 里不许联网时用 file:// 指向 testdata 下的页面快照。
	if p, ok := strings.CutPrefix(url, "file://"); ok {
		p = strings.TrimPrefix(p, "/")
		b, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	c := &http.Client{Timeout: 25 * time.Second}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// parsePage 找「band + 两个单价」的行。kind 由上文（缓存命中 / 未命中 / 输出）决定，
// 因为官方页对同一 kind 用了 rowspan，band 行本身不带 kind 字样。
func parsePage(body string) (map[string]*set, error) {
	sets := map[string]*set{}
	for _, name := range columnModels {
		sets[name] = &set{}
	}

	kind := ""
	rows := 0
	for _, cleaned := range rowsOf(body) {
		for _, c := range cleaned {
			if k, ok := kindOf(c); ok {
				kind = k
			}
		}

		band, bandIdx, ok := bandOf(cleaned)
		if !ok {
			continue
		}
		if kind == "" {
			return nil, fmt.Errorf("表格行「%s」出现时段但没有说明是哪一项价格", strings.Join(cleaned, " | "))
		}
		if bandIdx+2 >= len(cleaned) {
			return nil, fmt.Errorf("时段行缺少两列单价：%q", strings.Join(cleaned, " | "))
		}
		for i, name := range columnModels {
			v, ok := numberAt(cleaned[bandIdx+1+i])
			if !ok {
				return nil, fmt.Errorf("时段行第 %d 列不是单价：%q", i+1, cleaned[bandIdx+1+i])
			}
			sets[name].put(kind, band == "peak", v)
		}
		rows++
	}
	if rows != 6 {
		return nil, fmt.Errorf("预期 6 个时段行（3 项价格 × 峰谷），实际 %d 个；页面结构可能已改版", rows)
	}
	for name, s := range sets {
		if s.filled != 6 {
			return nil, fmt.Errorf("%s 抓到 %d/6 个单价", name, s.filled)
		}
	}
	return sets, nil
}

// rowsOf 把页面切成「行 → 单元格」。官方页是 HTML 表格；若拿到的是 markdown 表格（某些镜像/缓存会这样），
// 退回按 `|` 切分。两种形态共用后面同一套判定逻辑。
func rowsOf(body string) [][]string {
	var rows [][]string
	if strings.Contains(body, "<tr") {
		for _, m := range reTR.FindAllStringSubmatch(body, -1) {
			cells := reTD.FindAllStringSubmatch(m[1], -1)
			row := make([]string, 0, len(cells))
			for _, c := range cells {
				row = append(row, cleanCell(c[1]))
			}
			rows = append(rows, row)
		}
		return rows
	}
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		parts := strings.Split(trimmed, "|")
		row := make([]string, 0, len(parts))
		for _, p := range parts {
			row = append(row, cleanCell(p))
		}
		rows = append(rows, row)
	}
	return rows
}

func cleanCell(s string) string {
	s = reLinkTag.ReplaceAllString(s, "")
	s = reHTMLTag.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = strings.ReplaceAll(s, "&#36;", "$")
	s = strings.ReplaceAll(s, "&#036;", "$")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, `\`, "")
	s = strings.ReplaceAll(s, "*", "")
	return strings.TrimSpace(s)
}

func kindOf(cell string) (string, bool) {
	upper := strings.ToUpper(cell)
	switch {
	case strings.Contains(cell, "缓存未命中"), strings.Contains(upper, "CACHE MISS"):
		return "miss", true
	case strings.Contains(cell, "缓存命中"), strings.Contains(upper, "CACHE HIT"):
		return "hit", true
	case strings.Contains(cell, "输出"), strings.Contains(upper, "OUTPUT"):
		return "out", true
	}
	return "", false
}

func bandOf(cells []string) (string, int, bool) {
	for i, c := range cells {
		switch c {
		case "空闲时段", "OFF-PEAK":
			return "off", i, true
		case "高峰时段", "PEAK":
			return "peak", i, true
		}
	}
	return "", 0, false
}

// numberAt 只接受「纯单价」单元格，避免把「(2)」这类脚注或表头数字当成价格。
func numberAt(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "$")
	s = strings.TrimSuffix(s, "元")
	s = strings.ReplaceAll(s, ",", "")
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// sanity 是三道「出事前拦住」的校验，任何一条不过都拒绝写盘。
func sanity(all map[string]map[string]*set) error {
	for _, cur := range []string{pricing.CurrencyCNY, pricing.CurrencyUSD} {
		perModel, ok := all[cur]
		if !ok {
			return fmt.Errorf("缺少 %s 牌价", cur)
		}
		for _, name := range columnModels {
			s, ok := perModel[name]
			if !ok {
				return fmt.Errorf("%s 缺少 %s", cur, name)
			}
			if err := (pricing.Tier{Peak: s.peak, Off: s.off}).Validate(); err != nil {
				return fmt.Errorf("%s/%s 不合规: %w", cur, name, err)
			}
		}
		// 列序守卫：官方把 Flash 放左、Pro 放右；若抓反了，这里必然失败。
		if perModel[columnModels[0]].peak.Miss >= perModel[columnModels[1]].peak.Miss {
			return fmt.Errorf("%s: flash 未命中价不低于 pro，列序疑似抓反", cur)
		}
	}

	// 跨币种量级守卫：官方两套牌价是同一价格的两种标价，比值应稳定在 5–9 之间。
	// 超出说明其中一页换了口径，此时写回会毁掉双币种账本。
	for _, name := range columnModels {
		cny := all[pricing.CurrencyCNY][name].peak.Miss
		usd := all[pricing.CurrencyUSD][name].peak.Miss
		if usd <= 0 {
			return fmt.Errorf("%s: 美元未命中价为 0", name)
		}
		if r := cny / usd; r < 5 || r > 9 {
			return fmt.Errorf("%s: CNY/USD 比值 %.2f 超出 5–9，两页牌价可能不是同一口径", name, r)
		}
	}
	return nil
}

type diff struct {
	model, currency, band, field, old, new string
}

func compare(tbl *pricing.Table, scraped map[string]map[string]*set) []diff {
	var out []diff
	for _, cur := range []string{pricing.CurrencyCNY, pricing.CurrencyUSD} {
		for _, name := range columnModels {
			m, ok := tbl.Models[name]
			if !ok {
				out = append(out, diff{name, cur, "-", "model", "缺失", "新增"})
				continue
			}
			tier, ok := m.Price[cur]
			if !ok {
				out = append(out, diff{name, cur, "-", "tier", "缺失", "新增"})
				continue
			}
			s := scraped[cur][name]
			for _, p := range []struct {
				band       string
				old, scrap pricing.Rate
			}{
				{"off", tier.Off, s.off},
				{"peak", tier.Peak, s.peak},
			} {
				for _, f := range []struct {
					name     string
					old, new float64
				}{
					{"hit", p.old.Hit, p.scrap.Hit},
					{"miss", p.old.Miss, p.scrap.Miss},
					{"out", p.old.Out, p.scrap.Out},
				} {
					if f.old != f.new {
						out = append(out, diff{name, cur, p.band, f.name, num(f.old), num(f.new)})
					}
				}
			}
		}
	}
	return out
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// merge 只替换价格，保留 aliases / context / max_output / note 等人工维护的元信息。
func merge(tbl *pricing.Table, scraped map[string]map[string]*set) (string, error) {
	for _, name := range columnModels {
		m, ok := tbl.Models[name]
		if !ok {
			return "", fmt.Errorf("文件里没有 %s，自动新增会丢 aliases，请手工补一条再跑", name)
		}
		for _, cur := range []string{pricing.CurrencyCNY, pricing.CurrencyUSD} {
			s := scraped[cur][name]
			m.Price[cur] = pricing.Tier{Peak: s.peak, Off: s.off}
		}
		tbl.Models[name] = m
	}

	data := render(tbl)
	if _, err := pricing.Parse([]byte(data)); err != nil {
		return "", fmt.Errorf("生成结果未通过运行期校验，拒绝写盘: %w", err)
	}
	return data, nil
}

// render 手写 JSON，保持 deepseek.json 现有的紧凑风格（一档一行），否则每次核对都产生整文件 diff。
func render(tbl *pricing.Table) string {
	var b strings.Builder
	models := tbl.Names()

	b.WriteString("{\n")
	fmt.Fprintf(&b, "  \"source\": %q,\n", tbl.Source)
	fmt.Fprintf(&b, "  \"verified_at\": %q,\n", today())
	fmt.Fprintf(&b, "  \"unit\": %q,\n", tbl.Unit)
	if tbl.Note != "" {
		fmt.Fprintf(&b, "  \"note\": %q,\n", tbl.Note)
	}
	b.WriteString("  \"models\": {\n")
	for i, name := range models {
		m := tbl.Models[name]
		fmt.Fprintf(&b, "    %q: {\n", name)
		if len(m.Aliases) > 0 {
			b.WriteString("      \"aliases\": [")
			for j, a := range m.Aliases {
				if j > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(&b, "%q", a)
			}
			b.WriteString("],\n")
		}
		if m.Context > 0 {
			fmt.Fprintf(&b, "      \"context\": %d,\n", m.Context)
		}
		if m.MaxOutput > 0 {
			fmt.Fprintf(&b, "      \"max_output\": %d,\n", m.MaxOutput)
		}
		b.WriteString("      \"price\": {\n")
		curs := []string{pricing.CurrencyCNY, pricing.CurrencyUSD}
		for j, cur := range curs {
			tier := m.Price[cur]
			fmt.Fprintf(&b, "        %q: {\n", cur)
			fmt.Fprintf(&b, "          \"peak\": %s,\n", rateJSON(tier.Peak))
			fmt.Fprintf(&b, "          \"off\": %s\n", rateJSON(tier.Off))
			fmt.Fprintf(&b, "        }%s\n", comma(j < len(curs)-1))
		}
		b.WriteString("      }\n")
		fmt.Fprintf(&b, "    }%s\n", comma(i < len(models)-1))
	}
	b.WriteString("  }\n}\n")
	return b.String()
}

func rateJSON(r pricing.Rate) string {
	return fmt.Sprintf("{ \"hit\": %s, \"miss\": %s, \"out\": %s }", num(r.Hit), num(r.Miss), num(r.Out))
}

func comma(need bool) string {
	if need {
		return ","
	}
	return ""
}
