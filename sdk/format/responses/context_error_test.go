package responses

import (
	"strings"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/errtab"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

func TestErrorFieldsUnifiedExtraction(t *testing.T) {
	cases := []struct {
		name, body, code, typ, msg string
	}{
		{"error对象", `{"error":{"code":"context_length_exceeded","type":"invalid_request_error","message":"too long"}}`, "context_length_exceeded", "invalid_request_error", "too long"},
		{"error字符串", `{"code":"invalid-argument","error":"Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window"}`, "invalid-argument", "", "Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window"},
		{"detail字符串", `{"detail":"Unauthorized"}`, "", "", "Unauthorized"},
		{"detail对象", `{"detail":{"code":"deactivated_workspace"}}`, "", "", ""},
		{"顶层字段", `{"code":"context_length_exceeded","message":"too long"}`, "context_length_exceeded", "", "too long"},
		{"response.error", `{"type":"response.failed","response":{"error":{"code":"context_length_exceeded","message":"too long"}}}`, "context_length_exceeded", "", "too long"},
		{"body.error", `{"type":"error","status":502,"body":{"error":{"code":"context_length_exceeded","message":"too long"}}}`, "context_length_exceeded", "", "too long"},
		{"非JSON", `maximum context length exceeded`, "", "", "maximum context length exceeded"},
		{"合法JSON echo 不误读", `{"error":{"message":"upstream unavailable","code":"upstream_error"},"echo":"context_length_exceeded maximum context length"}`, "upstream_error", "", "upstream unavailable"},
		{"detail.code", `{"detail":{"code":"context_length_exceeded"}}`, "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ErrorFields([]byte(c.body))
			if got.Code != c.code || got.Type != c.typ || got.Message != c.msg {
				t.Fatalf("得到 %+v，要 code=%q type=%q msg=%q", got, c.code, c.typ, c.msg)
			}
			if c.name == "detail对象" && got.Detail != "deactivated_workspace" {
				t.Fatalf("Detail=%q", got.Detail)
			}
			if c.name == "detail.code" && got.Detail != "context_length_exceeded" {
				t.Fatalf("Detail=%q", got.Detail)
			}
		})
	}
}

func TestContextLengthErrorNormalization(t *testing.T) {
	info, ok := ContextLengthError(502, []byte(`{"error":{"message":"Your input exceeds the context window of this model.","type":"upstream_error","code":null}}`))
	if !ok || info.Status != 400 || info.Type != ir.ErrInvalidRequest || info.Code != "context_length_exceeded" ||
		info.Message != "Your input exceeds the context window of this model." {
		t.Fatalf("归一化结果 %+v ok=%v", info, ok)
	}
	info, ok = ContextLengthError(502, []byte(`{"error":{"message":"Your input exceeds the context window.","type":"upstream_error","code":null},"echo":"context_length_exceeded maximum context length"}`))
	if !ok || info.Code != "context_length_exceeded" {
		t.Fatalf("真实错误字段命中：%+v %v", info, ok)
	}
	for _, body := range []string{
		`{"error":{"message":"upstream unavailable","code":"upstream_error"},"echo":"context_length_exceeded maximum context length"}`,
		`{"error":{"message":"documentation mentions too many tokens, but this is a billing configuration failure","type":"server_error","code":"billing_config_error"}}`,
		`{"error":{"message":"context canceled"}}`,
		`{"error":{"message":"context deadline exceeded"}}`,
		`{"error":{"message":"too many tokens per minute"}}`,
		`{"error":{"message":"payload too large"}}`,
		`[{"echo":"maximum context length exceeded"}]`,
		`{"detail":{"code":"deactivated_workspace"}}`,
		`{"error":{"code":"billing_config_error","message":"Billing configuration for maximum context length is unavailable"}}`,
		`{"error":{"message":"maximum context length is configured for this model","type":"server_error"}}`,
	} {
		if info, ok := ContextLengthError(502, []byte(body)); ok {
			t.Errorf("不该识别为上下文超限 %s：%+v", body, info)
		}
	}
	// 纯文本上下文错误识别。
	if info, ok := ContextLengthError(502, []byte("maximum context length exceeded")); !ok || info.Message != "maximum context length exceeded" {
		t.Errorf("纯文本：%+v %v", info, ok)
	}
	// detail.code 也参与上下文判断；空消息用规范 code。
	if info, ok := ContextLengthError(502, []byte(`{"detail":{"code":"context_length_exceeded"}}`)); !ok || info.Message != "context_length_exceeded" {
		t.Errorf("detail.code：%+v %v", info, ok)
	}
}

func TestParseErrorContextAndNormal(t *testing.T) {
	info := ParseError(502, []byte(`{"error":{"code":"context_length_exceeded","message":"too long"}}`))
	if info.Status != 400 || info.Type != ir.ErrInvalidRequest || info.Code != "context_length_exceeded" || info.Message != "too long" {
		t.Errorf("ParseError context：%+v", info)
	}
	if info := ParseError(413, []byte(`{"error":{"message":"payload too large"}}`)); info.Status != 413 || info.Type != ir.ErrTooLarge {
		t.Errorf("普通 413 保持：%+v", info)
	}
	if info := ParseError(502, []byte(`<html>502 Bad Gateway</html>`)); info.Status != 502 || info.Type != ir.ErrAPI {
		t.Errorf("普通 502 保持：%+v", info)
	}
}

func TestSignalContextLengthNoRetry(t *testing.T) {
	c := llm.Common{Errors: errtab.Rows{{Status: 502, Signal: "retry_other"}, {Status: 401, Signal: "credential_invalid"}}}
	if err := c.Validate(presets); err != nil {
		t.Fatal(err)
	}
	sig := Signal(&c, time.Unix(1, 0))
	body := []byte(`{"error":{"message":"Your input exceeds the context window of this model.","type":"upstream_error","code":null}}`)
	if got := sig(502, nil, body); got.Then != convert.Return || got.CredentialInvalid {
		t.Errorf("502 上下文超限要 Return 不换号：%+v", got)
	}
	if got := sig(401, nil, []byte(`{"error":{"code":"context_length_exceeded","message":"too long"}}`)); got.Then != convert.Return || got.CredentialInvalid {
		t.Errorf("401 加 context code 也要 Return 不刷新：%+v", got)
	}
	if got := sig(502, nil, []byte(`<html>502 Bad Gateway</html>`)); got.Then != convert.RetryOther {
		t.Errorf("普通 502 仍按错误表换号：%+v", got)
	}
}

func newRawReader() *RawReader {
	c := llm.Common{}
	_ = c.Validate(presets)
	return &RawReader{Watch: Watcher{Decoder: (Codec{}).DecodeStream(&ir.Request{})}, Sig: Signal(&c, time.Unix(1, 0))}
}

func rawEvent(name, data string) convert.RawEvent {
	return convert.RawEvent{Value: &sse.Event{Name: name, Data: jsonv.ParseBody([]byte(data))}}
}

func TestRawReaderContextFailurePaths(t *testing.T) {
	ctxBody := []byte(`{"error":{"message":"Your input exceeds the context window of this model.","type":"upstream_error","code":null}}`)
	// HTTP 非 2xx：Classify 规范化成 400，不带原 Body。
	r := newRawReader()
	v := r.Classify(&convert.ErrReply{Status: 502, Body: ctxBody, Header: convert.Header{{Name: "Content-Type", Value: "text/plain"}}})
	if v.Failure.Status != 400 || v.Failure.Body != nil || v.Signal.Then != convert.Return {
		t.Fatalf("Classify：%+v", v)
	}
	info, ok := v.Failure.Detail.(ir.ErrorInfo)
	if !ok || info.Code != "context_length_exceeded" || info.Status != 400 {
		t.Fatalf("Classify Detail：%#v", v.Failure.Detail)
	}
	// 普通 502 仍原样透传。
	r = newRawReader()
	v = r.Classify(&convert.ErrReply{Status: 502, Body: []byte(`<html>502 Bad Gateway</html>`)})
	if v.Failure.Status != 502 || string(v.Failure.Body) != `<html>502 Bad Gateway</html>` {
		t.Fatalf("普通 502 不改：%+v", v)
	}

	// 流里 error 事件输出前：不写原帧，规范化 Failure。
	r = newRawReader()
	var step convert.Step[ir.Event]
	r.Feed(rawEvent("error", `{"type":"error","code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}`), &step)
	if len(step.Raw) != 0 || step.Failure == nil || step.Failure.Status != 400 || step.Failure.Body != nil || step.Signal.Then != convert.Return {
		t.Fatalf("流 error 输出前：%+v", step)
	}

	// 已输出内容后 response.failed：不写原失败帧，规范化 Failure，客户端只写一个精简事件。
	r = newRawReader()
	r.Feed(rawEvent("response.created", `{"type":"response.created","response":{"id":"resp_1","model":"m"}}`), &step)
	r.Feed(rawEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`), &step)
	r.Feed(rawEvent("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hi"}`), &step)
	if !step.Flush || len(step.Raw) == 0 {
		t.Fatalf("先输出一段内容：%+v", step)
	}
	var after convert.Step[ir.Event]
	r.Feed(rawEvent("response.failed", `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"context_length_exceeded","message":"too long"},"instructions":"secret","output":[{"type":"message"}],"usage":{"input_tokens":10}}}`), &after)
	if len(after.Raw) != 0 || after.Flush || after.Failure == nil || after.Failure.Status != 400 || after.Failure.Body != nil || after.Signal.Then != convert.Return {
		t.Fatalf("已输出后失败：%+v", after)
	}

	// response.error:{} + 顶层有效 error：按有效字段识别并抑制原帧。
	r = newRawReader()
	step = convert.Step[ir.Event]{}
	r.Feed(rawEvent("response.failed", `{"type":"response.failed","response":{"error":{}},"error":{"code":"context_length_exceeded","message":"too long"},"instructions":"secret"}`), &step)
	if len(step.Raw) != 0 || step.Failure == nil || step.Failure.Status != 400 || step.Failure.Body != nil {
		t.Fatalf("混合字段 response.failed：%+v", step)
	}

	// 整包 HTTP 200 status:failed。
	r = newRawReader()
	step = convert.Step[ir.Event]{}
	r.Feed(convert.RawEvent{Frame: []byte(`{"id":"resp_1","object":"response","status":"failed","error":{"code":"context_length_exceeded","message":"too long"},"output":[],"instructions":"secret"}`)}, &step)
	if len(step.Raw) != 0 || step.Failure == nil || step.Failure.Status != 400 || step.Failure.Body != nil {
		t.Fatalf("整包 failed：%+v", step)
	}
}

func TestDecoderFailureShapes(t *testing.T) {
	cases := []struct {
		name, event, data string
		status            int
		msg               string
	}{
		{"SSE error 顶层", "error", `{"type":"error","code":"context_length_exceeded","message":"Your input exceeds the context window."}`, 400, "Your input exceeds the context window."},
		{"SSE error 字符串", "error", `{"type":"error","error":"maximum context length exceeded"}`, 400, "maximum context length exceeded"},
		{"SSE error body.error", "error", `{"type":"error","status":502,"body":{"error":{"code":"context_length_exceeded","message":"too long"}}}`, 400, "too long"},
		{"response.failed nested", "response.failed", `{"type":"response.failed","response":{"error":{"code":"context_length_exceeded","message":"too long"}}}`, 400, "too long"},
		{"response.failed error null 顶层", "response.failed", `{"type":"response.failed","response":{"error":null},"error":{"code":"context_length_exceeded","message":"too long"}}`, 400, "too long"},
		{"response.failed 字符串", "response.failed", `{"type":"response.failed","response":{"error":"prompt is too long"}}`, 400, "prompt is too long"},
		{"SSE error字符串+外层code", "error", `{"type":"error","status":502,"code":"context_length_exceeded","error":"request rejected"}`, 400, "request rejected"},
		{"response.failed 空对象+顶层error", "response.failed", `{"type":"response.failed","response":{"error":{}},"error":{"code":"context_length_exceeded","message":"too long"}}`, 400, "too long"},
		{"response.failed 空串+顶层error", "response.failed", `{"type":"response.failed","response":{"error":""},"error":{"code":"context_length_exceeded","message":"too long"}}`, 400, "too long"},
		{"response.failed 仅body.error", "response.failed", `{"type":"response.failed","body":{"error":{"code":"context_length_exceeded","message":"too long"}}}`, 400, "too long"},
		{"普通限流错误", "error", `{"type":"error","code":"rate_limit_exceeded","message":"slow"}`, 429, "slow"},
		{"billing配置描述", "error", `{"type":"error","code":"billing_config_error","message":"Billing configuration for maximum context length is unavailable"}`, 502, "Billing configuration for maximum context length is unavailable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := (Codec{}).DecodeStream(&ir.Request{Model: "m"})
			ev := &sse.Event{Name: c.event, Data: jsonv.ParseBody([]byte(c.data))}
			if _, err := d.Feed(ev); err != nil {
				t.Fatal(err)
			}
			fl := d.Failure()
			if fl == nil {
				t.Fatal("没有失败")
			}
			info := ParseError(fl.Status, fl.Body)
			if info.Status != c.status || info.Message != c.msg {
				t.Fatalf("Failure=%+v ParseError=%+v，要 %d %q", fl, info, c.status, c.msg)
			}
			if c.status == 400 {
				if info.Code != "context_length_exceeded" || info.Type != ir.ErrInvalidRequest || fl.Status <= 0 {
					t.Errorf("上下文归一化：%+v fl=%+v", info, fl)
				}
				if strings.Contains(string(fl.Body), "instructions") || strings.Contains(string(fl.Body), "secret") {
					t.Errorf("Decoder Body 不该带完整事件附带字段：%s", fl.Body)
				}
			}
		})
	}
}

func TestReaderConversionAfterOutputContextError(t *testing.T) {
	d := (Codec{}).DecodeStream(&ir.Request{Model: "m"})
	c := llm.Common{}
	_ = c.Validate(presets)
	r := &Reader{Dec: d, ID: "req1", Created: 1, Sig: Signal(&c, time.Unix(1, 0))}
	var step convert.Step[ir.Event]
	for _, ev := range []*sse.Event{
		{Name: "response.created", Data: jsonv.ParseBody([]byte(`{"type":"response.created","response":{"id":"resp_1","model":"m"}}`))},
		{Name: "response.output_item.added", Data: jsonv.ParseBody([]byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`))},
		{Name: "response.output_text.delta", Data: jsonv.ParseBody([]byte(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hi"}`))},
	} {
		r.Feed(convert.RawEvent{Value: ev}, &step)
	}
	var after convert.Step[ir.Event]
	r.Feed(convert.RawEvent{Value: &sse.Event{Name: "response.failed", Data: jsonv.ParseBody([]byte(`{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"context_length_exceeded","message":"too long"}}}`))}}, &after)
	if after.Failure == nil || after.Failure.Status != 400 || after.Failure.Body != nil || after.Signal.Then != convert.Return {
		t.Fatalf("转换路径失败：%+v", after)
	}
	info, _ := after.Failure.Detail.(ir.ErrorInfo)
	if info.Code != "context_length_exceeded" || info.Message != "too long" {
		t.Fatalf("Detail：%#v", after.Failure.Detail)
	}
}

func TestContextErrorBodyShape(t *testing.T) {
	info := ir.ErrorInfo{Status: 400, Type: ir.ErrInvalidRequest, Code: "context_length_exceeded", Message: "too long"}
	body := string(ErrorBody(info))
	if body != `{"error":{"message":"too long","type":"invalid_request_error","param":null,"code":"context_length_exceeded"}}` {
		t.Errorf("ErrorBody：%s", body)
	}
	failed := string(appendFailedError(nil, info))
	if failed != `{"code":"context_length_exceeded","type":"invalid_request_error","message":"too long"}` {
		t.Errorf("appendFailedError：%s", failed)
	}
	// 没有具体 Code 的错误形状保持旧样。
	old := string(appendFailedError(nil, ir.ErrorInfo{Status: 429, Type: ir.ErrRateLimit, Message: "slow"}))
	if old != `{"code":"rate_limit_exceeded","message":"slow"}` {
		t.Errorf("普通流错误形状变了：%s", old)
	}
}
