package claude_test

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// 从 sub2api responses_to_anthropic_parallel_tool_test.go 搬来的场景：
// Responses 上游的并行工具调用转成 Claude 流时，每个工具块的参数增量、done、block stop 必须落在自己那个已经开始的块上；
// 参数只在 function_call_arguments.done 里给的第二个、第三个工具也不能出现无主 delta（ghost delta）。

type captureOut struct{ bytes.Buffer }

func (*captureOut) Head(int, convert.Header) {}
func (o *captureOut) Write(p []byte) error   { _, err := o.Buffer.Write(p); return err }

func responsesStreamToClaude(t *testing.T, stream string) string {
	t.Helper()
	dec := responses.Codec{}.DecodeStream(&ir.Request{})
	rd := sse.NewReader(strings.NewReader(stream))
	out := &captureOut{}
	w := (claude.Client{}).Writer(convert.Inspect{ClientStream: true})
	for {
		ev, err := rd.Next()
		if err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		evs, err := dec.Feed(ev)
		if err != nil {
			t.Fatal(err)
		}
		var irEvs []ir.Event
		for _, e := range evs {
			if e.Kind != ir.EvRaw {
				irEvs = append(irEvs, e)
			}
		}
		if err := w.Write(out, irEvs); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := dec.Finish(); !ok {
		t.Fatal("Responses 流不完整")
	}
	if err := w.Finish(out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

type claudeToolBlock struct {
	id, name string
	args     strings.Builder
	started  bool
	stopped  bool
}

func checkClaudeToolStream(t *testing.T, raw string, want map[string]string) {
	t.Helper()
	blocks := map[int]*claudeToolBlock{}
	stopReason := ""
	rd := sse.NewReader(strings.NewReader(raw))
	for {
		ev, err := rd.Next()
		if err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(ev.Data.Bytes(), &m); err != nil {
			t.Fatalf("Claude 事件 %s 不是 JSON：%v", ev.Name, err)
		}
		var idx int
		_ = json.Unmarshal(m["index"], &idx)
		switch ev.Name {
		case "content_block_start":
			var cb struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			_ = json.Unmarshal(m["content_block"], &cb)
			if cb.Type != "tool_use" {
				continue
			}
			if blocks[idx] != nil {
				t.Fatalf("块 %d 开了两次", idx)
			}
			blocks[idx] = &claudeToolBlock{id: cb.ID, name: cb.Name, started: true}
		case "content_block_delta":
			var d struct {
				Type        string `json:"type"`
				PartialJSON string `json:"partial_json"`
			}
			_ = json.Unmarshal(m["delta"], &d)
			if d.Type != "input_json_delta" {
				continue
			}
			b := blocks[idx]
			if b == nil {
				t.Fatalf("块 %d 还没 content_block_start 就来了参数增量", idx)
			}
			if b.stopped {
				t.Fatalf("块 %d 已经结束还来参数增量", idx)
			}
			b.args.WriteString(d.PartialJSON)
		case "content_block_stop":
			b := blocks[idx]
			if b == nil {
				t.Fatalf("块 %d 还没 content_block_start 就结束了", idx)
			}
			if b.stopped {
				t.Fatalf("块 %d 结束了两次", idx)
			}
			b.stopped = true
		case "message_delta":
			var d struct {
				Delta struct {
					StopReason string `json:"stop_reason"`
				} `json:"delta"`
			}
			_ = json.Unmarshal(ev.Data.Bytes(), &d)
			stopReason = d.Delta.StopReason
		}
	}
	if stopReason != "tool_use" {
		t.Fatalf("stop_reason 是 %q，要 tool_use", stopReason)
	}
	seen := map[string]bool{}
	for idx, b := range blocks {
		if !b.stopped {
			t.Fatalf("块 %d（%s）没有 content_block_stop", idx, b.name)
		}
		seen[b.id] = true
		w, ok := want[b.id]
		if !ok {
			t.Errorf("多出工具调用 %s（%s）：%s", b.id, b.name, b.args.String())
			continue
		}
		if !json.Valid([]byte(b.args.String())) || !sameJSON(t, b.args.String(), w) {
			t.Errorf("%s 参数是 %q，要 %q", b.id, b.args.String(), w)
		}
	}
	if len(seen) != len(want) {
		t.Errorf("工具调用 %v，要 %v", seen, want)
	}
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var va, vb any
	if json.Unmarshal([]byte(a), &va) != nil || json.Unmarshal([]byte(b), &vb) != nil {
		return false
	}
	ja, _ := json.Marshal(va)
	jb, _ := json.Marshal(vb)
	return string(ja) == string(jb)
}

func TestResponsesParallelToolStreamToClaude(t *testing.T) {
	t.Run("第一个工具走增量，第二个参数只在 done 里", func(t *testing.T) {
		stream := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_par\",\"model\":\"glm-5.2\",\"status\":\"in_progress\"}}\n\n" +
			"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"fc_a\",\"type\":\"function_call\",\"call_id\":\"call_a\",\"name\":\"tool_a\",\"arguments\":\"\"}}\n\n" +
			"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"item_id\":\"fc_a\",\"delta\":\"{\\\"x\\\":1}\"}\n\n" +
			"event: response.function_call_arguments.done\ndata: {\"type\":\"response.function_call_arguments.done\",\"output_index\":0,\"item_id\":\"fc_a\",\"name\":\"tool_a\",\"arguments\":\"{\\\"x\\\":1}\"}\n\n" +
			"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"fc_a\",\"type\":\"function_call\",\"call_id\":\"call_a\",\"name\":\"tool_a\",\"arguments\":\"\"}}\n\n" +
			"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":1,\"item\":{\"id\":\"fc_b\",\"type\":\"function_call\",\"call_id\":\"call_b\",\"name\":\"tool_b\",\"arguments\":\"\"}}\n\n" +
			"event: response.function_call_arguments.done\ndata: {\"type\":\"response.function_call_arguments.done\",\"output_index\":1,\"item_id\":\"fc_b\",\"name\":\"tool_b\",\"arguments\":\"{\\\"y\\\":2}\"}\n\n" +
			"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":1,\"item\":{\"id\":\"fc_b\",\"type\":\"function_call\",\"call_id\":\"call_b\",\"name\":\"tool_b\",\"arguments\":\"\"}}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_par\",\"model\":\"glm-5.2\",\"status\":\"completed\",\"output\":[{\"id\":\"fc_a\",\"type\":\"function_call\",\"call_id\":\"call_a\",\"name\":\"tool_a\",\"arguments\":\"{\\\"x\\\":1}\"},{\"id\":\"fc_b\",\"type\":\"function_call\",\"call_id\":\"call_b\",\"name\":\"tool_b\",\"arguments\":\"{\\\"y\\\":2}\"}]}}\n\n"
		checkClaudeToolStream(t, responsesStreamToClaude(t, stream), map[string]string{
			"call_a": `{"x":1}`,
			"call_b": `{"y":2}`,
		})
	})

	t.Run("arguments.done 后 item.done 带更长参数时不重复补后缀", func(t *testing.T) {
		stream := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"m\",\"status\":\"in_progress\"}}\n\n" +
			"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"fc_a\",\"type\":\"function_call\",\"call_id\":\"call_a\",\"name\":\"tool_a\",\"arguments\":\"\"}}\n\n" +
			"event: response.function_call_arguments.done\ndata: {\"type\":\"response.function_call_arguments.done\",\"output_index\":0,\"item_id\":\"fc_a\",\"name\":\"tool_a\",\"arguments\":\"{\\\"y\\\":2}\"}\n\n" +
			"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"fc_a\",\"type\":\"function_call\",\"call_id\":\"call_a\",\"name\":\"tool_a\",\"arguments\":\"{\\\"y\\\": 2}\"}}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"m\",\"status\":\"completed\",\"output\":[{\"id\":\"fc_a\",\"type\":\"function_call\",\"call_id\":\"call_a\",\"name\":\"tool_a\",\"arguments\":\"{\\\"y\\\": 2}\"}]}}\n\n"
		checkClaudeToolStream(t, responsesStreamToClaude(t, stream), map[string]string{"call_a": `{"y":2}`})
	})

	t.Run("三个并行工具参数都只在 done 里", func(t *testing.T) {
		stream := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_3par\",\"model\":\"glm-5.2\",\"status\":\"in_progress\"}}\n\n" +
			"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"fc_a\",\"type\":\"function_call\",\"call_id\":\"call_a\",\"name\":\"tool_a\"}}\n\n" +
			"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":1,\"item\":{\"id\":\"fc_b\",\"type\":\"function_call\",\"call_id\":\"call_b\",\"name\":\"tool_b\"}}\n\n" +
			"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":2,\"item\":{\"id\":\"fc_c\",\"type\":\"function_call\",\"call_id\":\"call_c\",\"name\":\"tool_c\"}}\n\n" +
			"event: response.function_call_arguments.done\ndata: {\"type\":\"response.function_call_arguments.done\",\"output_index\":0,\"item_id\":\"fc_a\",\"name\":\"tool_a\",\"arguments\":\"{\\\"a\\\":1}\"}\n\n" +
			"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"fc_a\",\"type\":\"function_call\",\"call_id\":\"call_a\",\"name\":\"tool_a\",\"arguments\":\"\"}}\n\n" +
			"event: response.function_call_arguments.done\ndata: {\"type\":\"response.function_call_arguments.done\",\"output_index\":1,\"item_id\":\"fc_b\",\"name\":\"tool_b\",\"arguments\":\"{\\\"b\\\":2}\"}\n\n" +
			"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":1,\"item\":{\"id\":\"fc_b\",\"type\":\"function_call\",\"call_id\":\"call_b\",\"name\":\"tool_b\",\"arguments\":\"\"}}\n\n" +
			"event: response.function_call_arguments.done\ndata: {\"type\":\"response.function_call_arguments.done\",\"output_index\":2,\"item_id\":\"fc_c\",\"name\":\"tool_c\",\"arguments\":\"{\\\"c\\\":3}\"}\n\n" +
			"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":2,\"item\":{\"id\":\"fc_c\",\"type\":\"function_call\",\"call_id\":\"call_c\",\"name\":\"tool_c\",\"arguments\":\"\"}}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_3par\",\"model\":\"glm-5.2\",\"status\":\"completed\",\"output\":[{\"id\":\"fc_a\",\"type\":\"function_call\",\"call_id\":\"call_a\",\"name\":\"tool_a\",\"arguments\":\"{\\\"a\\\":1}\"},{\"id\":\"fc_b\",\"type\":\"function_call\",\"call_id\":\"call_b\",\"name\":\"tool_b\",\"arguments\":\"{\\\"b\\\":2}\"},{\"id\":\"fc_c\",\"type\":\"function_call\",\"call_id\":\"call_c\",\"name\":\"tool_c\",\"arguments\":\"{\\\"c\\\":3}\"}]}}\n\n"
		checkClaudeToolStream(t, responsesStreamToClaude(t, stream), map[string]string{
			"call_a": `{"a":1}`,
			"call_b": `{"b":2}`,
			"call_c": `{"c":3}`,
		})
	})
}
