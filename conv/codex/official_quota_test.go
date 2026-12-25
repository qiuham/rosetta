package codex_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/testkit"
)

// 第四关：查额度（类别 quota_query，app/probe.go 手动查额度的样子）经转换器、核心（core.Server.Send）发出，和交互式 Codex 0.180.0
// 的 GET /backend-api/wham/usage 比（样本 tui-unset、tui-openai 的 side/*-wham_usage.req.headers，共 8 个）：
// 请求行、头的名字和值（HTTP/2 不比顺序）、没有请求体，允许清单外 0 差异（这里没有允许清单：一项都不许差）；
// 连接层和样本里 chatgpt.com 的 HTTP 连接（ALPN h2、http/1.1）比 ClientHello。cookie 不比（同对话请求，见 skipCookie）。

// whamReply 是假上游的回复：形状照样本 side/005-wham_usage.resp.body（值是编的）。
const whamReply = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n" +
	`{"plan_type":"pro","rate_limit":{"allowed":true,"limit_reached":false,` +
	`"primary_window":{"used_percent":42,"limit_window_seconds":18000,"reset_after_seconds":600,"reset_at":1795976634},` +
	`"secondary_window":{"used_percent":18.5,"limit_window_seconds":604800,"reset_after_seconds":6000,"reset_at":1796000000}},` +
	`"code_review_rate_limit":null,"additional_rate_limits":null,"credits":{"has_credits":true}}`

// whamSamples 是全部 wham/usage 请求的样本。没有样本时跳过。
func whamSamples(t *testing.T) []*testkit.Wire {
	t.Helper()
	var hs []string
	for _, set := range []string{"tui-unset", "tui-openai"} {
		m, _ := filepath.Glob(filepath.Join(sampleDir(set), "*", "side", "*-wham_usage.req.headers"))
		hs = append(hs, m...)
	}
	if len(hs) == 0 {
		t.Skip("没有官方样本 wham_usage：第四关没验证")
	}
	var out []*testkit.Wire
	for _, h := range hs {
		raw, err := os.ReadFile(h)
		if err != nil {
			t.Fatal(err)
		}
		w, err := testkit.ParseHeaderFile(raw)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, w)
	}
	return out
}

// sendQuota 用选项 o（nil 是第 1 层默认值）发一次查额度，返回线上的请求和 Send 的结果。凭据用样本里的值（打了码）。
func sendQuota(t *testing.T, off *testkit.Wire, o *codex.Options) (*testkit.Wire, core.SideResult, error) {
	t.Helper()
	if o == nil {
		d := codex.Defaults()
		o = &d
	}
	start := time.Date(2026, 11, 24, 3, 30, 0, 0, time.UTC)
	r := &coretest.Official[ir.Request, ir.Event]{Upstream: codex.Converter{}, Opts: o,
		Host: "chatgpt.com", Endpoint: core.Endpoint{BaseURL: "/backend-api/codex"},
		Cred: core.Header{{Name: "Authorization", Value: off.Header.Get("authorization")},
			{Name: "Chatgpt-Account-Id", Value: off.Header.Get("chatgpt-account-id")}},
		Reply: []byte(whamReply), Now: func() time.Time { return start }, NewID: func() string { return "req0123456789abc" }}
	return r.Side(t, core.Side[ir.Request, ir.Event]{Mid: &ir.Request{}, Class: llm.ClassQuotaQuery, Caller: core.Caller{Name: "admin"}})
}

var quotaRules = testkit.Rules{UnorderedHeaders: true, SkipHeaders: []string{"cookie"}}

// sampleOpts 是第 1 层默认值，只把 platform 换成采集机器的值（Ubuntu 24.4.0; x86_64）：这样 User-Agent 也逐字节比。
// 默认值的 platform 是中性的（对话请求的允许清单 header.user-agent 同理），TestOfficialQuota 另查默认值只差 User-Agent。
func sampleOpts() *codex.Options {
	o := codex.Defaults()
	o.Platform = "Ubuntu 24.4.0; x86_64"
	return &o
}

// TestOfficialQuota：8 个样本都 0 差异；连接层对样本里每条谈成 h2 的 chatgpt.com 连接 0 差异；回复里读出两个窗口。
// 第 1 层默认值只差 User-Agent 括号里的系统。
func TestOfficialQuota(t *testing.T) {
	offs := whamSamples(t)
	r := rules(t, false)
	var conns []*testkit.Conn
	for _, c := range testkit.SampleConns(t, sampleDir(), "chatgpt.com", "h2,http/1.1") {
		if c.ALPN == "h2" {
			conns = append(conns, c)
		}
	}
	for i, off := range offs {
		w, res, err := sendQuota(t, off, sampleOpts())
		if err != nil || res.Status != 200 {
			t.Fatalf("Send：%d %v", res.Status, err)
		}
		report(t, "wham_usage#"+string(rune('1'+i)), testkit.Compare(off, w, quotaRules))
		if i == 0 {
			t.Logf("样本里谈成 h2 的 chatgpt.com 连接 %d 条", len(conns))
			for j, c := range conns {
				for _, d := range testkit.CompareConn(c, w.Conn, r, shuffled(t, false)) {
					if d.Kind != "允许清单这一行没用上" {
						t.Errorf("连接（样本第 %d 条）：%s", j+1, d)
					}
				}
			}
		}
		got := llm.Quotas(res.Meter)
		want := []llm.QuotaWindow{{Minutes: 300, UsedPercent: 42, ResetAt: 1795976634}, {Minutes: 10080, UsedPercent: 18.5, ResetAt: 1796000000}}
		if !slices.Equal(got, want) {
			t.Fatalf("读出的窗口：%+v", got)
		}
	}
	w, _, _ := sendQuota(t, offs[0], nil)
	d := testkit.Compare(offs[0], w, quotaRules)
	if len(d) != 1 || d[0].Path != "header.user-agent" {
		t.Errorf("默认值要只差 User-Agent：%v", d)
	}
	if ua := w.Header.Get("user-agent"); ua != "codex-tui/0.180.0 (Ubuntu 22.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)" {
		t.Errorf("默认值的 User-Agent：%s", ua)
	}
}

// TestOfficialQuotaCatches：反例。换 originator（User-Agent 不同）、replace_headers（少 User-Agent）、headers 选项多加一个头、
// 少写一个头、多一个请求体，都要报差异。
func TestOfficialQuotaCatches(t *testing.T) {
	off := whamSamples(t)[0]
	opts := map[string]func(o *codex.Options){
		"换 originator":    func(o *codex.Options) { o.TUIOriginator = "codex_exec" },
		"replace_headers": func(o *codex.Options) { o.ReplaceHeaders = true },
		"多一个头":            func(o *codex.Options) { o.Headers = []opt.Header{{Name: "x-extra", Value: "1"}} },
	}
	for name, f := range opts {
		o := sampleOpts()
		f(o)
		w, _, _ := sendQuota(t, off, o)
		if len(testkit.Compare(off, w, quotaRules)) == 0 {
			t.Errorf("%s：没报差异", name)
		}
	}
	w, _, _ := sendQuota(t, off, sampleOpts())
	if d := testkit.Compare(off, w, quotaRules); len(d) != 0 {
		t.Fatalf("没改时就有差异 %v", d)
	}
	less := *w
	less.Header = slicesDelete(w.Header, "x-openai-codex-luna-reserve")
	body := *w
	body.Body = []byte("{}")
	for name, x := range map[string]*testkit.Wire{"少一个头": &less, "多请求体": &body} {
		if len(testkit.Compare(off, x, quotaRules)) == 0 {
			t.Errorf("%s：没报差异", name)
		}
	}
}

func slicesDelete(h core.Header, name string) core.Header {
	return slices.DeleteFunc(slices.Clone(h), func(f core.Field) bool { return strings.EqualFold(f.Name, name) })
}
