package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/luckyme258/tokenwatch/internal/provider"
)

// 余额接口是 DeepSeek 专有的，不在 OpenAI 协议里。
// 所以它是"可选能力"：只有 deepseek 方言去查，google 方言直接报不支持。
const balancePath = "/user/balance"

// wireBalance 是 GET /user/balance 的响应形态。
// 金额是**字符串**（"110.00"），不是数字——直接当 float 解析会失败。
type wireBalance struct {
	IsAvailable  bool `json:"is_available"`
	BalanceInfos []struct {
		Currency        string `json:"currency"`
		TotalBalance    string `json:"total_balance"`
		GrantedBalance  string `json:"granted_balance"`
		ToppedUpBalance string `json:"topped_up_balance"`
	} `json:"balance_infos"`
}

// Balance 实现 provider.Balancer。
//
// currency 为空时取第一条；多条币种时优先取 currency 参数指定的那条。
func (c *Client) Balance(ctx context.Context, currency string) (provider.Balance, error) {
	if c.dialect != DialectDeepSeek {
		return provider.Balance{}, fmt.Errorf("%w（%s）", provider.ErrNoBalance, c.name)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+balancePath, nil)
	if err != nil {
		return provider.Balance{}, fmt.Errorf("openai: 构造余额请求: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return provider.Balance{}, fmt.Errorf("openai: 查询余额: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return provider.Balance{}, fmt.Errorf("openai: 读余额响应: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return provider.Balance{}, fmt.Errorf("openai: 查询余额 HTTP %d: %s",
			resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var w wireBalance
	if err := json.Unmarshal(body, &w); err != nil {
		return provider.Balance{}, fmt.Errorf("openai: 解析余额: %w", err)
	}
	if len(w.BalanceInfos) == 0 {
		return provider.Balance{}, fmt.Errorf("openai: 余额响应里没有 balance_infos")
	}

	pick := w.BalanceInfos[0]
	if currency != "" {
		found := false
		for _, b := range w.BalanceInfos {
			if strings.EqualFold(b.Currency, currency) {
				pick, found = b, true
				break
			}
		}
		if !found {
			cur := make([]string, 0, len(w.BalanceInfos))
			for _, b := range w.BalanceInfos {
				cur = append(cur, b.Currency)
			}
			return provider.Balance{}, fmt.Errorf("openai: 余额里没有 %s（只有 %s）",
				currency, strings.Join(cur, "/"))
		}
	}

	total, err := parseMoney(pick.TotalBalance)
	if err != nil {
		return provider.Balance{}, fmt.Errorf("openai: total_balance %q: %w", pick.TotalBalance, err)
	}
	granted, _ := parseMoney(pick.GrantedBalance)
	topped, _ := parseMoney(pick.ToppedUpBalance)

	return provider.Balance{
		Currency:  pick.Currency,
		Total:     total,
		Granted:   granted,
		ToppedUp:  topped,
		Available: w.IsAvailable,
	}, nil
}

func parseMoney(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	return strconv.ParseFloat(s, 64)
}
