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
	out, _, err := Upstream{}.Build(plugin.NewInput[ir.Request](&plugin.Req{Body: []byte(`{}`)}, nil), &plugin.Attempt{Opts: c, ClientFormat: "claude", Op: llm.OpCountTokens})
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
	out, _, err := Upstream{}.Build(plugin.NewInput[ir.Request](raw, nil), &plugin.Attempt{Opts: o, ClientFormat: "claude"})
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

func TestClaudePassRequest(t *testing.T) {
	raw := []byte(`{"model":"a","messages":[]}`)
	out, drops, err := (Codec{}).PassRequest(raw, PassOptions{})
	if err != nil || len(drops) != 0 || len(out) != len(raw) || &out[0] != &raw[0] {
		t.Fatalf("恒等要返回原字节、不复制：%v %v", out, err)
	}
	out, _, err = (Codec{}).PassRequest(raw, PassOptions{ModelMap: map[string]string{"a": "b"}})
	if err != nil || string(out) != `{"model":"b","messages":[]}` {
		t.Fatalf("model_map：%s %v", out, err)
	}
}

func TestClaudePassRequestOptions(t *testing.T) {
	raw := []byte(`{"model":"m","system":[{"type":"text","text":"keep"},{"type":"text","text":"drop"}],"messages":[{"role":"user","content":[{"type":"thinking","thinking":"x"},{"type":"redacted_thinking","data":"y"},{"type":"text","text":"hi"}]}]}`)
	body, _, err := Codec{}.PassRequest(raw, PassOptions{SystemPrompt: llm.SystemPrompt{
		Prepend: []string{"pre"}, Remove: []llm.Match{{Exact: "drop"}},
	}, StripThinking: true})
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, `"pre"`) || !strings.Contains(s, `"keep"`) || strings.Contains(s, `"drop"`) ||
		strings.Contains(s, `"thinking"`) || strings.Contains(s, `"redacted_thinking"`) || !strings.Contains(s, `"hi"`) {
		t.Fatalf("PassRequest 选项没生效：%s", s)
	}
	// 无配置时原样返回。
	same, _, err := Codec{}.PassRequest(raw, PassOptions{})
	if err != nil || string(same) != string(raw) {
		t.Fatalf("无配置应原样：%v %s", err, same)
	}
}
