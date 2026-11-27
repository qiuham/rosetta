package anthropic

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"rosetta/conv/anthropic"
	"rosetta/conv/deepseek"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/errtab"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// 一次尝试的合同（设计稿 5.2、8.4 coretest.Attempt）。testkit 的假凭据只给 Authorization，
// 所以这里跑用 Authorization 的 anthropic-sub 和 deepseek-responses；anthropic-key、deepseek-claude 的鉴权槽是 X-Api-Key，
// 它们和 anthropic-sub 共用同一段 build 代码，端到端对照（harness_test.go）跑过。

var entries = map[string]core.Entry[ir.Request, ir.Event]{
	"POST /v1/messages":              claude.Entry{},
	"POST /v1/messages/count_tokens": claude.Entry{Op: llm.OpCountTokens},
	"POST /v1/responses":             responses.Entry{},
}

func tkReply(r upReply) coretest.Reply {
	h := http.Header{}
	for _, kv := range r.header {
		h.Add(kv[0], kv[1])
	}
	return coretest.Reply{Status: r.status, Header: h, Body: r.body}
}

// subOpts 是带错误表的 anthropic-sub 选项：401 刷新凭据再试，529 换节点。
func subOpts(string) any {
	o := anthropic.SubDefaults()
	o.Errors = []errtab.Row{{Status: 401, Signal: "credential_invalid"}, {Code: "overloaded_error", Signal: "retry_other"}}
	if err := o.Validate(); err != nil {
		panic(err)
	}
	return &o
}

func want(t *testing.T, r *coretest.AttemptResult, status int, body []byte) {
	t.Helper()
	if r.Status != status || !bytes.Equal(r.Body, body) {
		t.Fatalf("状态 %d，回复体和期望不同（%d 字节）", r.Status, len(r.Body))
	}
}

// checkSubDirect：第 2 步起 anthropic-sub 照官方 Claude Code 组装（请求体不再原样：装成 claude -p，加 billing 块、thread 等）。
func checkSubDirect(t *testing.T, r *coretest.AttemptResult) {
	want(t, r, 200, []byte(claudeText))
	if u := r.Upstream[0]; !bytes.Contains(u.Body, []byte(`"x-anthropic-billing-header: cc_version=`)) ||
		!bytes.Contains(u.Body, []byte(`"thread":{"type":"create"}`)) || u.Path != "/n1/v1/messages" ||
		u.Header.Get("Authorization") != "Bearer test-n1" {
		t.Fatal("请求体要照官方组装、路径和鉴权头要对")
	}
}

func TestAttemptSub(t *testing.T) {
	cl, cs := claudeBody("claude-opus-4-6", false), claudeBody("claude-opus-4-6", true)
	coretest.Attempt(t, entries, anthropic.Sub{}, subOpts, []coretest.AttemptCase{
		{Name: "Claude 流式直通", EntryPath: "POST /v1/messages", Body: cs, Replies: []coretest.Reply{tkReply(sseReply(claudeText))},
			Check: checkSubDirect},
		{Name: "Claude 非流式直通", EntryPath: "POST /v1/messages", Body: cl, Replies: []coretest.Reply{tkReply(jsonReply(200, claudeMessage))},
			Check: func(t *testing.T, r *coretest.AttemptResult) { want(t, r, 200, []byte(claudeMessage)) }},
		{Name: "Responses 流式转换", EntryPath: "POST /v1/responses", Body: responsesBody("claude-opus-4-6", true), Replies: []coretest.Reply{tkReply(sseReply(claudeRich))},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				if r.Status != 200 || !strings.Contains(string(r.Body), "response.completed") || !strings.Contains(string(r.Upstream[0].Body), `"stream":true`) {
					t.Fatal("要转成 Responses 流，发给上游的是流式")
				}
			}},
		{Name: "Responses 非流式转换", EntryPath: "POST /v1/responses", Body: responsesBody("claude-opus-4-6", false), Replies: []coretest.Reply{tkReply(sseReply(claudeText))},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				if r.Status != 200 || !strings.HasPrefix(string(r.Body), `{"id":"resp_msg_01"`) {
					t.Fatalf("要拼成一条 Responses 回复：%d", r.Status)
				}
			}},
		{Name: "数 token 原样回", EntryPath: "POST /v1/messages/count_tokens", Body: countBody("claude-opus-4-6"),
			Replies: []coretest.Reply{tkReply(jsonReply(200, `{"input_tokens":7}`))},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				want(t, r, 200, []byte(`{"input_tokens":7}`))
				if r.Upstream[0].Path != "/n1/v1/messages/count_tokens" {
					t.Fatalf("路径 %s", r.Upstream[0].Path)
				}
			}},
		{Name: "数 token 不查错误表、不重试", EntryPath: "POST /v1/messages/count_tokens", Body: countBody("claude-opus-4-6"), Nodes: 2,
			Replies: []coretest.Reply{tkReply(jsonReply(529, overloaded))},
			Check:   func(t *testing.T, r *coretest.AttemptResult) { want(t, r, 529, []byte(overloaded)) }},
		{Name: "401 刷新后同节点再试", EntryPath: "POST /v1/messages", Body: cs,
			Replies: []coretest.Reply{tkReply(jsonReply(401, `{"type":"error","error":{"type":"authentication_error","message":"expired"}}`)), tkReply(sseReply(claudeText))},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				want(t, r, 200, []byte(claudeText))
				if len(r.Upstream) != 2 || r.Upstream[1].Node != "n1" {
					t.Fatal("要在同一个节点再试一次")
				}
			}},
		{Name: "流里过载换节点", EntryPath: "POST /v1/messages", Body: cs, Nodes: 2,
			Replies: []coretest.Reply{tkReply(sseReply(claudeErrEarly)), tkReply(sseReply(claudeText))},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				want(t, r, 200, []byte(claudeText))
				if len(r.Upstream) != 2 || r.Upstream[0].Node == r.Upstream[1].Node {
					t.Fatal("要换节点")
				}
			}},
		{Name: "错误表查不到就原样回", EntryPath: "POST /v1/messages", Body: cs, Nodes: 2,
			Replies: []coretest.Reply{tkReply(jsonReply(400, badRequest))},
			Check:   func(t *testing.T, r *coretest.AttemptResult) { want(t, r, 400, []byte(badRequest)) }},
		{Name: "截断回 502", EntryPath: "POST /v1/messages", Body: cs, Replies: []coretest.Reply{tkReply(sseReply(claudeCutEarly))},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				if r.Status != 502 {
					t.Fatalf("状态 %d", r.Status)
				}
			}},
	})
}

func TestAttemptDeepSeekResponses(t *testing.T) {
	opts := func(string) any {
		o := deepseek.ResponsesDefaults()
		o.Errors = []errtab.Row{{Status: 429, Signal: "retry_after"}}
		if err := o.Validate(); err != nil {
			panic(err)
		}
		return &o
	}
	streams := responsesStreams(t)
	rs := responsesBody("deepseek-chat", true)
	coretest.Attempt(t, entries, deepseek.Responses.Converter, opts, []coretest.AttemptCase{
		{Name: "Responses 流式直通", EntryPath: "POST /v1/responses", Body: rs, Replies: []coretest.Reply{tkReply(streams["text"])},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				want(t, r, 200, streams["text"].body)
				if u := r.Upstream[0]; !bytes.Equal(u.Body, rs) || u.Path != "/n1/responses" || u.Header.Get("Accept") != "text/event-stream" {
					t.Fatal("请求体要原样，路径、Accept 要对")
				}
			}},
		{Name: "Responses 非流式直通", EntryPath: "POST /v1/responses", Body: responsesBody("deepseek-chat", false),
			Replies: []coretest.Reply{tkReply(jsonReply(200, respWhole))},
			Check:   func(t *testing.T, r *coretest.AttemptResult) { want(t, r, 200, []byte(respWhole)) }},
		{Name: "Claude 流式转换", EntryPath: "POST /v1/messages", Body: claudeBody("deepseek-chat", true), Replies: []coretest.Reply{tkReply(streams["tool_call"])},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				if r.Status != 200 || !strings.Contains(string(r.Body), "event: message_stop") {
					t.Fatalf("要转成 Claude 流：%d", r.Status)
				}
			}},
		// Retry-After（3 秒）超过单次等待上限（1 秒）：step3 起不在同一节点干等，摘除它、换节点再试（以前是等 1 秒同节点再试）
		{Name: "429 按错误表再试", EntryPath: "POST /v1/responses", Body: rs, Nodes: 2,
			Replies: []coretest.Reply{tkReply(jsonReply(429, `{"error":{"type":"rate_limit_error","message":"slow"}}`)), tkReply(streams["text"])},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				want(t, r, 200, streams["text"].body)
				if len(r.Upstream) != 2 {
					t.Fatal("要再试一次")
				}
			}},
		{Name: "上游错误原样回", EntryPath: "POST /v1/responses", Body: rs, Replies: []coretest.Reply{tkReply(jsonReply(400, respErr))},
			Check: func(t *testing.T, r *coretest.AttemptResult) { want(t, r, 400, []byte(respErr)) }},
	})
}
