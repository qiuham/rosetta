package antigravity_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/conv/antigravity"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/testkit"
	"rosetta/sdk/testkit/perfcap"
)

// 第四关：查额度（类别 quota_query，app/probe.go 手动查额度的样子）经转换器、核心（core.Server.Send）发出，和 agy 1.5.18 的
// POST /v1internal:retrieveUserQuotaSummary 比（样本 */*/side/*-v1internal:retrieveUserQuotaSummary.req.*，共 16 个，
// p-prod 的 3 个发到 prod 地址）：请求行、头（名字、顺序、大小写、值）、请求体，一项都不许差（没有允许清单）；连接层和样本里
// 同一个主机的连接（只报 http/1.1）比 ClientHello。

// summaryReply 是假上游的回复：形状照样本 tui-unset/two-turn/side/006 的回复（值是编的）。
const summaryReply = "HTTP/1.1 200 OK\r\nContent-Type: application/json; charset=UTF-8\r\nConnection: close\r\n\r\n" +
	`{"groups":[{"buckets":[` +
	`{"bucketId":"gemini-weekly","displayName":"Weekly Limit Remaining","window":"weekly","resetTime":"2026-12-01T04:49:33Z","remainingFraction":0.75},` +
	`{"bucketId":"gemini-5h","displayName":"Five Hour Limit Remaining","window":"5h","resetTime":"2026-11-24T22:09:36Z","remainingFraction":0.995}],` +
	`"displayName":"Gemini Models","description":"Models within this group: Gemini 4 Neon"},` +
	`{"buckets":[{"bucketId":"3p-5h","window":"5h","resetTime":"2026-11-24T22:24:40Z","remainingFraction":1},` +
	`{"bucketId":"3p-weekly","window":"weekly","resetTime":"2026-11-27T18:50:12Z"}],"displayName":"Claude and GPT models"}],` +
	`"description":"Within each group, models share a weekly limit and a 5-hour limit."}`

// summarySamples 是全部 retrieveUserQuotaSummary 请求的样本（按文件名排）。没有样本时跳过。
func summarySamples(t *testing.T) []*testkit.Wire {
	t.Helper()
	hs, _ := filepath.Glob(filepath.Join(agyDir(), "*", "*", "side", "*-v1internal:retrieveUserQuotaSummary.req.headers"))
	if len(hs) == 0 {
		t.Skip("没有 agy 样本 retrieveUserQuotaSummary：第四关没验证")
	}
	slices.Sort(hs)
	var out []*testkit.Wire
	for _, h := range hs {
		rel, _ := filepath.Rel(agyDir(), strings.TrimSuffix(h, ".req.headers"))
		out = append(out, offWire(t, rel))
	}
	return out
}

// sendSummary 用选项 o 发一次查额度，返回线上的请求和 Send 的结果。项目编号、凭据用样本里的值。
func sendSummary(t *testing.T, off *testkit.Wire, o *antigravity.Options) (*testkit.Wire, core.SideResult, error) {
	t.Helper()
	var body struct{ Project string }
	if err := json.Unmarshal(off.Body, &body); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 24, 17, 24, 40, 0, time.UTC)
	r := &coretest.Official[ir.Request, ir.Event]{Upstream: antigravity.Converter{}, Opts: o, Host: off.Header.Get("Host"),
		Attrs: core.Attrs{antigravity.AttrProject: body.Project},
		Cred:  core.Header{{Name: "Authorization", Value: off.Header.Get("Authorization")}},
		Reply: []byte(summaryReply), Now: func() time.Time { return start }, NewID: func() string { return "req0123456789abc" }}
	return r.Side(t, core.Side[ir.Request, ir.Event]{Mid: &ir.Request{}, Class: llm.ClassQuotaQuery, Caller: core.Caller{Name: "admin"}})
}

func defaults() *antigravity.Options {
	d := antigravity.Defaults()
	return &d
}

// TestOfficialQuota：每个样本都 0 差异（第 1 层默认值，没有资源也能发：查额度不用官方原文）；连接层 0 差异；
// 回复里读出 3 个窗口（没有 remainingFraction 的 bucket 跳过）。
func TestOfficialQuota(t *testing.T) {
	offs := summarySamples(t)
	conns := map[string]bool{}
	for i, off := range offs {
		w, res, err := sendSummary(t, off, defaults())
		if err != nil || res.Status != 200 {
			t.Fatalf("Send：%d %v", res.Status, err)
		}
		for _, d := range testkit.Compare(off, w, testkit.Rules{}) {
			t.Errorf("样本第 %d 个：%s", i+1, d)
		}
		if host := off.Header.Get("Host"); !conns[host] {
			conns[host] = true
			for j, c := range testkit.SampleConns(t, filepath.Join(perfcap.PrivateDir("official"), "agy"), host, "http/1.1") {
				for _, d := range testkit.CompareConn(c, w.Conn, testkit.Rules{}, false) {
					t.Errorf("%s 的连接（样本第 %d 条）：%s", host, j+1, d)
				}
			}
		}
		got := llm.Quotas(res.Meter)
		unix := func(s string) int64 { t, _ := time.Parse(time.RFC3339, s); return t.Unix() }
		want := []llm.QuotaWindow{{Scope: "Gemini Models", Minutes: 10080, UsedPercent: 25, ResetAt: unix("2026-12-01T04:49:33Z")},
			{Scope: "Gemini Models", Minutes: 300, UsedPercent: 0.5, ResetAt: unix("2026-11-24T22:09:36Z")},
			{Scope: "Claude and GPT models", Minutes: 300, UsedPercent: 0, ResetAt: unix("2026-11-24T22:24:40Z")}}
		if !slices.Equal(got, want) {
			t.Fatalf("读出的窗口：%+v", got)
		}
	}
	if len(conns) != 2 {
		t.Errorf("样本里的主机：%v", conns)
	}
}

// TestOfficialQuotaCatches：反例。换版本号、replace_headers（少 User-Agent）、headers 选项多一个头、换项目编号，都要报差异。
func TestOfficialQuotaCatches(t *testing.T) {
	off := summarySamples(t)[0]
	for name, layer := range map[string]string{
		"换版本号":            "client_version: 1.5.19",
		"replace_headers": "replace_headers: true",
		"多一个头":            "headers: [{name: X-Extra, value: '1'}]",
	} {
		o, err := opt.Load(antigravity.Defaults(), []byte(layer))
		if err != nil {
			t.Fatal(err)
		}
		w, _, _ := sendSummary(t, off, o)
		if len(testkit.Compare(off, w, testkit.Rules{})) == 0 {
			t.Errorf("%s：没报差异", name)
		}
	}
	other := *off
	other.Body = []byte(`{"project":"another-project"}`)
	w, _, _ := sendSummary(t, &other, defaults())
	if len(testkit.Compare(off, w, testkit.Rules{})) == 0 {
		t.Error("换项目编号：没报差异")
	}
}
