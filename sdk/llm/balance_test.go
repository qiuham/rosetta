package llm

import "testing"

// 余额的取法（v4-billing）：点分路径、数组下标、数字字符串、两个字段相减；币种字段优先于币种；取不到时报错。
func TestBalanceParse(t *testing.T) {
	ds := BalanceQuery{Field: "balance_infos.0.total_balance", CurrencyField: "balance_infos.0.currency", Currency: "CNY"}
	for _, c := range []struct {
		q    BalanceQuery
		body string
		bal  float64
		cur  string
		bad  bool
	}{
		{ds, `{"balance_infos":[{"currency":"CNY","total_balance":"110.00"}]}`, 110, "CNY", false},
		{ds, `{"balance_infos":[{"total_balance":"3.5"}]}`, 3.5, "CNY", false}, // 没有币种字段用币种
		{ds, `{"balance_infos":[]}`, 0, "", true},
		{ds, `not json`, 0, "", true},
		{BalanceQuery{Field: "data.available_balance", Currency: "cny"}, `{"data":{"available_balance":-1.25}}`, -1.25, "CNY", false},
		{BalanceQuery{Field: "data.limit_remaining", Currency: "USD"}, `{"data":{"limit_remaining":null}}`, 0, "", true},
		{BalanceQuery{Field: "data.total_credits - data.total_usage", Currency: "USD"}, `{"data":{"total_credits":100.5,"total_usage":25.75}}`, 74.75, "USD", false},
		{BalanceQuery{Field: "data.x", Currency: "USD"}, `{"data":{"x":"abc"}}`, 0, "", true},
	} {
		bal, cur, err := c.q.Parse([]byte(c.body))
		if (err != nil) != c.bad || !c.bad && (bal != c.bal || cur != c.cur) {
			t.Errorf("%s %s：%v %s %v", c.q.Field, c.body, bal, cur, err)
		}
	}
}

// 余额接口的地址：接在号地址的协议和主机后面；写完整地址时直接用；没写接口时用平台的（界线照选项的）。
func TestBalanceURL(t *testing.T) {
	for base, want := range map[string]string{
		"https://api.deepseek.com/anthropic": "https://api.deepseek.com/user/balance",
		"https://api.deepseek.com":           "https://api.deepseek.com/user/balance",
		"http://127.0.0.1:9/v1/":             "http://127.0.0.1:9/user/balance",
	} {
		if got, err := (BalanceQuery{Path: "/user/balance"}).URL(base); err != nil || got != want {
			t.Errorf("%s：%s %v", base, got, err)
		}
	}
	if got, _ := (BalanceQuery{Path: "https://x.test/b"}).URL("https://y.test/v1"); got != "https://x.test/b" {
		t.Errorf("完整地址：%s", got)
	}
	if _, err := (BalanceQuery{Path: "/b"}).URL("no-scheme"); err == nil {
		t.Error("地址不对要报错")
	}
}
