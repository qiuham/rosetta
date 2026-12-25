package responses_test

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"rosetta/sdk/sse"
)

// 从 sub2api anthropic_to_responses_stream_tool_input_test.go 搬来的场景：
// Anthropic 流里 tool_use 的完整参数可能放在 content_block_start.input（有些兼容接口这样发），也可能走 input_json_delta。
// 转成 Responses 流后，参数增量、arguments.done、output_item.done 和 response.completed 都要带完整参数。

type streamEvent struct {
	name string
	data map[string]json.RawMessage
}

func parseStreamEvents(t *testing.T, raw string) []streamEvent {
	t.Helper()
	rd := sse.NewReader(strings.NewReader(raw))
	var out []streamEvent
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
			t.Fatalf("事件 %s 不是 JSON：%v", ev.Name, err)
		}
		out = append(out, streamEvent{name: ev.Name, data: m})
	}
	return out
}

func claudeToolInputStream(input string, partials []string) string {
	block := `{"type":"tool_use","id":"toolu_01abc","name":"eval"`
	if input != "" {
		block += `,"input":` + input
	}
	block += `}`
	var b strings.Builder
	b.WriteString("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_tool_input\",\"model\":\"claude-opus-4-6\",\"role\":\"assistant\",\"usage\":{\"input_tokens\":12}}}\n\n")
	b.WriteString("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":" + block + "}\n\n")
	for _, p := range partials {
		raw, _ := json.Marshal(p)
		b.WriteString("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":" + string(raw) + "}}\n\n")
	}
	b.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
	b.WriteString("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":9}}\n\n")
	b.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	return b.String()
}

type toolStreamResult struct {
	deltas    []string
	doneArgs  string
	itemArgs  string
	itemName  string
	completed string
}

func readToolStream(t *testing.T, raw string) toolStreamResult {
	t.Helper()
	var r toolStreamResult
	foundDone, foundItem, foundCompleted := false, false, false
	for _, ev := range parseStreamEvents(t, raw) {
		switch ev.name {
		case "response.function_call_arguments.delta":
			var d string
			if err := json.Unmarshal(ev.data["delta"], &d); err == nil {
				r.deltas = append(r.deltas, d)
			}
		case "response.function_call_arguments.done":
			foundDone = true
			_ = json.Unmarshal(ev.data["arguments"], &r.doneArgs)
		case "response.output_item.done":
			var it struct {
				Type      string `json:"type"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			}
			if json.Unmarshal(ev.data["item"], &it) == nil && it.Type == "function_call" {
				foundItem = true
				r.itemArgs = it.Arguments
				r.itemName = it.Name
			}
		case "response.completed":
			var resp struct {
				Output []struct {
					Type      string `json:"type"`
					Arguments string `json:"arguments"`
				} `json:"output"`
			}
			if err := json.Unmarshal(ev.data["response"], &resp); err == nil && len(resp.Output) > 0 {
				foundCompleted = true
				r.completed = resp.Output[0].Arguments
			}
		}
	}
	if !foundDone {
		t.Fatal("缺少 response.function_call_arguments.done")
	}
	if !foundItem {
		t.Fatal("缺少 function_call 的 response.output_item.done")
	}
	if !foundCompleted {
		t.Fatal("缺少 response.completed")
	}
	return r
}

func TestClaudeToolInputSeedToResponses(t *testing.T) {
	const args = `{"language":"py","code":"print(1)"}`
	got := readToolStream(t, claudeStreamToResponses(t, claudeToolInputStream(args, nil)))
	if strings.Join(got.deltas, "") != args {
		t.Fatalf("参数增量拼起来是 %q，要 %q", strings.Join(got.deltas, ""), args)
	}
	if got.doneArgs != args || got.itemArgs != args || got.completed != args {
		t.Fatalf("参数没传完整：done=%q item=%q completed=%q", got.doneArgs, got.itemArgs, got.completed)
	}
	if got.itemName != "eval" {
		t.Fatalf("工具名是 %q", got.itemName)
	}
}

func TestClaudeToolInputDeltasUnchanged(t *testing.T) {
	const args = `{"language":"py","code":"print(1)"}`
	partials := []string{`{"language":"py",`, `"code":"print(1)"}`}
	got := readToolStream(t, claudeStreamToResponses(t, claudeToolInputStream(`{}`, partials)))
	if len(got.deltas) != len(partials) {
		t.Fatalf("增量数量 %d，要 %d：%q", len(got.deltas), len(partials), got.deltas)
	}
	for i := range partials {
		if got.deltas[i] != partials[i] {
			t.Fatalf("第 %d 个增量 %q，要 %q", i, got.deltas[i], partials[i])
		}
	}
	if got.doneArgs != args || got.itemArgs != args || got.completed != args {
		t.Fatalf("参数没传完整：%+v", got)
	}
}

func TestClaudeToolInputSeedNotDuplicatedByDeltas(t *testing.T) {
	const args = `{"language":"py","code":"print(1)"}`
	partials := []string{`{"language":"py",`, `"code":"print(1)"}`}
	got := readToolStream(t, claudeStreamToResponses(t, claudeToolInputStream(args, partials)))
	if strings.Join(got.deltas, "") != args || !json.Valid([]byte(got.itemArgs)) {
		t.Fatalf("seed 和 delta 不能拼两份：deltas=%q item=%q", strings.Join(got.deltas, ""), got.itemArgs)
	}
	if got.doneArgs != args || got.completed != args {
		t.Fatalf("参数没传完整：%+v", got)
	}
	// 前面的空 partial_json 不能误吞 seed。
	got = readToolStream(t, claudeStreamToResponses(t, claudeToolInputStream(args, []string{""})))
	if strings.Join(got.deltas, "") != args {
		t.Fatalf("只有空增量时应补 seed：%q", got.deltas)
	}
}

func TestClaudeToolInputEmptyStaysEmptyObject(t *testing.T) {
	for name, input := range map[string]string{"absent": "", "empty": `{}`} {
		t.Run(name, func(t *testing.T) {
			got := readToolStream(t, claudeStreamToResponses(t, claudeToolInputStream(input, nil)))
			if got.itemArgs != "{}" {
				t.Fatalf("参数是 %q，要 {}", got.itemArgs)
			}
			if len(got.deltas) != 0 {
				t.Fatalf("没有参数不该发增量：%q", got.deltas)
			}
		})
	}
}
