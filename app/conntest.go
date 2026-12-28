package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/auth"
	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/store"

	"rosetta/sdk/plugin"
)

// 测试连接（暂定名；管理接口 POST /api/accounts/{id}/test，admin/conntest.go）：在指定的号上发一条最小的请求，
// 当场看通不通。照 sub2api 的 TestAccountConnection（backend/internal/service/account_test_service.go:361）和
// CPA 网页的连通性测试（useConnectivityTest.ts:229-298：发 "Hi"、max_tokens 5）。
//
// 怎么发：和额度探测（probe.go）一样，应用层造一个中间格式的请求，用 core.Server.Send 在这个号上发——同一个插件组装、
// 同一个号的令牌、代理、TLS 档案、连接，不走路由挑号。请求是一条用户消息 "Hi"、max_tokens 5、流式，类别是主请求；
// 没带任何客户端的请求头，所以 Anthropic 插件照 claude -p 组装（和别的非 Claude Code 客户端发来的请求同一条路），
// OpenAI、Google、Compatible 插件按各自的官方写法组装。
//
// 错误怎么处理这个号：照 sub2api，测试的失败也改号的状态（account_test_service.go:613-619 Claude 403 标错误；
// 976-985 OpenAI 429 记限流、401 标错误）。这里不另写规则：Send 按插件的信号处理（冷却、停用），和真实请求一样，
// 结果里写一句发生了什么。成功不撤冷却（sub2api 的 Claude、OpenAI 测试成功也不清状态）。
//
// 记录：测试请求记进请求记录，标成测试（store.RequestRecord.Test）；统计照常算（用户 11-27 定）。

// testTimeout 是一次测试最多等多久。
const testTimeout = time.Minute

// testReplyRunes 是结果里回复最多留几个字。
const testReplyRunes = 200

// TestAccount 在号 id 上发一条测试请求（见上）。model 空时用号清单里第一个能用的模型。
// 号不存在返回包了 store.ErrNotFound 的错误；停用了、不在快照里、没有能用的模型返回包了 admin.ErrCannotTest 的错误。
// 上游不通不算错误：结果的 OK 为假，写状态码、错误原文和怎么处理。
func (g *Gateway) TestAccount(ctx context.Context, id, model string) (admin.TestResult, error) {
	accts, err := g.Store.Accounts(ctx)
	if err != nil {
		return admin.TestResult{}, err
	}
	i := slices.IndexFunc(accts, func(a store.Account) bool { return a.ID == id })
	switch {
	case i < 0:
		return admin.TestResult{}, fmt.Errorf("号 %s：%w", id, store.ErrNotFound)
	case !accts[i].Enabled && !accts[i].Paused():
		return admin.TestResult{}, fmt.Errorf("%w：号 %s 被上游停用了，启用后再测", admin.ErrCannotTest, id)
	}
	g.catchUp(g.Rosters.Current(ctx)) // 刚加、刚改的号先进快照
	var info nodeInfo
	ok := false
	if m := g.nodes.Load(); m != nil {
		info, ok = (*m)[id]
	}
	if !ok {
		return admin.TestResult{}, fmt.Errorf("%w：号 %s 的设置不对，详情见 rosetta 日志", admin.ErrCannotTest, id)
	}
	if model = strings.TrimSpace(model); model == "" {
		if model = g.testModel(info); model == "" {
			return admin.TestResult{}, fmt.Errorf("%w：号 %s 还没有模型清单，选一个模型再测", admin.ErrCannotTest, id)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	w := &testWriter{now: g.now}
	start := g.now()
	res, sendErr := g.Core.Send(ctx, core.Side[ir.Request, ir.Event]{Node: id, Mid: testRequest(model), Class: llm.ClassMain,
		Caller: core.Caller{Name: "test"}, RouteKey: model, Writer: w})
	if errors.Is(sendErr, core.ErrNoNode) {
		return admin.TestResult{}, fmt.Errorf("%w：账号 %s 不可用", admin.ErrCannotTest, id)
	}
	total := g.now().Sub(start)
	out := admin.TestResult{OK: sendErr == nil, Model: model, Status: res.Status, TotalMS: total.Milliseconds(), Reply: w.reply(),
		Usage: tokensOf(res.Usage), RequestID: res.RequestID}
	if !w.first.IsZero() {
		ms := w.first.Sub(start).Milliseconds()
		out.FirstMS = &ms
	}
	if sendErr != nil {
		out.Error = g.scrub(ctx, id, sendErr.Error())
		if out.Error == "" {
			out.Error = fmt.Sprintf("%s 内没回完", roughly(testTimeout))
		}
		out.Action = testAction(res.Signal, info.acct.Auth == account.AuthAPIKey, g.now())
	}
	mapped := model
	if c, ok := info.node.Opts.(interface{ CommonOptions() *llm.Common }); ok {
		mapped = c.CommonOptions().MapModel(model)
	}
	g.recorder.Record(store.RequestRecord{At: start, RequestID: res.RequestID, Model: mapped, Plugin: info.acct.Plugin, Platform: info.acct.Platform, Account: id,
		Attempts: 1, Status: res.Status, StreamFailed: sendErr != nil && !w.first.IsZero(), Millis: out.TotalMS, Tokens: out.Usage, Test: true})
	return out, nil
}

// testRequest 是测试请求的中间格式：一条用户消息 "Hi"，max_tokens 5，流式（照 CPA 的连通性测试）。
func testRequest(model string) *ir.Request {
	return &ir.Request{Model: model, MaxTokens: 5, Stream: true,
		Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("Hi")}}}}}
}

// testModel 是号默认测的模型：模型清单里第一个这个号接的；没有清单时用模型白名单里第一个不带通配的。都没有时返回空串。
func (g *Gateway) testModel(info nodeInfo) string {
	listed, _ := g.Catalog.AccountModels(info.acct)
	for _, m := range listed {
		if info.node.Accepts(m) {
			return m
		}
	}
	if c, ok := info.node.Opts.(interface{ CommonOptions() *llm.Common }); ok {
		for _, p := range c.CommonOptions().Models {
			if !strings.ContainsAny(p, "*?[") {
				return p
			}
		}
	}
	return ""
}

// testAction 说这个错误怎么处理这个号。冷却、停用 Send 已经按插件的信号做了；凭据被拒（credential_invalid）Send 只试一次、
// 不刷新，写真实请求会怎么做：订阅号先刷新令牌再试；API key 不能刷新，冷却 8 天（auth.BrokenFor，auth/auth.go:170-171）。
// 例：“冷却中 · 11-26 14:20 恢复，约 30 分钟”“账号被封禁：已停用，需人工处理”。
func testAction(sig core.Signal, apikey bool, now time.Time) string {
	if sig.Kind == plugin.KindDisabled {
		return "账号被封禁：已停用，需人工处理"
	}
	if !sig.EjectUntil.IsZero() {
		return fmt.Sprintf("冷却中 · %s 恢复，约 %s", sig.EjectUntil.In(beijing).Format("01-02 15:04"), roughly(sig.EjectUntil.Sub(now)))
	}
	switch {
	case sig.CredentialInvalid && apikey:
		return fmt.Sprintf("API Key 被拒：将冷却 %s", roughly(auth.BrokenFor))
	case sig.CredentialInvalid:
		return "令牌被拒：将刷新令牌后重试"
	case sig.Then == core.RetryOther:
		return "不冷却：将切换账号重试"
	case sig.Then == core.RetrySame:
		return "不冷却：将使用此账号重试"
	}
	return "不处理"
}

// scrub 把错误文字里这个号的令牌、key 换成 ***（上游的错误一般不带令牌；万一带了也不回给网页）。
func (g *Gateway) scrub(ctx context.Context, id, msg string) string {
	c, err := g.Store.Credential(ctx, id)
	if err != nil {
		return msg
	}
	for _, s := range []string{c.AccessToken, c.RefreshToken} {
		if len(s) >= 8 {
			msg = strings.ReplaceAll(msg, s, "***")
		}
	}
	return msg
}

// testWriter 收测试请求的回复：攒文字，记第一个内容到的时刻。
type testWriter struct {
	now   func() time.Time
	first time.Time
	text  strings.Builder
}

func (w *testWriter) Head(core.Out, int, core.Header) error { return nil }
func (w *testWriter) Write(_ core.Out, evs []ir.Event) error {
	for _, e := range evs {
		if w.first.IsZero() && (e.Kind == ir.EvBlockStart || e.Kind == ir.EvBlockDelta) {
			w.first = w.now()
		}
		if e.Kind == ir.EvBlockDelta && w.text.Len() < testReplyRunes*4 {
			w.text.WriteString(e.Delta.Text)
		}
	}
	return nil
}
func (w *testWriter) WriteRaw(core.Out, core.RawEvent) error   { return nil }
func (w *testWriter) Fail(core.Out, core.Failure) error        { return nil }
func (w *testWriter) StreamError(core.Out, core.Failure) error { return nil }
func (w *testWriter) Finish(core.Out) error                    { return nil }

// reply 是回复的前 200 个字。
func (w *testWriter) reply() string {
	r := []rune(w.text.String())
	if len(r) > testReplyRunes {
		r = r[:testReplyRunes]
	}
	return string(r)
}
