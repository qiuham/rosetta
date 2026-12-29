package deepseek_test

import (
	"strings"
	"testing"

	"rosetta/conv/deepseek"
	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	_ "rosetta/sdk/netguard"
	"rosetta/sdk/opt"
)

// 三种格式（合成请求，不发出去）：Claude 入口的请求发给 deepseek-claude 直通、Responses 入口转换后发给 deepseek-chat、
// Claude 入口转换后发给 deepseek-responses；路径、鉴权槽、默认地址照 DeepSeek 官方文档（api-docs.deepseek.com）。
func TestFormats(t *testing.T) {
	mid := &ir.Request{Model: "deepseek-v4", Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("你好")}}}}}
	for _, c := range []struct {
		conv           convert.Upstream[ir.Request, ir.Event]
		opts           any
		base, format   string
		path, slot     string
		raw            bool
		entry, bodyHas string
	}{
		{deepseek.Claude.Converter, ptr(deepseek.ClaudeDefaults()), deepseek.Claude.BaseURL, "claude", "/v1/messages", "X-Api-Key", true, "claude", `"model":"deepseek-v4"`},
		{deepseek.Chat.Converter, ptr(deepseek.ChatDefaults()), deepseek.Chat.BaseURL, "chat", "/chat/completions", "Authorization", false, "responses", `"stream_options"`},
		{deepseek.Responses.Converter, ptr(deepseek.ResponsesDefaults()), deepseek.Responses.BaseURL, "responses", "/responses", "Authorization", false, "claude", `"input"`},
	} {
		if c.conv.Format() != c.format {
			t.Errorf("%s：格式 %s", c.format, c.conv.Format())
		}
		raw := &convert.Req{Body: []byte(`{"model":"deepseek-v4","messages":[]}`)}
		var in convert.Input[ir.Request]
		if c.raw {
			in = convert.NewInput[ir.Request](raw, nil)
		} else {
			in = convert.MidInput[ir.Request](raw, mid.Clone())
		}
		out, _, err := c.conv.Build(in, &convert.Attempt{Opts: c.opts, ClientFormat: c.entry})
		if err != nil {
			t.Fatalf("%s：%v", c.format, err)
		}
		slot := false
		for _, f := range out.Header {
			slot = slot || (f.Name == c.slot && f.Slot == convert.SlotRequired)
		}
		if out.Path != c.path || !slot || !strings.Contains(string(out.Body), c.bodyHas) {
			t.Errorf("%s：%s %v %s", c.format, out.Path, out.Header, out.Body)
		}
	}
	if deepseek.Claude.BaseURL != "https://api.deepseek.com/anthropic" || deepseek.Chat.BaseURL != "https://api.deepseek.com" ||
		deepseek.Responses.BaseURL != "https://api.deepseek.com" {
		t.Error("默认地址")
	}
}

// 余额查询是平台的选项：三个转换器的默认值一样（official.yaml），号、平台设置能改。
func TestBalanceDefaults(t *testing.T) {
	want := llm.BalanceQuery{Path: "/user/balance", Field: "balance_infos.0.total_balance", CurrencyField: "balance_infos.0.currency",
		Currency: "CNY", WarnBelow: 10, LowBelow: 0.5, Every: 600}
	for name, q := range map[string]llm.BalanceQuery{"claude": deepseek.ClaudeDefaults().Balance, "chat": deepseek.ChatDefaults().Balance,
		"responses": deepseek.ResponsesDefaults().Balance} {
		if q != want {
			t.Errorf("%s：%+v", name, q)
		}
	}
	o, err := opt.Load(deepseek.ChatDefaults(), []byte("balance: {warn_below: 50}\nchat_path: /v2/chat\n"))
	if err != nil || o.Balance.WarnBelow != 50 || o.Balance.Path != "/user/balance" || o.ChatPath != "/v2/chat" {
		t.Fatalf("改选项：%+v %v", o, err)
	}
	if _, err := opt.Load(deepseek.ClaudeDefaults(), []byte("messages_path: v1\n")); err == nil {
		t.Error("messages_path 不以 / 开头要报错")
	}
}

func ptr[T any](v T) *T { return &v }
