package codex_test

import (
	"strings"
	"testing"

	"rosetta/conv/codex"
	"rosetta/sdk/convert"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
)

// 改选项后发出的请求跟着变（v4-options）：UA 模板、两种头的先后、头的值、路径、请求体里的值。
func TestOptionsChangeRequest(t *testing.T) {
	o, err := opt.Load(codex.Defaults(), []byte(`
user_agent: "my-ua/{version} {originator}"
http_header_order: [user-agent, accept, originator]
ws_header_order: [openai-beta, user-agent]
openai_beta: responses_websockets=2099-01-01
accept: application/x-test
responses_path: /v2/responses
verbosity: high
reasoning_context: this_turn
access_programs: {cyber: elevated}
turn_metadata: {sandbox: none, analytics_enabled: false}
`))
	if err != nil {
		t.Fatal(err)
	}
	// HTTP
	a := unitAttempt("https://relay.example.com/codex")
	a.Opts = o
	out, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	if out.Path != "/v2/responses" {
		t.Errorf("路径：%s", out.Path)
	}
	if ua := out.Header.Get("user-agent"); ua != "my-ua/"+o.ClientVersion+" codex_exec" {
		t.Errorf("UA：%q", ua)
	}
	if got := names(out.Header)[:3]; strings.Join(got, ",") != "user-agent,accept,originator" {
		t.Errorf("HTTP 头的先后：%v", names(out.Header))
	}
	if out.Header.Get("accept") != "application/x-test" {
		t.Errorf("accept：%q", out.Header.Get("accept"))
	}
	body := string(out.Body)
	for _, want := range []string{`"verbosity":"high"`, `"context":"this_turn"`, `"originator":"codex_exec"`,
		`\"sandbox\":\"none\"`, `\"analytics_enabled\":false`} {
		if !strings.Contains(body, want) {
			t.Errorf("请求体里没有 %s：%s", want, body)
		}
	}
	if strings.Contains(body, "mcp_attribution") {
		t.Errorf("0.180 不再发送 mcp_attribution：%s", body)
	}
	// WebSocket
	a = unitAttempt(official)
	a.Opts = o
	out, _, err = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(out.Header)[:2]; strings.Join(got, ",") != "openai-beta,user-agent" || out.Header.Get("openai-beta") != "responses_websockets=2099-01-01" {
		t.Errorf("WebSocket 头：%v %q", names(out.Header), out.Header.Get("openai-beta"))
	}
	// 正式请求帧在预热回复结束以后发，这里只看预热帧没有 access_programs、路径照选项
	if out.Path != "/v2/responses" || strings.Contains(string(out.Body), "access_programs") {
		t.Errorf("WebSocket 路径、预热帧：%s %s", out.Path, out.Body)
	}
	// 写错的路径报错
	if _, err := opt.Load(codex.Defaults(), []byte(`quota_path: wham`)); err == nil {
		t.Error("quota_path 不以 / 开头要报错")
	}
	// 0.180 删掉的旧字段：未知键拒绝，不做兼容读取
	if _, err := opt.Load(codex.Defaults(), []byte(`mcp_attribution: '{"status":"x"}'`)); err == nil {
		t.Error("旧 mcp_attribution 配置要按未知键报错")
	}
}

// 默认值下头的先后和不排时一样（第四关另外比样本）：两种头顺序列表的默认值把组装出的头全列到了。
func TestDefaultHeaderOrderComplete(t *testing.T) {
	d := codex.Defaults()
	for base, order := range map[string][]string{official: d.WSHeaderOrder, "https://relay.example.com/codex": d.HTTPHeaderOrder} {
		a := unitAttempt(base)
		a.StickyKey = "s1"
		out, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names(out.Header) {
			found := false
			for _, x := range order {
				found = found || strings.EqualFold(x, n)
			}
			if !found {
				t.Errorf("%s：头 %s 不在默认顺序里", base, n)
			}
		}
	}
}

func names(h convert.Header) []string {
	out := make([]string, 0, len(h))
	for _, f := range h {
		out = append(out, strings.ToLower(f.Name))
	}
	return out
}
