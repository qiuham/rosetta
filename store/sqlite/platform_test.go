package sqlite

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"rosetta/store"
)

// 第 17 版：号加平台。已有的 compatible 号按地址认：含 deepseek 记 deepseek，含 moonshot 记 kimi，别的记 other；
// 别的插件的号不记（只有一个平台）。之后能用 UpdateAccount 改平台。
func TestMigrateAccountPlatform(t *testing.T) {
	ctx := context.Background()
	var ins []string
	for i, a := range [][2]string{
		{"compatible", "https://api.deepseek.com/anthropic"},
		{"compatible", "https://API.Moonshot.cn/v1"},
		{"compatible", "https://open.bigmodel.cn/api/paas/v4"},
		{"compatible", ""},
		{"anthropic", ""},
		{"openai", "https://api.deepseek.com"},
	} {
		ins = append(ins, fmt.Sprintf(`INSERT INTO accounts (id, legacy_upstream, plugin, base_url, headers, enabled, created_at)
			VALUES ('a%d', '', '%s', '%s', '{}', 1, %d)`, i, a[0], a[1], i))
	}
	db := openFrom(t, 16, ins...)
	platforms := func() string {
		t.Helper()
		as, err := db.Accounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, a := range as {
			got = append(got, a.Platform)
		}
		return strings.Join(got, ",")
	}
	if got, want := platforms(), "deepseek,kimi,other,other,,"; got != want {
		t.Fatalf("迁移后的平台：得 %q，要 %q", got, want)
	}
	pf := "zhipu"
	if err := db.UpdateAccount(ctx, "a2", store.AccountChange{Platform: &pf}); err != nil {
		t.Fatal(err)
	}
	if got, want := platforms(), "deepseek,kimi,zhipu,other,,"; got != want {
		t.Fatalf("改平台后：得 %q，要 %q", got, want)
	}
}

// 第 23 版：订阅号的点数不要了（用户 11-27 定）。oauth 号存下的点数余额清掉，卡留着；API key 号的账户余额不动。
func TestMigrateDropPoints(t *testing.T) {
	ctx := context.Background()
	db := openFrom(t, 22,
		`INSERT INTO accounts (id, legacy_upstream, plugin, base_url, headers, enabled, created_at, auth) VALUES ('cx01', '', 'openai', '', '{}', 1, 1, 'oauth')`,
		`INSERT INTO accounts (id, legacy_upstream, plugin, base_url, headers, enabled, created_at, auth) VALUES ('ds01', '', 'compatible', '', '{}', 1, 2, 'apikey')`,
		`INSERT INTO credits (account, cards, cards_at, balance, balance_at, currency) VALUES ('cx01', '[{"id":"g1","left":1}]', 5, 62500, 5, '')`,
		`INSERT INTO credits (account, cards, cards_at, balance, balance_at, currency) VALUES ('ds01', '[]', 0, 23.5, 7, 'CNY')`)
	cs, err := db.Credits(ctx)
	if err != nil || len(cs) != 2 {
		t.Fatalf("%+v %v", cs, err)
	}
	if c := cs[0]; c.Account != "cx01" || c.HasBalance || !c.BalanceAt.IsZero() || len(c.Cards) != 1 {
		t.Errorf("订阅号的点数要清掉、卡留着：%+v", c)
	}
	if c := cs[1]; c.Account != "ds01" || !c.HasBalance || c.Balance != 23.5 || c.Currency != "CNY" {
		t.Errorf("API key 号的余额不动：%+v", c)
	}
}
