package claude

import (
	"strings"
	"testing"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
)

// Upstream：路径、默认身份照选项（默认没有 ?beta=true、补 gzip）；直通时按 model_map 换模型名。
func TestUpstreamOptions(t *testing.T) {
	c, err := opt.Load(DefaultOptions(), []byte(`count_tokens_path: /c`))
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := Upstream{}.Build(plugin.Input[ir.Request]{Raw: &plugin.Req{Body: []byte(`{}`)}}, &plugin.Attempt{Opts: c, ClientFormat: "claude", Op: llm.OpCountTokens})
	if err != nil {
		t.Fatal(err)
	}
	if out.Path != "/c" || out.Header.Get("Anthropic-Version") != "2023-06-01" || out.Header.Get("Accept-Encoding") != "gzip" {
		t.Errorf("数 token：%s %v", out.Path, out.Header)
	}
}

// Upstream：直通时按 model_map 换请求原文里的模型名；头里没有 anthropic-beta、User-Agent（不转客户端的 Claude Code 头）。
func TestUpstreamPassThrough(t *testing.T) {
	o, err := opt.Load(DefaultOptions(), []byte("model_map: {claude-opus-5-5: deepseek-v4}\n"))
	if err != nil {
		t.Fatal(err)
	}
	raw := &plugin.Req{Body: []byte(`{"model":"claude-opus-5-5","messages":[]}`),
		Header: plugin.Header{{Name: "Anthropic-Beta", Value: "x"}, {Name: "User-Agent", Value: "claude-cli"}}}
	out, _, err := Upstream{}.Build(plugin.Input[ir.Request]{Raw: raw}, &plugin.Attempt{Opts: o, ClientFormat: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out.Body), `"deepseek-v4"`) || out.Path != "/v1/messages" || out.Header.Has("Anthropic-Beta") || out.Header.Has("User-Agent") {
		t.Errorf("直通：%s %s %v", out.Path, out.Body, out.Header)
	}
	if _, err := opt.Load(DefaultOptions(), []byte("messages_path: v1\n")); err == nil {
		t.Error("messages_path 不以 / 开头要报错")
	}
	_ = llm.OpCountTokens
}
