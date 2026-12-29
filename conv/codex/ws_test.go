package codex_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

func unitAttempt(base string, marks ...string) *convert.Attempt {
	o := codex.Defaults()
	at := time.Unix(1795491000, 0)
	return &convert.Attempt{Node: "cx01", Opts: &o, ClientFormat: string(llm.FormatClaude), Caller: "k", StickyKey: "s1", N: 1,
		RequestID: "req1", Start: at, Now: at, BaseURL: base, Marks: marks}
}

func unitReq() *ir.Request {
	r := &ir.Request{Model: "gpt-6.2-sol"}
	r.Messages = []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}}}
	return r
}

const official = "https://chatgpt.com/backend-api/codex"

// transport auto：chatgpt.com 走 WebSocket，别的地址走 HTTP；选项可以强制。
func TestTransportChoice(t *testing.T) {
	for base, want := range map[string]convert.Transport{official: convert.TransportWebSocket, "https://chatgpt.com:443/x": convert.TransportWebSocket,
		"https://relay.example.com/codex": convert.TransportHTTP, "http://127.0.0.1:9/backend-api/codex": convert.TransportHTTP} {
		out, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(base))
		if err != nil || out.Transport != want {
			t.Errorf("%s：%v %v", base, out.Transport, err)
		}
	}
	a := unitAttempt(official)
	o := *a.Opts.(*codex.Options)
	o.Transport = codex.TransportHTTP
	a.Opts = &o
	if out, _, _ := (codex.Converter{}).Build(convert.MidInput[ir.Request](nil, unitReq()), a); out.Transport != convert.TransportHTTP {
		t.Error("transport: http 没生效")
	}
	o.Transport = "grpc"
	if err := o.Validate(); err == nil {
		t.Error("transport 写错要报错")
	}
}

// WebSocket：预热回复结束时发正式请求帧（previous_response_id 是预热回复的编号）；codex.rate_limits 换成计量；
// 包着状态码的错误照 HTTP 错误判；只有 WebSocket 才有的事件不交给读者。
func TestWSReader(t *testing.T) {
	out, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	if err != nil || !strings.Contains(string(out.Body), `"generate":false`) {
		t.Fatalf("预热帧：%s %v", out.Body, err)
	}
	var s convert.Step[ir.Event]
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"codex.rate_limits","plan_type":"pro","rate_limits":{"primary":{"used_percent":42,"window_minutes":10080,"reset_at":1795976634},"secondary":null}}`)}, &s)
	if len(s.Meter) != 3 || len(s.Events) != 0 {
		t.Fatalf("用量计量：%+v", s.Meter)
	}
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.created","response":{"id":"resp_w"}}`)}, &s)
	if len(s.Events)+len(s.Send) != 0 {
		t.Fatal("预热的事件不该交出")
	}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.completed","response":{"id":"resp_w","output":[]}}`)}, &s)
	if len(s.Send) != 1 || !strings.Contains(string(s.Send[0]), `"previous_response_id":"resp_w"`) || s.Done {
		t.Fatalf("预热结束要发正式请求帧：%d", len(s.Send))
	}
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"responsesapi.websocket_timing","timing_metrics":{}}`)}, &s)
	if len(s.Events) != 0 {
		t.Fatal("WebSocket 才有的事件不该交给读者")
	}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"error","status":429,"error":{"type":"usage_limit_reached","resets_in_seconds":60},"headers":{"x-codex-primary-used-percent":"100"}}`)}, &s)
	if s.Failure == nil || s.Failure.Status != 429 || s.Signal.Then != convert.RetryOther || s.Signal.EjectUntil.IsZero() {
		t.Fatalf("包着状态码的 429：%+v %+v", s.Failure, s.Signal)
	}
}

// x-codex-turn-state：服务端给了以后，同一个请求里同节点再试时带回（重试标记）；换节点不带。
func TestTurnState(t *testing.T) {
	_, rd, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt("https://relay.example.com"))
	rd.ReadHead(429, convert.Header{{Name: "x-codex-turn-state", Value: "ts-1"}})
	v := rd.Classify(&convert.ErrReply{Status: 429, Header: convert.Header{{Name: "Retry-After", Value: "1"}},
		Body: []byte(`{"error":{"type":"rate_limit_exceeded","message":"slow down"}}`)})
	if v.Signal.Then != convert.RetrySame || len(v.Signal.Marks) != 1 {
		t.Fatalf("同节点再试要带标记：%+v", v.Signal)
	}
	out, _, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt("https://relay.example.com", v.Signal.Marks...))
	if out.Header.Get("x-codex-turn-state") != "ts-1" {
		t.Fatal("再试时没带回 x-codex-turn-state")
	}
	ws, _, _ := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official, v.Signal.Marks...))
	if ws.Header.Has("x-codex-turn-state") {
		t.Fatal("WebSocket 握手头不该带 x-codex-turn-state")
	}
	var wb struct {
		CM map[string]string `json:"client_metadata"`
	}
	if err := json.Unmarshal(ws.Body, &wb); err != nil || wb.CM["x-codex-turn-state"] != "ts-1" {
		t.Fatalf("WebSocket 再试时 client_metadata 要带 x-codex-turn-state：%v %s", err, ws.Body)
	}
	if out, _, _ := (codex.Converter{}).Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt("https://relay.example.com")); out.Header.Has("x-codex-turn-state") {
		t.Fatal("没有标记时不该写")
	}
}

// 上游间歇地在正式请求以后一个字没回就正常关掉 WebSocket（11-30 winter）：照 sub2api 在同一个号上改用 HTTP 再试一次；
// 带了这个重试标记的尝试走 HTTP。已经回过内容、或正常结束的不改。
func TestWSFallbackToHTTP(t *testing.T) {
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	if err != nil {
		t.Fatal(err)
	}
	var s convert.Step[ir.Event]
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.created","response":{"id":"resp_w"}}`)}, &s)
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.completed","response":{"id":"resp_w","output":[]}}`)}, &s)
	s = convert.Step[ir.Event]{}
	rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"codex.rate_limits","rate_limits":{"primary":null,"secondary":null}}`)}, &s)
	s = convert.Step[ir.Event]{}
	if rd.Finish(&s) || s.Failure == nil || s.Signal.Then != convert.RetrySame || s.Signal.Times != 1 ||
		len(s.Signal.Marks) != 1 || s.Signal.Marks[0] != codex.MarkWSFallback {
		t.Fatalf("一个字没回就断了：%+v %+v", s.Failure, s.Signal)
	}
	out, _, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official, codex.MarkWSFallback))
	if err != nil || out.Transport != convert.TransportHTTP {
		t.Fatalf("带了标记的再试要走 HTTP：%v %v", out.Transport, err)
	}

	// 预热还没完就断了：同样改用 HTTP。
	_, rd, _ = codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	s = convert.Step[ir.Event]{}
	if rd.Finish(&s) || s.Signal.Then != convert.RetrySame || len(s.Signal.Marks) != 1 {
		t.Fatalf("预热没完就断了：%+v", s.Signal)
	}
}

// 改走 HTTP 成功以后记下临时回退状态（到 a.Now+300s）；冷却期内下一回合直接走 HTTP，别的对话照常走 WebSocket。
func TestStickHTTP(t *testing.T) {
	t0 := time.Unix(1795491000, 0)
	a0 := unitAttempt(official, codex.MarkWSFallback)
	a0.Start, a0.Now = t0, t0
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), a0)
	if err != nil {
		t.Fatal(err)
	}
	var s convert.Step[ir.Event]
	rd.ReadHead(200, convert.Header{{Name: "Content-Type", Value: "text/event-stream"}})
	for _, ev := range []string{`{"type":"response.created","response":{"id":"resp_1","model":"gpt-6.2-sol"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"好"}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`} {
		rd.Feed(convert.RawEvent{Frame: []byte(ev)}, &s)
	}
	s = convert.Step[ir.Event]{}
	if !rd.Finish(&s) {
		t.Fatal("改走 HTTP 没正常结束")
	}
	st := parseRawState(t, s.Session)
	if st["http_until_ms"].(float64) != 1795491300000 || st["r"] != "resp_1" || st["rt"] == nil {
		t.Fatalf("改走 HTTP 成功以后要记下临时回退状态和回复编号/轮次：%q", s.Session)
	}
	a := unitAttempt(official)
	a.Start, a.Now = t0.Add(time.Minute), t0.Add(time.Minute)
	a.Session = &convert.Session{Data: s.Session}
	if out, _, err := (codex.Converter{}).Build(convert.MidInput[ir.Request](nil, unitReq()), a); err != nil || out.Transport != convert.TransportHTTP || !out.KeepSession {
		t.Fatalf("冷却期内要走 HTTP：%v %v keep=%v", out.Transport, err, out.KeepSession)
	}
	if out, _, _ := (codex.Converter{}).Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official)); out.Transport != convert.TransportWebSocket {
		t.Fatal("别的对话照常走 WebSocket")
	}
	a.Start, a.Now = t0.Add(5*time.Minute), t0.Add(5*time.Minute)
	if out, _, _ := (codex.Converter{}).Build(convert.MidInput[ir.Request](nil, unitReq()), a); out.Transport != convert.TransportWebSocket {
		t.Fatal("到截止时刻要恢复 WebSocket")
	}
}
