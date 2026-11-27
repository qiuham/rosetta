package anthropic

import (
	"bufio"
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// 合成的对照输入。都是手写的，不含真实抓包。

// claudeHeaders 是 Claude Code 样子的请求头（合成的）：两条 anthropic-beta、Claude Code 的指纹头、要按 pass_headers 转的头。
var claudeHeaders = [][2]string{
	{"Content-Type", "application/json"},
	{"X-Api-Key", clientKey},
	{"Anthropic-Version", "2023-06-01"},
	{"Anthropic-Beta", "claude-code-20250219,interleaved-thinking-2025-05-14"},
	{"Anthropic-Beta", "context-1m-2025-08-07"},
	{"User-Agent", "claude-cli/2.1.330 (external, cli)"},
	{"X-App", "cli"},
	{"X-Stainless-Lang", "js-client"},
	{"X-Stainless-Package-Version", "0.128.0"},
	{"X-Claude-Code-Session-Id", "sess-e2e-1"},
	{"X-Trace-Id", "tr-1"},
	{"X-Trace-Span", "sp-1"},
	{"Accept", "application/json"},
	{"Accept-Language", "zh-CN"},
	{"X-Other", "not-forwarded"},
}

// responsesHeaders 是 Codex 样子的请求头（合成的）。
var responsesHeaders = [][2]string{
	{"Content-Type", "application/json"},
	{"Authorization", "Bearer " + clientKey},
	{"User-Agent", "codex_cli_rs/0.165.0 (Ubuntu 22.4.0; x86_64) xterm-256color"},
	{"Originator", "codex_cli_rs"},
	{"Session_id", "s-resp-1"},
	{"X-Trace-Id", "tr-2"},
	{"Anthropic-Beta", "from-responses-client"},
	{"Accept", "text/event-stream"},
}

func claudeBody(model string, stream bool) []byte {
	s := "false"
	if stream {
		s = "true"
	}
	return []byte(`{"model":"` + model + `","max_tokens":32000,"stream":` + s + `,"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."}],` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"你好"}]}],"metadata":{"user_id":"user_test"}}`)
}

func responsesBody(model string, stream bool) []byte {
	s := "false"
	if stream {
		s = "true"
	}
	return []byte(`{"model":"` + model + `","stream":` + s + `,"instructions":"回答要短。","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"北京天气？"}]},` +
		`{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"上海\"}"},{"type":"function_call_output","call_id":"call_1","output":"晴"}],` +
		`"tools":[{"type":"function","name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}],` +
		`"tool_choice":"auto","reasoning":{"effort":"high","summary":"auto"},"max_output_tokens":2000,"prompt_cache_key":"pck-1","store":false}`)
}

func countBody(model string) []byte {
	return []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"数一数"}],"system":"sys"}`)
}

// ---- 假上游的回复 ----

func sseReply(s string) upReply {
	return upReply{status: 200, header: [][2]string{{"Content-Type", "text/event-stream"}, {"Request-Id", "req_up_1"}, {"Cache-Control", "no-cache"}}, body: []byte(s)}
}

func jsonReply(status int, s string) upReply {
	return upReply{status: status, header: [][2]string{{"Content-Type", "application/json"}, {"Request-Id", "req_up_2"},
		{"Anthropic-Ratelimit-Requests-Remaining", "99"}, {"Retry-After", "3"}}, body: []byte(s)}
}

func ev(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }

const msgStart = `{"type":"message_start","message":{"id":"msg_01","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"cache_read_input_tokens":3,"output_tokens":1}}}`

var (
	textBlock = ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		ev("ping", `{"type": "ping"}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你好"}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"，世界"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
	msgEnd = ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`) +
		ev("message_stop", `{"type":"message_stop"}`)

	claudeText = ev("message_start", msgStart) + textBlock + msgEnd

	// claudeRich：思考（带签名）、redacted_thinking、文字、工具调用、服务端工具（opaque）。
	claudeRich = ev("message_start", msgStart) +
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"想一想"}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqQBCgIYAhIM"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		ev("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"EmwKAhgBEgy"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":1}`) +
		ev("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"我查一下。"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":2}`) +
		ev("content_block_start", `{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"toolu_01","name":"get_weather","input":{}}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"\"北京\"}"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":3}`) +
		ev("content_block_start", `{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"toolu_02","name":"get_weather","input":{"city":"上海"}}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":4}`) +
		ev("content_block_start", `{"type":"content_block_start","index":5,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"x"}}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":5}`) +
		ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"input_tokens":20,"output_tokens":40}}`) +
		ev("message_stop", `{"type":"message_stop"}`)

	overloaded     = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	claudeErrEarly = ev("message_start", msgStart) + ev("error", overloaded)
	claudeErrLate  = ev("message_start", msgStart) + textBlock + ev("error", overloaded)
	claudeCutLate  = ev("message_start", msgStart) + textBlock
	claudeCutEarly = ev("message_start", msgStart) + ev("ping", `{"type": "ping"}`)
	claudeEmpty    = ev("message_start", msgStart) + msgEnd
	claudeUnknown  = ev("message_start", msgStart) + ev("future_event", `{"type":"future_event","x":1}`) + textBlock + msgEnd
	claudeMaxTok   = ev("message_start", msgStart) + textBlock +
		ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null},"usage":{"output_tokens":5}}`) +
		ev("message_stop", `{"type":"message_stop"}`)

	claudeMessage      = `{"id":"msg_02","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"你好"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":5}}`
	claudeMessageEmpty = `{"id":"msg_03","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":0}}`
	badRequest         = `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 必须大于 0"},"request_id":"req_x"}`
	rateLimited        = `{"type":"error","error":{"type":"rate_limit_error","message":"Number of request tokens has exceeded your per-minute rate limit"}}`
)

// claudeReplies 是 Claude 格式上游的回复：名字 → 回复。流式的给流式客户端，整包的给非流式客户端，错误两边都给。
func claudeStreams() map[string]upReply {
	return map[string]upReply{
		"text": sseReply(claudeText), "rich": sseReply(claudeRich), "err-early": sseReply(claudeErrEarly), "err-late": sseReply(claudeErrLate),
		"cut-late": sseReply(claudeCutLate), "cut-early": sseReply(claudeCutEarly), "empty": sseReply(claudeEmpty),
		"unknown-event": sseReply(claudeUnknown), "max-tokens": sseReply(claudeMaxTok),
	}
}

func claudeWholes() map[string]upReply {
	return map[string]upReply{
		"message": jsonReply(200, claudeMessage), "message-empty": jsonReply(200, claudeMessageEmpty),
		"error-body-200": jsonReply(200, overloaded),
	}
}

func errorReplies() map[string]upReply {
	return map[string]upReply{
		"400": jsonReply(400, badRequest), "429": jsonReply(429, rateLimited), "529": jsonReply(529, overloaded),
		"500-text":  {status: 500, header: [][2]string{{"Content-Type", "text/plain"}}, body: []byte("upstream exploded")},
		"401-empty": {status: 401, header: [][2]string{{"Content-Type", "application/json"}}},
	}
}

// responsesStreams 读 testdata/responses/stream 里的（从旧 codec/responses/testdata 搬来）合成 Responses 流，再加几条。
func responsesStreams(t testing.TB) map[string]upReply {
	out := map[string]upReply{}
	files, err := filepath.Glob("testdata/responses/stream/*.sse")
	if err != nil || len(files) == 0 {
		t.Fatalf("找不到 Responses 流样例：%v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[strings.TrimSuffix(filepath.Base(f), ".sse")] = sseReply(string(b))
		if bytes.Contains(b, []byte("response.completed")) {
			cut := b[:bytes.LastIndex(b, []byte("event: response.completed"))]
			out[strings.TrimSuffix(filepath.Base(f), ".sse")+"-cut"] = sseReply(string(cut))
		}
	}
	return out
}

const (
	respWhole      = `{"id":"resp_w1","object":"response","created_at":1763600000,"status":"completed","model":"deepseek-chat","output":[{"id":"msg_w1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"你好","annotations":[]}]}],"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`
	respWholeEmpty = `{"id":"resp_w2","object":"response","created_at":1763600000,"status":"completed","model":"deepseek-chat","output":[]}`
	respWholeFail  = `{"id":"resp_w3","object":"response","created_at":1763600000,"status":"failed","model":"deepseek-chat","output":[],"error":{"code":"server_error","message":"boom"}}`
	respErr        = `{"error":{"message":"Invalid model","type":"invalid_request_error","code":"model_not_found","param":"model"}}`
)

func responsesWholes() map[string]upReply {
	return map[string]upReply{"whole": jsonReply(200, respWhole), "whole-empty": jsonReply(200, respWholeEmpty), "whole-failed": jsonReply(200, respWholeFail)}
}

func responsesErrors() map[string]upReply {
	return map[string]upReply{"400": jsonReply(400, respErr), "429": jsonReply(429, `{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit_exceeded"}}`),
		"503-text": {status: 503, header: [][2]string{{"Content-Type", "text/plain"}}, body: []byte("busy")}}
}

func sorted(m map[string]upReply) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func streamWord(s bool) string {
	if s {
		return "stream"
	}
	return "nonstream"
}

// synthCases 是全部合成样例。
func synthCases(t testing.TB) []tcase {
	var out []tcase
	add := func(v variant, entry string, stream bool, reqs clientReq, replies map[string]upReply) {
		for _, k := range sorted(replies) {
			g := entry + "/" + v.login.name + "/" + streamWord(stream)
			if entry == "count" {
				g = entry + "/" + v.login.name
			}
			out = append(out, tcase{name: v.id() + "/" + entry + "/" + streamWord(stream) + "/" + k, group: g, v: v, req: reqs, reply: replies[k]})
		}
	}
	merge := func(ms ...map[string]upReply) map[string]upReply {
		out := map[string]upReply{}
		for _, m := range ms {
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}
	for _, l := range logins {
		for hi, hv := range headerVariants {
			v := variant{login: l, headerOpts: hv}
			cl := func(stream bool) clientReq {
				return clientReq{path: "/v1/messages?beta=true", header: claudeHeaders, body: claudeBody(l.model, stream)}
			}
			rs := func(stream bool) clientReq {
				return clientReq{path: "/v1/responses", header: responsesHeaders, body: responsesBody(l.model, stream)}
			}
			full := hi == 0 // 请求头选项的变体只跑几个代表样例
			if l.format == "claude" {
				if full {
					add(v, "claude", true, cl(true), merge(claudeStreams(), errorReplies()))
					add(v, "claude", false, cl(false), merge(claudeWholes(), errorReplies()))
					add(v, "responses", true, rs(true), merge(claudeStreams(), errorReplies()))
					add(v, "responses", false, rs(false), merge(claudeStreams(), errorReplies()))
					add(v, "count", false, clientReq{path: "/v1/messages/count_tokens?beta=true", header: claudeHeaders, body: countBody(l.model)},
						map[string]upReply{"200": jsonReply(200, `{"input_tokens":1234}`), "400": jsonReply(400, badRequest),
							"500-text": {status: 500, header: [][2]string{{"Content-Type", "text/plain"}}, body: []byte("upstream exploded")}})
				} else {
					add(v, "claude", true, cl(true), map[string]upReply{"text": sseReply(claudeText)})
					add(v, "claude", false, cl(false), map[string]upReply{"message": jsonReply(200, claudeMessage)})
					add(v, "responses", true, rs(true), map[string]upReply{"text": sseReply(claudeText)})
					add(v, "count", false, clientReq{path: "/v1/messages/count_tokens", header: claudeHeaders, body: countBody(l.model)},
						map[string]upReply{"200": jsonReply(200, `{"input_tokens":1234}`)})
				}
				continue
			}
			if full {
				add(v, "claude", true, cl(true), merge(responsesStreams(t), responsesErrors()))
				add(v, "claude", false, cl(false), merge(responsesStreams(t), responsesErrors()))
				add(v, "responses", true, rs(true), merge(responsesStreams(t), responsesErrors()))
				add(v, "responses", false, rs(false), merge(responsesWholes(), responsesErrors()))
			} else {
				add(v, "claude", true, cl(true), map[string]upReply{"text": responsesStreams(t)["text"]})
				add(v, "responses", true, rs(true), map[string]upReply{"text": responsesStreams(t)["text"]})
				add(v, "responses", false, rs(false), map[string]upReply{"whole": jsonReply(200, respWhole)})
			}
		}
	}
	return out
}

// ---- 真实抓包（只在本机有） ----

// privateCases 是真实抓包的样例：Claude Code 发给 rosetta 的 60 个请求体（testdata/private/cap），
// 发给三种 Claude 格式上游（直通，回真实的 Claude 流 live/claude1.sse）和 deepseek-responses（转换）；
// Codex 命令行的 4 个 Responses 请求（codex-official），发给四种上游。没有抓包时返回 nil。
func privateCases(t testing.TB) []tcase {
	caps, _ := filepath.Glob(privateRoot + "/cap/req*.json")
	if len(caps) == 0 {
		return nil
	}
	sort.Strings(caps)
	var out []tcase
	plain := headerVariants[0]
	claudeSSE := readPrivate(t, "live/claude1.sse")
	respSSE, err := os.ReadFile("testdata/responses/stream/tool_call.sse")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range logins {
		v := variant{login: l, headerOpts: plain}
		rep := sseReply(string(claudeSSE))
		if l.format == "responses" {
			rep = sseReply(string(respSSE))
		}
		for _, f := range caps {
			body := readPrivate(t, strings.TrimPrefix(f, privateRoot+"/"))
			name := strings.TrimSuffix(filepath.Base(f), ".json")
			out = append(out, tcase{name: v.id() + "/cap/" + name, group: "claude/" + l.name + "/stream", v: v, hash: true,
				req: clientReq{path: "/v1/messages?beta=true", header: claudeHeaders, body: body}, reply: rep})
		}
		for _, h := range codexCaptures(t) {
			out = append(out, tcase{name: v.id() + "/codex/" + h.name, group: "responses/" + l.name + "/stream", v: v, hash: true,
				req: clientReq{path: "/v1/responses", header: h.header, body: h.body}, reply: rep})
		}
		if l.format != "claude" {
			continue
		}
		// 真实的 Claude 流走转换路（Responses 入口），流式和非流式。
		for _, f := range []string{"live/claude1.sse", "live-ag/claude1.sse"} {
			r := sseReply(string(readPrivate(t, f)))
			for _, stream := range []bool{true, false} {
				out = append(out, tcase{name: v.id() + "/live/" + f + "/" + streamWord(stream), group: "responses/" + l.name + "/" + streamWord(stream),
					v: v, hash: true, req: clientReq{path: "/v1/responses", header: responsesHeaders, body: responsesBody(l.model, stream)}, reply: r})
			}
		}
	}
	return out
}

func readPrivate(t testing.TB, rel string) []byte {
	b, err := os.ReadFile(filepath.Join(privateRoot, rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type httpCapture struct {
	name   string
	header [][2]string
	body   []byte
}

// codexCaptures 读 Codex 命令行的 HTTP 抓包：请求头（去掉鉴权、主机、长度）和请求体。
func codexCaptures(t testing.TB) []httpCapture {
	files, _ := filepath.Glob(privateRoot + "/codex-official/*/apikey-http/*/*.http")
	sort.Strings(files)
	var out []httpCapture
	for _, f := range files {
		raw := readPrivate(t, strings.TrimPrefix(f, privateRoot+"/"))
		head, body, ok := bytes.Cut(raw, []byte("\r\n\r\n"))
		if !ok {
			head, body, _ = bytes.Cut(raw, []byte("\n\n"))
		}
		c := httpCapture{name: filepath.Base(filepath.Dir(f)) + "-" + strings.TrimSuffix(filepath.Base(f), ".http"), body: body,
			header: [][2]string{{"Authorization", "Bearer " + clientKey}}}
		sc := bufio.NewScanner(bytes.NewReader(head))
		sc.Buffer(nil, 1<<20)
		for first := true; sc.Scan(); first = false {
			if first {
				continue
			}
			k, v, ok := strings.Cut(strings.TrimRight(sc.Text(), "\r"), ":")
			k = http.CanonicalHeaderKey(strings.TrimSpace(k))
			if !ok || k == "Authorization" || k == "Host" || k == "Content-Length" {
				continue
			}
			c.header = append(c.header, [2]string{k, strings.TrimSpace(v)})
		}
		out = append(out, c)
	}
	return out
}
