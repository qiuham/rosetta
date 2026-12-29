package anthropic

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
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
func headerNames(h convert.Header) []string {
	var out []string
	for _, f := range h {
		if f.Slot == convert.NoSlot {
			out = append(out, f.Name)
		}
	}
	return out
}

// 装成 claude -p（客户端不是 Claude Code）：UA 模板、超时头、模拟固定头、头的顺序、对话路径都照选项。
func TestValuesSubCloaked(t *testing.T) {
	body := []byte(`{"model":"claude-x","messages":[{"role":"user","content":"hi"}],"max_tokens":5,"stream":true}`)
	run := func(o *SubOptions) *convert.OutRequest {
		out, _, err := Sub{}.Build(convert.NewInput[ir.Request](&convert.Req{Header: convert.Header{{Name: "User-Agent", Value: "curl/8"}}, Body: body}, nil),
			&convert.Attempt{Opts: o, ClientFormat: "claude", RequestID: "r", Class: llm.ClassMain})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	def := run(loadSub(t, ""))
	if got := def.Header.Get("User-Agent"); got != "claude-cli/2.1.358 (external, sdk-cli)" {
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
	if v := got.Header.Get("User-Agent"); v != "my-cli/2.1.358 (x)" {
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
		`"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=cli;"}],` +
		`"tools":[{"name":"Agent","input_schema":{}}],"stream":true}`
	client := convert.Header{{Name: "User-Agent", Value: "claude-cli/2.1.358 (external, cli)"}, {Name: "X-Claude-Code-Session-Id", Value: "s"}}
	o := loadSub(t, `
claude_code:
  request_class: {main: primary, subagent: subagent, summary: auxiliary, quota: auxiliary, title: auxiliary, followup: auxiliary, count: auxiliary}
  advisor_type: advisor_29990101
`)
	out, _, err := Sub{}.Build(convert.NewInput[ir.Request](&convert.Req{Header: client, Body: []byte(body)}, nil),
		&convert.Attempt{Opts: o, ClientFormat: "claude", RequestID: "r", Class: llm.ClassMain})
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
		`"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=cli;"}],` +
		`"tools":[{"name":"Agent","input_schema":{}}],"stream":true}`
	client := convert.Header{{Name: "User-Agent", Value: "claude-cli/2.1.358 (external, cli)"}}
	b := &ccBuild{o: o, a: &convert.Attempt{RequestID: "r", NodeAttrs: convert.Attrs{AttrEmail: "a@example.com"}}, client: client}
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
	if out.Path != "/u" || out.Header.Get("User-Agent") != "cc/2.1.358" || out.Header.Get("Accept") != "*/*" {
		t.Errorf("查额度：%s %v", out.Path, out.Header)
	}
	a := &convert.Attempt{NodeAttrs: convert.Attrs{AttrOrgUUID: "org1"}, RouteAttrs: convert.Attrs{llm.AttrCardID: "g1", llm.AttrUseID: "u1"}}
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
	client := convert.Header{{Name: "X-Mine", Value: "1"}, {Name: "User-Agent", Value: "ua"}, {Name: "Anthropic-Beta", Value: "b"}}
	out, _, err := Key{}.Build(convert.NewInput[ir.Request](&convert.Req{Header: client, Body: []byte(`{}`)}, nil), &convert.Attempt{Opts: o, ClientFormat: "claude"})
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
	out, _, err = Key{}.Build(convert.MidInput[ir.Request](&convert.Req{}, mid), &convert.Attempt{Opts: o, ClientFormat: "responses"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out.Body), `"max_tokens":77`) {
		t.Errorf("默认输出上限：%s", out.Body)
	}
}

// 2.1.358：system 拆分点按 cc_entrypoint 选；本机 metadata.user_id 里的 cc_entrypoint 在发上游时去掉（官方直连不发）。
func TestValuesSystemSplitEntrypoints(t *testing.T) {
	session := "# Text output (does not apply to tool calls)\nAssume users can't see most tool calls"
	shared := "\nYou are an agent working with the user toward their goals."
	sum := sha256.Sum256([]byte(session[:32]))
	h := hex.EncodeToString(sum[:])
	body := fmt.Sprintf(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],`+
		`"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=sdk-cli;"},`+
		`{"type":"text","text":"You are a Claude agent.","cache_control":{"type":"ephemeral","ttl":"1h"}},`+
		`{"type":"text","text":%q,"cache_control":{"type":"ephemeral","ttl":"1h"}}],`+
		`"metadata":{"user_id":"{\"device_id\":\"old\",\"account_uuid\":\"old-acct\",\"session_id\":\"sess\",\"cc_entrypoint\":\"sdk-cli\"}"},"stream":true}`,
		shared+"\n\n"+session)
	client := convert.Header{{Name: "User-Agent", Value: "claude-cli/2.1.358 (external, sdk-cli)"}, {Name: "X-Claude-Code-Session-Id", Value: "s"}}
	o := loadSub(t, fmt.Sprintf("claude_code:\n  system_split: {cli: %s, sdk-cli: %s}\n", strings.Repeat("0", 64), h))
	out, _, err := Sub{}.Build(convert.NewInput[ir.Request](&convert.Req{Header: client, Body: []byte(body)}, nil),
		&convert.Attempt{Opts: o, ClientFormat: "claude", RequestID: "r", Class: llm.ClassMain,
			NodeAttrs: convert.Attrs{AttrDeviceID: "dev-new", AttrAccountUUID: "acct-new"}})
	if err != nil {
		t.Fatal(err)
	}
	got := string(out.Body)
	if !strings.Contains(got, `"text":"# Text output (does not apply to tool calls)\nAssume users can't see most tool calls"`) ||
		!strings.Contains(got, `"cache_control":{"type":"ephemeral","ttl":"1h","scope":"global"}`) {
		t.Errorf("sdk-cli 的 system 没按哈希拆开：%s", got)
	}
	if !strings.Contains(got, `"user_id":"{\"device_id\":\"dev-new\",\"account_uuid\":\"acct-new\",\"session_id\":\"sess\"}"`) {
		t.Errorf("metadata.user_id 要换身份、去掉 cc_entrypoint：%s", got)
	}
	if d := SubDefaults().ClaudeCode.SystemSplit; len(d) != 2 || d["cli"] == "" || d["sdk-cli"] == "" || d["cli"] == d["sdk-cli"] {
		t.Errorf("默认值的两个入口拆分哈希：%v", d)
	}
	// 没带号身份时也要去掉 cc_entrypoint，别的键照客户端
	out, _, err = Sub{}.Build(convert.NewInput[ir.Request](&convert.Req{Header: client, Body: []byte(body)}, nil),
		&convert.Attempt{Opts: o, ClientFormat: "claude", RequestID: "r", Class: llm.ClassMain})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out.Body); !strings.Contains(got, `"user_id":"{\"device_id\":\"old\",\"account_uuid\":\"old-acct\",\"session_id\":\"sess\"}"`) {
		t.Errorf("无身份时也要保留原值并去掉 cc_entrypoint：%s", got)
	}
	// 另一个入口不命中哈希时不拆；哈希不匹配也不拆
	for _, ep := range []string{"cli", "unknown"} {
		b2 := strings.Replace(body, "cc_entrypoint=sdk-cli", "cc_entrypoint="+ep, 1)
		out, _, err = Sub{}.Build(convert.NewInput[ir.Request](&convert.Req{Header: client, Body: []byte(b2)}, nil),
			&convert.Attempt{Opts: o, ClientFormat: "claude", RequestID: "r", Class: llm.ClassMain})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out.Body), `"scope":"global"`) {
			t.Errorf("cc_entrypoint=%s 不应拆开：%s", ep, out.Body)
		}
	}
	// 默认 map 是副本，改它不影响全局默认值
	d := SubDefaults()
	d.ClaudeCode.SystemSplit["cli"] = strings.Repeat("f", 64)
	if SubDefaults().ClaudeCode.SystemSplit["cli"] == strings.Repeat("f", 64) {
		t.Error("改 SubDefaults 返回的 SystemSplit 改到了全局默认值")
	}
	// 校验：非十六进制、空白入口、长度不对都拒绝
	for _, bad := range []string{
		"claude_code: {system_split: {cli: '" + strings.Repeat("z", 64) + "'}}",
		"claude_code: {system_split: {' ': '" + strings.Repeat("0", 64) + "'}}",
		"claude_code: {system_split: {cli: '00'}}",
	} {
		if _, err := opt.Load(SubDefaults(), []byte(bad)); err == nil {
			t.Errorf("system_split 配置 %s 要报错", bad)
		}
	}
}

// 2.1.358 的 TLS 档案：套件、扩展、签名算法跟着抓包变。
func TestValuesTLSProfile(t *testing.T) {
	tls := SubDefaults().TLS
	if len(tls.CipherSuites) < 8 || tls.CipherSuites[3] != 0xc02b || tls.CipherSuites[4] != 0xc02f || slices.Contains(tls.CipherSuites, 0xc027) {
		t.Errorf("cipher_suites：%x", tls.CipherSuites)
	}
	if !slices.Contains(tls.Extensions, 5) || !slices.Contains(tls.Extensions, 18) {
		t.Errorf("extensions 应有 5、18：%v", tls.Extensions)
	}
	if len(tls.SignatureAlgorithms) < 3 || tls.SignatureAlgorithms[0] != 0x0905 || tls.SignatureAlgorithms[1] != 0x0906 || tls.SignatureAlgorithms[2] != 0x0904 {
		t.Errorf("signature_algorithms 开头应是 0905,0906,0904：%x", tls.SignatureAlgorithms)
	}
	// 默认 TLS 档案也是副本，改它不影响全局默认值
	d := SubDefaults()
	d.TLS.CipherSuites[0], d.TLS.CipherSuites[1] = d.TLS.CipherSuites[1], d.TLS.CipherSuites[0]
	if SubDefaults().TLS.CipherSuites[0] != 0x1301 {
		t.Error("改 SubDefaults 返回的 TLS 改到了全局默认值")
	}
}

// 预置 IR 没有原文时普通请求照常组装；数 token 缺原文报错，不 panic。
func TestBuildWithoutRaw(t *testing.T) {
	o := loadSub(t, "")
	mid := &ir.Request{Model: "claude-x", Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}}}}
	if out, _, err := (Sub{}).Build(convert.MidInput[ir.Request](nil, mid), &convert.Attempt{Opts: o, ClientFormat: "responses", RequestID: "r"}); err != nil || out == nil || len(out.Body) == 0 {
		t.Fatalf("预置 IR 组装失败：%v %v", out, err)
	}
	if _, _, err := (Sub{}).Build(convert.MidInput[ir.Request](nil, mid), &convert.Attempt{Opts: o, Op: llm.OpCountTokens, ClientFormat: "claude"}); err == nil {
		t.Fatal("数 token 缺原文要报错")
	}
}
