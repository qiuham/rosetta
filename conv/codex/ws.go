package codex

import (
	"bytes"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// WebSocket 的读者（shapeWS，照官方 Codex 0.180.0 codex exec）：一条连接上先发预热帧，预热的回复结束（response.completed）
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
	convert.UpstreamReader[ir.Event]
	done() bool          // 见过正常的结束事件
	setTurnState(string) // 本轮已接受的 x-codex-turn-state（同一请求重试标记用）
	respID() string      // 上游回复编号（成功时写回会话状态）
}

func (r *reader) done() bool               { return r.dec.Done() }
func (r *rawReader) done() bool            { return r.watch.Done() }
func (r *reader) setTurnState(s string)    { r.turnState = s }
func (r *rawReader) setTurnState(s string) { r.turnState = s }
func (r *reader) respID() string           { return r.resp }
func (r *rawReader) respID() string        { return r.resp }

// wsReader 是 WebSocket 时一次尝试的读者。warm 是预热回复用的读者（它交出的事件不要），main 是正式请求的。
type wsReader struct {
	resp       string // 非交互式正式回复的编号（response.completed 的 response.id）
	warm, main codexReader
	body       *officialBody
	raw        bool // 回复直通：事件写成 SSE 给客户端
	sent       bool // 发过正式请求帧
	scratch    convert.Step[ir.Event]
	// 交互式的主请求（tui.go）：plan 是怎么发的，track 读回答的摘要，读完时把会话状态交给核心（Step.Session）。
	// cont：这次只发了增量（带 previous_response_id）；上游说找不到上一个回复时同节点再试一次（核心已经忘掉状态、
	// 关掉连接，再试时新开、发完整历史；照官方：previous_response_not_found 算可重试，sub2api 去掉 previous_response_id 重放）。
	plan  *wsPlan
	track *replyTracker
	cont  bool
	// flushed：正式请求的回复已经有能写给客户端的内容（Step.Flush）。没有时连接断了，Finish 叫核心改用 HTTP 再试一次。
	flushed bool
	// now/cooldown 是临时回退截止时刻用的时钟和冷却；ownsState 表示这次请求管会话状态。
	now        time.Time
	cooldown   time.Duration
	ownsState  bool
	headStatus int          // ReadHead 收到的握手状态，用来认出非 101 握手 426
	maxMessage int          // 握手回复头 x-codex-websocket-max-message-bytes 给的单条消息上限；0 不限
	turnState  string       // 本轮已接受的 x-codex-turn-state（OnceLock）
	marks      []string     // 这次尝试带着的重试标记（回退/426 覆盖信号时保留别的标记）
	tracker    *turnTracker // ownsState 时：会话状态写回
	reused     bool         // 复用 held 连接：ReadHead 拿到的是旧握手响应头，不能当新来源
	recorded   bool         // 交互式成功时 record 给过 Step.Session
}

// httpFallback 是本该走 WebSocket、改走 HTTP 的回退尝试的读者：同里面那个读者；持动态 tracker/base，
// 成功时保留回退状态、合并 turn-state（不延长 http_until_ms）；失败时由核心 FailureState 钩子/KeepSession 处理。
type httpFallback struct {
	codexReader
	tracker *turnTracker
}

// ReadHead 见 convert.UpstreamReader：先让内层 reader 读回复头，再观测 turn-state 并让内层用本轮生效值。
func (r *httpFallback) ReadHead(status int, h convert.Header) convert.Head {
	head := r.codexReader.ReadHead(status, h)
	if tok := h.Get("x-codex-turn-state"); tok != "" && r.tracker != nil {
		r.tracker.observe(tok)
	}
	if r.tracker != nil {
		r.codexReader.setTurnState(r.tracker.token)
	}
	return head
}

// Finish 见 convert.UpstreamReader。
func (r *httpFallback) Finish(out *convert.Step[ir.Event]) bool {
	complete := r.codexReader.Finish(out)
	if complete && out.Failure == nil && r.tracker != nil {
		r.tracker.setResp(r.codexReader.respID())
		if r.tracker.shouldWriteSuccess() {
			out.Session = r.tracker.bytes()
		}
	}
	return complete
}

// FailureSession 见 convert.FailureState。
func (r *httpFallback) FailureSession() []byte { return r.tracker.failureBytes() }

// 握手禁用和临时回退用的常量。
const (
	statusSwitchingProtocols  = 101
	statusUpgradeRequired     = 426
	defaultWSFallbackCooldown = 300
)

// MarkWSFallback 是“这次改用 HTTP”的重试标记：WebSocket 上正式请求一个字没回、连接就断了（上游间歇地这样：
// 不发错误事件，正常关闭，11-30 winter 连续遇到、测试实例复现到）。照 sub2api：还没往客户端写东西时改走 HTTP
// （openai_ws_forwarder.go 第 59 行 openAIWSFallbackError、openai_ws_forwarder_v2.go 第 744 行“首个 token 前先缓冲，
// 以便上游早期断连时仍可安全回退到 HTTP”）。
const MarkWSFallback = "codex.ws_fallback"

// MarkWSDisable 是 WebSocket 握手回 426 后整会话禁用 WebSocket、改走 HTTP 的重试标记（Codex 0.180.0
// client.rs websocket_connection：UPGRADE_REQUIRED → HttpFallback::Session）。
const MarkWSDisable = "codex.ws_disable"

// fallbackCooldown 是临时 HTTP 回退冷却；零值选项没有 Validate 过时兜底 5 分钟。
func fallbackCooldown(o *Options) time.Duration {
	sec := o.WSFallbackCooldown
	if sec <= 0 {
		sec = defaultWSFallbackCooldown
	}
	return time.Duration(sec) * time.Second
}

// carryRetryMarks 在 RetrySame 的新信号里保留本次尝试已有的全部重试标记（WS 回退/禁用、turn-state、删思考块、
// 凭据已刷新）：HTTP 回退或 WS 重试再遇到别的可重试错误时，核心会用新信号的 Marks 整体替换 Attempt.Marks，
// 不能因此弹回 WebSocket、丢 turn-state、重新带上思考块或重复刷新凭据。
func carryRetryMarks(sig convert.Signal, marks []string) convert.Signal {
	if sig.Then != convert.RetrySame {
		return sig
	}
	for _, m := range marks {
		if !containsMark(sig.Marks, m) {
			sig.Marks = append(sig.Marks, m)
		}
	}
	return sig
}

func containsMark(marks []string, want string) bool {
	for _, m := range marks {
		if m == want {
			return true
		}
	}
	return false
}

// ReadHead 见 convert.UpstreamReader：握手的回复（101 或别的状态码）。复用连接时核心交回的是建连时缓存的旧握手头，
// 不当作本轮 token 来源（官方 connect_websocket 传的 turn_state 是 None）。
func (w *wsReader) ReadHead(status int, h convert.Header) convert.Head {
	w.headStatus = status
	if !w.reused && status == statusSwitchingProtocols {
		if s := h.Get("x-codex-turn-state"); s != "" {
			w.observeTurn(s)
		}
		if v := h.Get("x-codex-websocket-max-message-bytes"); v != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
				w.maxMessage = n
			}
		}
	}
	head := w.main.ReadHead(status, h)
	head.MaxMessage = w.maxMessage
	// 内层 reader 也可能从同一头里读 token；统一成外层本轮生效值（旧复用头/被 OnceLock 忽略的新值都不采用）。
	w.main.setTurnState(w.turnState)
	if w.warm != nil {
		w.warm.setTurnState(w.turnState)
	}
	return head
}

// Classify 见 convert.UpstreamReader：握手回的不是 101。握手 426 是 Codex 的整会话禁用 WebSocket（HttpFallback::Session）：
// 保留原来的 Failure 格式，覆盖成同节点改走 HTTP 的重试，并把这个节点上的会话记 ws_disabled；HTTP POST 426 和流内包装
// 426 都不走这里（流内走 Feed 的 w.main.Classify）。
func (w *wsReader) Classify(e *convert.ErrReply) convert.Verdict {
	v := w.main.Classify(e)
	if e.Status == statusUpgradeRequired && w.headStatus != statusSwitchingProtocols {
		sig := convert.Signal{Then: convert.RetrySame, Times: 1, Marks: []string{MarkWSDisable}, Reason: "codex.ws-426"}
		sig = withTurnState(carryRetryMarks(sig, w.marks), w.turnState)
		if w.ownsState && w.tracker != nil {
			w.tracker.setDisabled()
			sig.Session = w.tracker.bytes()
		}
		v.Signal = sig
	}
	return v
}

// Finish 见 convert.UpstreamReader：对方关了连接或读完了。预热没完、或正式请求一个字没回就断了（还没往客户端写东西）时，
// 叫核心在同一个号上改用 HTTP 再试一次（MarkWSFallback），并记 5 分钟临时回退状态。正常成功时清掉旧的临时回退状态
// （交互式由 record 写新 wsState；非跟踪请求只在状态里带过 fallback 时清，避免 TUI 附带请求误抹主请求状态）。
func (w *wsReader) Finish(out *convert.Step[ir.Event]) bool {
	complete := w.sent && w.main.Finish(out)
	if !complete && !w.flushed && !out.Flush && out.Failure == nil {
		w.fallback(out, "上游的流没结束就断了")
	}
	if complete && out.Failure == nil && w.ownsState && w.tracker != nil {
		if w.track != nil && w.recorded {
			// record 已在 response.completed 写回新 TUI 状态；不重复覆盖。
		} else {
			w.tracker.clearFallback()
			if w.track != nil && !w.recorded {
				w.tracker.clearTUI() // 完成事件缺回复编号：旧续传字段不可再沿用
			} else if w.resp != "" {
				w.tracker.setResp(w.resp)
			}
			if w.tracker.shouldWriteSuccess() {
				out.Session = w.tracker.bytes()
			}
		}
	}
	return complete
}

// WSTooLarge 见核心的可选 WebSocket 发送上限钩子：握手声明的单条上限比要发的消息小，照官方 WebsocketMessageTooLarge
// 改走 HTTP（同无输出断连的回退信号）。
func (w *wsReader) WSTooLarge(out *convert.Step[ir.Event]) {
	w.fallback(out, "上游的 WebSocket 消息超过上限")
}

// fallback 把“还没往客户端写东西就失败”记成临时回退 HTTP 的信号。
func (w *wsReader) fallback(out *convert.Step[ir.Event], msg string) {
	out.Failure = &convert.Failure{Status: 502, Code: convert.CodeAPI, Message: msg} // 同核心的空回复（core/attempt.go）；改用 HTTP 再试是信号的事，客户端看到的文字不变
	sig := convert.Signal{Then: convert.RetrySame, Times: 1, Marks: []string{MarkWSFallback}, Reason: MarkWSFallback}
	sig = withTurnState(carryRetryMarks(sig, w.marks), w.turnState)
	if w.ownsState && w.tracker != nil {
		w.tracker.setTempFallback(w.now, w.cooldown)
		sig.Session = w.tracker.bytes()
	}
	out.Signal = sig
}

// FailureSession 见 convert.FailureState：WS 失败（不走 Finish 的读错/超时等）也要写回 token/状态变化，写前清 TUI 字段。
func (w *wsReader) FailureSession() []byte { return w.tracker.failureBytes() }

// withExhaustedFallback 给正式请求里的 RetrySame 信号挂上“重试耗尽改走 HTTP”的后备信号；Retry-After 超过冷却时延长冷却。
// lostPrev（补完整历史重试）不挂；预热阶段不挂。
func (w *wsReader) withExhaustedFallback(out *convert.Step[ir.Event]) {
	sig := &out.Signal
	if !w.sent || sig.Then != convert.RetrySame || sig.Exhausted != nil || sig.Reason == prevNotFound ||
		containsMark(sig.Marks, MarkWSFallback) || containsMark(sig.Marks, MarkWSDisable) {
		return
	}
	delay := w.cooldown
	if sig.Wait > delay {
		delay = sig.Wait
	}
	fb := convert.Signal{Then: convert.RetrySame, Times: 1, Marks: []string{MarkWSFallback}, Reason: MarkWSFallback, Wait: sig.Wait}
	fb = withTurnState(carryRetryMarks(fb, sig.Marks), w.turnState)
	if w.ownsState && w.tracker != nil {
		st := w.tracker.base
		st.setTempFallback(w.now, delay)
		fb.Session = st.bytes()
	}
	sig.Exhausted = &fb
}

// Feed 见 convert.UpstreamReader：一条消息。
func (w *wsReader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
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
		w.setTurnStateFrom(n)
		return
	case typ == "response.metadata":
		w.setTurnStateFrom(n)
	case strings.HasPrefix(typ, "codex.") || strings.HasPrefix(typ, "responsesapi."):
		return
	case typ == "error" && n.Get("status") != nil:
		if e, ok := wrappedError(n); ok {
			v := w.main.Classify(e)
			out.Failure, out.Signal = &v.Failure, v.Signal
			w.lostPrev(ev.Frame, out)
			w.withExhaustedFallback(out)
			return
		}
	}
	sev := &sse.Event{Name: typ, Data: body}
	if !w.sent {
		w.prewarm(sev, n, out)
		return
	}
	re := convert.RawEvent{Value: sev}
	if w.raw {
		re.Frame = sse.EncodeEvent(nil, sev)
	}
	w.main.Feed(re, out)
	w.flushed = w.flushed || out.Flush
	out.Done = w.main.done()
	w.lostPrev(ev.Frame, out)
	w.record(typ, n, out)
	if out.Failure != nil {
		w.withExhaustedFallback(out)
	}
}

// observeTurn 接受本轮首次 token（OnceLock）；接受后被忽略的新值不改本地 turnState。
func (w *wsReader) observeTurn(tok string) {
	if tok == "" {
		return
	}
	if w.tracker != nil {
		if w.tracker.observe(tok) {
			w.turnState = w.tracker.token
			w.syncInnerTurnState()
		}
		return
	}
	if w.turnState == "" {
		w.turnState = tok
		w.syncInnerTurnState()
	}
}

func (w *wsReader) syncInnerTurnState() {
	if w.main != nil {
		w.main.setTurnState(w.turnState)
	}
	if w.warm != nil {
		w.warm.setTurnState(w.turnState)
	}
}

// turnStateFromJSONHeaders 从 JSON 对象的 headers 里取 x-codex-turn-state（名字大小写不敏感，值兼容字符串/字符串数组首项）。
func turnStateFromJSONHeaders(n *jsonv.Node) string {
	hs := responses.ObjField(n, "headers")
	if hs == nil || hs.Kind() != jsonv.KindObject {
		return ""
	}
	for i := range hs.Len() {
		if !strings.EqualFold(hs.Key(i), "x-codex-turn-state") {
			continue
		}
		v := hs.Index(i)
		if v.Kind() == jsonv.KindString {
			return v.Str()
		}
		if v.Kind() == jsonv.KindArray && v.Len() > 0 && v.Index(0).Kind() == jsonv.KindString {
			return v.Index(0).Str()
		}
		return ""
	}
	return ""
}

// setTurnStateFrom 从 response.metadata / codex.response.metadata 的 headers 里取 x-codex-turn-state（官方
// responses_websocket.rs 的 turn_state()：两种事件都可能带）。
func (w *wsReader) setTurnStateFrom(n *jsonv.Node) {
	if s := turnStateFromJSONHeaders(n); s != "" {
		w.observeTurn(s)
	}
}

// record 读交互式主请求的回答（输出项、回复编号），读完时把会话状态交给核心（tui.go）。
func (w *wsReader) record(typ string, n *jsonv.Node, out *convert.Step[ir.Event]) {
	if w.track == nil {
		if typ == "response.completed" && out.Failure == nil {
			if id := responses.StrField(responses.ObjField(n, "response"), "id"); id != "" {
				w.resp = id
			}
		}
		return
	}
	switch typ {
	case "response.output_item.done":
		w.track.item(responses.ObjField(n, "item"))
	case "response.completed":
		if id := responses.StrField(responses.ObjField(n, "response"), "id"); id != "" && out.Failure == nil {
			if w.tracker != nil {
				out.Session = w.tracker.setTUI(w.plan, id, w.track.sum())
			} else {
				out.Session = stateOf(w.plan, id, w.track.sum())
			}
			w.recorded = true
		}
	}
}

// lostPrev：只发了增量、上游说找不到上一个回复（previous_response_not_found）时，同节点再试一次（见 wsReader.cont）。
func (w *wsReader) lostPrev(frame []byte, out *convert.Step[ir.Event]) {
	if w.cont && out.Failure != nil && !isContextFailure(out.Failure) && bytes.Contains(frame, []byte(prevNotFound)) {
		sig := convert.Signal{Then: convert.RetrySame, Times: 1, Marks: append([]string(nil), out.Signal.Marks...), Reason: prevNotFound}
		out.Signal = withTurnState(carryRetryMarks(sig, w.marks), w.turnState)
	}
}

// isContextFailure 报告失败是不是规范化的上下文超限错误；这类错误不能改回重试。
func isContextFailure(f *convert.Failure) bool {
	if f == nil {
		return false
	}
	info, ok := f.Detail.(ir.ErrorInfo)
	return ok && info.Code == "context_length_exceeded"
}

// prevNotFound 是上游找不到 previous_response_id 时的错误码（codex-rs responses_websocket.rs PREVIOUS_RESPONSE_NOT_FOUND_CODE）。
const prevNotFound = "previous_response_not_found"

// prewarm 读预热的回复：事件不要，只要失败和用量窗口；结束时发正式请求帧。
func (w *wsReader) prewarm(sev *sse.Event, n *jsonv.Node, out *convert.Step[ir.Event]) {
	s := &w.scratch
	clear(s.Events)
	s.Events, s.Raw, s.Meter, s.Failure, s.Signal = s.Events[:0], s.Raw[:0], s.Meter[:0], nil, convert.Signal{}
	w.warm.Feed(convert.RawEvent{Value: sev}, s)
	for _, m := range s.Meter {
		if m.Scope == convert.PerAttempt { // 用量窗口要；预热回复的 token 用量不算这个请求的（正式请求的回复另有）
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
		out.Failure = &convert.Failure{Status: 502, Code: convert.CodeAPI, Message: "预热的回复没有编号"}
		return
	}
	w.sent = true
	out.Send = append(out.Send, w.body.frameToken(id, w.turnState))
}

// wrappedError 把包着状态码的错误换成 HTTP 的错误回复：状态码、回复头（frame 里的 headers，和 error.headers）、
// 错误体 {"error":{…}}。状态码是 2xx 时不算错误（照官方）。
func wrappedError(n *jsonv.Node) (*convert.ErrReply, bool) {
	st, err := strconv.Atoi(n.Get("status").Num())
	if err != nil || st >= 200 && st < 300 {
		return nil, false
	}
	e := &convert.ErrReply{Status: st}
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
			e.Header = append(e.Header, convert.Field{Name: hs.Key(i), Value: val})
		}
	}
	// 选内层错误：error 有内容时优先，否则 body.error；空对象也当作没有字段。
	errNode := n.Get("error")
	if !wrappedErrHasFields(errNode) {
		if bo := responses.ObjField(n, "body"); bo != nil {
			if be := bo.Get("error"); wrappedErrHasFields(be) {
				errNode = be
			}
		}
	}
	b := []byte{'{'}
	first := true
	if errNode != nil && errNode.Kind() != jsonv.KindNull && errNode.Kind() != jsonv.KindString {
		b = responses.AppendCompact(jsonw.AppendKey(b, first, "error"), responses.RawOf(errNode))
		first = false
	} else if errNode != nil && errNode.Kind() == jsonv.KindString {
		b = jsonw.AppendQuoted(jsonw.AppendKey(b, first, "error"), errNode.Str())
		first = false
	} else {
		inner := []byte{'{'}
		inf := true
		for _, k := range []string{"code", "message"} {
			if v := responses.StrField(n, k); v != "" {
				inner = jsonw.AppendQuoted(jsonw.AppendKey(inner, inf, k), v)
				inf = false
			}
		}
		inner = append(inner, '}')
		b = jsonw.AppendKey(b, first, "error")
		b = append(b, inner...)
		first = false
	}
	// 外层 code/message/type 一律保留在错误体顶层，统一提取会用它们补内层缺的字段。
	b = appendOuterErrorFields(b, n, &first)
	if d := responses.ObjField(n, "detail"); d != nil {
		if code := responses.StrField(d, "code"); code != "" {
			b = jsonw.AppendKey(b, first, "detail")
			d := []byte{'{'}
			d = jsonw.AppendQuoted(jsonw.AppendKey(d, true, "code"), code)
			b = append(b, append(d, '}')...)
			first = false
		}
	}
	b = append(b, '}')
	e.Body = b
	return e, true
}

// wrappedErrHasFields 报告错误对象/字符串有没有可用的 code/message/type 字段。
func wrappedErrHasFields(v *jsonv.Node) bool {
	if v == nil || v.Kind() == jsonv.KindNull {
		return false
	}
	if v.Kind() == jsonv.KindString {
		return v.Str() != ""
	}
	if v.Kind() != jsonv.KindObject {
		return false
	}
	return responses.StrField(v, "code") != "" || responses.StrField(v, "message") != "" || responses.StrField(v, "type") != ""
}

// appendOuterErrorFields 把包装帧顶层的 code/message 加到错误体顶层（事件 type:error 不算错误类型）。
func appendOuterErrorFields(b []byte, n *jsonv.Node, first *bool) []byte {
	for _, k := range []string{"code", "message", "type"} {
		v := responses.StrField(n, k)
		if v == "" || k == "type" && v == "error" {
			continue
		}
		b = jsonw.AppendQuoted(jsonw.AppendKey(b, *first, k), v)
		*first = false
	}
	return b
}

// rateLimitHeader 把 codex.rate_limits 换成 HTTP 时同样意思的回复头（名字照真上游 HTTP 回复，exec-custom 的样本）：
// {"plan_type","rate_limits":{"primary":{"used_percent","window_minutes","reset_after_seconds","reset_at"},"secondary":…}} →
// X-Codex-Plan-Type、X-Codex-Primary-Used-Percent、-Window-Minutes、-Reset-After-Seconds、-Reset-At（secondary 同样）。
// 计量（usageMeters）和回复直通时给客户端的头都用它。credits、promo 等别的字段不换（推断客户端用不上）。
func rateLimitHeader(n *jsonv.Node) convert.Header {
	var h convert.Header
	if p := responses.StrField(n, "plan_type"); p != "" {
		h = append(h, convert.Field{Name: "X-Codex-Plan-Type", Value: p})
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
				h = append(h, convert.Field{Name: "X-Codex-" + k + "-" + f[1], Value: v.Num()})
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

// withTurnState：同节点再试的信号带上这次回复的 x-codex-turn-state（盖掉旧尝试带来的）。
func withTurnState(sig convert.Signal, state string) convert.Signal {
	if state == "" || sig.Then != convert.RetrySame {
		return sig
	}
	marks := make([]string, 0, len(sig.Marks)+1)
	for _, m := range sig.Marks {
		if !strings.HasPrefix(m, markTurnState) {
			marks = append(marks, m)
		}
	}
	sig.Marks = append(marks, markTurnState+state)
	return sig
}
