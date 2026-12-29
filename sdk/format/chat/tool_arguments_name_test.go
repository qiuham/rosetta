package chat_test

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/chat"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// 从 sub2api apicompat/responses_to_chatcompletions_tool_name_test.go 搬来：
// Responses 流里工具调用的参数增量转成 chat 流时，不能带空的 name 字段（客户端会把它盖到已经收到的工具名上）。
// 首个块带 name，后面的参数增量只带 arguments。

type captureOut struct {
	bytes.Buffer
}

func (*captureOut) Head(int, convert.Header) {}
func (o *captureOut) Write(p []byte) error   { _, err := o.Buffer.Write(p); return err }

func responsesStreamToChat(t *testing.T, stream string) string {
	t.Helper()
	dec := (responses.Codec{}).DecodeStream(&ir.Request{})
	rd := sse.NewReader(strings.NewReader(stream))
	out := &captureOut{}
	w := (chat.Client{}).Writer(convert.Inspect{ClientStream: true})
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

func TestResponsesStreamToChatArgumentsDeltaOmitsName(t *testing.T) {
	stream := "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-5.5","status":"in_progress"}}` + "\n\n" +
		"event: response.output_item.added\n" +
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_a","name":"exec","arguments":""}}` + "\n\n" +
		"event: response.function_call_arguments.delta\n" +
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{\"cmd\":\"ls\""}` + "\n\n" +
		"event: response.function_call_arguments.delta\n" +
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":",\"flags\":\"-la\"}"}` + "\n\n" +
		"event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_a","name":"exec","arguments":"{\"cmd\":\"ls\",\"flags\":\"-la\"}"}}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.5","status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_a","name":"exec","arguments":"{\"cmd\":\"ls\",\"flags\":\"-la\"}"}]}}` + "\n\n"

	raw := responsesStreamToChat(t, stream)
	rd := sse.NewReader(strings.NewReader(raw))
	sawName := false
	var args strings.Builder
	argDeltas := 0
	finish := ""
	for {
		ev, err := rd.Next()
		if err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		if string(ev.Data.Bytes()) == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal(ev.Data.Bytes(), &chunk); err != nil {
			t.Fatalf("chunk 不是 JSON：%v\n%s", err, ev.Data.Bytes())
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		choice, _ := choices[0].(map[string]any)
		if fr, _ := choice["finish_reason"].(string); fr != "" {
			finish = fr
		}
		delta, _ := choice["delta"].(map[string]any)
		calls, _ := delta["tool_calls"].([]any)
		if len(calls) == 0 {
			continue
		}
		call, _ := calls[0].(map[string]any)
		fn, _ := call["function"].(map[string]any)
		_, hasName := fn["name"]
		if hasName {
			if sawName {
				t.Fatalf("后续工具调用块重复带了 name：%s", ev.Data.Bytes())
			}
			sawName = true
			if name, _ := fn["name"].(string); name != "exec" {
				t.Fatalf("工具名：%q", name)
			}
			if id, _ := call["id"].(string); id != "call_a" {
				t.Fatalf("首个工具调用块的 id：%q", id)
			}
		} else {
			if !sawName {
				t.Fatal("工具调用参数块出现在工具名之前")
			}
			if _, hasID := call["id"]; hasID {
				t.Fatalf("参数块不应带 id：%s", ev.Data.Bytes())
			}
			argDeltas++
		}
		a, _ := fn["arguments"].(string)
		args.WriteString(a)
	}
	if !sawName {
		t.Fatal("第一个工具调用块没有带 name")
	}
	if argDeltas != 2 {
		t.Fatalf("参数增量块数：%d", argDeltas)
	}
	if got, want := args.String(), `{"cmd":"ls","flags":"-la"}`; got != want {
		t.Fatalf("参数拼起来：%q，要 %q", got, want)
	}
	if finish != "tool_calls" {
		t.Fatalf("finish_reason：%q", finish)
	}
}
