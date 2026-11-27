package antigravity_test

import (
	"os"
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
)

// 第四关（v3-credits 起）：查套餐（类别 plan_query；以前是查 AI 点数，11-27 点数去掉了）经转换器、核心发出，和 agy 1.5.18 的
// POST /v1internal:loadCodeAssist 比（样本 */*/side/*-v1internal:loadCodeAssist.req.*，有请求体的全部）：请求行、头（名字、顺序、
// 大小写、值）、请求体，一项都不许差。回复照样本的形状认出套餐，不交点数。

func loadSamples(t *testing.T) []string {
	t.Helper()
	hs, _ := filepath.Glob(filepath.Join(agyDir(), "*", "*", "side", "*-v1internal:loadCodeAssist.req.body"))
	if len(hs) == 0 {
		t.Skip("没有 agy 样本 loadCodeAssist：第四关没验证")
	}
	slices.Sort(hs)
	var out []string
	for _, h := range hs {
		rel, _ := filepath.Rel(agyDir(), strings.TrimSuffix(h, ".req.body"))
		out = append(out, rel)
	}
	return out
}

func sendLoad(t *testing.T, off *testkit.Wire, o *antigravity.Options, reply []byte) (*testkit.Wire, core.SideResult, error) {
	t.Helper()
	start := time.Date(2026, 11, 27, 3, 0, 0, 0, time.UTC)
	r := &coretest.Official[ir.Request, ir.Event]{Upstream: antigravity.Converter{}, Opts: o, Host: off.Header.Get("Host"),
		Cred:  core.Header{{Name: "Authorization", Value: off.Header.Get("Authorization")}},
		Reply: reply, Now: func() time.Time { return start }, NewID: func() string { return "req0123456789abc" }}
	return r.Side(t, core.Side[ir.Request, ir.Event]{Mid: &ir.Request{}, Class: llm.ClassPlanQuery, Caller: core.Caller{Name: "admin"}})
}

func jsonReply(body string) []byte {
	return []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json; charset=UTF-8\r\nConnection: close\r\n\r\n" + body)
}

// TestOfficialLoadCodeAssist：每个样本 0 差异；样本自己的回复认出套餐（都是 Ultra），不交点数的计量。
func TestOfficialLoadCodeAssist(t *testing.T) {
	names := loadSamples(t)
	for _, name := range names {
		off := offWire(t, name)
		resp, err := os.ReadFile(agyDir(name + ".resp.body"))
		if err != nil {
			t.Fatal(err)
		}
		w, res, err := sendLoad(t, off, defaults(), jsonReply(string(resp)))
		if err != nil || res.Status != 200 {
			t.Fatalf("Send：%d %v", res.Status, err)
		}
		for _, d := range testkit.Compare(off, w, testkit.Rules{}) {
			t.Errorf("%s：%s", name, d)
		}
		if p, _ := llm.PlanOf(res.Meter); p != "Ultra" {
			t.Errorf("%s：样本回复认出的套餐 %q", name, p)
		}
		for _, m := range res.Meter {
			if strings.Contains(m.Name, "credit") || strings.Contains(m.Name, "balance") {
				t.Errorf("%s：不该交点数的计量 %+v", name, m)
			}
		}
	}
	t.Logf("比了 %d 个样本", len(names))
}

// TestOfficialLoadCodeAssistCatches：反例。以前的请求体（多 ideVersion、ideName）、换版本号，都要报差异。
func TestOfficialLoadCodeAssistCatches(t *testing.T) {
	off := offWire(t, loadSamples(t)[0])
	w, _, _ := sendLoad(t, off, defaults(), jsonReply("{}"))
	old := *w
	old.Body = []byte(`{"metadata":{"ideType":"ANTIGRAVITY","ideVersion":"1.5.16","ideName":"antigravity"}}`)
	if len(testkit.Compare(off, &old, testkit.Rules{})) == 0 {
		t.Error("以前的请求体：没报差异")
	}
	o, err := opt.Load(antigravity.Defaults(), []byte("client_version: 1.5.19"))
	if err != nil {
		t.Fatal(err)
	}
	w, _, _ = sendLoad(t, off, o, jsonReply("{}"))
	if len(testkit.Compare(off, w, testkit.Rules{})) == 0 {
		t.Error("换版本号：没报差异")
	}
}
