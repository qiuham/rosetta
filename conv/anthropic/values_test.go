package anthropic

import (
	"strings"
	"testing"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
)

// 清单 A 的值做成选项（11-27）：改选项后发出的请求跟着变。默认值下和原来一样由第四关（TestOfficial*）管。

func loadSub(t *testing.T, layer string) *SubOptions {
	t.Helper()
	o, err := opt.Load(SubDefaults(), []byte(layer))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// headerNames 是头名的先后（不含凭据槽、传输占位）。
func headerNames(h plugin.Header) []string {
	var out []string
	for _, f := range h {
		if f.Slot == plugin.NoSlot {
			out = append(out, f.Name)
		}
	}
	return out
}

// 装成 claude -p（客户端不是 Claude Code）：UA 模板、超时头、模拟固定头、头的顺序、对话路径都照选项。
func TestValuesSubCloaked(t *testing.T) {
	body := []byte(`{"model":"claude-x","messages":[{"role":"user","content":"hi"}],"max_tokens":5,"stream":true}`)
	run := func(o *SubOptions) *plugin.OutRequest {
		out, _, err := Sub{}.Build(plugin.Input[ir.Request]{Raw: &plugin.Req{Header: plugin.Header{{Name: "User-Agent", Value: "curl/8"}}, Body: body}},
			&plugin.Attempt{Opts: o, ClientFormat: "claude", RequestID: "r", Class: llm.ClassMain})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	def := run(loadSub(t, ""))
	if got := def.Header.Get("User-Agent"); got != "claude-cli/2.1.331 (external, sdk-cli)" {
		t.Fatalf("默认 UA：%s", got)
	}
	if def.Path != "/v1/messages?beta=true" || def.Header.Get("X-Stainless-Timeout") != "600" || def.Header.Get("x-app") != "cli" {
		t.Fatalf("默认值：%s %v", def.Path, def.Header)
	}
	o := loadSub(t, `
messages_path: /v2/chat
claude_code:
  user_agent: "my-cli/{version} (x)"
  stainless_timeout: "30"
  synth_headers: {x-app: sdk, X-Stainless-Lang: js}
  header_order: [User-Agent, Accept, Authorization, Content-Type, X-Stainless-Timeout, x-app, anthropic-beta, Host]
`)
	got := run(o)
	if d := SubDefaults(); d.ClaudeCode.SynthHeaders["x-app"] != "cli" {
		t.Fatal("改选项改到了默认值的映射")
	}
	if v := got.Header.Get("User-Agent"); v != "my-cli/2.1.331 (x)" {
		t.Errorf("UA 模板：%s", v)
	}
	if got.Path != "/v2/chat" || got.Header.Get("X-Stainless-Timeout") != "30" || got.Header.Get("x-app") != "sdk" {
		t.Errorf("路径、超时头、固定头：%s %v", got.Path, got.Header)
	}
	if names := strings.Join(headerNames(got.Header), ","); names != "User-Agent,Accept,Content-Type,X-Stainless-Timeout,x-app,anthropic-beta" {
		t.Errorf("头的顺序：%s", names)
	}
}

// 请求类别、advisor 类型、计费块开头照选项（客户端是 Claude Code 的主请求）。
func TestValuesSubClassAdvisor(t *testing.T) {
	body := `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],` +
		`"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.331.abc; cc_entrypoint=cli;"}],` +
		`"tools":[{"name":"Agent","input_schema":{}}],"stream":true}`
	client := plugin.Header{{Name: "User-Agent", Value: "claude-cli/2.1.331 (external, cli)"}, {Name: "X-Claude-Code-Session-Id", Value: "s"}}
	o := loadSub(t, `
claude_code:
  request_class: {main: primary, subagent: subagent, summary: auxiliary, quota: auxiliary, title: auxiliary, followup: auxiliary, count: auxiliary}
  advisor_type: advisor_29990101
`)
	out, _, err := Sub{}.Build(plugin.Input[ir.Request]{Raw: &plugin.Req{Header: client, Body: []byte(body)}},
		&plugin.Attempt{Opts: o, ClientFormat: "claude", RequestID: "r", Class: llm.ClassMain})
	if err != nil {
		t.Fatal(err)
	}
	if v := out.Header.Get("x-claude-code-request-class"); v != "primary" {
		t.Errorf("请求类别：%s", v)
	}
	if !strings.Contains(string(out.Body), `"type":"advisor_29990101"`) {
		t.Errorf("advisor 类型没跟着变：%s", out.Body)
	}
}

// claude_code 的大文本（extra_tools_cli、user_email_block）：写了就用写的、没写的照资源；写错报错；Originals 交出资源原文。
func TestValuesExtrasFields(t *testing.T) {
	res := `{"tools":{"cli":[{"name":"Artifact","description":"a","input_schema":{"type":"object"}}]},"user_email":"<ctx>email is {email}.</ctx>"}`
	o := loadSub(t, `
claude_code:
  extra_tools_cli: |
    [
      {"name": "Zeta", "description": "z", "input_schema": {"type": "object"}}
    ]
`)
	if err := o.SetResources(map[string][]byte{o.ClaudeCode.SubscriberExtras: []byte(res)}); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],` +
		`"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.331.abc; cc_entrypoint=cli;"}],` +
		`"tools":[{"name":"Agent","input_schema":{}}],"stream":true}`
	client := plugin.Header{{Name: "User-Agent", Value: "claude-cli/2.1.331 (external, cli)"}}
	b := &ccBuild{o: o, a: &plugin.Attempt{RequestID: "r", NodeAttrs: plugin.Attrs{AttrEmail: "a@example.com"}}, client: client}
	out, _, err := b.assemble([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	// 选项里的工具压紧了再发（和资源的写法一样）
	if !strings.Contains(s, `{"name":"Zeta","description":"z","input_schema":{"type":"object"},"eager_input_streaming":true}`) || strings.Contains(s, "Artifact") {
		t.Errorf("extra_tools_cli 没照选项：%s", s)
	}
	if !strings.Contains(s, "<ctx>email is a@example.com.</ctx>") {
		t.Errorf("user_email_block 没写时要照资源：%s", s)
	}
	orig := o.Originals()["claude_code"].(map[string]any)
	if orig["user_email_block"] != "<ctx>email is {email}.</ctx>" || !strings.Contains(orig["extra_tools_cli"].(string), "\n  {\n    \"name\": \"Artifact\"") {
		t.Errorf("Originals：%v", orig)
	}
	if d := SubDefaults(); len(d.Originals()) != 0 {
		t.Error("没有资源时 Originals 要是空映射")
	}
	for _, bad := range []string{"claude_code: {extra_tools_cli: '{\"name\":\"x\"}'}", "claude_code: {extra_tools_sdk: '[{\"description\":\"x\"}]'}",
		"claude_code: {user_email_block: no slot}", "claude_code: {cch_seed: xyz}", "messages_path: v1"} {
		if _, err := opt.Load(SubDefaults(), []byte(bad)); err == nil {
			t.Errorf("%s 要报错", bad)
		}
	}
}

// 查额度、用卡：UA 模板、路径、Accept 照选项。
func TestValuesCredits(t *testing.T) {
	o := loadSub(t, `
claude_code: {cli_user_agent: "cc/{version}", usage_path: /u, reset_path: "/o/{org}/r", card_program: p1, account_accept: "*/*"}
`)
	out, _, err := buildUsage(o)
	if err != nil {
		t.Fatal(err)
	}
	if out.Path != "/u" || out.Header.Get("User-Agent") != "cc/2.1.331" || out.Header.Get("Accept") != "*/*" {
		t.Errorf("查额度：%s %v", out.Path, out.Header)
	}
	a := &plugin.Attempt{NodeAttrs: plugin.Attrs{AttrOrgUUID: "org1"}, RouteAttrs: plugin.Attrs{llm.AttrCardID: "g1", llm.AttrUseID: "u1"}}
	out, _, err = buildCardUse(a, o)
	if err != nil {
		t.Fatal(err)
	}
	if out.Path != "/o/org1/r" || !strings.Contains(string(out.Body), `"program":"p1"`) {
		t.Errorf("用卡：%s %s", out.Path, out.Body)
	}
}

// anthropic-key：anthropic-version、补的 Accept-Encoding、路径、转发头、默认输出上限照选项。
func TestValuesKey(t *testing.T) {
	o, err := opt.Load(KeyDefaults(), []byte(`
api_version: "2099-01-01"
accept_encoding: br
messages_path: /x/messages
default_max_tokens: 77
forward_headers: [X-Mine]
forward_prefixes: []
`))
	if err != nil {
		t.Fatal(err)
	}
	client := plugin.Header{{Name: "X-Mine", Value: "1"}, {Name: "User-Agent", Value: "ua"}, {Name: "Anthropic-Beta", Value: "b"}}
	out, _, err := Key{}.Build(plugin.Input[ir.Request]{Raw: &plugin.Req{Header: client, Body: []byte(`{}`)}}, &plugin.Attempt{Opts: o, ClientFormat: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	h := out.Header
	if out.Path != "/x/messages" || h.Get("Anthropic-Version") != "2099-01-01" || h.Get("Accept-Encoding") != "br" ||
		h.Get("X-Mine") != "1" || h.Has("User-Agent") || h.Has("Anthropic-Beta") {
		t.Errorf("key：%s %v", out.Path, h)
	}
	// 转换来的请求（中间格式）没有 max_tokens：写选项的值
	mid := &ir.Request{Model: "m", Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}}}}
	out, _, err = Key{}.Build(plugin.Input[ir.Request]{Raw: &plugin.Req{}, Mid: mid}, &plugin.Attempt{Opts: o, ClientFormat: "responses"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out.Body), `"max_tokens":77`) {
		t.Errorf("默认输出上限：%s", out.Body)
	}
}
