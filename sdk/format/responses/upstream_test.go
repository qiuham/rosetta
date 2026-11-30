package responses

import (
	"fmt"
	"strings"
	"testing"

	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/testkit"
)

// Upstream 的选项：路径改了，发出的请求跟着变；默认值是 /responses；不以 / 开头报错。
func TestUpstreamOptions(t *testing.T) {
	r := &ir.Request{Model: "m", Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}}}}
	build := func(o *Options) *plugin.OutRequest {
		t.Helper()
		out, _, err := Upstream{}.Build(plugin.Input[ir.Request]{Mid: r, Raw: &plugin.Req{}}, &plugin.Attempt{Opts: o})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	d, err := opt.Load(DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if out := build(d); out.Path != "/responses" || !strings.Contains(string(out.Body), `"model":"m"`) {
		t.Errorf("默认值：%s %s", out.Path, out.Body)
	}
	o, err := opt.Load(DefaultOptions(), []byte("responses_path: /v2/responses\n"))
	if err != nil {
		t.Fatal(err)
	}
	if out := build(o); out.Path != "/v2/responses" {
		t.Errorf("改了路径：%s", out.Path)
	}
	if _, err := opt.Load(DefaultOptions(), []byte("responses_path: responses\n")); err == nil {
		t.Error("responses_path 不以 / 开头要报错")
	}
}

func noSig(int, plugin.Header, []byte) plugin.Signal { return plugin.Signal{} }

// token 计量（合成样本）：直通的读者（RawReader）认流式和整包的 usage；DeepSeek 的字段（推断，没有样本）：命中算缓存读取，
// 没写 input_tokens 时输入是命中加没命中。
func TestRawTokenMeters(t *testing.T) {
	newRaw := func() plugin.UpstreamReader[ir.Event] { return &RawReader{Watch: NewWatcher(), Sig: noSig} }
	ev := func(b *strings.Builder, name, data string) { fmt.Fprintf(b, "event: %s\ndata: %s\n\n", name, data) }
	var sb strings.Builder
	ev(&sb, "response.created", `{"type":"response.created","response":{"id":"resp_1","model":"m","status":"in_progress"}}`)
	ev(&sb, "response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`)
	ev(&sb, "response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"好"}`)
	ev(&sb, "response.completed", `{"type":"response.completed","response":{"id":"resp_1","model":"m","status":"completed","output":[],`+
		`"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":90},"output_tokens":5}}}`)
	sseHead := plugin.Header{{Name: "Content-Type", Value: "text/event-stream"}}
	want := func(u ir.Usage) string { return fmt.Sprint(u.AppendMeters(nil)) }
	streamed := want(ir.Usage{Input: 10, CacheRead: 90, Output: 5})
	cases := []struct {
		name string
		rd   func() plugin.UpstreamReader[ir.Event]
		head plugin.Header
		body []byte
		want string
	}{
		{"直通，流式", newRaw, sseHead, []byte(sb.String()), streamed},
		{"直通，非流式", newRaw, plugin.Header{{Name: "Content-Type", Value: "application/json"}},
			[]byte(`{"id":"resp_2","object":"response","status":"completed","output":[{"type":"message","content":[]}],` +
				`"usage":{"input_tokens":100000,"input_tokens_details":{"cached_tokens":90000},"output_tokens":500}}`),
			want(ir.Usage{Input: 10000, CacheRead: 90000, Output: 500})},
		// DeepSeek 的字段（推断，没有样本）：命中算缓存读取；没写 input_tokens 时输入是命中加没命中
		{"直通，非流式，DeepSeek 字段", newRaw, plugin.Header{{Name: "Content-Type", Value: "application/json"}},
			[]byte(`{"id":"resp_3","object":"response","status":"completed","output":[],` +
				`"usage":{"prompt_cache_hit_tokens":64,"prompt_cache_miss_tokens":36,"output_tokens":7}}`),
			want(ir.Usage{Input: 36, CacheRead: 64, Output: 7})},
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
