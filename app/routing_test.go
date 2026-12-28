package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/pool"
	"rosetta/sdk/llm"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeapi"

	"rosetta/testsupport/pluginids"
)

// routeEnv 是路由测试的环境：兼容接口的几个号，各自的地址是假上游下面不同的路径（从路径看出挑中了哪个号）。
type routeEnv struct {
	t   *testing.T
	fa  *fakeapi.Server
	g   *Gateway
	srv *httptest.Server
}

// routeAccount 是一个号：名字、路由层、号的设置（第 3 层）。地址是 {假上游}/{名字}，格式 responses（转换，不直通：别名换名看得到）。
type routeAccount struct {
	id      string
	tier    int
	options string
}

func newRouteEnv(t *testing.T, settings string, accts ...routeAccount) *routeEnv {
	t.Helper()
	e := &routeEnv{t: t, fa: fakeapi.New(t, "test-api-key")}
	dir := t.TempDir()
	conf := "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n  compatible: " + settings + "\n" +
		"limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s}\n"
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.AddUser(ctx, store.User{Name: "tester", Enabled: true}))
	must(st.AddKey(ctx, store.Key{Name: "tester", SHA256: sha256.Sum256([]byte("test-client-key")), User: "tester"}))
	for i, a := range accts {
		must(st.AddAccount(ctx, store.Account{ID: a.id, Plugin: "deepseek", Auth: account.AuthAPIKey, Format: "responses",
			BaseURL: e.fa.URL + "/" + a.id, Options: a.options, Enabled: true,
			CreatedAt: time.Now().Add(time.Duration(i) * time.Millisecond)},
			store.Credential{AccessToken: "test-api-key", State: store.StateOK}))
	}
	rule := &store.RoutingRule{Pattern: "*", Enabled: true, Strategy: "round_robin"}
	byTier := map[int][]string{}
	for _, a := range accts {
		byTier[a.tier] = append(byTier[a.tier], a.id)
	}
	for tier := range 2 {
		for seq, id := range byTier[tier] {
			rule.Targets = append(rule.Targets, store.RoutingTarget{Tier: tier, Seq: seq, Type: store.RoutingAccount, TargetID: id, Weight: 1})
		}
	}
	// 超过 1 的旧测试层（cat 的 5）归到最后一层之后：按最小层用，只有它能接时才用。
	for tier, ids := range byTier {
		if tier < 2 {
			continue
		}
		for seq, id := range ids {
			rule.Targets = append(rule.Targets, store.RoutingTarget{Tier: 2, Seq: seq, Type: store.RoutingAccount, TargetID: id, Weight: 1})
		}
	}
	if len(accts) > 0 {
		must(st.SaveRoutingRule(ctx, rule))
	}
	_ = st.Close()
	pluginids.Seed(t, dir)
	e.g, err = New(dir, Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.g.Close() })
	e.srv = httptest.NewServer(e.g.Handler)
	t.Cleanup(e.srv.Close)
	return e
}

// ask 发一个模型请求（没有会话编号：不粘性，层内轮流），返回状态码、正文和挑中的号（假上游收到的路径的第一段；没发出去是空串）。
func (e *routeEnv) ask(model string) (int, string, string) {
	e.t.Helper()
	n := len(e.fa.Requests())
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/v1/messages",
		strings.NewReader(`{"model":"`+model+`","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("X-Api-Key", "test-client-key")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	rs := e.fa.Requests()
	if len(rs) == n {
		return res.StatusCode, string(b), ""
	}
	r := rs[len(rs)-1]
	id, _, _ := strings.Cut(strings.TrimPrefix(r.Path, "/"), "/")
	if !strings.Contains(string(r.Body), `"model":"`) {
		e.t.Fatalf("上游请求没有模型名：%s", r.Body)
	}
	return res.StatusCode, string(b), id
}

// seq 连发 n 次，挑中的号连起来（用空格分）。
func (e *routeEnv) seq(model string, n int) string {
	e.t.Helper()
	var out []string
	for range n {
		status, body, id := e.ask(model)
		if status != http.StatusOK {
			e.t.Fatalf("%s：%d %s", model, status, body)
		}
		out = append(out, id)
	}
	return strings.Join(out, " ")
}

// 路由照 CPA（用户 11-26 定）：模型名 → 能接它的号（白名单、号的清单、别名、排除）→ 优先级小的先用 → 层内轮流；
// 这一层的号都在冷却时用下一层；没有号接时回 400，点名清单还没拉到的号。
func TestRouting(t *testing.T) {
	e := newRouteEnv(t, `{model_map: {"alias-*": deep-x}}`,
		routeAccount{"p0a", 0, "models: [\"deep-*\"]\nexclude_models: [deep-banned]\n"},
		routeAccount{"p0b", 0, "models: [\"deep-*\"]\n"},
		routeAccount{"p1", 1, "models: [\"deep-*\", \"other-*\"]\n"},
		routeAccount{"cat", 2, "exclude_models: [\"claude-sonnet-*\"]\n"}, // 没写白名单：按号的清单接
	)
	for _, c := range []struct{ model, want string }{
		{"deep-x", "p0a p0b p0a p0b"}, // 白名单；第 0 层两个号轮流，第 1 层的 p1 不用
		{"deep-banned", "p0b p0b"},    // p0a 排除了它
		{"other-1", "p1 p1"},          // 只有第 1 层的 p1 接
		{"alias-foo", "p0a p0b"},      // 插件设置的别名：换成 deep-x，第 0 层接
		{"deep-x", "p0a p0b"},         // 轮流接着上一轮
	} {
		if got := e.seq(c.model, len(strings.Fields(c.want))); got != c.want {
			t.Errorf("%s：挑中 %s，要 %s", c.model, got, c.want)
		}
	}
	rs := e.fa.Requests()
	if last := rs[len(rs)-3]; !strings.Contains(string(last.Body), `"model":"deep-x"`) {
		t.Errorf("别名要换成 deep-x 发给上游：%s", last.Body)
	}
	// 没有号接：白名单外、清单还没拉到。
	if status, body, _ := e.ask("claude-haiku-4-5"); status != http.StatusBadRequest ||
		!strings.Contains(body, "没有号接模型 claude-haiku-4-5；号 cat 的模型清单还没拉到") {
		t.Errorf("清单没拉到：%d %s", status, body)
	}
	// 拉到清单以后按清单接；排除的不接。
	if _, err := e.g.Catalog.Sync(context.Background(), pluginids.DeepSeek); err != nil {
		t.Fatal(err)
	}
	if got := e.seq("claude-haiku-4-5", 1); got != "cat" {
		t.Errorf("按号的清单：挑中 %s", got)
	}
	if status, body, _ := e.ask("claude-sonnet-4-5"); status != http.StatusBadRequest || !strings.Contains(body, "没有号接模型 claude-sonnet-4-5") {
		t.Errorf("清单里有、但排除了：%d %s", status, body)
	}
	// 第 0 层都在冷却：用第 1 层。
	for _, id := range []string{"p0a", "p0b"} {
		e.g.Pool.Cool(pool.Cooldown{Account: id, Until: time.Now().Add(time.Hour), Reason: pool.ReasonRateLimited, Rule: "test"})
	}
	if err := e.g.Refresh(); err != nil {
		t.Fatal(err)
	}
	if got := e.seq("deep-x", 2); got != "p1 p1" {
		t.Errorf("第 0 层都在冷却：挑中 %s，要 p1 p1", got)
	}
}

// TestRoutingRules：路由规则的表和目标层覆盖账号旧优先级；FallbackRest 把链外账号放到最后；显式规则目标都不接模型时不掉到链外。
func TestRoutingRules(t *testing.T) {
	e := newRouteEnv(t, `{}`,
		routeAccount{"a", 0, `models: ["deep-*"]`},
		routeAccount{"b", 0, `models: ["deep-*"]`},
		routeAccount{"c", 1, `models: ["deep-*", "other-*"]`},
	)
	ctx := context.Background()
	rule := &store.RoutingRule{Pattern: "deep-*", Enabled: true, Strategy: "round_robin", SortOrder: 0,
		Targets: []store.RoutingTarget{{Tier: 0, Seq: 0, Type: store.RoutingAccount, TargetID: "c"},
			{Tier: 1, Seq: 0, Type: store.RoutingAccount, TargetID: "a"}}}
	if err := e.g.Store.SaveRoutingRule(ctx, rule); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Refresh(); err != nil {
		t.Fatal(err)
	}
	// 规则第 0 层是 c，第 1 层是 a。
	if got := e.seq("deep-x", 2); got != "c c" {
		t.Fatalf("规则优先：挑中 %s，要 c c", got)
	}
	rule.FallbackRest = true
	if err := e.g.Store.SaveRoutingRule(ctx, rule); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "c"} {
		e.g.Pool.Cool(pool.Cooldown{Account: id, Until: time.Now().Add(time.Hour), Reason: pool.ReasonRateLimited, Rule: "test"})
	}
	if err := e.g.Refresh(); err != nil {
		t.Fatal(err)
	}
	if got := e.seq("deep-x", 2); got != "b b" {
		t.Fatalf("FallbackRest 用链外 b：挑中 %s", got)
	}
	// other-* 规则只点 a；a 不接 other-*，带 Restrict 不能掉到 catchall 的 c。
	if err := e.g.Store.SaveRoutingRule(ctx, &store.RoutingRule{Pattern: "other-*", Enabled: true, Strategy: "round_robin", SortOrder: 1,
		Targets: []store.RoutingTarget{{Tier: 0, Seq: 0, Type: store.RoutingAccount, TargetID: "a"}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Refresh(); err != nil {
		t.Fatal(err)
	}
	n := len(e.fa.Requests())
	if status, body, _ := e.ask("other-1"); status != http.StatusBadRequest {
		t.Fatalf("显式规则没号接应 400，不该掉到链外：%d %s", status, body)
	}
	if len(e.fa.Requests()) != n {
		t.Fatalf("不该发到链外的 c：多了 %d 个上游请求", len(e.fa.Requests())-n)
	}
}

// 设置分 3 层（设计稿第零节）：插件默认值（第 1 层）→ 插件设置（第 2 层）→ 号的设置（第 3 层）。映射按键盖，标量整个换，
// 错误表按行合并（哪一层都只写要改的行）。号的设置写成 JSON 也行。写错的键报出是哪个号。
func TestThreeLayers(t *testing.T) {
	dir := t.TempDir()
	writeConf(t, dir, "plugin_settings:\n  openai:\n    client_version: 0.180.0\n    model_map: {a: b, c: d}\n"+
		"    errors:\n      - {status: 500, signal: cooldown, cooldown: 60}\n      - {status: 529, signal: return}\n")
	pluginids.Seed(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := convByName["codex"]
	def, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	defCommon := def.(interface{ CommonOptions() *llm.Common }).CommonOptions()
	want := len(defCommon.Errors) // 默认的行都在；500、529、418 默认表没有的各加一行
	for _, st := range []int{500, 529, 418} {
		if defCommon.Lookup(st).Signal == "" {
			want++
		}
	}
	for _, opts := range []string{
		"model_map: {c: x}\nerrors:\n  - {status: 500, signal: return}\n  - {status: 418, signal: return}\n",
		`{"model_map": {"c": "x"}, "errors": [{"status": 500, "signal": "return"}, {"status": 418, "signal": "return"}]}`,
	} {
		o, err := options(cfg, e, account.Account{ID: "cx01", Plugin: pluginids.OpenAI, Auth: account.AuthOAuth, Options: opts}, resourcesOf(cfg))
		if err != nil {
			t.Fatalf("%s：%v", opts, err)
		}
		c := o.(interface{ CommonOptions() *llm.Common }).CommonOptions()
		// client_version 第 2 层盖第 1 层；model_map 按键盖（a 是第 2 层的，c 被第 3 层改了）；
		// 错误表：500 第 2 层写 cooldown、第 3 层改成 return；529 是第 2 层加的；418 是第 3 层加的；默认的 401 留着。
		got := fmt.Sprint(c.ClientVersion, " ", c.MapModel("a"), c.MapModel("c"), " ", c.Lookup(500).Signal, c.Lookup(529).Signal,
			c.Lookup(418).Signal, " ", c.Lookup(401).Signal == defCommon.Lookup(401).Signal, " ", len(c.Errors) == want)
		if got != "0.180.0 bx returnreturnreturn true true" {
			t.Errorf("%s：得 %s", opts, got)
		}
	}
	if _, err := options(cfg, e, account.Account{ID: "cx09", Plugin: pluginids.OpenAI, Auth: account.AuthOAuth, Options: "model_mapp: {}\n"},
		resourcesOf(cfg)); err == nil || !strings.Contains(err.Error(), "号 cx09 的设置") || !strings.Contains(err.Error(), "model_mapp") {
		t.Errorf("号的设置写错要报出号和键：%v", err)
	}
	if err := checkAccount(cfg, resolved(cfg, account.Account{ID: "cx09", Plugin: pluginids.OpenAI, Auth: account.AuthOAuth,
		Options: "errors: [{status: 500, signal: nope}]"})); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("号的错误表写了不认识的信号：%v", err)
	}
}

// 规则目标权重传到路由：同层账号的权重也按目标给出来（不是一律 1）。
func TestRuleTiersWeights(t *testing.T) {
	nodes := map[string]nodeInfo{
		"a": {acct: account.Account{ID: "a", Platform: "p"}},
		"b": {acct: account.Account{ID: "b", Platform: "p"}},
	}
	rule := store.RoutingRule{Targets: []store.RoutingTarget{
		{Tier: 0, Seq: 0, Type: store.RoutingAccount, TargetID: "a", Weight: 5},
		{Tier: 0, Seq: 1, Type: store.RoutingAccount, TargetID: "b", Weight: 1},
	}}
	tiers, weights := ruleTiers(rule, nodes)
	if tiers["a"] != 0 || tiers["b"] != 0 || weights["a"] != 5 || weights["b"] != 1 {
		t.Fatalf("展开后的层和权重：%v %v", tiers, weights)
	}
}
