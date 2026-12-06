package openai

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/luckyme258/tokenwatch/internal/provider"
)

func balanceServer(t *testing.T, body string, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/balance" {
			t.Errorf("打错路径: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test-key-1234567890" {
			t.Errorf("鉴权头不对: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

func newBalanceClient(t *testing.T, url string, dialect string) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: url, APIKey: "sk-test-key-1234567890", Dialect: dialect})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBalanceParsesStrings(t *testing.T) {
	srv := balanceServer(t, `{"is_available":true,"balance_infos":[
		{"currency":"CNY","total_balance":"110.00","granted_balance":"10.00","topped_up_balance":"100.00"}]}`, 200)
	defer srv.Close()

	b, err := newBalanceClient(t, srv.URL, DialectDeepSeek).Balance(context.Background(), "CNY")
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	// 金额是字符串，解析成 float 不能丢精度或变成 0。
	if b.Total != 110 || b.Granted != 10 || b.ToppedUp != 100 {
		t.Fatalf("金额解析错: %+v", b)
	}
	if !b.Available || b.Currency != "CNY" {
		t.Fatalf("字段错: %+v", b)
	}
}

func TestBalancePicksRequestedCurrency(t *testing.T) {
	srv := balanceServer(t, `{"is_available":true,"balance_infos":[
		{"currency":"CNY","total_balance":"110.00"},
		{"currency":"USD","total_balance":"7.50"}]}`, 200)
	defer srv.Close()

	b, err := newBalanceClient(t, srv.URL, DialectDeepSeek).Balance(context.Background(), "USD")
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	if b.Total != 7.5 || b.Currency != "USD" {
		t.Fatalf("没取到美元那条: %+v", b)
	}
}

func TestBalanceMissingCurrency(t *testing.T) {
	srv := balanceServer(t, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"1"}]}`, 200)
	defer srv.Close()

	if _, err := newBalanceClient(t, srv.URL, DialectDeepSeek).Balance(context.Background(), "USD"); err == nil {
		t.Fatal("没有 USD 余额时该报错，而不是拿人民币充数")
	}
}

func TestBalanceGoogleUnsupported(t *testing.T) {
	c := newBalanceClient(t, "http://127.0.0.1:1", DialectGoogle)
	_, err := c.Balance(context.Background(), "USD")
	if !errors.Is(err, provider.ErrNoBalance) {
		t.Fatalf("Google 应返回 ErrNoBalance，实际 %v", err)
	}
}

func TestBalanceHTTPError(t *testing.T) {
	srv := balanceServer(t, `{"error":{"message":"invalid key"}}`, 401)
	defer srv.Close()

	_, err := newBalanceClient(t, srv.URL, DialectDeepSeek).Balance(context.Background(), "")
	if err == nil {
		t.Fatal("401 必须报错")
	}
}
