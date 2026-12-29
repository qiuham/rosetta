package antigravity

import (
	"strings"
	"testing"

	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
)

// optsWith 是第 1 层默认值叠上一层 YAML，加合成的资源（testPrompt）。
func optsWith(t *testing.T, layer string) *Options {
	t.Helper()
	o, err := opt.Load(Defaults(), []byte(layer))
	if err != nil {
		t.Fatal(err)
	}
	if err := o.SetResources(map[string][]byte{o.Agy.Prompt: []byte(testPrompt)}); err != nil {
		t.Fatal(err)
	}
	return o
}

func names(o *Options) string {
	var out []string
	for _, f := range header(o, nil) {
		out = append(out, f.Name)
	}
	return strings.Join(out, ",")
}

// 改请求头的先后和 User-Agent 模板：发出的头跟着变，没列进先后的排在最后；{version} 换成 client_version。
// 别的头用通用选项 headers 加、改、删。
func TestOptionHeaders(t *testing.T) {
	def := testOpts(t)
	if got := names(def); got != "Host,User-Agent,Content-Length,Authorization,Content-Type,Accept-Encoding" {
		t.Fatalf("默认头的先后：%s", got)
	}
	o := optsWith(t, `client_version: 9.9.9
headers: [{name: accept-encoding, value: br}, {name: X-Extra, value: "1"}]
agy: {user_agent: "agy/{version} x", header_order: [host, content-length, authorization, user-agent]}
`)
	h := header(o, nil)
	if got := names(o); got != "Host,Content-Length,Authorization,User-Agent,Content-Type,Accept-Encoding,X-Extra" {
		t.Errorf("改过的先后：%s", got)
	}
	if ua, enc := h.Get("User-Agent"), h.Get("Accept-Encoding"); ua != "agy/9.9.9 x" || enc != "br" {
		t.Errorf("User-Agent：%s，Accept-Encoding：%s", ua, enc)
	}
	// agy.headers 已经并进上面几项，写了要报错；User-Agent 不能清空
	for _, bad := range []string{"agy: {headers: [{name: Host}]}", `agy: {user_agent: ""}`} {
		if _, err := opt.Load(Defaults(), []byte(bad)); err == nil {
			t.Errorf("%s 要报错", bad)
		}
	}
}

// 改系统提示（agy.prompt_text.system）：发出的 systemInstruction 用改的文字，占位照填；没改的段照资源。
func TestOptionPromptText(t *testing.T) {
	o := optsWith(t, `agy: {prompt_text: {system: "MINE conv={{conversation_id}}"}}`)
	x := &agyCtx{agy: &o.Agy, p: o.Agy.prompt, ids: newIDs("seed-1"), start: t0, now: t0, attempt: 1}
	b, _ := encodeWith(t, &ir.Request{Model: "gemini-4-neon-high", Messages: []ir.Message{userText("hi")}}, x)
	if !strings.Contains(string(b), `"text":"MINE conv=`+x.ids.cascade+`"`) || strings.Contains(string(b), "SYS ws=") {
		t.Errorf("systemInstruction 没换成选项的文字：%s", b)
	}
	if !strings.Contains(string(b), "T=") { // metadata 没改，照资源
		t.Errorf("没改的段要照资源：%s", b)
	}
	// 占位写错要报错
	if _, err := opt.Load(Defaults(), []byte(`agy: {prompt_text: {metadata: "at {{when}}"}}`)); err == nil {
		t.Error("占位写错要报错")
	}
	// 原文：资源里的各段，网页“载入原文”用
	got := testOpts(t).Originals()
	text := got["agy"].(map[string]any)["prompt_text"].(map[string]any)
	if text["system"] != "SYS ws={{workspace}} home={{home}} conv={{conversation_id}}" || text["home"] != "/home/user" || len(text) != 7 {
		t.Errorf("Originals：%v", got)
	}
	o2 := Defaults()
	if len(o2.Originals()) != 0 {
		t.Error("没读资源时 Originals 是空映射")
	}
}

// 改请求体里的值：userAgent、requestId 前缀、客户端提示的说明和标签、替代签名。
func TestOptionBodyValues(t *testing.T) {
	o := optsWith(t, `agy: {body_user_agent: ag2, request_prefix: "a2/", client_note: NOTE, client_tag: CTAG, dummy_signature: SKIP}`)
	x := &agyCtx{agy: &o.Agy, p: o.Agy.prompt, ids: newIDs("seed-1"), start: t0, now: t0, attempt: 1}
	r := &ir.Request{Model: "gemini-4-neon-high", System: []ir.Block{{Kind: ir.KindText, Text: ir.S("rules")}},
		Messages: []ir.Message{userText("hi"),
			{Role: ir.RoleAssistant, Blocks: []ir.Block{{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "t1", Name: "f", Input: []byte(`{}`)}}}}}}
	b, _ := encodeWith(t, r, x)
	s := string(b)
	for _, want := range []string{`"userAgent":"ag2"`, `"requestId":"a2/`, `NOTE\n<CTAG>\nrules\n</CTAG>\n`, `"thoughtSignature":"SKIP"`} {
		if !strings.Contains(s, want) {
			t.Errorf("请求体里没有 %s：%s", want, s)
		}
	}
}

// 改 loadCodeAssist 的路径、ideType：查套餐的请求跟着变；写了已删的选项 credit_type 加载报错（点数 11-27 去掉了）。
func TestOptionLoadCodeAssist(t *testing.T) {
	o := optsWith(t, `{load_path: /v2:load, agy: {ide_type: X1}}`)
	out, _ := planRequest(o, nil)
	if out.Path != "/v2:load" || string(out.Body) != `{"metadata":{"ideType":"X1"}}` {
		t.Errorf("查套餐：%s %s", out.Path, out.Body)
	}
	def, _ := planRequest(testOpts(t), nil)
	if string(def.Body) != `{"metadata":{"ideType":"ANTIGRAVITY"}}` {
		t.Errorf("默认的请求体：%s", def.Body)
	}
	if _, err := opt.Load(Defaults(), []byte("agy: {credit_type: OTHER}")); err == nil {
		t.Error("credit_type 已经删了，写了要报错")
	}
}
