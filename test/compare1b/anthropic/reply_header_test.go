package anthropic

import (
	"net/http"
	"strings"
	"testing"

	"rosetta/conv/anthropic"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/llm/ir"
)

// 回给客户端时去掉上游的身份头（step2-cc-headers）：anthropic-sub、anthropic-key 走 Claude 入口直通、数 token、Responses 入口转换时，
// 上游回复里的 request-id、anthropic-organization-id、anthropic-ratelimit-*、cf-ray 等都不到客户端；
// Content-Type、Cache-Control、Retry-After、Retry-After-Ms、X-Should-Retry 留着。头的值都是合成的。

// identityHeaders 是上游会带、客户端不该看到的头（样本 forwarded-upstream 里见过的名字，加上报告里列的 via、x-envoy-*、set-cookie）。
var identityHeaders = map[string]string{
	"Request-Id":                                       "req_011SYNTHETIC",
	"Anthropic-Organization-Id":                        "00000000-0000-4000-8000-000000000001",
	"Anthropic-Workspace-Id":                           "wrkspc_synthetic",
	"Anthropic-Organization-Type":                      "claude_max",
	"Anthropic-Ratelimit-Unified-Status":               "allowed",
	"Anthropic-Ratelimit-Unified-5h-Utilization":       "0.12",
	"Anthropic-Ratelimit-Unified-Reset":                "1790000000",
	"Anthropic-Ratelimit-Unified-Representative-Claim": "five_hour",
	"Anthropic-Ratelimit-Requests-Remaining":           "99",
	"Cf-Ray":                                           "0000000000000000-NRT",
	"Cf-Cache-Status":                                  "DYNAMIC",
	"Server":                                           "cloudflare",
	"Server-Timing":                                    "x-originResponse;dur=1",
	"Traceresponse":                                    "00-00000000000000000000000000000001-0000000000000001-01",
	"Via":                                              "1.1 google",
	"X-Envoy-Upstream-Service-Time":                    "5",
	"X-Request-Id":                                     "synthetic",
	"X-Upstream-Request-Id":                            "synthetic",
	"Set-Cookie":                                       "_cfuvid=synthetic; path=/",
	"Strict-Transport-Security":                        "max-age=31536000",
	"Content-Security-Policy":                          "default-src 'none'",
	"X-Robots-Tag":                                     "none",
	"Vary":                                             "Accept-Encoding",
}

// keptHeaders 是要留的头（Content-Type 由各样例自己给）。
var keptHeaders = map[string]string{
	"Cache-Control":  "no-cache",
	"Retry-After":    "3",
	"Retry-After-Ms": "3000",
	"X-Should-Retry": "false",
}

// withIdentity 给假上游的回复加上身份头和要留的头。
func withIdentity(r upReply) coretest.Reply {
	rep := tkReply(r)
	for k, v := range identityHeaders {
		rep.Header.Set(k, v)
	}
	for k, v := range keptHeaders {
		rep.Header.Set(k, v)
	}
	return rep
}

// checkNoIdentity 查客户端收到的回复头：身份头一个都没有；直通时要留的头都在、值不变。
func checkNoIdentity(raw bool) func(t *testing.T, r *coretest.AttemptResult) {
	return func(t *testing.T, r *coretest.AttemptResult) {
		t.Helper()
		for k := range r.Header {
			if _, bad := identityHeaders[http.CanonicalHeaderKey(k)]; bad {
				t.Errorf("客户端收到了上游的 %s", k)
			}
			if strings.HasPrefix(strings.ToLower(k), "anthropic-") {
				t.Errorf("客户端收到了上游的 %s", k)
			}
		}
		if r.Header.Get("Content-Type") == "" {
			t.Error("Content-Type 要留")
		}
		if !raw {
			return
		}
		for k, v := range keptHeaders {
			if got := r.Header.Get(k); got != v {
				t.Errorf("%s 要原样留：得到 %q", k, got)
			}
		}
	}
}

// replyHeaderCases 是要查的 7 种情况：Claude 入口流式、非流式、错误原样回；数 token 成功、出错；Responses 入口流式、出错。
func replyHeaderCases() []coretest.AttemptCase {
	cl, cs := claudeBody("claude-opus-4-6", false), claudeBody("claude-opus-4-6", true)
	rs := responsesBody("claude-opus-4-6", true)
	count := countBody("claude-opus-4-6")
	return []coretest.AttemptCase{
		{Name: "Claude 流式直通", EntryPath: "POST /v1/messages", Body: cs, Replies: []coretest.Reply{withIdentity(sseReply(claudeText))},
			Check: checkNoIdentity(true)},
		{Name: "Claude 非流式直通", EntryPath: "POST /v1/messages", Body: cl, Replies: []coretest.Reply{withIdentity(jsonReply(200, claudeMessage))},
			Check: checkNoIdentity(true)},
		{Name: "Claude 错误原样回", EntryPath: "POST /v1/messages", Body: cs, Replies: []coretest.Reply{withIdentity(jsonReply(400, badRequest))},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				want(t, r, 400, []byte(badRequest))
				checkNoIdentity(true)(t, r)
			}},
		{Name: "数 token", EntryPath: "POST /v1/messages/count_tokens", Body: count,
			Replies: []coretest.Reply{withIdentity(jsonReply(200, `{"input_tokens":7}`))}, Check: checkNoIdentity(true)},
		{Name: "数 token 错误", EntryPath: "POST /v1/messages/count_tokens", Body: count,
			Replies: []coretest.Reply{withIdentity(jsonReply(529, overloaded))},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				want(t, r, 529, []byte(overloaded))
				checkNoIdentity(true)(t, r)
			}},
		{Name: "Responses 流式转换", EntryPath: "POST /v1/responses", Body: rs, Replies: []coretest.Reply{withIdentity(sseReply(claudeRich))},
			Check: checkNoIdentity(false)},
		{Name: "Responses 错误", EntryPath: "POST /v1/responses", Body: rs, Replies: []coretest.Reply{withIdentity(jsonReply(400, badRequest))},
			Check: checkNoIdentity(false)},
	}
}

func TestSubReplyHeaders(t *testing.T) {
	t.Run("anthropic-sub", func(t *testing.T) { coretest.Attempt(t, entries, anthropic.Sub{}, subOpts, replyHeaderCases()) })
	t.Run("anthropic-key", func(t *testing.T) {
		coretest.Attempt(t, entries, core.Upstream[ir.Request, ir.Event](bearerKey{}), keyOpts, replyHeaderCases())
	})
}

// bearerKey 是 anthropic-key，只把鉴权槽 X-Api-Key 改名成 Authorization：testkit 的假凭据只给 Authorization。
// 这里只查回复头，鉴权头的名字不影响。
type bearerKey struct{ anthropic.Key }

func (k bearerKey) Build(in core.Input[ir.Request], a *core.Attempt) (*core.OutRequest, core.UpstreamReader[ir.Event], error) {
	out, rd, err := k.Key.Build(in, a)
	if err != nil {
		return nil, nil, err
	}
	h := make(core.Header, len(out.Header))
	copy(h, out.Header)
	for i := range h {
		if h[i].Name == "X-Api-Key" {
			h[i].Name = "Authorization"
		}
	}
	out.Header = h
	return out, rd, nil
}

func keyOpts(string) any {
	o := anthropic.KeyDefaults()
	if err := o.Validate(); err != nil {
		panic(err)
	}
	return &o
}
