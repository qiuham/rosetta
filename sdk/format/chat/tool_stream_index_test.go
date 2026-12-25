package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"rosetta/sdk/llm/ir"
)

// 按事件顺序取工具调用块，检查 start/delta/stop 的 index 对得上、没有重开或漏停。
type gotToolCall struct {
	index int
	id    string
	name  string
	args  strings.Builder
}

func toolBlocks(t *testing.T, evs []ir.Event) []*gotToolCall {
	t.Helper()
	byIndex := map[int]*gotToolCall{}
	var out []*gotToolCall
	stopped := map[int]bool{}
	for _, e := range evs {
		switch e.Kind {
		case ir.EvBlockStart:
			if e.Block.Kind != ir.KindToolUse {
				continue
			}
			if _, dup := byIndex[e.Index]; dup {
				t.Fatalf("块 index %d 开了两次", e.Index)
			}
			c := &gotToolCall{index: e.Index, id: e.Block.ToolUse.ID, name: e.Block.ToolUse.Name}
			byIndex[e.Index] = c
			out = append(out, c)
		case ir.EvBlockDelta:
			if e.Delta.ArgsJSON == "" {
				continue
			}
			c := byIndex[e.Index]
			if c == nil {
				t.Fatalf("块 %d 还没开始就来了参数增量", e.Index)
			}
			if stopped[e.Index] {
				t.Fatalf("块 %d 已经结束还来参数增量", e.Index)
			}
			c.args.WriteString(e.Delta.ArgsJSON)
		case ir.EvBlockStop:
			if byIndex[e.Index] != nil {
				if stopped[e.Index] {
					t.Fatalf("块 %d 结束了两次", e.Index)
				}
				stopped[e.Index] = true
			}
		}
	}
	for _, c := range out {
		if !stopped[c.index] {
			t.Fatalf("工具调用块 %d（%s）没有结束", c.index, c.id)
		}
	}
	return out
}

func checkToolBlocks(t *testing.T, evs []ir.Event, want []struct{ id, name, args string }) {
	t.Helper()
	got := toolBlocks(t, evs)
	if len(got) != len(want) {
		t.Fatalf("工具调用数量 %d，要 %d：%+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.id != w.id || g.name != w.name {
			t.Errorf("第 %d 个调用是 %s/%s，要 %s/%s", i, g.name, g.id, w.name, w.id)
		}
		raw := g.args.String()
		if raw != w.args {
			t.Errorf("%s 的参数是 %q，要 %q", w.id, raw, w.args)
		}
		if !json.Valid([]byte(raw)) {
			t.Errorf("%s 的参数不是合法 JSON：%q", w.id, raw)
		}
	}
}

func chunk(tail string) string {
	return data(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1795491000,"model":"m","choices":[` + tail + `]}`)
}

// Google AI Studio 的 OpenAI 兼容端点流式返回并行工具调用时不带 index：
// 每个调用整段到达、带自己的 id。不能当成 index=0 拼成一个调用。
func TestStreamParallelToolCallsWithoutIndexStaySeparate(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"role":"assistant","tool_calls":[{"id":"call_a","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":\"ls /tmp\"}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"id":"call_b","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":\"date\"}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"tool_calls"}`) + data("[DONE]")
	evs, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if !ok {
		t.Fatal("流应当完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{
		{"call_a", "exec_command", `{"cmd":"ls /tmp"}`},
		{"call_b", "exec_command", `{"cmd":"date"}`},
	})
}

// 不带 index、只在第一片带 id（或重复同一个 id）时，后面的片段仍归到同一个调用。
func TestStreamToolCallFragmentsWithoutIndexContinueLastCall(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"role":"assistant","tool_calls":[{"id":"call_a","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"function":{"arguments":"\"ls /tmp\""}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"id":"call_a","function":{"arguments":"}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"tool_calls"}`) + data("[DONE]")
	evs, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if !ok {
		t.Fatal("流应当完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{{"call_a", "exec_command", `{"cmd":"ls /tmp"}`}})
}

// 带 index 的并行调用交错到达：两个调用都完整保留，回到 index=0 的后缀不能丢。
// 只靠 finish_reason 收尾、没有 [DONE] 也要补出完整块。
func TestStreamIndexedParallelToolCallsInterleaved(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":\"date\"}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls\"}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"tool_calls"}`)
	evs, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if !ok {
		t.Fatal("见过 finish_reason 应当算完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{
		{"call_a", "exec_command", `{"cmd":"ls"}`},
		{"call_b", "exec_command", `{"cmd":"date"}`},
	})
}

// 同一调用第一片带 index，续片只带 id（没有 index），仍要合并成一个调用。
func TestStreamToolCallIndexAndIDAlias(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"exec","arguments":"{\"cmd\":"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"id":"call_a","function":{"arguments":"\"ls\"}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"tool_calls"}`)
	evs, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if !ok {
		t.Fatal("流应当完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{{"call_a", "exec", `{"cmd":"ls"}`}})
}

// 没有 index 也没有 id 的续片，接到最近收到片段的调用上：A、B、A、匿名续片应归 A。
func TestStreamAnonymousFragmentContinuesMostRecentCall(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"fa","arguments":"{\"a\":"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"fb","arguments":"{\"b\":1}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"arguments":"\"x\""}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"function":{"arguments":"}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"tool_calls"}`)
	evs, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if !ok {
		t.Fatal("流应当完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{
		{"call_a", "fa", `{"a":"x"}`},
		{"call_b", "fb", `{"b":1}`},
	})
}

// 工具参数中间穿插文字时，前后片段都不能丢。
func TestStreamToolFragmentsSurviveTextInterleave(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"fa","arguments":"{\"a\":"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"fb","arguments":"{\"b\":"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"content":"中间文字"},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"arguments":"1}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","function":{"arguments":"2}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"tool_calls"}`) + data("[DONE]")
	evs, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if !ok {
		t.Fatal("流应当完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{
		{"call_a", "fa", `{"a":1}`},
		{"call_b", "fb", `{"b":2}`},
	})
	text := ""
	for _, e := range evs {
		if e.Kind == ir.EvBlockDelta {
			text += e.Delta.Text
		}
	}
	if text != "中间文字" {
		t.Fatalf("文字丢了：%q", text)
	}
}

// name、id 比参数晚到：最后补发的块要带完整工具名和 id。
func TestStreamToolCallLateMetadata(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"short_n","arguments":"\"x\"}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"tool_calls"}`)
	evs, ok := feed(t, newDecoder(&ir.Request{ToolNames: map[string]string{"short_n": "long_name"}}), stream)
	if !ok {
		t.Fatal("流应当完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{{"call_a", "long_name", `{"q":"x"}`}})
}

// index 和 id 分别先出现、后来才关联：三片要合并成一个调用，不能留下两个重复 ID。
func TestStreamToolCallDelayedIndexIDMerge(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"x\":"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"id":"call_a","function":{"name":"exec","arguments":"1"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"arguments":"}"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"tool_calls"}`)
	evs, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if !ok {
		t.Fatal("流应当完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{{"call_a", "exec", `{"x":1}`}})
}

// 部分兼容网关中间块写 finish_reason:""，不能当成结束；后面的参数片段仍要收进来。
func TestStreamEmptyFinishReasonNotEnd(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"exec","arguments":"{\"a\":"}}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":""}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"tool_calls"}`)
	evs, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if !ok {
		t.Fatal("流应当完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{{"call_a", "exec", `{"a":1}`}})
}

// 空 finish_reason 后直接断流：不能把截断流当完整。
func TestStreamEmptyFinishReasonAloneStaysIncomplete(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"content":"a"},"finish_reason":""}`)
	_, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if ok {
		t.Fatal("只有空 finish_reason 的流应当算不完整")
	}
}

// 空壳 tool_calls 不造出空工具调用，也不把停止原因改成 tool_use。
func TestStreamEmptyToolCallShellIgnored(t *testing.T) {
	stream := chunk(`{"index":0,"delta":{"tool_calls":[{}]},"finish_reason":null}`) +
		chunk(`{"index":0,"delta":{},"finish_reason":"stop"}`) + data("[DONE]")
	evs, ok := feed(t, newDecoder(&ir.Request{}), stream)
	if !ok {
		t.Fatal("流应当完整")
	}
	if got := toolBlocks(t, evs); len(got) != 0 {
		t.Fatalf("空壳不应产出工具块：%+v", got)
	}
	for _, e := range evs {
		if e.Kind == ir.EvMessageDelta && e.Stop != ir.StopEndTurn {
			t.Fatalf("停止原因被改成 %q", e.Stop)
		}
	}
}

// 非流式整个回复里多个无 index 的并行工具调用也要分开保留。
func TestWholeParallelToolCallsWithoutIndex(t *testing.T) {
	raw := `{"id":"chatcmpl-2","object":"chat.completion","created":1795491000,"model":"m","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"call_a","type":"function","function":{"name":"fa","arguments":"{\"a\":1}"}},{"id":"call_b","type":"function","function":{"name":"fb","arguments":"{\"b\":2}"}}]},"finish_reason":"tool_calls"}]}`
	evs, ok := feed(t, newDecoder(&ir.Request{}), data(raw))
	if !ok {
		t.Fatal("非流式回复应当完整")
	}
	checkToolBlocks(t, evs, []struct{ id, name, args string }{
		{"call_a", "fa", `{"a":1}`},
		{"call_b", "fb", `{"b":2}`},
	})
}
