package codex_test

import (
	"strings"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
)

func unitAttempt(base string, marks ...string) *plugin.Attempt {
	o := codex.Defaults()
	at := time.Unix(1795491000, 0)
	return &plugin.Attempt{Node: "cx01", Opts: &o, ClientFormat: string(llm.FormatClaude), Caller: "k", StickyKey: "s1", N: 1,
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
	for base, want := range map[string]plugin.Transport{official: plugin.TransportWebSocket, "https://chatgpt.com:443/x": plugin.TransportWebSocket,
		"https://relay.example.com/codex": plugin.TransportHTTP, "http://127.0.0.1:9/backend-api/codex": plugin.TransportHTTP} {
		out, _, err := codex.Converter{}.Build(plugin.Input[ir.Request]{Mid: unitReq()}, unitAttempt(base))
		if err != nil || out.Transport != want {
			t.Errorf("%s：%v %v", base, out.Transport, err)
		}
	}
	a := unitAttempt(official)
	o := *a.Opts.(*codex.Options)
	o.Transport = codex.TransportHTTP
	a.Opts = &o
	if out, _, _ := (codex.Converter{}).Build(plugin.Input[ir.Request]{Mid: unitReq()}, a); out.Transport != plugin.TransportHTTP {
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
	out, rd, err := codex.Converter{}.Build(plugin.Input[ir.Request]{Mid: unitReq()}, unitAttempt(official))
	if err != nil || !strings.Contains(string(out.Body), `"generate":false`) {
		t.Fatalf("预热帧：%s %v", out.Body, err)
	}
	var s plugin.Step[ir.Event]
	rd.Feed(plugin.RawEvent{Frame: []byte(`{"type":"codex.rate_limits","plan_type":"pro","rate_limits":{"primary":{"used_percent":42,"window_minutes":10080,"reset_at":1795976634},"secondary":null}}`)}, &s)
	if len(s.Meter) != 3 || len(s.Events) != 0 {
		t.Fatalf("用量计量：%+v", s.Meter)
	}
	s = plugin.Step[ir.Event]{}
	rd.Feed(plugin.RawEvent{Frame: []byte(`{"type":"response.created","response":{"id":"resp_w"}}`)}, &s)
	if len(s.Events)+len(s.Send) != 0 {
		t.Fatal("预热的事件不该交出")
	}
	rd.Feed(plugin.RawEvent{Frame: []byte(`{"type":"response.completed","response":{"id":"resp_w","output":[]}}`)}, &s)
	if len(s.Send) != 1 || !strings.Contains(string(s.Send[0]), `"previous_response_id":"resp_w"`) || s.Done {
		t.Fatalf("预热结束要发正式请求帧：%d", len(s.Send))
	}
	s = plugin.Step[ir.Event]{}
	rd.Feed(plugin.RawEvent{Frame: []byte(`{"type":"responsesapi.websocket_timing","timing_metrics":{}}`)}, &s)
	if len(s.Events) != 0 {
		t.Fatal("WebSocket 才有的事件不该交给读者")
	}
	rd.Feed(plugin.RawEvent{Frame: []byte(`{"type":"error","status":429,"error":{"type":"usage_limit_reached","resets_in_seconds":60},"headers":{"x-codex-primary-used-percent":"100"}}`)}, &s)
	if s.Failure == nil || s.Failure.Status != 429 || s.Signal.Then != plugin.RetryOther || s.Signal.EjectUntil.IsZero() {
		t.Fatalf("包着状态码的 429：%+v %+v", s.Failure, s.Signal)
	}
}

// x-codex-turn-state：服务端给了以后，同一个请求里同节点再试时带回（重试标记）；换节点不带。
func TestTurnState(t *testing.T) {
	_, rd, _ := codex.Converter{}.Build(plugin.Input[ir.Request]{Mid: unitReq()}, unitAttempt("https://relay.example.com"))
	rd.ReadHead(429, plugin.Header{{Name: "x-codex-turn-state", Value: "ts-1"}})
	v := rd.Classify(&plugin.ErrReply{Status: 429, Header: plugin.Header{{Name: "Retry-After", Value: "1"}},
		Body: []byte(`{"error":{"type":"rate_limit_exceeded","message":"slow down"}}`)})
	if v.Signal.Then != plugin.RetrySame || len(v.Signal.Marks) != 1 {
		t.Fatalf("同节点再试要带标记：%+v", v.Signal)
	}
	out, _, _ := codex.Converter{}.Build(plugin.Input[ir.Request]{Mid: unitReq()}, unitAttempt("https://relay.example.com", v.Signal.Marks...))
	if out.Header.Get("x-codex-turn-state") != "ts-1" {
		t.Fatal("再试时没带回 x-codex-turn-state")
	}
	ws, _, _ := codex.Converter{}.Build(plugin.Input[ir.Request]{Mid: unitReq()}, unitAttempt(official, v.Signal.Marks...))
	if ws.Header.Get("x-codex-turn-state") != "ts-1" {
		t.Fatal("WebSocket 再试时没带回 x-codex-turn-state")
	}
	if out, _, _ := (codex.Converter{}).Build(plugin.Input[ir.Request]{Mid: unitReq()}, unitAttempt("https://relay.example.com")); out.Header.Has("x-codex-turn-state") {
		t.Fatal("没有标记时不该写")
	}
}
