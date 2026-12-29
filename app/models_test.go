package app_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/pool"
	"rosetta/sdk/llm/ir"
	"rosetta/store"
	"rosetta/testsupport/fakeapi"
	"rosetta/tokens"
)

// POST /v1/messages/count_tokens 和 GET /v1/models 的端到端测试（假服务）。

// postCount 发一个 count_tokens 请求，返回状态和回复体。
func postCount(t *testing.T, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/v1/messages/count_tokens?beta=true", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// TestCountTokensLocal：号是 Codex 订阅号（不写 count_tokens，默认本地估）：不发上游请求，回本地数的 token；记一行请求记录。
func TestCountTokensLocal(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	status, body := postCount(t, e.srv.URL, `{"model":"gpt-6.1-sol","system":"You are Claude Code.","messages":[{"role":"user","content":"列出当前目录"}]}`)
	var v struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || status != 200 || v.InputTokens < 5 || v.InputTokens > 30 {
		t.Fatalf("%d：%s", status, body)
	}
	if n := len(e.responses()); n != 0 {
		t.Fatalf("本地估还发了 %d 个上游请求", n)
	}
	e.eventually("请求记录", func() bool {
		rs, _ := e.gw.Store.Requests(context.Background(), store.RequestQuery{Limit: 10})
		return len(rs) == 1 && rs[0].Status == 200 && rs[0].Account == "" && rs[0].Model == "gpt-6.1-sol"
	})
	if status, body := postCount(t, e.srv.URL, `{"model":"no-such-model","messages":[]}`); status != 400 || !strings.Contains(body, "没有号接模型") {
		t.Fatalf("没有号接：%d %s", status, body)
	}
}

// TestCountTokensUpstream：平台设置写 count_tokens: upstream（Anthropic 官方 key）：转给 {base}/v1/messages/count_tokens?beta=true，
// 回复原样回；上游的错误也原样回，不重试。
func TestCountTokensUpstream(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", count_tokens: upstream, models: ["claude-*"]}`, "",
		apiAccount{id: "an01", auth: account.AuthAPIKey})
	in := `{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`
	if status, body := postCount(t, e.srv.URL, in); status != 200 || body != `{"input_tokens":42}` {
		t.Fatalf("%d：%s", status, body)
	}
	reqs := e.fa.Requests()
	last := reqs[len(reqs)-1]
	if last.Path != "/v1/messages/count_tokens?beta=true" || string(last.Body) != in || last.Header.Get("X-Api-Key") != "test-api-key" ||
		last.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatalf("上游收到 %s：%s", last.Path, last.Body)
	}
	e.fa.Push(fakeapi.ClaudeError(429, "rate_limit_error", "slow down"))
	if status, body := postCount(t, e.srv.URL, in); status != 429 || !strings.Contains(body, "rate_limit_error") {
		t.Fatalf("错误：%d %s", status, body)
	}
	if n := len(e.fa.Requests()); n != len(reqs)+1 {
		t.Fatalf("错误时重试了：%d", n-len(reqs))
	}
}

// getModels 发 GET /v1/models，h 是另加的请求头。
func getModels(t *testing.T, url string, h map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url+"/v1/models?limit=1000", nil)
	req.Header.Set("Authorization", "Bearer "+testKey)
	for k, v := range h {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// TestModels：带 anthropic-version 回 Anthropic 格式，不带回 OpenAI 格式；没写模型白名单的号列它的清单（各号的并集），
// 写了白名单的只列不带通配符的名字；清单还空时不列；key 不对回 401。
func TestModels(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}"}`, "", apiAccount{id: "an01", auth: account.AuthAPIKey})
	if _, body := getModels(t, e.srv.URL, nil); body != `{"object":"list","data":[]}` {
		t.Fatalf("清单还空：%s", body)
	}
	if _, err := e.gw.Catalog.Sync(context.Background(), "anthropic"); err != nil {
		t.Fatal(err)
	}
	status, body := getModels(t, e.srv.URL, map[string]string{"Anthropic-Version": "2023-06-01"})
	var a struct {
		Data []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"data"`
		LastID string `json:"last_id"`
	}
	if err := json.Unmarshal([]byte(body), &a); err != nil || status != 200 || len(a.Data) != 3 || a.Data[0].ID != "claude-haiku-4-5" ||
		a.Data[0].Type != "model" || a.LastID != "claude-sonnet-4-5" {
		t.Fatalf("Anthropic 格式 %d：%s", status, body)
	}
	_, body = getModels(t, e.srv.URL, map[string]string{"User-Agent": "pi/1.0"})
	if !strings.HasPrefix(body, `{"object":"list","data":[{"id":"claude-haiku-4-5","object":"model","created":`) {
		t.Fatalf("OpenAI 格式：%s", body)
	}
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/v1/models", nil)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != 401 || !strings.Contains(string(b), "authentication_error") {
		t.Fatalf("没带 key：%d %s", res.StatusCode, b)
	}

	w := newAPIEnv(t, `anthropic: {base_url: "{base}", models: ["claude-*", "claude-opus-4-6"]}`, "", apiAccount{id: "an01", auth: account.AuthAPIKey})
	if _, body := getModels(t, w.srv.URL, nil); !strings.Contains(body, `"id":"claude-opus-4-6"`) || strings.Contains(body, "claude-*") {
		t.Fatalf("通配列表：%s", body)
	}
}

// 名单、精确别名和本地计数都受首条规则限制。链外有上游计数能力也不转发。
func TestModelScopeRoutingAndCount(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", count_tokens: upstream, models: [real], model_map: {alias: real}}`, "", apiAccount{id: "a", auth: account.AuthAPIKey})
	ctx := context.Background()
	must(t, e.gw.Store.AddAccount(ctx, store.Account{ID: "b", Platform: "deepseek", Auth: account.AuthAPIKey, Format: "responses", Enabled: true, Options: `models: [local]
model_map: {alias: local}`}, store.Credential{AccessToken: "test-key", State: store.StateOK}))
	rule := store.RoutingRule{Pattern: "alias", Enabled: true, Stages: []store.RoutingStage{{Targets: []store.RoutingTarget{{Type: "account", TargetID: "b"}}}}}
	must(t, e.gw.Store.SaveRoutingRule(ctx, &rule))
	const body = `{"model":"alias","messages":[{"role":"user","content":"hi"}]}`
	if code, out := getModels(t, e.srv.URL, nil); code != 200 || !strings.Contains(out, `"id":"alias"`) {
		t.Fatalf("精确别名：%d %s", code, out)
	}
	if code, out := postCount(t, e.srv.URL, body); code != 200 || len(e.fa.Requests()) != 0 {
		t.Fatalf("本地计数：%d %s", code, out)
	}
	must(t, e.gw.Store.SetAccountEnabled(ctx, "b", false, store.ReasonManualDisable))
	if _, out := getModels(t, e.srv.URL, nil); strings.Contains(out, `"alias"`) || strings.Contains(out, `"local"`) {
		t.Fatalf("不应列出暂停号或链外号的别名：%s", out)
	}
	if code, out := postCount(t, e.srv.URL, body); code != 400 || len(e.fa.Requests()) != 0 {
		t.Fatalf("计数不能掉到链外：%d %s", code, out)
	}
	rule.OnExhausted = store.RoutingFallbackAll
	must(t, e.gw.Store.SaveRoutingRule(ctx, &rule))
	if code, out := postCount(t, e.srv.URL, body); code != 200 || out != `{"input_tokens":42}` || len(e.fa.Requests()) != 1 {
		t.Fatalf("允许兜底才转发：%d %s", code, out)
	}
}

func TestCountRespectsStageAndCooling(t *testing.T) {
	ctx := context.Background()
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", count_tokens: upstream, models: [m]}`, "", apiAccount{id: "up", auth: account.AuthAPIKey})
	must(t, e.gw.Store.AddAccount(ctx, store.Account{ID: "local", Platform: "deepseek", Auth: account.AuthAPIKey, Format: "responses", Enabled: true, Options: `models: [m]`}, store.Credential{AccessToken: "test-key", State: store.StateOK}))
	stage := func(id string) store.RoutingStage {
		return store.RoutingStage{Targets: []store.RoutingTarget{{Type: "account", TargetID: id}}}
	}
	rule := &store.RoutingRule{Pattern: "m", Enabled: true, Stages: []store.RoutingStage{stage("local")}, OnExhausted: store.RoutingFallbackAll}
	const body = `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	checkLocal := func() {
		t.Helper()
		must(t, e.gw.Store.SaveRoutingRule(ctx, rule))
		if code, b := postCount(t, e.srv.URL, body); code != 200 || b == `{"input_tokens":42}` || len(e.fa.Requests()) != 0 {
			t.Fatalf("不该跨阶段转发：%d %s", code, b)
		}
	}
	checkLocal()
	rule.Stages = append(rule.Stages, stage("up"))
	checkLocal()
	e.gw.Pool.Cool(pool.Cooldown{Account: "up", Reason: pool.ReasonRateLimited, Until: time.Now().Add(time.Hour)})
	rule.Stages = []store.RoutingStage{stage("up"), stage("local")}
	checkLocal()
	rule.Stages = rule.Stages[:1]
	rule.OnExhausted = store.RoutingStop
	must(t, e.gw.Store.SaveRoutingRule(ctx, rule))
	if code, b := postCount(t, e.srv.URL, body); code != 429 || !strings.Contains(b, "冷却") {
		t.Fatalf("全冷却应返回真实冷却错误：%d %s", code, b)
	}
}

func TestCountOnceCanSwitchBeforeSend(t *testing.T) {
	testCountBusy(t, false, true)
}

func TestCountBusyUsesLocalBeforeNextStage(t *testing.T)  { testCountBusy(t, true, true) }
func TestCountBusyUsesLocalWithoutNextStage(t *testing.T) { testCountBusy(t, true, false) }

// 第一个请求实际占住 A；第二个请求必须在 A 释放前完成。B 是本地计数号，C 为可选的上游计数号。
func testCountBusy(t *testing.T, local, second bool) {
	t.Helper()
	accts := []apiAccount{{id: "a", auth: account.AuthAPIKey}}
	if second {
		accts = append(accts, apiAccount{id: "c", auth: account.AuthAPIKey, key: "second-key"})
	}
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", count_tokens: upstream, models: [m]}`, "", accts...)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
		_, _ = w.Write([]byte(`{"input_tokens":11}`))
	}))
	defer gate.Close()
	defer close(release)
	ctx := context.Background()
	must(t, e.gw.Store.SetAccountMaxConcurrency(ctx, "a", 1))
	must(t, e.gw.Store.UpdateAccount(ctx, "a", store.AccountChange{BaseURL: &gate.URL}))
	target := func(id string) store.RoutingTarget {
		return store.RoutingTarget{Type: store.RoutingAccount, TargetID: id}
	}
	rule := &store.RoutingRule{Pattern: "m", Strategy: store.RoutingFillFirst, Enabled: true, Stages: []store.RoutingStage{{Targets: []store.RoutingTarget{target("a")}}}}
	if local {
		must(t, e.gw.Store.AddAccount(ctx, store.Account{ID: "b", Platform: "deepseek", Auth: account.AuthAPIKey, Format: "responses", Enabled: true, Options: `models: [local-model]
model_map: {m: local-model}
system_prompt: {prepend: [local-count-prompt]}`}, store.Credential{AccessToken: "test-key", State: store.StateOK}))
		rule.Stages[0].Targets = append(rule.Stages[0].Targets, target("b"))
		if second {
			rule.Stages = append(rule.Stages, store.RoutingStage{Targets: []store.RoutingTarget{target("c")}})
		}
	} else {
		rule.Stages[0].Targets = append(rule.Stages[0].Targets, target("c"))
	}
	must(t, e.gw.Store.SaveRoutingRule(ctx, rule))
	const body = `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	done := make(chan int, 1)
	go func() { code, _ := postCount(t, e.srv.URL, body); done <- code }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("A 未收到计数请求")
	}
	type result struct {
		code int
		body string
	}
	reply := make(chan result, 1)
	go func() { code, b := postCount(t, e.srv.URL, body); reply <- result{code, b} }()
	var got result
	select {
	case got = <-reply:
	case <-time.After(2 * time.Second):
		t.Fatal("不能排队等 A，应立即使用同阶段备选")
	}
	code, b := got.code, got.body
	if local {
		var v struct {
			InputTokens int `json:"input_tokens"`
		}
		want, err := tokens.Count(&ir.Request{System: []ir.Block{{Text: ir.S("local-count-prompt")}}, Messages: []ir.Message{{Blocks: []ir.Block{{Text: ir.S("hi")}}}}})
		must(t, err)
		if code != 200 || json.Unmarshal([]byte(b), &v) != nil || v.InputTokens != want || len(e.fa.Requests()) != 0 {
			t.Fatalf("应在第一阶段本地计数：%d %s，链外请求 %d", code, b, len(e.fa.Requests()))
		}
	} else if code != 200 || b != `{"input_tokens":42}` || len(e.fa.Requests()) != 1 || e.fa.Requests()[0].Header.Get("X-Api-Key") != "second-key" {
		t.Fatalf("A 并发满时应发给同阶段备选一次：%d %s", code, b)
	}
	if local {
		deadline := time.Now().Add(2 * time.Second)
		for {
			rs, err := e.gw.Store.Requests(ctx, store.RequestQuery{Limit: 10})
			must(t, err)
			if len(rs) > 0 {
				if len(rs) != 1 || rs[0].Account != "" || rs[0].Model != "local-model" || rs[0].Attempts != 0 {
					t.Fatalf("本地计数应使用 B 的映射且不计上游尝试：%+v", rs)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("没有本地计数记录")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	release <- struct{}{}
	if code := <-done; code != 200 {
		t.Fatal(code)
	}
}
