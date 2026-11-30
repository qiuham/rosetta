package codex_test

import (
	"strings"
	"testing"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// 交互式形状的规则（tui.go）：接得上只发增量、对不上发完整历史、连接没了新开不预热、会话不记得新开并预热、
// 附带请求不接着发、找不到上一个回复时同节点再试。用合成的请求直接调 Build 和读者。

// tuiReq 是交互式 Claude Code 的请求：billing 块（cc_entrypoint=cli）+ 系统提示 + 消息（user、assistant 交替，从 user 起）。
func tuiReq(texts ...string) *ir.Request {
	r := &ir.Request{Model: "gpt-6.2-sol"}
	r.System = []ir.Block{{Kind: ir.KindText, Text: ir.S("x-anthropic-billing-header: cc_version=2.1.331.e3f; cc_entrypoint=cli;")},
		{Kind: ir.KindText, Text: ir.S("你是助手。")}}
	for i, t := range texts {
		role := ir.RoleUser
		if i%2 == 1 {
			role = ir.RoleAssistant
		}
		r.Messages = append(r.Messages, ir.Message{Role: role, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S(t)}}})
	}
	return r
}

// feed 把服务端的消息一条条交给读者，返回最后给的会话状态、要再发的消息、失败和信号。
func feed(rd core.UpstreamReader[ir.Event], msgs ...string) (session []byte, sends [][]byte, f *core.Failure, sig core.Signal) {
	rd.ReadHead(101, nil)
	for _, m := range msgs {
		var st core.Step[ir.Event]
		rd.Feed(core.RawEvent{Frame: []byte(m), Value: core.WSText}, &st)
		if st.Session != nil {
			session = st.Session
		}
		sends = append(sends, st.Send...)
		if st.Failure != nil {
			f, sig = st.Failure, st.Signal
		}
	}
	return
}

const (
	warmDone = `{"type":"response.completed","response":{"id":"resp_warm","status":"completed","output":[]}}`
)

// answer 是服务端的一次回答：一条助手消息，回复编号 id。
func answer(id, text string) []string {
	item := `{"type":"message","id":"msg_x","role":"assistant","status":"completed","content":[{"type":"output_text","text":"` + text + `","annotations":[]}]}`
	return []string{`{"type":"response.created","response":{"id":"` + id + `"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":` + item + `}`,
		`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
		`{"type":"response.completed","response":{"id":"` + id + `","status":"completed","output":[` + item + `]}}`}
}

func build(t *testing.T, r *ir.Request, a *core.Attempt) (*core.OutRequest, core.UpstreamReader[ir.Event]) {
	t.Helper()
	out, rd, err := codex.Converter{}.Build(core.Input[ir.Request]{Mid: r}, a)
	if err != nil {
		t.Fatal(err)
	}
	return out, rd
}

func frameOf(t *testing.T, b []byte) *jsonv.Node {
	t.Helper()
	n, err := jsonv.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func turnMeta(t *testing.T, h core.Header) string {
	t.Helper()
	n := frameOf(t, []byte(h.Get("x-codex-turn-metadata")))
	return str(n.Get("request_kind")) + "/" + str(n.Get("turn_trigger"))
}

// firstTurn 跑第一轮（会话启动：新连接、预热、完整历史），返回记下的会话状态。
func firstTurn(t *testing.T) []byte {
	t.Helper()
	out, rd := build(t, tuiReq("记住 391"), unitAttempt(official))
	if out.Reuse || !out.Keep || out.Header == nil || !strings.Contains(string(out.Body), `"generate":false`) {
		t.Fatalf("第一轮要新连接、预热、留着：reuse %v keep %v", out.Reuse, out.Keep)
	}
	if out.Header.Get("originator") != "codex-tui" || !strings.HasPrefix(out.Header.Get("user-agent"), "codex-tui/") ||
		turnMeta(t, out.Header) != "prewarm/" {
		t.Fatalf("交互式的头：%s %s %s", out.Header.Get("originator"), out.Header.Get("user-agent"), turnMeta(t, out.Header))
	}
	st, sends, f, _ := feed(rd, append([]string{warmDone}, answer("resp_1", "好")...)...)
	if f != nil || len(sends) != 1 || st == nil {
		t.Fatalf("第一轮：失败 %v，发了 %d 条，状态 %q", f, len(sends), st)
	}
	full := frameOf(t, sends[0])
	if str(full.Get("previous_response_id")) != "resp_warm" || full.Get("input").Len() != 2 {
		t.Fatalf("第一轮完整历史：%s", sends[0])
	}
	cm := frameOf(t, []byte(str(full.Get("client_metadata").Get("x-codex-turn-metadata"))))
	if str(cm.Get("turn_trigger")) != "user" {
		t.Fatalf("turn_trigger %q", str(cm.Get("turn_trigger")))
	}
	return st
}

// TestTUIContinue：第二轮接得上（同一条连接）：只发新的用户消息，带上一轮回复的编号；回复读完记新状态。
func TestTUIContinue(t *testing.T) {
	st := firstTurn(t)
	a := unitAttempt(official)
	a.Session = &core.Session{Data: st, Held: true}
	out, rd := build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	if !out.Reuse || !out.Keep {
		t.Fatalf("要复用连接：reuse %v keep %v", out.Reuse, out.Keep)
	}
	f := frameOf(t, out.Body)
	in := f.Get("input")
	if str(f.Get("previous_response_id")) != "resp_1" || in.Len() != 1 || str(in.Index(0).Get("role")) != "user" {
		t.Fatalf("增量帧：%s", out.Body)
	}
	if f.Get("generate") != nil || str(f.Get("type")) != "response.create" || f.Get("access_programs") == nil {
		t.Fatalf("增量帧的键：%s", out.Body)
	}
	st2, sends, fl, _ := feed(rd, answer("resp_2", "391")...)
	if fl != nil || len(sends) != 0 || st2 == nil {
		t.Fatalf("第二轮：失败 %v，发了 %d 条，状态 %q", fl, len(sends), st2)
	}
	// 第三轮接着第二轮。
	a.Session = &core.Session{Data: st2, Held: true}
	out, _ = build(t, tuiReq("记住 391", "好", "数字是几？", "391", "再说一遍"), a)
	if f := frameOf(t, out.Body); str(f.Get("previous_response_id")) != "resp_2" || f.Get("input").Len() != 1 {
		t.Fatalf("第三轮：%s", out.Body)
	}
	// 客户端带回的回答多了空白（例：去掉了换行）也算接得上。
	a.Session = &core.Session{Data: st, Held: true}
	out, _ = build(t, tuiReq("记住 391", " 好\n", "数字是几？"), a)
	if str(frameOf(t, out.Body).Get("previous_response_id")) != "resp_1" {
		t.Fatal("回答的空白不同就接不上了")
	}
}

// TestTUIMismatch：连接还在、但对不上（改了历史、回答不一样、换了参数）：同一条连接上发完整历史，不带 previous_response_id。
func TestTUIMismatch(t *testing.T) {
	st := firstTurn(t)
	for name, r := range map[string]*ir.Request{
		"改了第一条": tuiReq("记住 392", "好", "数字是几？"),
		"回答不一样": tuiReq("记住 391", "不好", "数字是几？"),
		"压缩了历史": tuiReq("（前情摘要）", "好", "数字是几？"),
	} {
		a := unitAttempt(official)
		a.Session = &core.Session{Data: st, Held: true}
		out, _ := build(t, r, a)
		f := frameOf(t, out.Body)
		if !out.Reuse || f.Get("previous_response_id") != nil || f.Get("input").Len() != 4 || f.Get("generate") != nil {
			t.Errorf("%s：要在同一条连接上发完整历史、不带 previous_response_id：%.300s", name, out.Body)
		}
	}
	// 换了思考档位（参数变了）。
	r := tuiReq("记住 391", "好", "数字是几？")
	r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "high"}
	a := unitAttempt(official)
	a.Session = &core.Session{Data: st, Held: true}
	out, _ := build(t, r, a)
	if frameOf(t, out.Body).Get("previous_response_id") != nil {
		t.Error("参数变了还接着发")
	}
}

// TestTUINoConn：会话记得但连接没了（空闲到点、上游关了、另一个请求正借着）：新连接、不预热、发完整历史、
// 不带 previous_response_id，握手的轮次元数据是这一轮的；会话什么都不记得：新连接、预热。
func TestTUINoConn(t *testing.T) {
	st := firstTurn(t)
	a := unitAttempt(official)
	a.Session = &core.Session{Data: st}
	out, rd := build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	f := frameOf(t, out.Body)
	if out.Reuse || !out.Keep || out.Header == nil || f.Get("generate") != nil || f.Get("previous_response_id") != nil ||
		f.Get("input").Len() != 4 || turnMeta(t, out.Header) != "turn/user" {
		t.Fatalf("连接没了：reuse %v，%s，%.200s", out.Reuse, turnMeta(t, out.Header), out.Body)
	}
	if st2, sends, fl, _ := feed(rd, answer("resp_2", "391")...); fl != nil || len(sends) != 0 || st2 == nil {
		t.Fatalf("读回复：%v %d %q", fl, len(sends), st2)
	}
	// 坏的状态（例：换了程序版本）当作不记得。
	a.Session = &core.Session{Data: []byte("{")}
	out, _ = build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	if !strings.Contains(string(out.Body), `"generate":false`) {
		t.Fatal("状态读不出来时要预热")
	}
	// 只留着连接、没有状态：同一条连接上发完整历史。
	a.Session = &core.Session{Held: true}
	out, _ = build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	if !out.Reuse || frameOf(t, out.Body).Get("previous_response_id") != nil {
		t.Fatal("只留着连接时要在这条连接上发完整历史")
	}
}

// TestTUISide：Claude Code 自己的附带请求（起标题等，请求类别不是 main）和一次性客户端：每次新连接、预热、不留着。
// 附带请求用交互式的头。
func TestTUISide(t *testing.T) {
	st := firstTurn(t)
	for _, class := range []string{llm.ClassTitle, llm.ClassQuotaProbe, llm.ClassFollowup, llm.ClassSubagent} {
		a := unitAttempt(official)
		a.Class = class
		a.Session = &core.Session{Data: st, Held: true}
		out, rd := build(t, tuiReq("记住 391", "好", "起个标题"), a)
		if out.Reuse || out.Keep || !strings.Contains(string(out.Body), `"generate":false`) || out.Header.Get("originator") != "codex-tui" {
			t.Errorf("%s：reuse %v keep %v originator %s", class, out.Reuse, out.Keep, out.Header.Get("originator"))
		}
		if s, _, _, _ := feed(rd, append([]string{warmDone}, answer("resp_t", "标题")...)...); s != nil {
			t.Errorf("%s 记了会话状态", class)
		}
	}
	// 一次性客户端（claude -p：sdk-cli）：codex exec 的形状。
	r := tuiReq("hi")
	r.System[0].Text = ir.S("x-anthropic-billing-header: cc_version=2.1.331.e3f; cc_entrypoint=sdk-cli;")
	out, _ := build(t, r, unitAttempt(official))
	if out.Keep || out.Header.Get("originator") != "codex_exec" || turnMeta(t, out.Header) != "prewarm/" {
		t.Errorf("claude -p：keep %v originator %s", out.Keep, out.Header.Get("originator"))
	}
	if !strings.Contains(string(out.Body), `"generate":false`) {
		t.Error("claude -p 要预热")
	}
}

// TestTUIResponsesEntry：Responses 入口：originator 头是 codex-tui 的客户端是交互式，别的照 exec。
func TestTUIResponsesEntry(t *testing.T) {
	for orig, want := range map[string]string{"codex-tui": "codex-tui", "codex_exec": "codex_exec", "": "codex_exec", "my-app": "codex_exec"} {
		a := unitAttempt(official)
		a.ClientFormat = string(llm.FormatResponses)
		raw := &core.Req{}
		if orig != "" {
			raw.Header = core.Header{{Name: "originator", Value: orig}}
		}
		out, _, err := codex.Converter{}.Build(core.Input[ir.Request]{Mid: unitReq(), Raw: raw}, a)
		if err != nil {
			t.Fatal(err)
		}
		if out.Header.Get("originator") != want || out.Keep != (want == "codex-tui") {
			t.Errorf("originator %q：发 %q keep %v", orig, out.Header.Get("originator"), out.Keep)
		}
	}
}

// TestTUIPrevNotFound：只发了增量、上游说找不到上一个回复：同节点再试一次（核心忘掉状态、关掉连接，再试时新开）。
// 发完整历史时同样的错误照错误表（不改）。
func TestTUIPrevNotFound(t *testing.T) {
	st := firstTurn(t)
	errFrame := `{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"Previous response with id 'resp_1' not found."}}`
	a := unitAttempt(official)
	a.Session = &core.Session{Data: st, Held: true}
	_, rd := build(t, tuiReq("记住 391", "好", "数字是几？"), a)
	if _, _, f, sig := feed(rd, errFrame); f == nil || sig.Then != core.RetrySame || sig.Times != 1 {
		t.Fatalf("增量时找不到上一个回复：%v %+v", f, sig)
	}
	a.Session = &core.Session{Data: st, Held: true}
	_, rd = build(t, tuiReq("记住 392", "好", "数字是几？"), a) // 对不上：完整历史
	if _, _, f, sig := feed(rd, errFrame); f == nil || sig.Then == core.RetrySame {
		t.Fatalf("完整历史时不该改信号：%+v", sig)
	}
}

// TestTUIHTTP：自定义上游（HTTP）时交互式客户端也用交互式的头（originator、User-Agent、turn_trigger；推断：没有交互式
// 对自定义上游的样本），每个请求照旧发完整历史。
func TestTUIHTTP(t *testing.T) {
	out, _ := build(t, tuiReq("hi"), unitAttempt("https://relay.example.com/codex"))
	if out.Transport != core.TransportHTTP || out.Keep || out.Header.Get("originator") != "codex-tui" || turnMeta(t, out.Header) != "turn/user" {
		t.Fatalf("HTTP：%v keep %v originator %s %s", out.Transport, out.Keep, out.Header.Get("originator"), turnMeta(t, out.Header))
	}
}
