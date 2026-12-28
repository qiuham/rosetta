package antigravity

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// sseChunk 造一个 SSE 事件：{"response":{"candidates":[{"content":{"role":"model","parts":parts},"finishReason"?}],…}}。
func sseChunk(parts string, finish string, usage string) string {
	c := `{"content":{"role":"model","parts":[` + parts + `]}`
	if finish != "" {
		c += `,"finishReason":"` + finish + `"`
	}
	c += `}`
	r := `{"response":{"candidates":[` + c + `]`
	if usage != "" {
		r += `,"usageMetadata":` + usage
	}
	return r + `,"responseId":"resp_ag_1","modelVersion":"gemini-4-neon-high"},"traceId":"t1"}`
}

func feed(t *testing.T, r *ir.Request, datas ...string) ([]ir.Event, bool, *ir.Failure) {
	t.Helper()
	d := decodeStream(r)
	var all []ir.Event
	for _, s := range datas {
		evs, err := d.Feed(&sse.Event{Data: jsonv.ParseBody([]byte(s))})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, evs...)
		if d.Failure() != nil {
			return all, false, d.Failure()
		}
	}
	evs, ok := d.Finish()
	return append(all, evs...), ok, d.Failure()
}

// brief 把事件写成短的文字，方便比较。
func brief(evs []ir.Event) string {
	var s []string
	for _, e := range evs {
		switch e.Kind {
		case ir.EvMessageStart:
			s = append(s, "start:"+e.Message.ID)
		case ir.EvBlockStart:
			x := "block" + fmt.Sprint(e.Index) + ":" + string(e.Block.Kind)
			if e.Block.ToolUse != nil {
				x += ":" + e.Block.ToolUse.ID + ":" + e.Block.ToolUse.Name
			}
			s = append(s, x)
		case ir.EvBlockDelta:
			switch {
			case e.Delta.Text != "":
				s = append(s, "text:"+e.Delta.Text)
			case e.Delta.Thinking != "":
				s = append(s, "think:"+e.Delta.Thinking)
			case e.Delta.ArgsJSON != "":
				s = append(s, "args:"+e.Delta.ArgsJSON)
			case e.Delta.Ext != nil:
				x := e.Delta.Ext[llm.FormatAntigravity]
				var sig string
				_ = json.Unmarshal(x.Known["thoughtSignature"], &sig)
				s = append(s, "sig:"+sig+"@"+x.Model)
			}
		case ir.EvBlockStop:
			s = append(s, "stop"+fmt.Sprint(e.Index))
		case ir.EvMessageDelta:
			x := "end:" + string(e.Stop)
			if e.Usage != nil {
				x += fmt.Sprintf(":%d/%d/%d/%d", e.Usage.Input, e.Usage.CacheRead, e.Usage.Output, e.Usage.Reasoning)
			}
			s = append(s, x)
		case ir.EvMessageStop:
			s = append(s, "msgstop")
		}
	}
	return strings.Join(s, " ")
}

var streamReq = &ir.Request{Model: "gemini-4-neon-high", Account: "ag01"}

func TestStreamThinkingTextUsage(t *testing.T) {
	evs, ok, _ := feed(t, streamReq,
		sseChunk(`{"text":"先想","thought":true}`, "", ""),
		sseChunk(`{"text":"再想","thought":true,"thoughtSignature":"SIG1"}`, "", ""),
		sseChunk(`{"text":"答案"},{"text":"的后半"}`, "", ""),
		sseChunk(`{"text":"","thoughtSignature":"SIG2"}`, "STOP", ""),
		`{"response":{"candidates":[],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":40,"candidatesTokenCount":20,"thoughtsTokenCount":5}}}`,
	)
	// 回答后面的签名 SIG2 丢掉：最后一块是回答文字。
	want := "start:resp_ag_1 block0:thinking think:先想 think:再想 sig:SIG1@gemini-4-neon-high stop0 " +
		"block1:text text:答案 text:的后半 stop1 end:end_turn:60/40/25/5 msgstop"
	if got := brief(evs); !ok || got != want {
		t.Fatalf("ok=%v\n得到 %s\n想要 %s", ok, got, want)
	}
}

func TestStreamSignatureAccountTag(t *testing.T) {
	evs, _, _ := feed(t, streamReq, sseChunk(`{"text":"想","thought":true,"thoughtSignature":"S"}`, "STOP", ""))
	for _, e := range evs {
		if e.Delta.Ext != nil {
			if got := string(e.Delta.Ext[llm.FormatAntigravity].Known["acct"]); got != `"`+ir.AcctTag("ag01")+`"` {
				t.Fatalf("账号标记：%s", got)
			}
			return
		}
	}
	t.Fatal("没有签名增量")
}

func TestStreamFunctionCalls(t *testing.T) {
	r := &ir.Request{Model: "gemini-x", ToolNames: map[string]string{"mcp__short": "mcp__very_long_original"}}
	evs, ok, _ := feed(t, r,
		sseChunk(`{"text":"我去读"}`, "", ""),
		sseChunk(`{"functionCall":{"name":"Read","args":{"file_path": "/a"}},"thoughtSignature":"F1"},{"functionCall":{"id":"c2","name":"mcp__short","args":{}}}`, "STOP", `{"promptTokenCount":7,"candidatesTokenCount":3}`),
	)
	want := "start:resp_ag_1 block0:text text:我去读 stop0 block1:tool_use:toolu_ag_" + callHash("resp_ag_1") + "_1:Read sig:F1@gemini-x args:{\"file_path\":\"/a\"} stop1 " +
		"block2:tool_use:c2:mcp__very_long_original args:{} stop2 end:tool_use:7/0/3/0 msgstop"
	if got := brief(evs); !ok || got != want {
		t.Fatalf("得到 %s\n想要 %s", got, want)
	}
}

func callHash(id string) string {
	d := decodeStream(&ir.Request{})
	evs, _ := d.Feed(&sse.Event{Data: jsonv.ParseBody([]byte(`{"response":{"responseId":"` + id + `","candidates":[{"content":{"parts":[{"functionCall":{"name":"x"}}]}}]}}`))})
	for _, e := range evs {
		if e.Kind == ir.EvBlockStart {
			return strings.TrimSuffix(strings.TrimPrefix(e.Block.ToolUse.ID, "toolu_ag_"), "_0")
		}
	}
	return ""
}

func TestStreamPendingSignature(t *testing.T) {
	// 开头只有签名：挂到下一个块；下一个块是文字时丢掉。结尾只有签名而没有下一个块：丢掉，不补块。
	for _, c := range []struct{ name, next, want string }{
		{"下一个是思考", `{"text":"想","thought":true}`, "start:resp_ag_1 block0:thinking sig:P1@gemini-4-neon-high think:想 stop0 end:end_turn msgstop"},
		{"下一个是工具调用", `{"functionCall":{"id":"c1","name":"Read","args":{}}}`, "start:resp_ag_1 block0:tool_use:c1:Read sig:P1@gemini-4-neon-high args:{} stop0 end:tool_use msgstop"},
		{"下一个是文字", `{"text":"答"}`, "start:resp_ag_1 block0:text text:答 stop0 end:end_turn msgstop"},
	} {
		evs, ok, _ := feed(t, streamReq, sseChunk(`{"text":"","thoughtSignature":"P1"}`, "", ""), sseChunk(c.next, "STOP", ""))
		if got := brief(evs); !ok || got != c.want {
			t.Errorf("%s：%s", c.name, got)
		}
	}
	d := decodeStream(streamReq)
	_, _ = d.Feed(&sse.Event{Data: jsonv.ParseBody([]byte(sseChunk(`{"text":"","thoughtSignature":"P2"}`, "STOP", "")))})
	fin, ok := d.Finish()
	if got := brief(fin); !ok || got != "start:resp_ag_1 end:end_turn msgstop" {
		t.Fatalf("结尾的签名：%s", got)
	}
}

// 输出 token 按 Claude 的口径：回答加思考。数字取自 11-20 本机实测的一次回复（gemini-4-neon-low）：
// candidatesTokenCount 28 + thoughtsTokenCount 257 = 285，promptTokenCount 55，totalTokenCount 340。
func TestStreamUsageOutputIncludesThoughts(t *testing.T) {
	evs, ok, _ := feed(t, streamReq,
		sseChunk(`{"text":"答"}`, "", `{"promptTokenCount":55,"candidatesTokenCount":24,"totalTokenCount":336,"thoughtsTokenCount":257}`),
		sseChunk(`{"text":"","thoughtSignature":"T1"}`, "STOP", `{"promptTokenCount":55,"candidatesTokenCount":28,"totalTokenCount":340,"thoughtsTokenCount":257}`),
	)
	if got := brief(evs); !ok || !strings.HasSuffix(got, "end:end_turn:55/0/285/257 msgstop") {
		t.Fatalf("用量：%s", got)
	}
}

func TestStreamEmptyPartsNoContent(t *testing.T) {
	evs, _, _ := feed(t, streamReq, sseChunk(`{"text":"","thought":true}`, "", ""))
	if ir.HasContent(evs) {
		t.Fatal("只有空 part 不算写过内容")
	}
}

func TestStreamIncomplete(t *testing.T) {
	if _, ok, _ := feed(t, streamReq, sseChunk(`{"text":"半句"}`, "", "")); ok {
		t.Fatal("没见过 finishReason 的流不完整")
	}
}

func TestStreamStopReasons(t *testing.T) {
	for finish, want := range map[string]ir.StopReason{"MAX_TOKENS": ir.StopMaxTokens, "SAFETY": ir.StopRefusal, "OTHER": ir.StopOther} {
		evs, ok, _ := feed(t, streamReq, sseChunk(`{"text":"x"}`, finish, ""))
		if !ok || evs[len(evs)-2].Stop != want {
			t.Errorf("%s → %v", finish, evs[len(evs)-2].Stop)
		}
	}
}

func TestStreamMalformedCall(t *testing.T) {
	_, ok, fl := feed(t, streamReq, sseChunk(`{"text":"想","thought":true}`, "MALFORMED_FUNCTION_CALL", ""))
	if ok || fl == nil || fl.Status != http.StatusBadGateway || !strings.Contains(string(fl.Body), `"status":"MALFORMED_FUNCTION_CALL"`) {
		t.Fatalf("没有可见输出的 MALFORMED_FUNCTION_CALL 要报失败：%v %+v", ok, fl)
	}
	evs, ok, fl := feed(t, streamReq, sseChunk(`{"text":"答"}`, "MALFORMED_FUNCTION_CALL", ""))
	if !ok || fl != nil || evs[len(evs)-2].Stop != ir.StopOther {
		t.Fatalf("有可见输出时照常结束：%v %+v", ok, fl)
	}
}

func TestStreamError(t *testing.T) {
	_, _, fl := feed(t, streamReq, `{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`)
	if fl == nil || fl.Status != 429 {
		t.Fatalf("流里的错误：%+v", fl)
	}
	info := parseError(fl.Status, fl.Body)
	if info.Type != ir.ErrRateLimit || info.Message != "Resource has been exhausted (e.g. check quota)." {
		t.Fatalf("错误信息：%+v", info)
	}
}

func TestParseError(t *testing.T) {
	cases := []struct {
		status int
		body   string
		typ    ir.ErrType
		msg    string
	}{
		{429, `{"error":{"code":429,"message":"too many","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"15s"}]}}`, ir.ErrRateLimit, "too many"},
		{503, `[{"error":{"code":503,"message":"No capacity available","status":"UNAVAILABLE"}}]`, ir.ErrOverloaded, "No capacity available"},
		{400, `{"error":{"code":400,"status":"INVALID_ARGUMENT"}}`, ir.ErrInvalidRequest, "INVALID_ARGUMENT"},
		{401, `{"error":{"code":401,"message":"bad token","status":"UNAUTHENTICATED"}}`, ir.ErrAuth, "bad token"},
		{403, `<html>forbidden</html>`, ir.ErrPermission, "<html>forbidden</html>"},
		{500, ``, ir.ErrAPI, "上游回 500 Internal Server Error"},
	}
	for _, c := range cases {
		got := parseError(c.status, []byte(c.body))
		if got.Status != c.status || got.Type != c.typ || got.Message != c.msg {
			t.Errorf("%d %s：%+v", c.status, c.body, got)
		}
	}
}

// 只有签名的空思考 part 不算语义输出（不记首字），随后来的真实文字才算。
func TestContentIgnoresSignatureOnly(t *testing.T) {
	d := decodeStream(streamReq)
	ev, err := d.Feed(&sse.Event{Data: jsonv.ParseBody([]byte(sseChunk(`{"text":"","thought":true,"thoughtSignature":"SIG"}`, "", "")))})
	if err != nil {
		t.Fatal(err)
	}
	if d.Content() || !ir.HasContent(ev) {
		t.Fatalf("只有签名时：content=%v evs=%v", d.Content(), brief(ev))
	}
	if _, err := d.Feed(&sse.Event{Data: jsonv.ParseBody([]byte(sseChunk(`{"text":"答案"}`, "STOP", "")))}); err != nil {
		t.Fatal(err)
	}
	if !d.Content() {
		t.Fatal("有文字后应算内容")
	}
}
