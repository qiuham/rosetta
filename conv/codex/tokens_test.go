package codex

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
)

// token 计量（合成样本，usage 的形状照真实样本 codex/0.180.0 exec-custom/tool/011）：
// input_tokens 含缓存，input_tokens_details.cached_tokens 是缓存读取，在 response.completed 里。

const tokenUsage = `{"input_tokens":17631,"input_tokens_details":{"cached_tokens":17536,"cache_write_tokens":0,` +
	`"cache_write_tokens_details":{"ttl_30m_tokens":0,"ttl_12h_tokens":0}},"output_tokens":51,` +
	`"output_tokens_details":{"reasoning_tokens":12},"total_tokens":17682}`

// tokenSSE 是一段 Responses 流式回复；cut 为真时在文字增量后断开（没有 response.completed）。
func tokenSSE(cut bool) []byte {
	var b strings.Builder
	ev := func(name, data string) { fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", name, data) }
	ev("response.created", `{"type":"response.created","response":{"id":"resp_1","model":"gpt-6.1-sol","status":"in_progress"}}`)
	ev("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`)
	ev("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"好"}`)
	if cut {
		return []byte(b.String())
	}
	ev("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant",`+
		`"content":[{"type":"output_text","text":"好"}]}}`)
	ev("response.completed", `{"type":"response.completed","response":{"id":"resp_1","model":"gpt-6.1-sol","status":"completed",`+
		`"output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"好"}]}],"usage":`+tokenUsage+`}}`)
	return []byte(b.String())
}

var sseHead = convert.Header{{Name: "Content-Type", Value: "text/event-stream"}}

func want(u ir.Usage) string { return fmt.Sprint(u.AppendMeters(nil)) }

func TestTokenMeters(t *testing.T) {
	newReader := func() convert.UpstreamReader[ir.Event] {
		return &reader{dec: (responses.Codec{}).DecodeStream(&ir.Request{}), errs: &defaultOptions.Common}
	}
	newRaw := func() convert.UpstreamReader[ir.Event] {
		return &rawReader{watch: responses.NewWatcher(), errs: &defaultOptions.Common}
	}
	streamed := want(ir.Usage{Input: 95, CacheRead: 17536, Output: 51})
	cases := []struct {
		name string
		rd   func() convert.UpstreamReader[ir.Event]
		head convert.Header
		body []byte
		want string // 空串：一个 token 计量都没有
	}{
		{"转换，流式", newReader, sseHead, tokenSSE(false), streamed},
		{"直通，流式", newRaw, sseHead, tokenSSE(false), streamed},
		{"转换，中途断开", newReader, sseHead, tokenSSE(true), ""},
		{"直通，中途断开", newRaw, sseHead, tokenSSE(true), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ms, _ := testkit.ReadReply(c.rd(), 200, c.head, c.body)
			got := ""
			if len(ms) > 0 {
				got = fmt.Sprint(ms)
			}
			if got != c.want {
				t.Fatalf("token 计量：\n得到 %s\n要   %s", got, c.want)
			}
		})
	}
}

// WebSocket：预热回复的 usage 不算这个请求的，只记正式请求的 response.completed 里的。
func TestTokenMetersWS(t *testing.T) {
	o := Defaults()
	at := time.Unix(1795491000, 0)
	a := &convert.Attempt{Node: "cx01", Opts: &o, ClientFormat: string(llm.FormatClaude), Caller: "k", StickyKey: "s1", N: 1, RequestID: "req1",
		Start: at, Now: at, BaseURL: "https://chatgpt.com/backend-api/codex"}
	r := &ir.Request{Model: "gpt-6.2-sol", Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}}}}
	out, rd, err := Converter{}.Build(convert.MidInput[ir.Request](nil, r), a)
	if err != nil || out.Transport != convert.TransportWebSocket {
		t.Fatalf("要走 WebSocket：%v %v", out, err)
	}
	var tokens []convert.Meter
	feed := func(frame string) {
		var s convert.Step[ir.Event]
		rd.Feed(convert.RawEvent{Frame: []byte(frame)}, &s)
		for _, m := range s.Meter {
			if m.Scope == convert.PerRequest {
				tokens = append(tokens, m)
			}
		}
	}
	feed(`{"type":"response.created","response":{"id":"resp_w"}}`)
	feed(`{"type":"response.completed","response":{"id":"resp_w","status":"completed","output":[],"usage":{"input_tokens":9,"output_tokens":0}}}`)
	if len(tokens) != 0 {
		t.Fatalf("预热回复的用量不该记：%v", tokens)
	}
	for _, f := range strings.Split(strings.TrimSpace(string(tokenSSE(false))), "\n\n") {
		_, data, _ := strings.Cut(f, "\ndata: ")
		feed(data)
	}
	if got := fmt.Sprint(tokens); got != want(ir.Usage{Input: 95, CacheRead: 17536, Output: 51}) {
		t.Fatalf("正式请求的 token 计量：%s", got)
	}
}
