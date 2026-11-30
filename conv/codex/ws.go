package codex

import (
	"bytes"
	"strconv"
	"strings"

	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// WebSocket 的读者（shapeWS，照官方 Codex 0.172.0 codex exec）：一条连接上先发预热帧，预热的回复结束（response.completed）
// 后发正式请求帧（previous_response_id 写预热回复的编号），正式请求的回复结束后读完。
//
// 服务端发来的消息（真实样本 exec-unset 的 *.ws.jsonl）：
//   - 和 HTTP 的 SSE 相同的事件（response.created、response.output_text.delta、response.completed 等）：
//     JSON 的 type 就是 SSE 的事件名。转成 SSE 事件交给 HTTP 时同一套读者，中间事件和 HTTP 时相同；
//     回复直通时写成 "event: <type>\ndata: <JSON>\n\n"，客户端看到的和 HTTP 时一样。
//   - 只有 WebSocket 才有的：codex.rate_limits（用量窗口，换成和 HTTP 回复头同样的计量）、codex.response.metadata
//     （x-codex-turn-state 等回复头）、responsesapi.websocket_timing。这些不交给读者，也不写给客户端。
//   - 包着状态码的错误 {"type":"error","status":429,"error":{…},"headers":{…}}：照 HTTP 的错误回复处理（Classify），
//     错误体写成 {"error":{…}}（和 HTTP 时的错误体一样）。没有状态码的 error 事件照 SSE 的 error 事件处理。
//     出处：codex-rs codex-api/src/endpoint/responses_websocket.rs 的 map_wrapped_websocket_error_event。

// codexReader 是 HTTP 时的两种读者（reader、rawReader）：WebSocket 读者把 SSE 事件交给它们。
type codexReader interface {
	plugin.UpstreamReader[ir.Event]
	done() bool          // 见过正常的结束事件
	setTurnState(string) // 服务端给的 x-codex-turn-state（同一个请求里同节点再试时带回）
}

func (r *reader) done() bool               { return r.dec.Done() }
func (r *rawReader) done() bool            { return r.watch.Done() }
func (r *reader) setTurnState(s string)    { r.turnState = s }
func (r *rawReader) setTurnState(s string) { r.turnState = s }

// wsReader 是 WebSocket 时一次尝试的读者。warm 是预热回复用的读者（它交出的事件不要），main 是正式请求的。
type wsReader struct {
	warm, main codexReader
	body       *officialBody
	raw        bool // 回复直通：事件写成 SSE 给客户端
	sent       bool // 发过正式请求帧
	scratch    plugin.Step[ir.Event]
	// 交互式的主请求（tui.go）：plan 是怎么发的，track 读回答的摘要，读完时把会话状态交给核心（Step.Session）。
	// cont：这次只发了增量（带 previous_response_id）；上游说找不到上一个回复时同节点再试一次（核心已经忘掉状态、
	// 关掉连接，再试时新开、发完整历史；照官方：previous_response_not_found 算可重试，sub2api 去掉 previous_response_id 重放）。
	plan  *wsPlan
	track *replyTracker
	cont  bool
	// flushed：正式请求的回复已经有能写给客户端的内容（Step.Flush）。没有时连接断了，Finish 叫核心改用 HTTP 再试一次。
	flushed bool
}

// httpStuck 是本该走 WebSocket、改走 HTTP 的尝试的读者：同里面那个读者，读完、成功时记下会话状态“这个对话走 HTTP”
// （stuckHTTP 认它）。核心只在尝试成功时记会话状态，失败的那次 WebSocket 尝试记不住，所以由改走 HTTP 成功的这次记。
type httpStuck struct{ codexReader }

// stuckState 是“这个对话走 HTTP”的会话状态。
var stuckState = []byte(`{"http":true}`)

// Finish 见 plugin.UpstreamReader。
func (r httpStuck) Finish(out *plugin.Step[ir.Event]) bool {
	complete := r.codexReader.Finish(out)
	if complete && out.Failure == nil {
		out.Session = stuckState
	}
	return complete
}

// stuckHTTP 报告会话状态里记着“这个对话走 HTTP”。
func stuckHTTP(s *plugin.Session) bool { return s != nil && bytes.Equal(s.Data, stuckState) }

// MarkWSFallback 是“这次改用 HTTP”的重试标记：WebSocket 上正式请求一个字没回、连接就断了（上游间歇地这样：
// 不发错误事件，正常关闭，11-30 winter 连续遇到、测试实例复现到）。照 sub2api：还没往客户端写东西时改走 HTTP
// （openai_ws_forwarder.go 第 59 行 openAIWSFallbackError、openai_ws_forwarder_v2.go 第 744 行“首个 token 前先缓冲，
// 以便上游早期断连时仍可安全回退到 HTTP”）。
const MarkWSFallback = "codex.ws_fallback"

// ReadHead 见 plugin.UpstreamReader：握手的回复（101 或别的状态码）。
func (w *wsReader) ReadHead(status int, h plugin.Header) plugin.Head {
	if s := h.Get("x-codex-turn-state"); s != "" {
		w.main.setTurnState(s)
	}
	return w.main.ReadHead(status, h)
}

// Classify 见 plugin.UpstreamReader：握手回的不是 101。
func (w *wsReader) Classify(e *plugin.ErrReply) plugin.Verdict { return w.main.Classify(e) }

// Finish 见 plugin.UpstreamReader：对方关了连接或读完了。预热没完、或正式请求一个字没回就断了（还没往客户端写东西）时，
// 叫核心在同一个号上改用 HTTP 再试一次（MarkWSFallback）。
func (w *wsReader) Finish(out *plugin.Step[ir.Event]) bool {
	complete := w.sent && w.main.Finish(out)
	if !complete && !w.flushed && out.Failure == nil {
		out.Failure = &plugin.Failure{Status: 502, Code: plugin.CodeAPI, Message: "上游的流没结束就断了"} // 同核心的空回复（core/attempt.go）；改用 HTTP 再试是信号的事，客户端看到的文字不变
		out.Signal = plugin.Signal{Then: plugin.RetrySame, Times: 1, Marks: []string{MarkWSFallback}, Reason: MarkWSFallback}
	}
	return complete
}

// Feed 见 plugin.UpstreamReader：一条消息。
func (w *wsReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	body := jsonv.ParseBody(ev.Frame)
	n := body.JSON
	typ := responses.StrField(n, "type")
	switch {
	case typ == "codex.rate_limits":
		h := rateLimitHeader(n)
		out.Meter = append(out.Meter, usageMeters(h)...)
		if w.raw {
			out.Header = h // 回复直通：照 HTTP 时的回复头写给客户端（客户端靠它们显示用量）
		}
		return
	case typ == "codex.response.metadata":
		if s := responses.StrField(responses.ObjField(n, "headers"), "x-codex-turn-state"); s != "" {
			w.main.setTurnState(s)
		}
		return
	case strings.HasPrefix(typ, "codex.") || strings.HasPrefix(typ, "responsesapi."):
		return
	case typ == "error" && n.Get("status") != nil:
		if e, ok := wrappedError(n); ok {
			v := w.main.Classify(e)
			out.Failure, out.Signal = &v.Failure, v.Signal
			w.lostPrev(ev.Frame, out)
			return
		}
	}
	sev := &sse.Event{Name: typ, Data: body}
	if !w.sent {
		w.prewarm(sev, n, out)
		return
	}
	re := plugin.RawEvent{Value: sev}
	if w.raw {
		re.Frame = sse.EncodeEvent(nil, sev)
	}
	w.main.Feed(re, out)
	w.flushed = w.flushed || out.Flush
	out.Done = w.main.done()
	w.lostPrev(ev.Frame, out)
	w.record(typ, n, out)
}

// record 读交互式主请求的回答（输出项、回复编号），读完时把会话状态交给核心（tui.go）。
func (w *wsReader) record(typ string, n *jsonv.Node, out *plugin.Step[ir.Event]) {
	if w.track == nil {
		return
	}
	switch typ {
	case "response.output_item.done":
		w.track.item(responses.ObjField(n, "item"))
	case "response.completed":
		if id := responses.StrField(responses.ObjField(n, "response"), "id"); id != "" && out.Failure == nil {
			out.Session = stateOf(w.plan, id, w.track.sum())
		}
	}
}

// lostPrev：只发了增量、上游说找不到上一个回复（previous_response_not_found）时，同节点再试一次（见 wsReader.cont）。
func (w *wsReader) lostPrev(frame []byte, out *plugin.Step[ir.Event]) {
	if w.cont && out.Failure != nil && bytes.Contains(frame, []byte(prevNotFound)) {
		out.Signal = plugin.Signal{Then: plugin.RetrySame, Times: 1, Reason: prevNotFound}
	}
}

// prevNotFound 是上游找不到 previous_response_id 时的错误码（codex-rs responses_websocket.rs PREVIOUS_RESPONSE_NOT_FOUND_CODE）。
const prevNotFound = "previous_response_not_found"

// prewarm 读预热的回复：事件不要，只要失败和用量窗口；结束时发正式请求帧。
func (w *wsReader) prewarm(sev *sse.Event, n *jsonv.Node, out *plugin.Step[ir.Event]) {
	s := &w.scratch
	clear(s.Events)
	s.Events, s.Raw, s.Meter, s.Failure, s.Signal = s.Events[:0], s.Raw[:0], s.Meter[:0], nil, plugin.Signal{}
	w.warm.Feed(plugin.RawEvent{Value: sev}, s)
	for _, m := range s.Meter {
		if m.Scope == plugin.PerAttempt { // 用量窗口要；预热回复的 token 用量不算这个请求的（正式请求的回复另有）
			out.Meter = append(out.Meter, m)
		}
	}
	if s.Failure != nil {
		out.Failure, out.Signal = s.Failure, s.Signal
		return
	}
	if !w.warm.done() {
		return
	}
	id := responses.StrField(responses.ObjField(n, "response"), "id")
	if id == "" {
		out.Failure = &plugin.Failure{Status: 502, Code: plugin.CodeAPI, Message: "预热的回复没有编号"}
		return
	}
	w.sent = true
	out.Send = append(out.Send, w.body.frame(id))
}

// wrappedError 把包着状态码的错误换成 HTTP 的错误回复：状态码、回复头（frame 里的 headers，和 error.headers）、
// 错误体 {"error":{…}}。状态码是 2xx 时不算错误（照官方）。
func wrappedError(n *jsonv.Node) (*plugin.ErrReply, bool) {
	st, err := strconv.Atoi(n.Get("status").Num())
	if err != nil || st >= 200 && st < 300 {
		return nil, false
	}
	e := &plugin.ErrReply{Status: st}
	for _, hs := range []*jsonv.Node{responses.ObjField(responses.ObjField(n, "error"), "headers"), responses.ObjField(n, "headers")} {
		if hs == nil || hs.Kind() != jsonv.KindObject {
			continue
		}
		for i := range hs.Len() {
			v := hs.Index(i)
			val := string(responses.RawOf(v))
			if v.Kind() == jsonv.KindString {
				val = v.Str()
			}
			e.Header = append(e.Header, plugin.Field{Name: hs.Key(i), Value: val})
		}
	}
	b := []byte(`{"error":`)
	if eo := responses.ObjField(n, "error"); eo != nil {
		b = responses.AppendCompact(b, responses.RawOf(eo))
	} else {
		b = append(b, "{}"...)
	}
	b = append(b, '}')
	e.Body = b
	return e, true
}

// rateLimitHeader 把 codex.rate_limits 换成 HTTP 时同样意思的回复头（名字照真上游 HTTP 回复，exec-custom 的样本）：
// {"plan_type","rate_limits":{"primary":{"used_percent","window_minutes","reset_after_seconds","reset_at"},"secondary":…}} →
// X-Codex-Plan-Type、X-Codex-Primary-Used-Percent、-Window-Minutes、-Reset-After-Seconds、-Reset-At（secondary 同样）。
// 计量（usageMeters）和回复直通时给客户端的头都用它。credits、promo 等别的字段不换（推断客户端用不上）。
func rateLimitHeader(n *jsonv.Node) plugin.Header {
	var h plugin.Header
	if p := responses.StrField(n, "plan_type"); p != "" {
		h = append(h, plugin.Field{Name: "X-Codex-Plan-Type", Value: p})
	}
	rl := responses.ObjField(n, "rate_limits")
	for _, k := range []string{"Primary", "Secondary"} {
		win := responses.ObjField(rl, strings.ToLower(k))
		if win == nil {
			continue
		}
		for _, f := range [...][2]string{{"used_percent", "Used-Percent"}, {"window_minutes", "Window-Minutes"},
			{"reset_after_seconds", "Reset-After-Seconds"}, {"reset_at", "Reset-At"}} {
			if v := win.Get(f[0]); v != nil && v.Kind() == jsonv.KindNumber {
				h = append(h, plugin.Field{Name: "X-Codex-" + k + "-" + f[1], Value: v.Num()})
			}
		}
	}
	return h
}

// markTurnState 是重试标记的前缀：同一个请求里同节点再试时带回服务端给的 x-codex-turn-state（照官方：同一轮的后续请求带回）。
const markTurnState = "turn_state="

// turnStateOf 从重试标记里取 x-codex-turn-state。
func turnStateOf(marks []string) string {
	for _, m := range marks {
		if s, ok := strings.CutPrefix(m, markTurnState); ok {
			return s
		}
	}
	return ""
}

// withTurnState：同节点再试的信号带上 x-codex-turn-state。
func withTurnState(sig plugin.Signal, state string) plugin.Signal {
	if state != "" && sig.Then == plugin.RetrySame {
		sig.Marks = append(append([]string(nil), sig.Marks...), markTurnState+state)
	}
	return sig
}
