package codex

import (
	"strings"
	"testing"
	"time"

	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

func TestClassifyContextLengthPriority(t *testing.T) {
	now := time.Unix(1763600000, 0)
	c := &defaultOptions.Common
	ctxBody := `{"error":{"message":"Your input exceeds the context window of this model.","type":"upstream_error","code":null}}`
	for _, cse := range []struct {
		name   string
		status int
		hdr    plugin.Header
		body   string
	}{
		{"502包裹", 502, nil, ctxBody},
		{"429不摘除", 429, plugin.Header{{Name: "X-Codex-Primary-Used-Percent", Value: "100"}, {Name: "X-Codex-Primary-Reset-After-Seconds", Value: "600"}}, ctxBody},
		{"401不刷新", 401, nil, `{"error":{"code":"context_length_exceeded","message":"too long"}}`},
		{"413", 413, nil, `{"error":{"message":"maximum context length exceeded"}}`},
		{"字符串error", 502, nil, `{"code":"invalid-argument","error":"Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window"}`},
		{"顶层code", 502, nil, `{"code":"context_length_exceeded","message":"too long"}`},
		{"body.error", 502, nil, `{"type":"error","status":502,"body":{"error":{"code":"context_length_exceeded","message":"too long"}}}`},
	} {
		s := classify(c, cse.status, cse.hdr, []byte(cse.body), now, nil)
		if s.Then != plugin.Return || s.Reason != "codex.context-too-large" || !s.EjectUntil.IsZero() || s.CredentialInvalid {
			t.Errorf("%s：%+v", cse.name, s)
		}
	}
	// 封号优先于上下文超限（Signal 和 Failure 都按封号）。
	s := classify(c, 502, nil, []byte(`{"error":{"code":"account_deactivated","message":"Your OpenAI account has been deactivated; also the context window exceeded"}}`), now, nil)
	if s.Then == plugin.Return || !strings.Contains(s.Reason, "account_deactivated") {
		t.Errorf("封号仍要优先：%+v", s)
	}
	deact := []byte(`{"error":{"code":"account_deactivated","message":"Your OpenAI account has been deactivated; also the context window exceeded"}}`)
	v := newCtxRawReader().Classify(&plugin.ErrReply{Status: 502, Body: deact})
	if v.Failure.Status != 502 || string(v.Failure.Body) != string(deact) || v.Signal.Then == plugin.Return {
		t.Errorf("rawReader 封号冲突：%+v", v)
	}
	rd := &reader{dec: (responses.Codec{}).DecodeStream(&ir.Request{Model: "m"}), now: now, errs: &defaultOptions.Common}
	cv := rd.Classify(&plugin.ErrReply{Status: 502, Body: deact})
	if cv.Failure.Status != 502 || cv.Signal.Then == plugin.Return {
		t.Errorf("conversion reader 封号冲突：%+v", cv)
	}
	// billing_config_error 的 too many tokens 不误判，普通 502 仍换号。
	s = classify(c, 502, nil, []byte(`{"error":{"message":"documentation mentions too many tokens, but this is a billing configuration failure","type":"server_error","code":"billing_config_error"}}`), now, nil)
	if s.Then != plugin.RetryOther {
		t.Errorf("billing 不该算上下文超限：%+v", s)
	}
	s = classify(c, 502, nil, []byte(`<html>502 Bad Gateway</html>`), now, nil)
	if s.Then != plugin.RetryOther {
		t.Errorf("普通 502 仍换号：%+v", s)
	}
}

func newCtxRawReader() *rawReader {
	return &rawReader{watch: responses.Watcher{Decoder: (responses.Codec{}).DecodeStream(&ir.Request{})}, now: time.Unix(1763600000, 0), errs: &defaultOptions.Common}
}

func ctxRawEvent(name, data string) plugin.RawEvent {
	return plugin.RawEvent{Value: &sse.Event{Name: name, Data: jsonv.ParseBody([]byte(data))}}
}

func TestRawReaderContextHTTPAndStream(t *testing.T) {
	r := newCtxRawReader()
	ctxBody := []byte(`{"error":{"message":"Your input exceeds the context window of this model.","type":"upstream_error","code":null}}`)
	v := r.Classify(&plugin.ErrReply{Status: 502, Body: ctxBody, Header: plugin.Header{{Name: "Content-Type", Value: "text/plain"}}})
	if v.Failure.Status != 400 || v.Failure.Body != nil || v.Signal.Then != plugin.Return || v.Signal.Reason != "codex.context-too-large" {
		t.Fatalf("HTTP Classify：%+v", v)
	}
	info, _ := v.Failure.Detail.(ir.ErrorInfo)
	if info.Code != "context_length_exceeded" {
		t.Fatalf("Detail：%#v", v.Failure.Detail)
	}
	// 普通 502 原样。
	v = r.Classify(&plugin.ErrReply{Status: 502, Body: []byte(`<html>502 Bad Gateway</html>`)})
	if v.Failure.Status != 502 || string(v.Failure.Body) != `<html>502 Bad Gateway</html>` || v.Signal.Then != plugin.RetryOther {
		t.Fatalf("普通 502：%+v", v)
	}

	// SSE error 输出前。
	r = newCtxRawReader()
	var step plugin.Step[ir.Event]
	r.Feed(ctxRawEvent("error", `{"type":"error","code":"context_length_exceeded","message":"Your input exceeds the context window."}`), &step)
	if len(step.Raw) != 0 || step.Failure == nil || step.Failure.Status != 400 || step.Failure.Body != nil || step.Signal.Then != plugin.Return {
		t.Fatalf("SSE error：%+v", step)
	}

	// 输出内容后 response.failed：不写原失败帧，规范化失败。
	r = newCtxRawReader()
	r.Feed(ctxRawEvent("response.created", `{"type":"response.created","response":{"id":"resp_1","model":"m"}}`), &step)
	r.Feed(ctxRawEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`), &step)
	r.Feed(ctxRawEvent("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hi"}`), &step)
	if !step.Flush {
		t.Fatalf("应先有内容")
	}
	var after plugin.Step[ir.Event]
	r.Feed(ctxRawEvent("response.failed", `{"type":"response.failed","response":{"error":{"code":"context_length_exceeded","message":"too long"},"instructions":"secret","usage":{"input_tokens":1}}}`), &after)
	if len(after.Raw) != 0 || after.Flush || after.Failure == nil || after.Failure.Status != 400 || after.Failure.Body != nil || after.Signal.Then != plugin.Return {
		t.Fatalf("已输出后失败：%+v", after)
	}
}

func TestWSWrappedContextErrorAndPrewarm(t *testing.T) {
	// 顶层 code/message 包装保留，不丢字段。
	n := jsonv.ParseBody([]byte(`{"type":"error","status":502,"code":"context_length_exceeded","message":"Your input exceeds the context window."}`)).JSON
	if n == nil {
		t.Fatal("坏 JSON")
	}
	e, ok := wrappedError(n)
	if !ok || !strings.Contains(string(e.Body), `"code":"context_length_exceeded"`) {
		t.Fatalf("wrappedError：%v %s", ok, e.Body)
	}
	main := newCtxRawReader()
	w := &wsReader{warm: newCtxRawReader(), main: main, raw: true, body: &officialBody{body: []byte(`{}`)}}
	var out plugin.Step[ir.Event]
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"error","status":502,"code":"context_length_exceeded","message":"Your input exceeds the context window."}`)}, &out)
	if out.Failure == nil || out.Failure.Status != 400 || out.Failure.Body != nil || out.Signal.Then != plugin.Return {
		t.Fatalf("WS 顶层包装：%+v", out)
	}
	// 字符串 error + 外层 code 保留。
	out = plugin.Step[ir.Event]{}
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"error","status":502,"code":"context_length_exceeded","error":"request rejected"}`)}, &out)
	if out.Failure == nil || out.Failure.Status != 400 || out.Failure.Body != nil || out.Signal.Then != plugin.Return {
		t.Fatalf("WS 字符串 error + 外层 code：%+v", out)
	}
	// 内层只有 message，外层 context code。
	out = plugin.Step[ir.Event]{}
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"error","status":502,"code":"context_length_exceeded","error":{"message":"request rejected"}}`)}, &out)
	if out.Failure == nil || out.Failure.Status != 400 || out.Failure.Body != nil || out.Signal.Then != plugin.Return {
		t.Fatalf("WS 内层 message+外层 code：%+v", out)
	}
	// 内层普通 code，外层 context message。
	out = plugin.Step[ir.Event]{}
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"error","status":502,"message":"Your input exceeds the context window.","error":{"code":"upstream_error"}}`)}, &out)
	if out.Failure == nil || out.Failure.Status != 400 || out.Failure.Body != nil || out.Signal.Then != plugin.Return {
		t.Fatalf("WS 内层 code+外层 message：%+v", out)
	}
	// 内层空对象，body.error 有 context code。
	out = plugin.Step[ir.Event]{}
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"error","status":502,"error":{},"body":{"error":{"code":"context_length_exceeded"}}}`)}, &out)
	if out.Failure == nil || out.Failure.Status != 400 || out.Failure.Body != nil || out.Signal.Then != plugin.Return {
		t.Fatalf("WS 空 error+body.error：%+v", out)
	}
	// 只有 detail.code 是 context code。
	out = plugin.Step[ir.Event]{}
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"error","status":502,"detail":{"code":"context_length_exceeded"}}`)}, &out)
	if out.Failure == nil || out.Failure.Status != 400 || out.Failure.Body != nil || out.Signal.Then != plugin.Return {
		t.Fatalf("WS detail.code context：%+v", out)
	}
	// detail.code 的停用工作区，保留停用判断依据。
	out = plugin.Step[ir.Event]{}
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"error","status":402,"detail":{"code":"deactivated_workspace"}}`)}, &out)
	if out.Signal.Then == plugin.Return || !strings.Contains(out.Signal.Reason, "deactivated_workspace") {
		t.Fatalf("WS detail.code deactivated_workspace：%+v", out)
	}
	// body.error 包装。
	out = plugin.Step[ir.Event]{}
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"error","status":502,"body":{"error":{"code":"context_length_exceeded","message":"too long"}}}`)}, &out)
	if out.Failure == nil || out.Failure.Status != 400 || out.Failure.Body != nil || out.Signal.Then != plugin.Return {
		t.Fatalf("WS body.error：%+v", out)
	}
	// 预热阶段上下文超限：不触发 WS→HTTP fallback。
	w2 := &wsReader{warm: newCtxRawReader(), main: newCtxRawReader(), raw: true, body: &officialBody{body: []byte(`{}`)}}
	var pre plugin.Step[ir.Event]
	w2.Feed(plugin.RawEvent{Frame: []byte(`{"type":"response.failed","response":{"error":{"code":"context_length_exceeded","message":"too long"}}}`)}, &pre)
	if pre.Failure == nil || pre.Failure.Status != 400 || pre.Failure.Body != nil || pre.Signal.Then != plugin.Return {
		t.Fatalf("预热失败：%+v", pre)
	}
	if w2.sent {
		t.Fatal("预热失败后不应发正式请求")
	}
	// lostPrev 不能把上下文超限改成 RetrySame。
	var lp plugin.Step[ir.Event]
	info := ir.ErrorInfo{Status: 400, Type: ir.ErrInvalidRequest, Code: "context_length_exceeded", Message: "too long"}
	f := info.Failure()
	lp.Failure, lp.Signal = &f, plugin.Signal{Then: plugin.Return, Reason: "codex.context-too-large"}
	(&wsReader{cont: true}).lostPrev([]byte("previous_response_not_found"), &lp)
	if lp.Signal.Then != plugin.Return {
		t.Fatalf("lostPrev 覆盖了上下文 Return：%+v", lp.Signal)
	}
}

func TestWSContextFormalAfterOutputAndHandshake(t *testing.T) {
	// 握手非 101：委托 main.Classify，上下文超限归一化 400。
	w := &wsReader{warm: newCtxRawReader(), main: newCtxRawReader(), raw: true, body: &officialBody{body: []byte(`{}`)}}
	v := w.Classify(&plugin.ErrReply{Status: 502, Body: []byte(`{"error":{"message":"Your input exceeds the context window.","type":"upstream_error","code":null}}`)})
	if v.Failure.Status != 400 || v.Failure.Body != nil || v.Signal.Then != plugin.Return {
		t.Fatalf("握手 Classify：%+v", v)
	}
	// 正式响应已输出后失败：保留前面内容，失败帧不写原始 JSON。
	w = &wsReader{warm: newCtxRawReader(), main: newCtxRawReader(), raw: true, body: &officialBody{body: []byte(`{}`)}}
	w.sent = true
	var out plugin.Step[ir.Event]
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"response.created","response":{"id":"resp_1","model":"m"}}`)}, &out)
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`)}, &out)
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hi"}`)}, &out)
	if !out.Flush {
		t.Fatalf("正式内容没写出：%+v", out)
	}
	var after plugin.Step[ir.Event]
	w.Feed(plugin.RawEvent{Frame: []byte(`{"type":"response.failed","response":{"error":{"code":"context_length_exceeded","message":"too long"},"instructions":"secret"}}`)}, &after)
	if len(after.Raw) != 0 || after.Flush || after.Failure == nil || after.Failure.Status != 400 || after.Failure.Body != nil || after.Signal.Then != plugin.Return {
		t.Fatalf("正式已输出后失败：%+v", after)
	}
}

func TestDisableMessagesBeatsContext(t *testing.T) {
	c := defaultOptions.Common
	c.DisableMessages = []string{"account disabled"}
	body := []byte(`{"error":{"message":"account disabled; context window exceeded"}}`)
	now := time.Unix(1763600000, 0)
	newRaw := func() *rawReader {
		return &rawReader{watch: responses.Watcher{Decoder: (responses.Codec{}).DecodeStream(&ir.Request{})}, now: now, errs: &c}
	}
	// Raw HTTP。
	v := newRaw().Classify(&plugin.ErrReply{Status: 502, Body: body})
	if v.Signal.Then == plugin.Return || !strings.Contains(v.Signal.Reason, "account disabled") || v.Failure.Body != nil {
		t.Errorf("Raw HTTP 封号冲突：%+v", v)
	}
	if _, disable := llm.DisableReason(v.Signal.Reason); !disable {
		t.Errorf("Raw HTTP 应是 disable：%q", v.Signal.Reason)
	}
	info, _ := v.Failure.Detail.(ir.ErrorInfo)
	if info.Code == "context_length_exceeded" {
		t.Errorf("封号时不该归一成 context：%+v", info)
	}
	// 转换 HTTP。
	rd := &reader{dec: (responses.Codec{}).DecodeStream(&ir.Request{Model: "m"}), now: now, errs: &c}
	cv := rd.Classify(&plugin.ErrReply{Status: 502, Body: body})
	if _, disable := llm.DisableReason(cv.Signal.Reason); !disable || cv.Failure.Status != 502 {
		t.Errorf("转换 HTTP 封号冲突：%+v", cv)
	}
	if ci, _ := cv.Failure.Detail.(ir.ErrorInfo); ci.Code == "context_length_exceeded" {
		t.Errorf("转换 HTTP 不该归一成 context：%+v", ci)
	}
	// Raw SSE 已输出后失败：不写原失败帧，给标准错误，不泄漏附带字段。
	r := newRaw()
	var step plugin.Step[ir.Event]
	r.Feed(ctxRawEvent("response.created", `{"type":"response.created","response":{"id":"resp_1","model":"m"}}`), &step)
	r.Feed(ctxRawEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`), &step)
	r.Feed(ctxRawEvent("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hi"}`), &step)
	var after plugin.Step[ir.Event]
	r.Feed(ctxRawEvent("response.failed", `{"type":"response.failed","response":{"error":{"message":"account disabled; context window exceeded"},"instructions":"secret","usage":{"input_tokens":1}}}`), &after)
	if len(after.Raw) != 0 || after.Failure == nil || after.Failure.Body != nil || after.Signal.Then == plugin.Return {
		t.Fatalf("SSE 封号冲突：%+v", after)
	}
	if _, disable := llm.DisableReason(after.Signal.Reason); !disable {
		t.Errorf("SSE 应是 disable：%q", after.Signal.Reason)
	}
	if strings.Contains(string(after.Failure.Detail.(ir.ErrorInfo).Message), "instructions") {
		t.Errorf("泄漏附带字段")
	}
}
