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
	"rosetta/sdk/opt"
	"rosetta/sdk/sse"
)

// fbState 是 Codex 会话状态 JSON 的测试形状（和 conv/codex/state.go 对应）。
type fbState struct {
	Resp      string `json:"r"`
	RespTurn  string `json:"rt"`
	N         int    `json:"n"`
	Hist      string `json:"h"`
	Reply     string `json:"a"`
	Props     string `json:"p"`
	UntilMS   int64  `json:"http_until_ms"`
	WSDisable bool   `json:"ws_disabled"`
}

func parseFBState(t *testing.T, b []byte) fbState {
	t.Helper()
	var st fbState
	if len(b) == 0 {
		t.Fatalf("没有状态字节")
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatalf("状态不是 JSON：%q：%v", b, err)
	}
	return st
}

func feedHTTPAnswer(t *testing.T, rd convert.UpstreamReader[ir.Event], id, text string) convert.Step[ir.Event] {
	t.Helper()
	rd.ReadHead(200, convert.Header{{Name: "Content-Type", Value: "text/event-stream"}})
	for _, ev := range []string{
		`{"type":"response.created","response":{"id":"` + id + `","model":"gpt-6.2-sol"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"` + text + `"}`,
		`{"type":"response.completed","response":{"id":"` + id + `","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`,
	} {
		var s convert.Step[ir.Event]
		rd.Feed(convert.RawEvent{Frame: []byte(ev)}, &s)
	}
	var s convert.Step[ir.Event]
	if !rd.Finish(&s) {
		t.Fatalf("HTTP 回复没正常结束")
	}
	return s
}

func feedWSAnswer(t *testing.T, rd convert.UpstreamReader[ir.Event], id, text string) []byte {
	t.Helper()
	rd.ReadHead(101, nil)
	var last []byte
	for _, m := range append([]string{warmDone}, answer(id, text)...) {
		var s convert.Step[ir.Event]
		rd.Feed(convert.RawEvent{Frame: []byte(m)}, &s)
		if s.Session != nil {
			last = s.Session
		}
	}
	var s convert.Step[ir.Event]
	if !rd.Finish(&s) {
		t.Fatalf("WebSocket 回复没正常结束")
	}
	if s.Session != nil {
		last = s.Session
	}
	return last
}

func rawAttempt(base string, marks ...string) *convert.Attempt {
	a := unitAttempt(base, marks...)
	a.ClientFormat = string(llm.FormatResponses)
	a.ClientStream = true
	return a
}

// TestWSFallbackStateAndDeadline：WS 无输出断连记 5 分钟临时回退；回退 HTTP 成功不延长截止值；
// a.Start 等于 deadline 恢复 WS，早 1ms 仍 HTTP；同一请求 Start 在冷却内、Now 跨过 deadline 也不弹回；恢复 WS 成功后清 fallback。
func TestWSFallbackStateAndDeadline(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	a := unitAttempt(official)
	a.Start, a.Now = t0, t0
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(101, nil)
	var s convert.Step[ir.Event]
	rd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &s)
	s = convert.Step[ir.Event]{}
	if rd.Finish(&s) || s.Failure == nil || s.Signal.Then != convert.RetrySame || s.Signal.Times != 1 ||
		len(s.Signal.Marks) != 1 || s.Signal.Marks[0] != codex.MarkWSFallback || s.Signal.Session == nil {
		t.Fatalf("无输出断连：%+v %+v", s.Failure, s.Signal)
	}
	wantUntil := t0.Add(300 * time.Second).UnixMilli()
	if st := parseFBState(t, s.Signal.Session); st.UntilMS != wantUntil || st.WSDisable {
		t.Fatalf("临时回退状态：%+v，要 until=%d", st, wantUntil)
	}

	// 回退 HTTP 成功：保留原截止值，不按这次 Now 延长。
	ha := unitAttempt(official, codex.MarkWSFallback)
	ha.Start, ha.Now = t0.Add(10*time.Second), t0.Add(200*time.Second)
	ha.Session = &convert.Session{Data: s.Signal.Session}
	out, hrd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), ha)
	if err != nil || out.Transport != convert.TransportHTTP || !out.KeepSession {
		t.Fatalf("回退 HTTP：%v %v keep=%v", out.Transport, err, out.KeepSession)
	}
	hs := feedHTTPAnswer(t, hrd, "resp_h", "好")
	if st := parseFBState(t, hs.Session); st.UntilMS != wantUntil || st.WSDisable || st.Resp != "resp_h" || st.RespTurn == "" {
		t.Fatalf("HTTP 回退成功的状态：%+v，要 until=%d、回复编号和轮次", st, wantUntil)
	}
	// 回退期间同轮下一段请求也要带 predecessor_response_ids。
	ha2 := unitAttempt(official, codex.MarkWSFallback)
	ha2.Start, ha2.Now = t0.Add(11*time.Second), t0.Add(11*time.Second)
	ha2.Session = &convert.Session{Data: hs.Session}
	out2, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), ha2)
	if err != nil {
		t.Fatal(err)
	}
	if _, tm := turnMetaOf(t, out2.Body); len(tm["predecessor_response_ids"].([]any)) != 1 || tm["predecessor_response_ids"].([]any)[0] != "resp_h" {
		t.Fatalf("HTTP 回退后的同轮 predecessor_response_ids=%v，要 [resp_h]", tm["predecessor_response_ids"])
	}

	// 冷却内后续请求：直接 HTTP；Start 在 deadline 内但 Now 已跨过 deadline 仍是 HTTP。
	for _, c := range []struct{ start, now time.Time }{
		{t0.Add(11 * time.Second), t0.Add(11 * time.Second)},
		{t0.Add(1 * time.Second), t0.Add(10 * time.Minute)},
		{t0.Add(300*time.Second - time.Millisecond), t0.Add(300*time.Second - time.Millisecond)},
	} {
		b := unitAttempt(official)
		b.Start, b.Now = c.start, c.now
		b.Session = &convert.Session{Data: hs.Session}
		if o, _, err := (codex.Converter{}).Build(convert.MidInput[ir.Request](nil, unitReq()), b); err != nil || o.Transport != convert.TransportHTTP || !o.KeepSession {
			t.Fatalf("Start=%v Now=%v 要 HTTP：%v %v", c.start, c.now, o.Transport, err)
		}
	}

	// a.Start 精确等于 deadline：恢复 WS。
	deadline := t0.Add(300 * time.Second)
	r := unitAttempt(official)
	r.Start, r.Now = deadline, deadline
	r.Session = &convert.Session{Data: hs.Session}
	out, rrd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), r)
	if err != nil || out.Transport != convert.TransportWebSocket || out.KeepSession {
		t.Fatalf("deadline 要恢复 WS：%v %v keep=%v", out.Transport, err, out.KeepSession)
	}
	recovered := feedWSAnswer(t, rrd, "resp_1", "好")
	st := parseFBState(t, recovered)
	if st.UntilMS != 0 || st.WSDisable {
		t.Fatalf("WS 恢复成功没清 fallback：%+v", st)
	}
}

// TestWSFallbackCarriesTurnState：预热/正式阶段的 response.metadata 或 codex.response.metadata 给的 turn-state
// 要带到临时回退的 HTTP 重试；服务端 Close 1009 走同一条无输出断连回退路径（app e2e 测真实关闭帧）。
func TestWSFallbackCarriesTurnState(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	for _, c := range []struct {
		name, frame string
	}{
		{"response.metadata", `{"type":"response.metadata","headers":{"x-codex-turn-state":"startup-route"}}`},
		{"codex.response.metadata", `{"type":"codex.response.metadata","headers":{"x-codex-turn-state":"startup-route"}}`},
	} {
		a := unitAttempt(official)
		a.Start, a.Now = t0, t0
		_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
		if err != nil {
			t.Fatal(err)
		}
		rd.ReadHead(101, nil)
		var s convert.Step[ir.Event]
		rd.Feed(convert.RawEvent{Frame: []byte(c.frame)}, &s)
		s = convert.Step[ir.Event]{}
		rd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &s)
		s = convert.Step[ir.Event]{}
		if rd.Finish(&s) || !hasStr(s.Signal.Marks, codex.MarkWSFallback) || !hasStr(s.Signal.Marks, "turn_state=startup-route") {
			t.Fatalf("%s Finish 信号：%+v", c.name, s.Signal)
		}
		ha := unitAttempt(official, s.Signal.Marks...)
		ha.Start, ha.Now = t0, t0
		ha.Session = &convert.Session{Data: s.Signal.Session}
		out, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), ha)
		if err != nil || out.Transport != convert.TransportHTTP || out.Header.Get("x-codex-turn-state") != "startup-route" {
			t.Fatalf("%s 回退 HTTP 要带 turn-state：%v %v %q", c.name, out.Transport, err, out.Header.Get("x-codex-turn-state"))
		}
	}
}

// TestWSFallbackCooldownOption：默认 300 秒、校验大于 0、未校验的零值兜底 300、自定义值生效。
func TestWSFallbackCooldownOption(t *testing.T) {
	o := codex.Defaults()
	if o.WSFallbackCooldown != 300 {
		t.Fatalf("默认冷却 %d", o.WSFallbackCooldown)
	}
	bad := codex.Defaults()
	bad.WSFallbackCooldown = 0
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "ws_fallback_cooldown") {
		t.Fatalf("0 要校验失败：%v", err)
	}
	bad.WSFallbackCooldown = -1
	if err := bad.Validate(); err == nil {
		t.Fatal("负数要校验失败")
	}
	t0 := time.Unix(1795491000, 0)
	for _, c := range []struct {
		name string
		sec  int
		want time.Duration
	}{{"零值兜底", 0, 300 * time.Second}, {"自定义", 12, 12 * time.Second}} {
		oo := codex.Defaults()
		oo.WSFallbackCooldown = c.sec
		a := unitAttempt(official)
		a.Start, a.Now = t0, t0
		a.Opts = &oo
		_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
		if err != nil {
			t.Fatal(err)
		}
		rd.ReadHead(101, nil)
		var s convert.Step[ir.Event]
		if rd.Finish(&s) || s.Signal.Session == nil {
			t.Fatalf("%s：%+v", c.name, s.Signal)
		}
		if st := parseFBState(t, s.Signal.Session); st.UntilMS != t0.Add(c.want).UnixMilli() {
			t.Fatalf("%s：until=%d，要 %d", c.name, st.UntilMS, t0.Add(c.want).UnixMilli())
		}
	}
}

// TestWSHandshake426Disable：握手 426 保留 Failure、覆盖错误表信号为同号 HTTP 禁用，保留 turn-state，记 ws_disabled；
// 这个会话以后（超过 5 分钟）仍走 HTTP。HTTP POST 426 和流内包装 426 不触发。
func TestWSHandshake426Disable(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	o, err := opt.Load(codex.Defaults(), []byte("errors: [{status: 426, signal: return}]"))
	if err != nil {
		t.Fatal(err)
	}
	a := unitAttempt(official, "turn_state=ts426")
	a.Opts = o
	a.Start, a.Now = t0, t0
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(426, nil)
	v := rd.Classify(&convert.ErrReply{Status: 426, Body: []byte(`{"error":{"message":"upgrade required"}}`)})
	if v.Failure.Status != 426 || v.Signal.Then != convert.RetrySame || v.Signal.Times != 1 || v.Signal.Reason != "codex.ws-426" {
		t.Fatalf("握手 426 信号：%+v %+v", v.Failure, v.Signal)
	}
	if !hasStr(v.Signal.Marks, codex.MarkWSDisable) || !hasStr(v.Signal.Marks, "turn_state=ts426") || hasStr(v.Signal.Marks, codex.MarkWSFallback) {
		t.Fatalf("握手 426 标记：%v", v.Signal.Marks)
	}
	st := parseFBState(t, v.Signal.Session)
	if !st.WSDisable || st.UntilMS != 0 {
		t.Fatalf("握手 426 状态：%+v", st)
	}

	// 同会话后续请求，超过 5 分钟仍直接 HTTP，不握手。
	b := unitAttempt(official, v.Signal.Marks...)
	b.Opts = o
	b.Start, b.Now = t0.Add(10*time.Minute), t0.Add(10*time.Minute)
	b.Session = &convert.Session{Data: v.Signal.Session}
	out, hrd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), b)
	if err != nil || out.Transport != convert.TransportHTTP || !out.KeepSession {
		t.Fatalf("禁用后要 HTTP：%v %v keep=%v", out.Transport, err, out.KeepSession)
	}
	hs := feedHTTPAnswer(t, hrd, "resp_h", "好")
	if st := parseFBState(t, hs.Session); !st.WSDisable || st.UntilMS != 0 {
		t.Fatalf("HTTP 回退成功没保留 ws_disabled：%+v", st)
	}
	// 不再带 MarkWSDisable、只靠会话状态，仍直接 HTTP。
	c := unitAttempt(official)
	c.Start, c.Now = t0.Add(time.Hour), t0.Add(time.Hour)
	c.Session = &convert.Session{Data: hs.Session}
	if o, _, _ := (codex.Converter{}).Build(convert.MidInput[ir.Request](nil, unitReq()), c); o.Transport != convert.TransportHTTP {
		t.Fatal("ws_disabled 会话以后都要 HTTP")
	}

	// HTTP POST 426：普通 reader，不触发握手禁用（默认错误表没配 426，不产生 MarkWSDisable/状态）。
	relay := "https://relay.example.com/codex"
	_, hrd2, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(relay))
	if err != nil {
		t.Fatal(err)
	}
	hrd2.ReadHead(426, nil)
	hv := hrd2.Classify(&convert.ErrReply{Status: 426, Body: []byte(`{"error":{"message":"upgrade required"}}`)})
	if hv.Failure.Status != 426 || hasStr(hv.Signal.Marks, codex.MarkWSDisable) || hv.Signal.Session != nil {
		t.Fatalf("HTTP 426 不该禁用：%+v %+v", hv.Failure, hv.Signal)
	}

	// WS 流内包装 426：走 main.Classify，不触发握手禁用。
	_, wrd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	if err != nil {
		t.Fatal(err)
	}
	wrd.ReadHead(101, nil)
	var ws convert.Step[ir.Event]
	wrd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &ws)
	ws = convert.Step[ir.Event]{}
	wrd.Feed(convert.RawEvent{Frame: []byte(`{"type":"error","status":426,"error":{"message":"upgrade required"}}`)}, &ws)
	if ws.Failure == nil || ws.Failure.Status != 426 || hasStr(ws.Signal.Marks, codex.MarkWSDisable) || ws.Signal.Session != nil {
		t.Fatalf("流内包装 426 不该禁用：%+v %+v", ws.Failure, ws.Signal)
	}
}

// TestWSHandshake426RawReader：rawReader（同时还有 wsReader raw）的握手 426 也禁用。
func TestWSHandshake426RawReader(t *testing.T) {
	o, err := opt.Load(codex.Defaults(), []byte("errors: [{status: 426, signal: return}]"))
	if err != nil {
		t.Fatal(err)
	}
	a := rawAttempt(official, "turn_state=raw-ts")
	a.Opts = o
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(426, convert.Header{{Name: "x-codex-turn-state", Value: "raw-ts"}})
	v := rd.Classify(&convert.ErrReply{Status: 426, Body: []byte(`{"error":{"message":"upgrade required"}}`)})
	if v.Failure.Status != 426 || v.Signal.Then != convert.RetrySame || !hasStr(v.Signal.Marks, codex.MarkWSDisable) ||
		!hasStr(v.Signal.Marks, "turn_state=raw-ts") || v.Signal.Session == nil {
		t.Fatalf("raw 握手 426：%+v %+v", v.Failure, v.Signal)
	}
	if st := parseFBState(t, v.Signal.Session); !st.WSDisable || st.UntilMS != 0 {
		t.Fatalf("raw 握手 426 状态：%+v", st)
	}
	// raw HTTP POST 426 不禁用。
	_, hrd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), rawAttempt("https://relay.example.com/codex"))
	if err != nil {
		t.Fatal(err)
	}
	hrd.ReadHead(426, nil)
	hv := hrd.Classify(&convert.ErrReply{Status: 426, Body: []byte(`{"error":{"message":"upgrade required"}}`)})
	if hasStr(hv.Signal.Marks, codex.MarkWSDisable) || hv.Signal.Session != nil {
		t.Fatalf("raw HTTP 426 不该禁用：%+v", hv.Signal)
	}
}

// TestWSFallbackBoundaries：预热 EOF 回退；预热显式错误/缺编号、上下文超限、已输出内容不触发回退；lostPrev 不覆盖上下文。
func TestWSFallbackBoundaries(t *testing.T) {
	// 预热未完成 EOF：回退。
	_, rd, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	rd.ReadHead(101, nil)
	var s convert.Step[ir.Event]
	if rd.Finish(&s) || s.Signal.Then != convert.RetrySame || !hasStr(s.Signal.Marks, codex.MarkWSFallback) || s.Signal.Session == nil {
		t.Fatalf("预热 EOF：%+v %+v", s.Failure, s.Signal)
	}

	// 预热显式 429 错误：不回退；Signal.Session 空。
	_, rd, _ = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	rd.ReadHead(101, nil)
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"error","status":429,"error":{"type":"usage_limit_reached","message":"limit"}}`)}, &s)
	if s.Failure == nil || s.Signal.Then == convert.RetrySame && hasStr(s.Signal.Marks, codex.MarkWSFallback) || s.Signal.Session != nil {
		t.Fatalf("预热显式错误：%+v %+v", s.Failure, s.Signal)
	}
	var fin convert.Step[ir.Event]

	// 预热完成但没有回复编号：不触发回退。
	_, rd, _ = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	rd.ReadHead(101, nil)
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.completed","response":{"status":"completed","output":[]}}`)}, &s)
	if s.Failure == nil || hasStr(s.Signal.Marks, codex.MarkWSFallback) || s.Signal.Session != nil {
		t.Fatalf("预热缺编号：%+v %+v", s.Failure, s.Signal)
	}

	// 正式请求已输出内容后断了：不回退。
	_, rd, _ = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	rd.ReadHead(101, nil)
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &s)
	for _, ev := range []string{
		`{"type":"response.created","response":{"id":"resp_1","model":"gpt-6.2-sol"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hi"}`,
	} {
		s = convert.Step[ir.Event]{}
		rd.Feed(convert.RawEvent{Frame: []byte(ev)}, &s)
	}
	if !s.Flush {
		t.Fatal("应先有内容")
	}
	fin = convert.Step[ir.Event]{}
	if rd.Finish(&fin); fin.Signal.Then == convert.RetrySame || hasStr(fin.Signal.Marks, codex.MarkWSFallback) || fin.Signal.Session != nil {
		t.Fatalf("已输出后断了不该回退：%+v", fin.Signal)
	}

	// 上下文超限（正式请求）：不回退、不写状态。
	_, rd, _ = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	rd.ReadHead(101, nil)
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &s)
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"error","status":502,"code":"context_length_exceeded","message":"too long"}`)}, &s)
	if s.Failure == nil || s.Failure.Status != 400 || s.Signal.Then != convert.Return || s.Signal.Session != nil {
		t.Fatalf("上下文超限：%+v %+v", s.Failure, s.Signal)
	}
}

// TestWSFallbackMarksCarried：HTTP 回退请求里后续同请求 RetrySame（400 删思考块、401 刷新）要保留已有重试标记
// （MarkWSFallback/MarkWSDisable、turn-state、删思考块、凭据已刷新）；无粘性键也成立；reader/rawReader 都测。
func TestWSFallbackMarksCarried(t *testing.T) {
	for _, mark := range []string{codex.MarkWSFallback, codex.MarkWSDisable} {
		for _, raw := range []bool{false, true} {
			a := unitAttempt(official, mark, llm.MarkStripThinking)
			a.StickyKey = "" // 没有粘性键，只靠这次请求的重试标记
			if raw {
				a = rawAttempt(official, mark, llm.MarkStripThinking)
				a.StickyKey = ""
			}
			out, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
			if err != nil || out.Transport != convert.TransportHTTP {
				t.Fatalf("mark=%s raw=%v 回退 HTTP：%v %v", mark, raw, out.Transport, err)
			}
			rd.ReadHead(200, convert.Header{{Name: "x-codex-turn-state", Value: "ts-h"}})
			v := rd.Classify(&convert.ErrReply{Status: 400, Body: []byte(`{"error":{"code":"invalid_encrypted_content","message":"bad"}}`)})
			if v.Signal.Then != convert.RetrySame || !hasStr(v.Signal.Marks, mark) || !hasStr(v.Signal.Marks, llm.MarkStripThinking) || !hasStr(v.Signal.Marks, "turn_state=ts-h") {
				t.Fatalf("mark=%s raw=%v 400 重试标记：%+v", mark, raw, v.Signal)
			}
			v = rd.Classify(&convert.ErrReply{Status: 401, Body: []byte(`{"error":{"message":"unauthorized"}}`)})
			if v.Signal.Then != convert.RetrySame || !v.Signal.CredentialInvalid || !hasStr(v.Signal.Marks, mark) ||
				!hasStr(v.Signal.Marks, llm.MarkStripThinking) || !hasStr(v.Signal.Marks, llm.MarkRefreshed) {
				t.Fatalf("mark=%s raw=%v 401 重试标记：%+v", mark, raw, v.Signal)
			}
			// 已经刷新过凭据（MarkRefreshed），再遇 400 删思考块重试：仍保留已刷新标记。
			rf := unitAttempt(official, mark, llm.MarkRefreshed)
			rf.StickyKey = ""
			if raw {
				rf = rawAttempt(official, mark, llm.MarkRefreshed)
				rf.StickyKey = ""
			}
			_, rd, err = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), rf)
			if err != nil {
				t.Fatal(err)
			}
			rd.ReadHead(200, nil)
			v = rd.Classify(&convert.ErrReply{Status: 400, Body: []byte(`{"error":{"code":"invalid_encrypted_content","message":"bad"}}`)})
			if v.Signal.Then != convert.RetrySame || !hasStr(v.Signal.Marks, mark) || !hasStr(v.Signal.Marks, llm.MarkRefreshed) || !hasStr(v.Signal.Marks, llm.MarkStripThinking) {
				t.Fatalf("mark=%s raw=%v refreshed 后 400：%+v", mark, raw, v.Signal)
			}
		}
	}
	// 本轮已有 turn-state 时后到的新值被 OnceLock 忽略，仍保留原值。
	for _, c := range []struct {
		hdr  string
		want string
	}{{"", "turn_state=ts-old"}, {"ts-new", "turn_state=ts-old"}} {
		a := unitAttempt(official, codex.MarkWSFallback, "turn_state=ts-old")
		a.Start = time.Unix(1795491000, 0)
		_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
		if err != nil {
			t.Fatal(err)
		}
		var h convert.Header
		if c.hdr != "" {
			h = convert.Header{{Name: "x-codex-turn-state", Value: c.hdr}}
		}
		rd.ReadHead(200, h)
		v := rd.Classify(&convert.ErrReply{Status: 400, Body: []byte(`{"error":{"code":"invalid_encrypted_content","message":"bad"}}`)})
		if !hasStr(v.Signal.Marks, codex.MarkWSFallback) || !hasStr(v.Signal.Marks, c.want) {
			t.Fatalf("hdr=%q 标记：%+v", c.hdr, v.Signal)
		}
		n := 0
		for _, m := range v.Signal.Marks {
			if strings.HasPrefix(m, "turn_state=") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("hdr=%q turn_state 标记个数 %d：%v", c.hdr, n, v.Signal.Marks)
		}
	}
}

// TestWSFallbackKeepsOldMarks：WS 临时失败和握手 426 覆盖信号时保留尝试原有的 strip_thinking/MarkRefreshed/turn-state。
func TestWSFallbackKeepsOldMarks(t *testing.T) {
	// WS 无输出断连。
	a := unitAttempt(official, llm.MarkStripThinking, llm.MarkRefreshed, "turn_state=old-ts")
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(101, nil)
	var s convert.Step[ir.Event]
	rd.Feed(convert.RawEvent{Frame: []byte(warmDone)}, &s)
	s = convert.Step[ir.Event]{}
	rd.Finish(&s)
	if s.Signal.Then != convert.RetrySame || !hasStr(s.Signal.Marks, llm.MarkStripThinking) || !hasStr(s.Signal.Marks, llm.MarkRefreshed) ||
		!hasStr(s.Signal.Marks, "turn_state=old-ts") || !hasStr(s.Signal.Marks, codex.MarkWSFallback) {
		t.Fatalf("WS 临时失败旧标记：%+v", s.Signal)
	}
	// 握手 426 没给新 turn-state：保留旧标记（含旧 turn-state）。
	b := unitAttempt(official, llm.MarkStripThinking, llm.MarkRefreshed, "turn_state=old-ts")
	_, rd, err = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), b)
	if err != nil {
		t.Fatal(err)
	}
	rd.ReadHead(426, nil)
	v := rd.Classify(&convert.ErrReply{Status: 426, Body: []byte(`{"error":{"message":"upgrade required"}}`)})
	if v.Signal.Then != convert.RetrySame || !hasStr(v.Signal.Marks, llm.MarkStripThinking) || !hasStr(v.Signal.Marks, llm.MarkRefreshed) ||
		!hasStr(v.Signal.Marks, "turn_state=old-ts") || !hasStr(v.Signal.Marks, codex.MarkWSDisable) {
		t.Fatalf("426 旧标记：%+v", v.Signal)
	}
}

// TestTUIStateAndFallback：TUI 主请求临时失败/426 清旧 wsState；附带请求读回退态走 HTTP、不写状态、KeepSession；
// 附带请求 WS 失败也不写状态且 KeepSession；冷却结束 TUI 主请求 WS 成功写新 wsState 并清 fallback。
func TestTUIStateAndFallback(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	st := firstTurn(t)
	old := parseFBState(t, st)
	if old.Resp == "" || old.Props == "" {
		t.Fatalf("第一轮 TUI 状态不完整：%+v", old)
	}

	// TUI 主请求临时失败：清 TUI 字段、设 http_until_ms。
	a := unitAttempt(official)
	a.Start, a.Now = t0, t0
	a.Session = &convert.Session{Data: st, Held: true}
	out, rd := build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	if out.Transport != convert.TransportWebSocket || !out.Reuse {
		t.Fatalf("TUI 主请求要复用连接：%v reuse=%v", out.Transport, out.Reuse)
	}
	rd.ReadHead(101, nil)
	var s convert.Step[ir.Event]
	if rd.Finish(&s) || s.Signal.Session == nil || !hasStr(s.Signal.Marks, codex.MarkWSFallback) {
		t.Fatalf("TUI 主请求临时失败：%+v", s.Signal)
	}
	failState := s.Signal.Session
	if fs := parseFBState(t, failState); fs.Resp != "" || fs.N != 0 || fs.Hist != "" || fs.Reply != "" || fs.Props != "" ||
		fs.UntilMS != t0.Add(300*time.Second).UnixMilli() || fs.WSDisable {
		t.Fatalf("临时失败状态：%+v", fs)
	}

	// TUI 附带请求在冷却期读回退态走 HTTP，KeepSession，不写 Session。
	for _, class := range []string{llm.ClassTitle, llm.ClassQuotaProbe, llm.ClassFollowup, llm.ClassSubagent} {
		sa := unitAttempt(official)
		sa.Class = class
		sa.Start, sa.Now = t0.Add(time.Minute), t0.Add(time.Minute)
		sa.Session = &convert.Session{Data: failState}
		out, hrd := build(t, tuiReq("记住 391", "好", "起个标题"), sa)
		if out.Transport != convert.TransportHTTP || !out.KeepSession || out.Reuse || out.Keep {
			t.Fatalf("%s 冷却期要 HTTP：%v keepS=%v reuse=%v keep=%v", class, out.Transport, out.KeepSession, out.Reuse, out.Keep)
		}
		hs := feedHTTPAnswer(t, hrd, "resp_side", "标题")
		if hs.Session != nil {
			t.Fatalf("%s 附带请求写了 Session：%q", class, hs.Session)
		}
	}

	// 附带请求在非冷却期走 WS，失败时也不写 Session，KeepSession=true。
	sa := unitAttempt(official)
	sa.Class = llm.ClassTitle
	sa.Start, sa.Now = t0, t0
	sa.Session = &convert.Session{Data: st, Held: true}
	out, srd := build(t, tuiReq("记住 391", "好", "起个标题"), sa)
	if out.Transport != convert.TransportWebSocket || !out.KeepSession {
		t.Fatalf("附带请求 WS：%v keepS=%v", out.Transport, out.KeepSession)
	}
	srd.ReadHead(101, nil)
	s = convert.Step[ir.Event]{}
	if srd.Finish(&s) || s.Signal.Then != convert.RetrySame || s.Signal.Session != nil || !hasStr(s.Signal.Marks, codex.MarkWSFallback) {
		t.Fatalf("附带请求 WS 失败：%+v", s.Signal)
	}

	// 冷却结束：TUI 主请求恢复 WS，成功写新 wsState 并清 fallback。
	ra := unitAttempt(official)
	ra.Start, ra.Now = t0.Add(300*time.Second), t0.Add(300*time.Second)
	ra.Session = &convert.Session{Data: failState}
	out, rrd := build(t, tuiReq("记住 391", "好", "数字是几？"), ra)
	if out.Transport != convert.TransportWebSocket || out.Reuse {
		t.Fatalf("冷却结束要新开 WS：%v reuse=%v", out.Transport, out.Reuse)
	}
	st2 := feedWSAnswer(t, rrd, "resp_2", "391")
	fs2 := parseFBState(t, st2)
	if fs2.Resp != "resp_2" || fs2.Reply == "" || fs2.UntilMS != 0 || fs2.WSDisable {
		t.Fatalf("TUI 恢复状态：%+v (raw %q)", fs2, st2)
	}

	// TUI 主请求握手 426：清旧 wsState、设 ws_disabled；随后 HTTP 保留禁用状态。
	da := unitAttempt(official)
	da.Start, da.Now = t0, t0
	da.Session = &convert.Session{Data: st}
	_, drd := build(t, tuiReq("记住 391", "好", "数字是几？"), da)
	drd.ReadHead(426, nil)
	dv := drd.Classify(&convert.ErrReply{Status: 426, Body: []byte(`{"error":{"message":"upgrade required"}}`)})
	if dv.Failure.Status != 426 || dv.Signal.Then != convert.RetrySame || !hasStr(dv.Signal.Marks, codex.MarkWSDisable) || dv.Signal.Session == nil {
		t.Fatalf("TUI 426：%+v %+v", dv.Failure, dv.Signal)
	}
	if ds := parseFBState(t, dv.Signal.Session); !ds.WSDisable || ds.Resp != "" || ds.Props != "" || ds.UntilMS != 0 {
		t.Fatalf("TUI 426 状态：%+v", ds)
	}
	ha := unitAttempt(official, dv.Signal.Marks...)
	ha.Start, ha.Now = t0.Add(time.Minute), t0.Add(time.Minute)
	ha.Session = &convert.Session{Data: dv.Signal.Session}
	out, hrd := build(t, tuiReq("记住 391", "好", "数字是几？"), ha)
	if out.Transport != convert.TransportHTTP || !out.KeepSession {
		t.Fatalf("TUI 426 后要 HTTP：%v keepS=%v", out.Transport, out.KeepSession)
	}
	hs := feedHTTPAnswer(t, hrd, "resp_h", "好")
	if hst := parseFBState(t, hs.Session); !hst.WSDisable || hst.UntilMS != 0 {
		t.Fatalf("TUI HTTP 回退状态：%+v", hst)
	}
	// TUI 附带请求在 ws_disabled 期间也走 HTTP，不写状态。
	sa = unitAttempt(official)
	sa.Class = llm.ClassTitle
	sa.Start, sa.Now = t0.Add(time.Hour), t0.Add(time.Hour)
	sa.Session = &convert.Session{Data: hs.Session}
	out, hrd = build(t, tuiReq("记住 391", "好", "起个标题"), sa)
	if out.Transport != convert.TransportHTTP || !out.KeepSession {
		t.Fatalf("附带请求禁用期要 HTTP：%v keepS=%v", out.Transport, out.KeepSession)
	}
	if hs2 := feedHTTPAnswer(t, hrd, "resp_side2", "标题"); hs2.Session != nil {
		t.Fatalf("附带请求禁用期写了 Session：%q", hs2.Session)
	}
}

// TestHTTPFallbackRawState：rawReader 路径走 HTTP 回退成功时也交 Step.Session（保留截止值）。
func TestHTTPFallbackRawState(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	state := []byte(`{"http_until_ms":1795491300000}`)
	a := rawAttempt(official, codex.MarkWSFallback)
	a.Start, a.Now = t0.Add(time.Second), t0.Add(time.Second)
	a.Session = &convert.Session{Data: state}
	out, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a)
	if err != nil || out.Transport != convert.TransportHTTP || !out.KeepSession {
		t.Fatalf("raw HTTP 回退：%v %v keep=%v", out.Transport, err, out.KeepSession)
	}
	rd.ReadHead(200, convert.Header{{Name: "Content-Type", Value: "text/event-stream"}})
	var s convert.Step[ir.Event]
	for _, m := range answer("resp_raw", "好") {
		var ev struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(m), &ev); err != nil {
			t.Fatal(err)
		}
		rd.Feed(convert.RawEvent{Value: &sse.Event{Name: ev.Type, Data: jsonv.ParseBody([]byte(m))}}, &s)
	}
	if !rd.Finish(&s) || s.Session == nil {
		t.Fatalf("raw HTTP 回退成功要交状态：complete? Session %q", s.Session)
	}
	if st := parseFBState(t, s.Session); st.UntilMS != 1795491300000 || st.WSDisable {
		t.Fatalf("raw HTTP 回退状态：%+v", st)
	}
}

// TestTUILostPrevKeepsTurnState：TUI 增量发 previous_response_not_found 时同节点再试，保留 turn-state 标记。
func TestTUILostPrevKeepsTurnState(t *testing.T) {
	st := firstTurn(t)
	a := unitAttempt(official)
	a.Session = &convert.Session{Data: st, Held: true}
	_, rd := build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	rd.ReadHead(101, nil)
	var s convert.Step[ir.Event]
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-lost"}}`)}, &s)
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"Previous response with id 'resp_1' not found."}}`)}, &s)
	if s.Failure == nil || s.Signal.Then != convert.RetrySame || s.Signal.Times != 1 || s.Signal.Reason != "previous_response_not_found" {
		t.Fatalf("lostPrev 信号：%+v %+v", s.Failure, s.Signal)
	}
	if !hasStr(s.Signal.Marks, "turn_state=ts-lost") {
		t.Fatalf("lostPrev 要保留 turn-state：%v", s.Signal.Marks)
	}
}

// TestTUIStateBadJSON：坏状态按空处理，但 TUI Build 不 panic。
func TestTUIStateBadJSON(t *testing.T) {
	a := unitAttempt(official)
	a.Session = &convert.Session{Data: []byte("{"), Held: true}
	out, _ := build(t, tuiReq("hi"), a)
	if out.Transport != convert.TransportWebSocket || !out.Reuse {
		t.Fatalf("坏状态但有连接：%v reuse=%v", out.Transport, out.Reuse)
	}
}

func hasStr(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
