package codex_test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

var samplingUUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// turnMetaOf 取请求体 client_metadata["x-codex-turn-metadata"] 的原始字符串和解析后的对象。
func turnMetaOf(t *testing.T, body []byte) (string, map[string]any) {
	t.Helper()
	var obj struct {
		ClientMetadata map[string]any `json:"client_metadata"`
	}
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("请求体不是 JSON：%v", err)
	}
	for _, k := range []string{"sampling_request_id", "ws_request_header_oai_client_session"} {
		if _, ok := obj.ClientMetadata[k]; ok {
			t.Fatalf("client_metadata 顶层不该有 %s：%s", k, body)
		}
	}
	raw, ok := obj.ClientMetadata["x-codex-turn-metadata"].(string)
	if !ok {
		t.Fatalf("缺 client_metadata.x-codex-turn-metadata：%s", body)
	}
	var tm map[string]any
	if err := json.Unmarshal([]byte(raw), &tm); err != nil {
		t.Fatalf("x-codex-turn-metadata 不是 JSON：%v", err)
	}
	return raw, tm
}

func headerTurnMetaOf(t *testing.T, h convert.Header) map[string]any {
	t.Helper()
	var tm map[string]any
	if err := json.Unmarshal([]byte(h.Get("x-codex-turn-metadata")), &tm); err != nil {
		t.Fatalf("请求头 x-codex-turn-metadata 不是 JSON：%v", err)
	}
	return tm
}

func formalFrame(t *testing.T, rd convert.UpstreamReader[ir.Event]) []byte {
	t.Helper()
	var s convert.Step[ir.Event]
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.completed","response":{"id":"resp_w"}}`)}, &s)
	if len(s.Send) != 1 {
		t.Fatalf("预热结束应发一条正式帧：%d", len(s.Send))
	}
	return s.Send[0]
}

func TestSamplingRequestIDPlacement(t *testing.T) {
	a := unitAttempt(official)
	out, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	// 预热帧、WS 握手头都没有；正式请求帧的 canonical metadata 有。
	headerTM := headerTurnMetaOf(t, out.Header)
	if headerTM["sampling_request_id"] != nil {
		t.Fatalf("WS 握手头不该带 sampling_request_id：%v", headerTM)
	}
	if got := out.Header.Get("x-codex-installation-id"); got == "" || got != headerTM["installation_id"] {
		t.Fatalf("官方 OAuth 握手要带 x-codex-installation-id：%q vs %v", got, headerTM["installation_id"])
	}
	idx := func(name string) int {
		for i, f := range out.Header {
			if strings.EqualFold(f.Name, name) {
				return i
			}
		}
		t.Fatalf("握手头缺 %s", name)
		return -1
	}
	if !(idx("originator") < idx("version") && idx("version") < idx("x-codex-exclude-stream-fields") &&
		idx("openai-beta") < idx("x-codex-installation-id") && idx("x-codex-installation-id") < idx("sec-websocket-extensions")) {
		t.Fatalf("官方 0.180 握手头顺序不对：%v", out.Header)
	}
	if _, tm := turnMetaOf(t, out.Body); tm["sampling_request_id"] != nil {
		t.Fatalf("预热帧不该带 sampling_request_id：%v", tm)
	}
	formal := formalFrame(t, rd)
	raw, tm := turnMetaOf(t, formal)
	id, _ := tm["sampling_request_id"].(string)
	if !samplingUUIDRe.MatchString(id) {
		t.Fatalf("正式帧 sampling_request_id 不是 UUIDv4：%q", id)
	}
	if ids, ok := tm["predecessor_response_ids"].([]any); !ok || len(ids) != 0 {
		t.Errorf("普通请求 predecessor_response_ids 应为空数组：%v", tm["predecessor_response_ids"])
	}
	if !(strings.Index(raw, `"root_turn_id"`) < strings.Index(raw, `"sampling_request_id"`) &&
		strings.Index(raw, `"sampling_request_id"`) < strings.Index(raw, `"predecessor_response_ids"`) &&
		strings.Index(raw, `"predecessor_response_ids"`) < strings.Index(raw, `"thread_source"`)) {
		t.Fatalf("sampling/predecessor 键位不对：%s", raw)
	}

	// 同 RequestID + 同节点：重试/再 Build 值相同且正式帧字节一致。
	a2 := unitAttempt(official)
	a2.N = 3
	a2.Marks = []string{"retry"}
	out2, rd2, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a2)
	if err != nil {
		t.Fatal(err)
	}
	if got := formalFrame(t, rd2); string(got) != string(formal) {
		t.Fatalf("同请求同节点重试的正式帧应一致：\n%s\n%s", got, formal)
	}
	_ = out2

	// 不同 RequestID（即使同会话）值不同。
	a3 := unitAttempt(official)
	a3.RequestID = "req2"
	_, rd3, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a3)
	_, tm3 := turnMetaOf(t, formalFrame(t, rd3))
	if tm3["sampling_request_id"] == id {
		t.Fatal("不同请求应生成不同的 sampling_request_id")
	}

	// 同 RequestID 换节点值不同，不把同一个 ID 发给两个账号。
	a4 := unitAttempt(official)
	a4.Node = "cx02"
	_, rd4, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a4)
	_, tm4 := turnMetaOf(t, formalFrame(t, rd4))
	if tm4["sampling_request_id"] == id {
		t.Fatal("换节点应生成不同的 sampling_request_id")
	}

	// 空 RequestID 不生成固定常量。
	a5 := unitAttempt(official)
	a5.RequestID = ""
	_, rd5, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a5)
	if _, tm5 := turnMetaOf(t, formalFrame(t, rd5)); tm5["sampling_request_id"] != nil {
		t.Fatalf("空 RequestID 不该写：%v", tm5)
	}
}

func TestSamplingRequestIDHTTPFallbackAndCustom(t *testing.T) {
	// 内置 provider 临时回退 HTTP：请求体 canonical metadata 带同 RequestID + 同节点的值，兼容头不带。
	a := unitAttempt(official)
	_, rd, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	_, wsTM := turnMetaOf(t, formalFrame(t, rd))
	want := wsTM["sampling_request_id"].(string)

	fa := unitAttempt(official, codex.MarkWSFallback)
	out, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), fa)
	if err != nil || out.Transport != convert.TransportHTTP {
		t.Fatalf("回退 HTTP：%v %v", out.Transport, err)
	}
	if h := headerTurnMetaOf(t, out.Header); h["sampling_request_id"] != nil {
		t.Fatalf("HTTP 兼容头不该带 sampling_request_id：%v", h)
	}
	if got := out.Header.Get("x-codex-installation-id"); got == "" {
		t.Fatal("官方 OAuth 的 HTTP 回退也应带 x-codex-installation-id 头")
	}
	_, tm := turnMetaOf(t, out.Body)
	if tm["sampling_request_id"] != want {
		t.Fatalf("WS→HTTP 回退应沿用同一 sampling_request_id：%v，要 %s", tm["sampling_request_id"], want)
	}

	// 自定义 HTTP provider（auto，非内置地址）也带（0.180 实测 HTTP body 的 client_metadata 有 sampling_request_id）。
	custom := unitAttempt("https://relay.example.com/codex")
	out, _, err = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), custom)
	if err != nil || out.Transport != convert.TransportHTTP {
		t.Fatalf("自定义 HTTP：%v %v", out.Transport, err)
	}
	if _, tm := turnMetaOf(t, out.Body); tm["sampling_request_id"] == nil {
		t.Fatalf("自定义 HTTP provider 也该带 sampling_request_id：%v", tm)
	}
	if h := headerTurnMetaOf(t, out.Header); h["sampling_request_id"] != nil {
		t.Fatalf("自定义 HTTP 兼容头不该带：%v", h)
	}
	if out.Header.Get("x-codex-installation-id") != "" {
		t.Fatal("非官方 OAuth 的自定义 HTTP provider 不该带 x-codex-installation-id")
	}

	// 强制 websocket 的非内置地址按内置 provider 形状：正式帧带，预热不带。
	o := codex.Defaults()
	o.Transport = codex.TransportWebSocket
	wa := unitAttempt("https://relay.example.com/codex")
	wa.Opts = &o
	out, rd, err = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), wa)
	if err != nil || out.Transport != convert.TransportWebSocket {
		t.Fatalf("强制 WS：%v %v", out.Transport, err)
	}
	if _, tm := turnMetaOf(t, out.Body); tm["sampling_request_id"] != nil {
		t.Fatalf("强制 WS 预热帧不带：%v", tm)
	}
	if _, tm := turnMetaOf(t, formalFrame(t, rd)); tm["sampling_request_id"] == nil {
		t.Fatal("强制 WS 正式帧应带 sampling_request_id")
	}
	if out.Header.Get("x-codex-installation-id") != "" {
		t.Fatal("强制 WS 的非官方地址不带 x-codex-installation-id")
	}

	// 强制 HTTP 的 chatgpt 地址按自定义 HTTP provider 形状：body 带 sampling_request_id。
	o = codex.Defaults()
	o.Transport = codex.TransportHTTP
	ha := unitAttempt(official)
	ha.Opts = &o
	out, _, err = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), ha)
	if err != nil || out.Transport != convert.TransportHTTP {
		t.Fatalf("强制 HTTP：%v %v", out.Transport, err)
	}
	if _, tm := turnMetaOf(t, out.Body); tm["sampling_request_id"] == nil {
		t.Fatalf("强制 HTTP 的 chatgpt 地址按自定义 HTTP 形状应带 sampling_request_id：%v", tm)
	}
	if out.Header.Get("x-codex-installation-id") == "" {
		t.Fatal("强制 HTTP 的 chatgpt 地址仍属官方 OAuth 目标，要带 x-codex-installation-id")
	}
}

// TestSamplingRequestIDTUI：TUI 首轮预热不带；正式帧带；连接没了但会话已知（握手头是 turn kind）时握手头仍不带、
// 完整历史正文带新 ID；复用连接发增量时正文也带新 ID，且 previous_response_id/增量不受影响。
func TestSamplingRequestIDTUI(t *testing.T) {
	a1 := unitAttempt(official)
	a1.RequestID = "req-tui-1"
	out1, rd1 := build(t, tuiReq("记住 391"), a1)
	if h := headerTurnMetaOf(t, out1.Header); h["sampling_request_id"] != nil {
		t.Fatalf("TUI 预热握手头不该带 sampling_request_id：%v", h)
	}
	if _, tm := turnMetaOf(t, out1.Body); tm["sampling_request_id"] != nil {
		t.Fatalf("TUI 预热帧不该带 sampling_request_id：%v", tm)
	}
	st, sends, f, _ := feed(rd1, append([]string{warmDone}, answer("resp_1", "好")...)...)
	if f != nil || len(sends) != 1 || st == nil {
		t.Fatalf("TUI 首轮：失败 %v，发 %d 条，状态 %q", f, len(sends), st)
	}
	_, tm1 := turnMetaOf(t, sends[0])
	first, _ := tm1["sampling_request_id"].(string)
	if !samplingUUIDRe.MatchString(first) {
		t.Fatalf("TUI 首轮正式帧 sampling_request_id：%q", first)
	}

	// 会话记得但连接没了（Held=false）：新连接、不预热、发完整历史、握手头是 turn kind 但不带 sampling。
	a2 := unitAttempt(official)
	a2.RequestID = "req-tui-2"
	a2.Session = &core.Session{Data: st}
	out2, _ := build(t, tuiReq("记住 391", "好", "数字是几？"), a2)
	if out2.Reuse || strings.Contains(string(out2.Body), `"generate":false`) {
		t.Fatalf("连接没了应新开且不预热：reuse %v body=%.120s", out2.Reuse, out2.Body)
	}
	h2 := headerTurnMetaOf(t, out2.Header)
	if h2["request_kind"] != "turn" || h2["sampling_request_id"] != nil {
		t.Fatalf("TUI turn 握手头不能带 sampling_request_id：%v", h2)
	}
	_, tm2 := turnMetaOf(t, out2.Body)
	second, _ := tm2["sampling_request_id"].(string)
	if !samplingUUIDRe.MatchString(second) || second == first {
		t.Fatalf("TUI 新请求完整历史正文 sampling_request_id：%q，首轮 %s", second, first)
	}

	// 复用连接、发增量：正文带新 ID，previous_response_id 仍工作。
	a3 := unitAttempt(official)
	a3.RequestID = "req-tui-3"
	a3.Session = &core.Session{Data: st, Held: true}
	out3, _ := build(t, tuiReq("记住 391", "好", "数字是几？"), a3)
	if !out3.Reuse || !strings.Contains(string(out3.Body), `"previous_response_id":"resp_1"`) {
		t.Fatalf("TUI 第二轮应复用连接发增量：reuse %v body=%.160s", out3.Reuse, out3.Body)
	}
	_, tm3 := turnMetaOf(t, out3.Body)
	third, _ := tm3["sampling_request_id"].(string)
	if !samplingUUIDRe.MatchString(third) || third == first || third == second {
		t.Fatalf("TUI 增量正文 sampling_request_id：%q，前两轮 %s/%s", third, first, second)
	}
}

func TestPredecessorResponseIDs(t *testing.T) {
	// 先取这一轮（同 RequestID/节点/Start 的第一次构建）的 turn_id。
	a := unitAttempt(official)
	_, rd0, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	_, tm0 := turnMetaOf(t, formalFrame(t, rd0))
	turn, _ := tm0["turn_id"].(string)
	if turn == "" {
		t.Fatal("首轮缺 turn_id")
	}
	pred := func(state string) []any {
		t.Helper()
		b := unitAttempt(official)
		b.Session = &convert.Session{Data: []byte(state)}
		_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), b)
		if err != nil {
			t.Fatal(err)
		}
		_, tm := turnMetaOf(t, formalFrame(t, rd))
		ids, _ := tm["predecessor_response_ids"].([]any)
		return ids
	}
	// 同一轮才带（状态里记了 RespTurn 且等于本轮）；跨轮、缺 RespTurn 都不带（不能当同轮）。
	if ids := pred(`{"r":"resp_prev","rt":"` + turn + `"}`); len(ids) != 1 || ids[0] != "resp_prev" {
		t.Fatalf("同轮 predecessor_response_ids=%v，要 [resp_prev]", ids)
	}
	for _, state := range []string{`{"r":"resp_prev"}`, `{"r":"resp_prev","rt":"other-turn"}`} {
		if ids := pred(state); len(ids) != 0 {
			t.Fatalf("状态 %s 不该带 predecessor_response_ids：%v", state, ids)
		}
	}
}

// TestReplyTurnIDs：同一段连续模型回复项（reasoning/message/function_call）共用一个回复段 turn_id，且不同于客户端轮次；
// 工具结果把回复段隔开后，下一段模型回复换一个号。样本只有单条 assistant 回复，连续关系和分段按客户端/工具结果边界推断。
func TestReplyTurnIDs(t *testing.T) {
	r := unitReq()
	r.Messages = []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("a")}}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{
			{Kind: ir.KindThinking, Text: ir.S("想"), Ext: ir.Ext{"responses": {Known: map[string]json.RawMessage{"encrypted_content": []byte(`"enc"`)}}}},
			{Kind: ir.KindText, Text: ir.S("好")},
			{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "c1", Name: "exec", Input: []byte(`{}`)}},
		}},
		{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "c1", Content: []ir.Block{{Kind: ir.KindText, Text: ir.S("ok")}}}}}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("完")}}},
	}
	a := unitAttempt(official)
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, r), a)
	if err != nil {
		t.Fatal(err)
	}
	frame := formalFrame(t, rd)
	_, tm := turnMetaOf(t, frame)
	clientTurn, _ := tm["turn_id"].(string)
	var obj struct {
		Input []struct {
			Type string `json:"type"`
			Role string `json:"role"`
			Meta struct {
				TurnID string `json:"turn_id"`
			} `json:"internal_chat_message_metadata_passthrough"`
		} `json:"input"`
	}
	if err := json.Unmarshal(frame, &obj); err != nil {
		t.Fatal(err)
	}
	var replyIDs []string
	for _, it := range obj.Input {
		name := it.Type
		if it.Type == "message" {
			name += "/" + it.Role
		}
		if it.Type == "reasoning" || it.Type == "function_call" || it.Type == "message" && it.Role == "assistant" {
			if it.Meta.TurnID == "" {
				t.Fatalf("%s 缺回复段 turn_id", name)
			}
			replyIDs = append(replyIDs, it.Meta.TurnID)
			if it.Meta.TurnID == clientTurn {
				t.Fatalf("%s 的回复段 turn_id 不能等于客户端轮次：%s", name, clientTurn)
			}
		}
	}
	if len(replyIDs) < 3 {
		t.Fatalf("回复项不够：%v（input=%+v）", replyIDs, obj.Input)
	}
	if replyIDs[0] != replyIDs[1] || replyIDs[1] != replyIDs[2] {
		t.Fatalf("同一段连续回复项应共用一个 turn_id：%v", replyIDs)
	}
	if replyIDs[len(replyIDs)-1] == replyIDs[0] {
		t.Fatalf("工具结果后的新回复段应换 turn_id：%v", replyIDs)
	}
	// TUI 附带请求（ownsState=false）即便会话状态里 RespTurn 命中，也不带主会话的 predecessor。
	_, rdT, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, tuiReq("记住 391")), unitAttempt(official))
	if err != nil {
		t.Fatal(err)
	}
	_, tmT := turnMetaOf(t, formalFrame(t, rdT))
	tuiTurn, _ := tmT["turn_id"].(string)
	side := unitAttempt(official)
	side.Class = llm.ClassTitle
	side.Session = &convert.Session{Data: []byte(`{"r":"resp_main","rt":"` + tuiTurn + `","p":"props"}`), Held: true}
	sout, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, tuiReq("记住 391")), side)
	if err != nil {
		t.Fatal(err)
	}
	all := string(sout.Body)
	for _, f := range sout.Header {
		all += "\n" + f.Name + ": " + f.Value
	}
	if strings.Contains(all, "resp_main") {
		t.Fatalf("TUI 附带请求不该带主会话的 predecessor：%s", all)
	}
}
