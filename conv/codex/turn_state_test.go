package codex_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

func parseRawState(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if len(b) == 0 || json.Unmarshal(b, &m) != nil {
		t.Fatalf("状态不是 JSON：%q", b)
	}
	return m
}

func stateTurn(t *testing.T, b []byte) (turn, token string) {
	t.Helper()
	var st struct {
		Turn  string `json:"turn"`
		Token string `json:"turn_state"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st.Turn, st.Token
}

func feedWS(t *testing.T, rd convert.UpstreamReader[ir.Event], frames ...string) convert.Step[ir.Event] {
	t.Helper()
	var last convert.Step[ir.Event]
	for _, f := range frames {
		last = convert.Step[ir.Event]{}
		rd.Feed(convert.RawEvent{Frame: []byte(f)}, &last)
	}
	return last
}

// wsTurnState 跑一次 WS 正式请求（预热+正式），返回完成的 Step 和捕获的正式帧。
func wsTurnState(t *testing.T, a *convert.Attempt, req *ir.Request, meta ...string) (convert.Step[ir.Event], []byte) {
	t.Helper()
	if req == nil {
		req = unitReq()
	}
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, req), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(101, nil)
	var last convert.Step[ir.Event]
	last = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &last)
	var sent []byte
	if len(last.Send) > 0 {
		sent = last.Send[0]
	}
	for _, m := range meta {
		last = convert.Step[ir.Event]{}
		rd.Feed(convert.RawEvent{Frame: []byte(m)}, &last)
	}
	for _, m := range answer("resp_1", "好") {
		last = convert.Step[ir.Event]{}
		rd.Feed(convert.RawEvent{Frame: []byte(m)}, &last)
	}
	last = convert.Step[ir.Event]{}
	if !rd.Finish(&last) {
		t.Fatalf("WS 没正常结束")
	}
	return last, sent
}

func clientMeta(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var obj struct {
		ClientMetadata map[string]any `json:"client_metadata"`
	}
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("请求体不是 JSON：%v %s", err, body)
	}
	return obj.ClientMetadata
}

func metaFrame(tok string) string {
	return `{"type":"response.metadata","headers":{"x-codex-turn-state":"` + tok + `"}}`
}

// TestTurnStateWirePlacement：token 在 HTTP 请求头、WS 正式/预热帧 client_metadata；WS 握手头不带；HTTP body 不带。
func TestTurnStateWirePlacement(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	a := unitAttempt(official)
	a.Start, a.Now = t0, t0
	done, _ := wsTurnState(t, a, nil, metaFrame("ts-1"))
	if done.Session == nil {
		t.Fatal("成功应写 turn 状态")
	}
	turn, tok := stateTurn(t, done.Session)
	if turn == "" || tok != "ts-1" {
		t.Fatalf("状态：turn=%q token=%q raw=%s", turn, tok, done.Session)
	}

	// HTTP：请求头带。
	relay := "https://relay.example.com/codex"
	ha := unitAttempt(relay)
	ha.Start, ha.Now = t0, t0
	ha.Session = &convert.Session{Data: done.Session}
	out, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), ha)
	if err != nil || out.Header.Get("x-codex-turn-state") != "ts-1" {
		t.Fatalf("HTTP 头：%v %q", err, out.Header.Get("x-codex-turn-state"))
	}
	if cm := clientMeta(t, out.Body); cm["x-codex-turn-state"] != nil {
		t.Fatalf("HTTP body client_metadata 不该带 turn-state：%v", cm)
	}

	// WS：握手头不带，预热和正式帧 client_metadata 都带；没有 token 时都不带。
	wa := unitAttempt(official)
	wa.Start, wa.Now = t0, t0
	wa.Session = &convert.Session{Data: done.Session}
	wout, wrd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), wa)
	if err != nil {
		t.Fatal(err)
	}
	if wout.Header.Has("x-codex-turn-state") {
		t.Fatal("WS 握手头不该带 turn-state")
	}
	if cm := clientMeta(t, wout.Body); cm["x-codex-turn-state"] != "ts-1" {
		t.Fatalf("WS 预热 client_metadata：%v", cm)
	}
	wrd.ReadHead(101, nil)
	var s convert.Step[ir.Event]
	wrd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &s)
	if len(s.Send) != 1 {
		t.Fatalf("预热结束要发正式帧：%d", len(s.Send))
	}
	if cm := clientMeta(t, s.Send[0]); cm["x-codex-turn-state"] != "ts-1" {
		t.Fatalf("WS 正式 client_metadata：%v", cm)
	}
	fresh, freshRd, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	if fresh.Header.Has("x-codex-turn-state") || clientMeta(t, fresh.Body)["x-codex-turn-state"] != nil {
		t.Fatal("无 token 时不该写 turn-state")
	}
	freshRd.ReadHead(101, nil)
	s = convert.Step[ir.Event]{}
	freshRd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &s)
	if cm := clientMeta(t, s.Send[0]); cm["x-codex-turn-state"] != nil {
		t.Fatal("无 token 时正式帧不该写")
	}
}

// TestTurnStatePrewarmIntoFormal：预热 metadata 给的 token 立即进同一次正式帧 client_metadata，并写回状态。
func TestTurnStatePrewarmIntoFormal(t *testing.T) {
	a := unitAttempt(official)
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(101, nil)
	feedWS(t, rd, metaFrame("warm-ts"))
	last := feedWS(t, rd, warmDone)
	if len(last.Send) != 1 {
		t.Fatalf("预热结束要发正式帧：%d", len(last.Send))
	}
	if cm := clientMeta(t, last.Send[0]); cm["x-codex-turn-state"] != "warm-ts" {
		t.Fatalf("预热 token 没进正式帧：%v", cm)
	}
	for _, m := range answer("resp_1", "好") {
		feedWS(t, rd, m)
	}
	var s convert.Step[ir.Event]
	if !rd.Finish(&s) {
		t.Fatal("没完成")
	}
	_, tok := stateTurn(t, s.Session)
	if tok != "warm-ts" {
		t.Fatalf("状态 token %q (%s)", tok, s.Session)
	}
	// token 里有引号、反斜杠、Unicode 也要按 JSON 正确转义补进正式帧。
	special := "a\"b\\c中文"
	meta, _ := json.Marshal(map[string]any{"type": "response.metadata", "headers": map[string]string{"x-codex-turn-state": special}})
	_, rd2, _ := (codex.Converter{}).Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	rd2.ReadHead(101, nil)
	feedWS(t, rd2, string(meta))
	last2 := feedWS(t, rd2, warmDone)
	if len(last2.Send) != 1 || clientMeta(t, last2.Send[0])["x-codex-turn-state"] != special {
		t.Fatalf("特殊字符 token 没正确补进正式帧：%v", last2.Send)
	}
}

// TestTurnStateHandshakeHeader：WS 101 握手回复头给 token 后，同一连接随后的正式帧 client_metadata 带上并持久。
func TestTurnStateHandshakeHeader(t *testing.T) {
	a := unitAttempt(official)
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(101, convert.Header{{Name: "x-codex-turn-state", Value: "hand-ts"}})
	last := feedWS(t, rd, warmDone)
	if len(last.Send) != 1 || clientMeta(t, last.Send[0])["x-codex-turn-state"] != "hand-ts" {
		t.Fatalf("握手头 token 没进正式帧：%v", last.Send)
	}
	for _, m := range answer("resp_1", "好") {
		feedWS(t, rd, m)
	}
	var s convert.Step[ir.Event]
	if !rd.Finish(&s) {
		t.Fatal("没完成")
	}
	if _, tok := stateTurn(t, s.Session); tok != "hand-ts" {
		t.Fatalf("状态 token %q", tok)
	}
}

// TestTurnStatePersistenceAndOnceLock：同轮后续请求复用首个 token、忽略后来的新值；新用户轮清空并接受新 token。
func TestTurnStatePersistenceAndOnceLock(t *testing.T) {
	a := unitAttempt(official)
	done, _ := wsTurnState(t, a, nil, metaFrame("ts-1"))
	turn1, token1 := stateTurn(t, done.Session)
	if token1 != "ts-1" {
		t.Fatalf("首轮 token %q", token1)
	}
	// 同轮后续请求：Build 的 WS 帧带 ts-1；响应给 ts-2 被忽略。
	a2 := unitAttempt(official)
	a2.Session = &convert.Session{Data: done.Session}
	done2, sent2 := wsTurnState(t, a2, nil, metaFrame("ts-2"))
	if cm := clientMeta(t, sent2); cm["x-codex-turn-state"] != "ts-1" {
		t.Fatalf("同轮下一请求要带 ts-1：%v", cm)
	}
	turn2, token2 := stateTurn(t, done2.Session)
	if token2 != "ts-1" || turn2 != turn1 {
		t.Fatalf("OnceLock 应保留 ts-1：%q %q", turn2, token2)
	}
	// 新用户轮：不带旧 token，接受新值，turn 变了。
	req2 := unitReq()
	req2.Messages = append(req2.Messages, ir.Message{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("下一轮")}}})
	a3 := unitAttempt(official)
	a3.Session = &convert.Session{Data: done2.Session}
	done3, sent3 := wsTurnState(t, a3, req2, metaFrame("ts-3"))
	if cm := clientMeta(t, sent3); cm["x-codex-turn-state"] != nil {
		t.Fatalf("新轮不该带旧 token：%v", cm)
	}
	turn3, token3 := stateTurn(t, done3.Session)
	if token3 != "ts-3" || turn3 == "" || turn3 == turn1 {
		t.Fatalf("新轮状态：%q %q", turn3, token3)
	}
}

// TestTurnStateReusePickState 单独可靠地取 TUI 复用连接后的 Step.Session。
func TestTurnStateReusePickState(t *testing.T) {
	st := firstTurn(t)
	var m map[string]any
	if err := json.Unmarshal(st, &m); err != nil {
		t.Fatal(err)
	}
	m["turn"], m["turn_state"] = "old-turn", "old-ts"
	stale, _ := json.Marshal(m)
	a := unitAttempt(official)
	a.Session = &convert.Session{Data: stale, Held: true}
	_, rd := build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	rd.ReadHead(101, convert.Header{{Name: "x-codex-turn-state", Value: "old-ts"}})
	var state []byte
	for _, f := range append([]string{`{"type":"response.metadata","headers":{"x-codex-turn-state":"new-ts"}}`}, answer("resp_2", "391")...) {
		var s convert.Step[ir.Event]
		rd.Feed(convert.RawEvent{Frame: []byte(f)}, &s)
		if s.Session != nil {
			state = s.Session
		}
	}
	if state == nil {
		t.Fatal("没拿到会话状态")
	}
	_, tok := stateTurn(t, state)
	if tok != "new-ts" {
		t.Fatalf("复用旧握手头污染或没接受新 token：%q", tok)
	}
}

// TestTurnStateReuseNoNewTokenClearsOld：复用连接且旧轮换新轮、没有新 token 时，状态不残留旧 token。
func TestTurnStateReuseNoNewTokenClearsOld(t *testing.T) {
	st := firstTurn(t)
	var m map[string]any
	if err := json.Unmarshal(st, &m); err != nil {
		t.Fatal(err)
	}
	m["turn"], m["turn_state"] = "old-turn", "old-ts"
	stale, _ := json.Marshal(m)
	a := unitAttempt(official)
	a.Session = &convert.Session{Data: stale, Held: true}
	_, rd := build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	rd.ReadHead(101, convert.Header{{Name: "x-codex-turn-state", Value: "old-ts"}})
	var state []byte
	for _, f := range answer("resp_2", "391") {
		var s convert.Step[ir.Event]
		rd.Feed(convert.RawEvent{Frame: []byte(f)}, &s)
		if s.Session != nil {
			state = s.Session
		}
	}
	if state == nil {
		t.Fatal("没拿到状态")
	}
	obj := parseRawState(t, state)
	if obj["turn"] != nil || obj["turn_state"] != nil || obj["r"] != "resp_2" {
		t.Fatalf("换轮无新 token 应清旧 turn 保留 TUI：%v", state)
	}
}

// TestTurnStateJSONHeaders：metadata headers 名字大小写不敏感、值兼容字符串数组。
func TestTurnStateJSONHeaders(t *testing.T) {
	a := unitAttempt(official)
	done, _ := wsTurnState(t, a, nil, `{"type":"response.metadata","headers":{"X-Codex-Turn-State":["ts-arr"]}}`)
	_, tok := stateTurn(t, done.Session)
	if tok != "ts-arr" {
		t.Fatalf("数组 header token %q", tok)
	}
}

// TestTurnStateFailures：HTTP 非 2xx/流失败、WS 失败都通过 FailureSession 带新 token（清 TUI 字段，保留 turn）。
func TestTurnStateFailures(t *testing.T) {
	// HTTP 200 头给 token 后截断（Finish false，没有 Failure）。
	a := unitAttempt("https://relay.example.com/codex")
	a.Session = &convert.Session{Data: []byte(`{"r":"resp_old","p":"props_old"}`)}
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(200, convert.Header{{Name: "x-codex-turn-state", Value: "ts-http"}})
	var s convert.Step[ir.Event]
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.created","response":{"id":"resp_x","model":"gpt-6.2-sol"}}`)}, &s)
	s = convert.Step[ir.Event]{}
	if rd.Finish(&s) {
		t.Fatal("没 completed 不应完成")
	}
	fs := rd.(convert.FailureState)
	b := fs.FailureSession()
	if b == nil {
		t.Fatal("失败应带新 token 状态")
	}
	obj := parseRawState(t, b)
	if obj["turn_state"] != "ts-http" || obj["turn"] == "" || obj["r"] != nil || obj["p"] != nil {
		t.Fatalf("HTTP 截断失败状态：%v", b)
	}

	// HTTP 非 2xx 响应头带 token。
	a2 := unitAttempt("https://relay.example.com/codex")
	_, rd2, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a2)
	rd2.ReadHead(429, convert.Header{{Name: "x-codex-turn-state", Value: "ts-err"}})
	v := rd2.Classify(&convert.ErrReply{Status: 429, Body: []byte(`{"error":{"code":"rate_limit_exceeded","message":"slow"}}`)})
	if v.Failure.Status != 429 {
		t.Fatalf("429：%+v", v.Failure)
	}
	b2 := rd2.(convert.FailureState).FailureSession()
	if obj := parseRawState(t, b2); obj["turn_state"] != "ts-err" {
		t.Fatalf("HTTP 429 状态：%v", b2)
	}
	// 这次失败写回的 token 下一次同轮请求继续用。
	a3 := unitAttempt("https://relay.example.com/codex")
	a3.Session = &convert.Session{Data: b2}
	if out, _, err := (codex.Converter{}).Build(convert.MidInput[ir.Request](nil, unitReq()), a3); err != nil || out.Header.Get("x-codex-turn-state") != "ts-err" {
		t.Fatalf("失败后的下一请求要带 ts-err：%v %q", err, out.Header.Get("x-codex-turn-state"))
	}

	// WS 收到 token 后上下文错误：FailureSession 带 token，清 TUI 字段。
	wa := unitAttempt(official)
	wa.Session = &convert.Session{Data: []byte(`{"r":"resp_old","p":"props_old"}`)}
	_, wrd, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), wa)
	wrd.ReadHead(101, nil)
	feedWS(t, wrd, warmDone, metaFrame("ts-ws"))
	ws := feedWS(t, wrd, `{"type":"error","status":502,"code":"context_length_exceeded","message":"too long"}`)
	if ws.Failure == nil || ws.Signal.Then != convert.Return {
		t.Fatalf("WS 上下文：%+v %+v", ws.Failure, ws.Signal)
	}
	b3 := wrd.(convert.FailureState).FailureSession()
	if b3 == nil {
		t.Fatal("WS 失败应带新 token 状态")
	}
	obj3 := parseRawState(t, b3)
	if obj3["turn_state"] != "ts-ws" || obj3["r"] != nil || obj3["p"] != nil {
		t.Fatalf("WS 失败状态：%v", b3)
	}

	// rawReader：HTTP 200 成功带 token、失败也带。
	ra := rawAttempt("https://relay.example.com/codex")
	rout, rrd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), ra)
	if err != nil {
		t.Fatal(err)
	}
	_ = rout
	rrd.ReadHead(200, convert.Header{{Name: "x-codex-turn-state", Value: "ts-raw"}})
	for _, m := range answer("resp_raw", "好") {
		var ev struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(m), &ev)
		rrd.Feed(convert.RawEvent{Value: &sse.Event{Name: ev.Type, Data: jsonv.ParseBody([]byte(m))}}, &s)
	}
	s = convert.Step[ir.Event]{}
	if !rrd.Finish(&s) {
		t.Fatal("raw 没完成")
	}
	if _, tok := stateTurn(t, s.Session); tok != "ts-raw" {
		t.Fatalf("raw 成功 token：%q (%s)", tok, s.Session)
	}
	_, rrd2, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), rawAttempt("https://relay.example.com/codex"))
	rrd2.ReadHead(500, convert.Header{{Name: "x-codex-turn-state", Value: "ts-raw-err"}})
	rrd2.Classify(&convert.ErrReply{Status: 500, Body: []byte(`{"error":{"message":"boom"}}`)})
	if b := rrd2.(convert.FailureState).FailureSession(); b == nil || parseRawState(t, b)["turn_state"] != "ts-raw-err" {
		t.Fatalf("raw 失败状态：%s", b)
	}
}

// TestTurnStateHTTPSSEMetadataIgnored：HTTP SSE 路径不在事件里取 turn-state（官方只从 HTTP 响应头取）。
func TestTurnStateHTTPSSEMetadataIgnored(t *testing.T) {
	a := unitAttempt("https://relay.example.com/codex")
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(200, convert.Header{{Name: "Content-Type", Value: "text/event-stream"}})
	var s convert.Step[ir.Event]
	for _, ev := range []string{
		`{"type":"response.metadata","headers":{"x-codex-turn-state":"sse-ts"}}`,
		`{"type":"response.created","response":{"id":"resp_1","model":"gpt-6.2-sol"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"好"}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`,
	} {
		s = convert.Step[ir.Event]{}
		rd.Feed(convert.RawEvent{Frame: []byte(ev)}, &s)
	}
	s = convert.Step[ir.Event]{}
	if !rd.Finish(&s) {
		t.Fatal("没完成")
	}
	if obj := parseRawState(t, s.Session); obj["turn_state"] != nil || obj["turn"] != nil {
		t.Fatalf("HTTP SSE metadata 不该写 turn-state：%s", s.Session)
	}
}

// TestTurnStateHTTPFallbackDynamic：HTTP 回退用当前 tracker（非 Build 快照），成功/失败都合并 turn token 与 fallback。
func TestTurnStateHTTPFallbackDynamic(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	until := t0.Add(300 * time.Second).UnixMilli()
	state, _ := json.Marshal(map[string]any{"http_until_ms": until, "r": "stale", "p": "stale"})
	a := unitAttempt(official, codex.MarkWSFallback)
	a.Start, a.Now = t0.Add(time.Second), t0.Add(time.Second)
	a.Session = &convert.Session{Data: state}
	out, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil || out.Transport != convert.TransportHTTP || !out.KeepSession {
		t.Fatalf("回退 HTTP：%v %v", out.Transport, err)
	}
	rd.ReadHead(200, convert.Header{{Name: "x-codex-turn-state", Value: "ts-new"}})
	var s convert.Step[ir.Event]
	for _, ev := range []string{
		`{"type":"response.created","response":{"id":"resp_h","model":"gpt-6.2-sol"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"好"}`,
		`{"type":"response.completed","response":{"id":"resp_h","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`,
	} {
		rd.Feed(convert.RawEvent{Frame: []byte(ev)}, &s)
	}
	s = convert.Step[ir.Event]{}
	if !rd.Finish(&s) {
		t.Fatal("回退 HTTP 没完成")
	}
	obj := parseRawState(t, s.Session)
	if obj["turn_state"] != "ts-new" || obj["http_until_ms"].(float64) != float64(until) {
		t.Fatalf("回退成功合并状态：%v", s.Session)
	}

	// 失败路径：同样从当前 tracker 合并，不用 Build 快照。
	a2 := unitAttempt(official, codex.MarkWSFallback)
	a2.Start, a2.Now = t0.Add(time.Second), t0.Add(time.Second)
	a2.Session = &convert.Session{Data: state}
	_, rd2, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a2)
	rd2.ReadHead(429, convert.Header{{Name: "x-codex-turn-state", Value: "ts-fail"}})
	rd2.Classify(&convert.ErrReply{Status: 429, Body: []byte(`{"error":{"code":"rate_limit_exceeded","message":"slow"}}`)})
	b := rd2.(convert.FailureState).FailureSession()
	if b == nil {
		t.Fatal("回退失败应带状态")
	}
	obj2 := parseRawState(t, b)
	if obj2["turn_state"] != "ts-fail" || obj2["http_until_ms"].(float64) != float64(until) || obj2["r"] != nil {
		t.Fatalf("回退失败状态：%v", b)
	}
}

// TestTurnStateOldTurnOnlyKeepsFallback：老状态只有 Turn 没有 TurnState、又有 fallback 时，换轮只清 Turn 保留 fallback。
func TestTurnStateOldTurnOnlyKeepsFallback(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	until := t0.Add(300 * time.Second).UnixMilli()
	st, _ := json.Marshal(map[string]any{"turn": "old", "http_until_ms": until})
	req2 := unitReq()
	req2.Messages = append(req2.Messages, ir.Message{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("下一轮")}}})
	a := unitAttempt(official)
	a.Start, a.Now = t0, t0
	a.Session = &convert.Session{Data: st}
	out, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, req2), a)
	if err != nil || out.Transport != convert.TransportHTTP {
		t.Fatalf("有 fallback 应走 HTTP：%v %v", out.Transport, err)
	}
	s := feedHTTPAnswer(t, rd, "resp_h", "好")
	obj := parseRawState(t, s.Session)
	if obj["http_until_ms"].(float64) != float64(until) || obj["turn"] != nil || obj["turn_state"] != nil {
		t.Fatalf("换轮应保留 fallback、清旧 Turn：%v", s.Session)
	}
}

// TestTurnStateNewTurnWritesClearedOnlyForOldEntry：旧条目有 token 换轮无新 token 时写 {} 清掉；原本无状态不写空条目。
func TestTurnStateNewTurnWritesClearedOnlyForOldEntry(t *testing.T) {
	req2 := unitReq()
	req2.Messages = append(req2.Messages, ir.Message{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("下一轮")}}})
	a := unitAttempt(official)
	a.Session = &convert.Session{Data: []byte(`{"turn":"old","turn_state":"old-ts"}`)}
	done, _ := wsTurnState(t, a, req2)
	if obj := parseRawState(t, done.Session); obj["turn"] != nil || obj["turn_state"] != nil {
		t.Fatalf("旧 token 换轮应清掉 turn、turn_state：%q", done.Session)
	}
	// 原本没有状态：只记回复编号，不写 turn、turn_state。
	fresh, _ := wsTurnState(t, unitAttempt(official), req2)
	if obj := parseRawState(t, fresh.Session); obj["turn"] != nil || obj["turn_state"] != nil || obj["r"] == nil {
		t.Fatalf("无 token 无 fallback 请求只记回复编号：%q", fresh.Session)
	}
}

// TestTurnStateTUIMerge：TUI 主请求状态带 turn；同轮临时回退清 TUI 保留 turn；恢复/HTTP 回退携带与清 fallback 正常；side 不带持久 token。
func TestTurnStateTUIMerge(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	a := unitAttempt(official)
	a.Start, a.Now = t0, t0
	// 第一轮带 metadata token。
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, tuiReq("记住 391")), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(101, nil)
	var st []byte
	for _, f := range append([]string{warmDone}, append([]string{metaFrame("ts-tui1")}, answer("resp_1", "好")...)...) {
		var s convert.Step[ir.Event]
		rd.Feed(convert.RawEvent{Frame: []byte(f)}, &s)
		if s.Session != nil {
			st = s.Session
		}
	}
	if st == nil {
		t.Fatal("TUI 第一轮没状态")
	}
	if obj := parseRawState(t, st); obj["turn_state"] != "ts-tui1" || obj["r"] != "resp_1" {
		t.Fatalf("TUI 第一轮状态：%v", st)
	}
	// 第二轮（新 turn）先成功拿到本轮 token ts-tui2。
	req2 := tuiReq("记住 391", "好", "数字是几？")
	a2 := unitAttempt(official)
	a2.Start, a2.Now = t0, t0
	a2.Session = &convert.Session{Data: st}
	_, rd2 := build(t, req2, a2)
	rd2.ReadHead(101, nil)
	var st2 []byte
	for _, f := range append([]string{metaFrame("ts-tui2")}, answer("resp_2", "391")...) {
		var s convert.Step[ir.Event]
		rd2.Feed(convert.RawEvent{Frame: []byte(f)}, &s)
		if s.Session != nil {
			st2 = s.Session
		}
	}
	if obj := parseRawState(t, st2); obj["turn_state"] != "ts-tui2" || obj["r"] != "resp_2" {
		t.Fatalf("TUI 第二轮状态：%v", st2)
	}
	// 同一轮临时无输出断连：清 TUI 字段，保留 turn/token。
	a3 := unitAttempt(official)
	a3.Start, a3.Now = t0, t0
	a3.Session = &convert.Session{Data: st2, Held: true}
	_, rd3 := build(t, req2, a3)
	rd3.ReadHead(101, nil)
	var s convert.Step[ir.Event]
	if rd3.Finish(&s) || s.Signal.Session == nil {
		t.Fatalf("TUI 临时失败：%+v", s.Signal)
	}
	failObj := parseRawState(t, s.Signal.Session)
	if failObj["turn_state"] != "ts-tui2" || failObj["r"] != nil || failObj["http_until_ms"] == nil {
		t.Fatalf("TUI 临时失败状态：%v", s.Signal.Session)
	}
	// HTTP 回退带 turn-state 头；成功保留 turn + until。
	ha := unitAttempt(official, codex.MarkWSFallback)
	ha.Start, ha.Now = t0.Add(time.Second), t0.Add(time.Second)
	ha.Session = &convert.Session{Data: s.Signal.Session}
	out, hrd := build(t, req2, ha)
	if out.Transport != convert.TransportHTTP || out.Header.Get("x-codex-turn-state") != "ts-tui2" {
		t.Fatalf("TUI HTTP 回退要带 turn-state：%v %q", out.Transport, out.Header.Get("x-codex-turn-state"))
	}
	hs := feedHTTPAnswer(t, hrd, "resp_h", "好")
	if o := parseRawState(t, hs.Session); o["turn_state"] != "ts-tui2" || o["http_until_ms"] == nil || o["r"] != "resp_h" || o["rt"] == nil {
		t.Fatalf("TUI HTTP 回退成功状态：%v", hs.Session)
	}
	// 附带请求（side）即便主状态有 token、无 fallback 走 WS，也不读/不带持久 turn token。
	sideWS := unitAttempt(official)
	sideWS.Class = llm.ClassTitle
	sideWS.Start, sideWS.Now = t0, t0
	sideWS.Session = &convert.Session{Data: st2}
	swsOut, _ := build(t, tuiReq("记住 391", "好", "起个标题"), sideWS)
	if swsOut.Transport != convert.TransportWebSocket || swsOut.Header.Get("x-codex-turn-state") != "" || clientMeta(t, swsOut.Body)["x-codex-turn-state"] != nil {
		t.Fatalf("side WS 不该带持久 turn-state：%v %q %v", swsOut.Transport, swsOut.Header.Get("x-codex-turn-state"), clientMeta(t, swsOut.Body))
	}
	// 附带请求（side）读回退态走 HTTP，但不带持久 turn token。
	sa := unitAttempt(official)
	sa.Class = llm.ClassTitle
	sa.Start, sa.Now = t0.Add(time.Minute), t0.Add(time.Minute)
	sa.Session = &convert.Session{Data: hs.Session}
	sout, _ := build(t, tuiReq("记住 391", "好", "起个标题"), sa)
	if sout.Transport != convert.TransportHTTP || sout.Header.Has("x-codex-turn-state") {
		t.Fatalf("side 不该带持久 turn-state：%v %q", sout.Transport, sout.Header.Get("x-codex-turn-state"))
	}
	// 冷却结束恢复 WS：预热/正式帧 client_metadata 带 ts-tui2，成功后清 fallback、保留 turn。
	ra := unitAttempt(official)
	ra.Start, ra.Now = t0.Add(300*time.Second), t0.Add(300*time.Second)
	ra.Session = &convert.Session{Data: hs.Session}
	rout, rrd := build(t, req2, ra)
	if tout := clientMeta(t, rout.Body); tout["x-codex-turn-state"] != "ts-tui2" || !strings.Contains(string(rout.Body), `"generate":false`) {
		t.Fatalf("TUI 恢复要先预热并带 turn-state：%v %s", tout, rout.Body)
	}
	rrd.ReadHead(101, nil)
	var last []byte
	for _, f := range append([]string{warmDone}, answer("resp_3", "391")...) {
		var s convert.Step[ir.Event]
		rrd.Feed(convert.RawEvent{Frame: []byte(f)}, &s)
		if s.Session != nil {
			last = s.Session
		}
	}
	if o := parseRawState(t, last); o["turn_state"] != "ts-tui2" || o["http_until_ms"] != nil || o["r"] != "resp_3" {
		t.Fatalf("TUI 恢复成功状态：%v", last)
	}
}

// TestTurnStateNoNewTokenFailureNoHook：换轮/重复禁用等没有新 token 的普通失败，FailureSession 不应写空状态或刷 TTL。
func TestTurnStateNoNewTokenFailureNoHook(t *testing.T) {
	req2 := unitReq()
	req2.Messages = append(req2.Messages, ir.Message{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("下一轮")}}})
	a := unitAttempt("https://relay.example.com/codex")
	a.Session = &convert.Session{Data: []byte(`{"turn":"old","turn_state":"old-ts"}`)}
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, req2), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(400, nil)
	rd.Classify(&convert.ErrReply{Status: 400, Body: []byte(`{"error":{"code":"invalid_prompt","message":"bad"}}`)})
	if b := rd.(convert.FailureState).FailureSession(); b != nil {
		t.Fatalf("换轮普通失败不该写状态：%q", b)
	}
	// 已有 ws_disabled，重复 SetDisabled 没有实际变化：失败也不该由钩子写回（交给 KeepSession）。
	a2 := unitAttempt(official, codex.MarkWSDisable)
	a2.Session = &convert.Session{Data: []byte(`{"ws_disabled":true}`)}
	_, rd2, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a2)
	if err != nil {
		t.Fatal(err)
	}
	rd2.ReadHead(400, nil)
	rd2.Classify(&convert.ErrReply{Status: 400, Body: []byte(`{"error":{"code":"invalid_prompt","message":"bad"}}`)})
	if b := rd2.(convert.FailureState).FailureSession(); b != nil {
		t.Fatalf("重复禁用失败不该由钩子写状态：%q", b)
	}
}

// TestTurnStateTUIMissingIDClearsTUI：TUI 完成事件缺回复编号但写了 token 状态时，旧 TUI 续传字段要清掉。
func TestTurnStateTUIMissingIDClearsTUI(t *testing.T) {
	a := unitAttempt(official)
	a.Session = &convert.Session{Data: []byte(`{"r":"old_resp","n":2,"h":"old_h","a":"old_a","p":"old_p"}`)}
	_, rd := build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	rd.ReadHead(101, nil)
	var s convert.Step[ir.Event]
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.created","response":{"id":"resp_x"}}`)}, &s)
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.completed","response":{"status":"completed","output":[]}}`)}, &s)
	s = convert.Step[ir.Event]{}
	if !rd.Finish(&s) {
		t.Fatal("应完成")
	}
	if s.Session == nil {
		t.Fatal("缺 id 但清了旧 TUI 应写回状态")
	}
	obj := parseRawState(t, s.Session)
	if obj["r"] != nil || obj["n"] != nil || obj["h"] != nil || obj["a"] != nil || obj["p"] != nil {
		t.Fatalf("旧 TUI 字段没清：%s", s.Session)
	}
}
