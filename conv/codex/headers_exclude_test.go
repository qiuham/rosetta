package codex_test

import (
	"testing"

	"rosetta/conv/codex"
	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
)

func loadOpts(t *testing.T, layer string) *codex.Options {
	t.Helper()
	o, err := opt.Load(codex.Defaults(), []byte(layer))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func headerIdx(h convert.Header, name string) int {
	for i := range h {
		if h[i].Name == name {
			return i
		}
	}
	return -1
}

// TestExcludeHeadersDefault：HTTP/WS 握手默认带 0.180 的两个响应排除头，顺序在 beta 前；body client_metadata 不带。
func TestExcludeHeadersDefault(t *testing.T) {
	const ex = "tools,usage.attribution"
	const sf = "delta.sequence_number,reasoning.added.encrypted_content"
	check := func(name string, h convert.Header) {
		t.Helper()
		if h.Get("x-codex-exclude") != ex || h.Get("x-codex-exclude-stream-fields") != sf {
			t.Fatalf("%s 默认头：exclude=%q stream=%q", name, h.Get("x-codex-exclude"), h.Get("x-codex-exclude-stream-fields"))
		}
		iSF, iEx, iBeta := headerIdx(h, "x-codex-exclude-stream-fields"), headerIdx(h, "x-codex-exclude"), headerIdx(h, "x-codex-beta-features")
		if iSF < 0 || iEx < 0 || iBeta < 0 || !(iSF < iEx && iEx < iBeta) {
			t.Fatalf("%s 头顺序：stream=%d exclude=%d beta=%d", name, iSF, iEx, iBeta)
		}
	}
	// HTTP（自定义地址走 HTTP 形状）。
	relay := "https://relay.example.com/codex"
	hout, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(relay))
	if err != nil {
		t.Fatal(err)
	}
	check("HTTP", hout.Header)
	if cm := clientMeta(t, hout.Body); cm["x-codex-exclude"] != nil || cm["x-codex-exclude-stream-fields"] != nil {
		t.Fatalf("HTTP body 不该带排除头：%v", cm)
	}
	// WS 握手 + 预热/正式帧。
	wa := unitAttempt(official)
	wout, wrd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), wa)
	if err != nil {
		t.Fatal(err)
	}
	check("WS 握手", wout.Header)
	if cm := clientMeta(t, wout.Body); cm["x-codex-exclude"] != nil || cm["x-codex-exclude-stream-fields"] != nil {
		t.Fatalf("WS 预热 body 不该带排除头：%v", cm)
	}
	wrd.ReadHead(101, nil)
	var s convert.Step[ir.Event]
	wrd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &s)
	if len(s.Send) != 1 {
		t.Fatal("预热后没有正式帧")
	}
	if cm := clientMeta(t, s.Send[0]); cm["x-codex-exclude"] != nil || cm["x-codex-exclude-stream-fields"] != nil {
		t.Fatalf("WS 正式 body 不该带排除头：%v", cm)
	}
}

// TestExcludeHeadersOptions：Wire 空串不写、Retain 值、headers 覆盖/显式空值/删除、replace_headers 仍发送。
func TestExcludeHeadersOptions(t *testing.T) {
	buildAt := func(t *testing.T, base, mode string) *convert.OutRequest {
		t.Helper()
		a := unitAttempt(base)
		a.Opts = loadOpts(t, mode)
		out, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	build := func(t *testing.T, mode string) *convert.OutRequest { return buildAt(t, official, mode) }
	// opt.Load 用空串清掉 official.yaml 默认值；WS 和 HTTP 都不生成头（不是空值头）。
	for _, base := range []string{official, "https://relay.example.com/codex"} {
		out := buildAt(t, base, "exclude: \"\"\nexclude_stream_fields: \"\"\n")
		if headerIdx(out.Header, "x-codex-exclude") >= 0 || headerIdx(out.Header, "x-codex-exclude-stream-fields") >= 0 {
			t.Fatalf("Wire 空串应不写：%v", out.Header)
		}
		// replace_headers 不跳过这两个非身份头（HTTP/WS 都测）。
		out = buildAt(t, base, "replace_headers: true\n")
		if out.Header.Get("x-codex-exclude") != "tools,usage.attribution" || out.Header.Get("x-codex-exclude-stream-fields") != "delta.sequence_number,reasoning.added.encrypted_content" {
			t.Fatalf("replace_headers 应仍带排除头：%q %q", out.Header.Get("x-codex-exclude"), out.Header.Get("x-codex-exclude-stream-fields"))
		}
	}
	out := build(t, "exclude: \"\"\nexclude_stream_fields: \"\"\n")
	if headerIdx(out.Header, "x-codex-exclude") >= 0 || headerIdx(out.Header, "x-codex-exclude-stream-fields") >= 0 {
		t.Fatalf("Wire 空串应不写：%v", out.Header)
	}
	// Wire 值 tools 等价官方 Retain；流字段默认仍在。
	out = build(t, "exclude: tools\n")
	if out.Header.Get("x-codex-exclude") != "tools" || out.Header.Get("x-codex-exclude-stream-fields") != "delta.sequence_number,reasoning.added.encrypted_content" {
		t.Fatalf("Retain/默认流字段：%q %q", out.Header.Get("x-codex-exclude"), out.Header.Get("x-codex-exclude-stream-fields"))
	}
	// headers 覆盖：流字段显式空值要发出空头；exclude 改值。
	out = build(t, "headers: [{name: x-codex-exclude-stream-fields, value: \"\"}, {name: x-codex-exclude, value: tools}]\n")
	if headerIdx(out.Header, "x-codex-exclude-stream-fields") < 0 || out.Header.Get("x-codex-exclude-stream-fields") != "" || out.Header.Get("x-codex-exclude") != "tools" {
		t.Fatalf("headers 覆盖：%v", out.Header)
	}
	// headers 删除后不会被默认逻辑补回。
	out = build(t, "headers: [{name: x-codex-exclude, delete: true}, {name: x-codex-exclude-stream-fields, delete: true}]\n")
	if headerIdx(out.Header, "x-codex-exclude") >= 0 || headerIdx(out.Header, "x-codex-exclude-stream-fields") >= 0 {
		t.Fatalf("headers 删除没生效：%v", out.Header)
	}
}

// TestExcludeHeadersSideRequests：查额度/查卡/用卡等旁路请求不带这两个 Wire 默认的对话响应排除头
// （通用 headers 选项仍按通用逻辑作用于所有请求，不在这里断言）。
func TestExcludeHeadersSideRequests(t *testing.T) {
	for _, class := range []string{llm.ClassQuotaQuery, llm.ClassCardQuery, llm.ClassCardUse} {
		a := unitAttempt(official)
		a.Class = class
		if class == llm.ClassCardUse {
			a.RouteAttrs = map[string]string{llm.AttrCardID: "cr_a", llm.AttrUseID: "use_1"}
		}
		out, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
		if err != nil {
			t.Fatalf("%s：%v", class, err)
		}
		if headerIdx(out.Header, "x-codex-exclude") >= 0 || headerIdx(out.Header, "x-codex-exclude-stream-fields") >= 0 {
			t.Fatalf("%s 旁路请求不该带排除头：%v", class, out.Header)
		}
	}
}
