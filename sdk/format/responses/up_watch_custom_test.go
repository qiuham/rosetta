package responses

import (
	"testing"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// 直通时 custom_tool_call（Codex 的 apply_patch）开始就算有内容：以前被当成空回复回 502（11-30）。
func TestWatcherCustomToolCall(t *testing.T) {
	w := NewWatcher()
	feed := func(typ, data string) []ir.Event {
		t.Helper()
		evs, err := w.Feed(&sse.Event{Name: typ, Data: jsonv.ParseBody([]byte(data))})
		if err != nil {
			t.Fatal(err)
		}
		return evs
	}
	feed("response.created", `{"type":"response.created","response":{"id":"resp_1","model":"gpt-6.1-sol"}}`)
	if !ir.HasContent(feed("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"type":"custom_tool_call","id":"ctc_1","call_id":"call_1","name":"apply_patch","input":""}}`)) {
		t.Fatal("custom_tool_call 开始时要算有内容")
	}
	feed("response.custom_tool_call_input.delta", `{"type":"response.custom_tool_call_input.delta","output_index":0,"delta":"*** Begin Patch"}`)
	feed("response.completed", `{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":10,"output_tokens":5}}}`)
	if !w.Done() {
		t.Fatal("见过 response.completed 要算结束")
	}
}
