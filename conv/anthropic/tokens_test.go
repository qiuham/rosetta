package anthropic

import (
	"fmt"
	"strings"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
)

// token 计量（合成样本，字段照真实样本 claude-code/2.1.358 tui-unset/tool/022）：
// message_start 带输入、缓存读、缓存写和开头的输出，message_delta 带累计的 4 个数；整包回复的 usage 在顶层。

var noSig claude.Signaler = func(int, convert.Header, []byte) convert.Signal { return convert.Signal{} }

// tokenSSE 是一段 Claude 流式回复。delta 是 message_delta 的 usage；cut 为真时在第一段文字后断开（没有 message_delta）。
func tokenSSE(delta string, cut bool) []byte {
	var b strings.Builder
	ev := func(name, data string) { fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", name, data) }
	ev("message_start", `{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":3,`+
		`"cache_creation_input_tokens":2000,"cache_read_input_tokens":90000,"output_tokens":1}}}`)
	ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"好"}}`)
	if cut {
		return []byte(b.String())
	}
	ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
	ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":`+delta+`}`)
	ev("message_stop", `{"type":"message_stop"}`)
	return []byte(b.String())
}

var sseHead = convert.Header{{Name: "Content-Type", Value: "text/event-stream"}}

func want(u ir.Usage) string { return fmt.Sprint(u.AppendMeters(nil)) }

func TestTokenMeters(t *testing.T) {
	full := `{"input_tokens":3,"cache_creation_input_tokens":2000,"cache_read_input_tokens":90000,"output_tokens":82}`
	cases := []struct {
		name string
		rd   func() convert.UpstreamReader[ir.Event]
		head convert.Header
		body []byte
		want string // 空串：一个 token 计量都没有
	}{
		{"转换，流式", func() convert.UpstreamReader[ir.Event] {
			return &reader{Reader: claude.Reader{Dec: claude.Codec{}.DecodeStream(&ir.Request{}), Sig: noSig, HeadHook: replyHead(nil)}}
		},
			sseHead, tokenSSE(full, false), want(ir.Usage{Input: 3, CacheRead: 90000, CacheWrite: 2000, Output: 82})},
		// 老的 message_delta 只带输出：输入、缓存从 message_start 来
		{"转换，流式，message_delta 只有输出", func() convert.UpstreamReader[ir.Event] {
			return &reader{Reader: claude.Reader{Dec: claude.Codec{}.DecodeStream(&ir.Request{}), Sig: noSig, HeadHook: replyHead(nil)}}
		},
			sseHead, tokenSSE(`{"output_tokens":40}`, false), want(ir.Usage{Input: 3, CacheRead: 90000, CacheWrite: 2000, Output: 40})},
		{"直通，流式", func() convert.UpstreamReader[ir.Event] {
			return &rawReader{RawReader: claude.RawReader{Sig: noSig, HeadHook: replyHead(nil)}}
		},
			sseHead, tokenSSE(full, false), want(ir.Usage{Input: 3, CacheRead: 90000, CacheWrite: 2000, Output: 82})},
		{"直通，非流式", func() convert.UpstreamReader[ir.Event] {
			return &rawReader{RawReader: claude.RawReader{Sig: noSig, HeadHook: replyHead(nil)}}
		},
			convert.Header{{Name: "Content-Type", Value: "application/json"}},
			[]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"好"}],"stop_reason":"end_turn",` +
				`"usage":{"input_tokens":8000,"cache_creation_input_tokens":2000,"cache_read_input_tokens":90000,"output_tokens":500}}`),
			want(ir.Usage{Input: 8000, CacheRead: 90000, CacheWrite: 2000, Output: 500})},
		// DeepSeek 的字段（推断，没有样本）：命中算缓存读取，没命中算未缓存输入
		{"直通，非流式，DeepSeek 字段", func() convert.UpstreamReader[ir.Event] {
			return &rawReader{RawReader: claude.RawReader{Sig: noSig, HeadHook: replyHead(nil)}}
		},
			convert.Header{{Name: "Content-Type", Value: "application/json"}},
			[]byte(`{"id":"m","type":"message","content":[],"usage":{"input_tokens":100,"output_tokens":7,` +
				`"prompt_cache_hit_tokens":64,"prompt_cache_miss_tokens":36}}`),
			want(ir.Usage{Input: 36, CacheRead: 64, Output: 7})},
		{"转换，中途断开", func() convert.UpstreamReader[ir.Event] {
			return &reader{Reader: claude.Reader{Dec: claude.Codec{}.DecodeStream(&ir.Request{}), Sig: noSig, HeadHook: replyHead(nil)}}
		},
			sseHead, tokenSSE(full, true), ""},
		{"直通，中途断开", func() convert.UpstreamReader[ir.Event] {
			return &rawReader{RawReader: claude.RawReader{Sig: noSig, HeadHook: replyHead(nil)}}
		},
			sseHead, tokenSSE(full, true), ""},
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
