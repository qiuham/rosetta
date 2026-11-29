package app_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/store"
	"rosetta/testsupport/fakeag"
	"rosetta/testsupport/fakeapi"
	"rosetta/testsupport/fakecodex"

	"rosetta/testsupport/pluginids"
)

// 测试连接（Gateway.TestAccount，管理接口 POST /admin/api/accounts/{id}/test 调它）：4 个插件各测一次通、一次不通（假上游）。
// 通：回复的文字、首字耗时、token 数都有；不通：状态码、错误原文、这个错误怎么处理这个号（和真实请求一样按插件的信号）。
// 测试请求记进请求记录、标成测试，统计照常算。

// testOK 查通的结果：回复是 want，有首字耗时、token 数、请求编号。
func testOK(t *testing.T, res admin.TestResult, err error, want string) {
	t.Helper()
	if err != nil || !res.OK || res.Status != 200 || res.Reply != want || res.FirstMS == nil || res.Usage == nil || res.RequestID == "" ||
		res.Error != "" || res.Action != "" {
		t.Fatalf("要通：%+v %v", res, err)
	}
}

// testFailed 查不通的结果：状态码 status，错误原文里有 msg，怎么处理里有 action。
func testFailed(t *testing.T, res admin.TestResult, err error, status int, msg, action string) {
	t.Helper()
	if err != nil || res.OK || res.Status != status || !strings.Contains(res.Error, msg) || !strings.Contains(res.Action, action) {
		t.Fatalf("要不通（%d、%q、%q）：%+v %v", status, msg, action, res, err)
	}
}

// testRecords 等请求记录里有 n 条测试请求，都标成测试、都是号 id 的；默认的查询、计数里一条都没有。
func testRecords(t *testing.T, st store.Store, id string, n int) {
	t.Helper()
	ctx := context.Background()
	var rows []store.RequestRecord
	for deadline := time.Now().Add(5 * time.Second); len(rows) < n; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("请求记录里只有 %d 条测试请求，要 %d 条", len(rows), n)
		}
		var err error
		if rows, err = st.Requests(ctx, store.RequestQuery{RequestFilter: store.RequestFilter{Account: id}, Limit: 50}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range rows {
		if !r.Test || r.Key != "" || r.Attempts != 1 {
			t.Fatalf("要标成测试：%+v", r)
		}
	}
	cs, err := st.CountRequests(ctx, store.RequestCountQuery{RequestFilter: store.RequestFilter{Account: id}})
	must(t, err)
	total := 0
	for _, c := range cs {
		total += c.N
	}
	if total != len(rows) {
		t.Fatalf("测试请求照常计数：查到 %d 行，计数 %d", len(rows), total)
	}
}

// newConnAnthropic 建 Anthropic 的环境：key 号 ak01、订阅号 cc01。
func newConnAnthropic(t *testing.T) *apiEnv {
	return newAPIEnv(t, `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token"}`, errOpts,
		apiAccount{id: "ak01", auth: account.AuthAPIKey}, apiAccount{id: "cc01", auth: account.AuthOAuth})
}

// Anthropic 通：key 号默认测清单里第一个模型（没有清单又没写模型时不能测），上游收到 "Hi"、max_tokens 5；
// 订阅号照官方 Claude Code（claude -p）组装。
func TestConnTestAnthropic(t *testing.T) {
	e := newConnAnthropic(t)
	ctx := context.Background()
	if _, err := e.gw.TestAccount(ctx, "ak01", ""); !errors.Is(err, admin.ErrCannotTest) {
		t.Fatalf("没有清单又没写模型：%v", err)
	}
	e.fa.SetModels(10, "claude-t1", "claude-t2")
	if _, err := e.gw.Catalog.Sync(ctx, pluginids.Anthropic); err != nil {
		t.Fatal(err)
	}
	res, err := e.gw.TestAccount(ctx, "ak01", "")
	testOK(t, res, err, "你好")
	if res.Model != "claude-t1" || *res.Usage != (store.Tokens{Input: 12, Output: 5}) {
		t.Fatalf("默认模型、用量：%+v %+v", res, res.Usage)
	}
	up := e.models("/v1/messages")
	if len(up) != 1 || up[0].Header.Get("X-Api-Key") != "test-api-key" || !strings.Contains(string(up[0].Body), `"max_tokens":5`) ||
		!strings.Contains(string(up[0].Body), `"text":"Hi"`) || !strings.Contains(string(up[0].Body), `"model":"claude-t1"`) {
		t.Fatalf("上游收到：%v", up)
	}
	res, err = e.gw.TestAccount(ctx, "cc01", "claude-t2")
	testOK(t, res, err, "你好")
	up = e.models("/v1/messages")
	if r := up[1]; r.Header.Get("Authorization") != "Bearer test-oauth-access-0" || !strings.HasPrefix(r.Header.Get("User-Agent"), "claude-cli/2.1.331 ") ||
		!strings.Contains(string(r.Body), "x-anthropic-billing-header") {
		t.Fatalf("订阅号要照官方组装：%v %s", r.Header, r.Body)
	}
}

// 号不存在、被上游停用了时不能测。
func TestConnTestRefused(t *testing.T) {
	e := newConnAnthropic(t)
	ctx := context.Background()
	if _, err := e.gw.TestAccount(ctx, "nope", "claude-t1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的号：%v", err)
	}
	must(t, e.gw.Store.SetAccountEnabled(ctx, "cc01", false, "disable: TOS_VIOLATION"))
	if _, err := e.gw.TestAccount(ctx, "cc01", "claude-t1"); !errors.Is(err, admin.ErrCannotTest) || !strings.Contains(err.Error(), "停用") {
		t.Fatalf("停用的号：%v", err)
	}
}

// Anthropic 不通：上游回 403 时照错误表冷却这个号 30 分钟（冷却记录里真有）；401 时写真实请求会怎么做。
func TestConnTestAnthropicFailed(t *testing.T) {
	e := newConnAnthropic(t)
	ctx := context.Background()
	e.fa.Push(fakeapi.ClaudeError(http.StatusForbidden, "permission_error", "not allowed here"))
	res, err := e.gw.TestAccount(ctx, "ak01", "claude-t1")
	testFailed(t, res, err, 403, "not allowed here", "冷却中 · ")
	if !strings.Contains(res.Action, "约 30 分钟") {
		t.Fatalf("冷却多久：%s", res.Action)
	}
	cooled := false
	for _, cd := range e.gw.Pool.Active() {
		cooled = cooled || cd.Account == "ak01"
	}
	if !cooled {
		t.Fatal("测试的失败要和真实请求一样冷却这个号")
	}
	e.fa.Push(fakeapi.Unauthorized()) // key 被拒：Send 不刷新，写真实请求会怎么做
	res, err = e.gw.TestAccount(ctx, "ak01", "claude-t1")
	testFailed(t, res, err, 401, "invalid x-api-key", "API Key 被拒：将冷却 8 天")
	testRecords(t, e.gw.Store, "ak01", 2)
}

// OpenAI：指定的号不走路由（连测 3 次 cx02，上游收到的都是 cx02 的令牌，cx01 一次都没用）；上游回额度用完时冷却到重置时刻。
func TestConnTestOpenAI(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	ctx := context.Background()
	for i := range 3 {
		e.fc.Push(fakecodex.Text("r"+string(rune('1'+i)), "你好"))
		res, err := e.gw.TestAccount(ctx, "cx02", "gpt-6.1-sol")
		testOK(t, res, err, "你好")
	}
	rs := e.responses()
	if len(rs) != 3 {
		t.Fatalf("上游收到 %d 个请求", len(rs))
	}
	for _, r := range rs {
		bearer(t, r, "test-access-cx02")
	}
	e.fc.Push(fakecodex.UsageLimit(http.StatusTooManyRequests, time.Now().Add(2*time.Hour), 0))
	res, err := e.gw.TestAccount(ctx, "cx02", "gpt-6.1-sol")
	testFailed(t, res, err, 429, "usage limit", "冷却中 · ")
	testRecords(t, e.gw.Store, "cx02", 4)
}

// Google：上游回文字时通；回 403 TOS_VIOLATION 时照错误表停用这个号（要人工处理）。
func TestConnTestGoogle(t *testing.T) {
	e := newAGEnv(t, "proj-1")
	ctx := context.Background()
	e.fa.Push(fakeag.Text("你好"))
	res, err := e.gw.TestAccount(ctx, "ag01", "gemini-4-neon-high")
	testOK(t, res, err, "你好")
	if n := len(e.fa.Calls("streamGenerateContent")); n != 1 {
		t.Fatalf("上游收到 %d 个对话请求", n)
	}
	e.fa.Push(fakeag.GoogleError(http.StatusForbidden, "PERMISSION_DENIED", "banned",
		`[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TOS_VIOLATION"}]`))
	res, err = e.gw.TestAccount(ctx, "ag01", "gemini-4-neon-high")
	testFailed(t, res, err, 403, "banned", "已停用，需人工处理")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		accts, err := e.gw.Store.Accounts(ctx)
		must(t, err)
		if !accts[0].Enabled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("号要停用")
		}
	}
	testRecords(t, e.gw.Store, "ag01", 2)
}

// Compatible（chat 格式）：通；上游回 429、错误表没写这一行时不处理这个号。
func TestConnTestCompatible(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}/v1", models: ["kimi-*"]}`, "",
		apiAccount{id: "km01", auth: account.AuthAPIKey, format: "chat"})
	ctx := context.Background()
	res, err := e.gw.TestAccount(ctx, "km01", "kimi-k2")
	testOK(t, res, err, "你好")
	if r := e.models("/chat/completions"); len(r) != 1 || r[0].Header.Get("Authorization") != "Bearer test-api-key" ||
		!strings.Contains(string(r[0].Body), `"content":"Hi"`) {
		t.Fatalf("上游收到：%v", r)
	}
	e.fa.Push(fakeapi.Reply{Status: 429, Body: `{"error":{"message":"slow down","type":"rate_limit_reached_error"}}`})
	res, err = e.gw.TestAccount(ctx, "km01", "kimi-k2")
	testFailed(t, res, err, 429, "slow down", "不处理")
	testRecords(t, e.gw.Store, "km01", 2)
}
