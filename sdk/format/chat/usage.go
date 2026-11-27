package chat

import (
	"encoding/json"
	"strconv"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
)

// 用量和停止原因的两个方向都在这里定义（入口写、上游读）。
//
// chat 的用量（OpenAI 文档）：prompt_tokens 含缓存读的部分，prompt_tokens_details.cached_tokens 是缓存读；
// completion_tokens 含推理，completion_tokens_details.reasoning_tokens 是推理。
// DeepSeek 另写 prompt_cache_hit_tokens（缓存读）、prompt_cache_miss_tokens（没命中）；Kimi 写顶层 cached_tokens（推断，没核实）。
// 中间格式的 Input 不含缓存读写（ir.Usage）。chat 没有“缓存写入”，上游读时记 0；入口写时把缓存写入算进 prompt_tokens（照 CPA）。

// appendUsage 写 chat 的 usage 对象。nil 写全 0。
// 例子：{Input 8000, CacheRead 90000, CacheWrite 2000, Output 500, Reasoning 100} →
// {"prompt_tokens":100000,"completion_tokens":500,"total_tokens":100500,"prompt_tokens_details":{"cached_tokens":90000},
// "completion_tokens_details":{"reasoning_tokens":100}}。
func appendUsage(b []byte, u *ir.Usage) []byte {
	if u == nil {
		u = &ir.Usage{}
	}
	in := u.Input + u.CacheRead + u.CacheWrite
	b = append(b, `{"prompt_tokens":`...)
	b = strconv.AppendInt(b, int64(in), 10)
	b = append(b, `,"completion_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Output), 10)
	b = append(b, `,"total_tokens":`...)
	b = strconv.AppendInt(b, int64(in+u.Output), 10)
	b = append(b, `,"prompt_tokens_details":{"cached_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheRead), 10)
	b = append(b, `},"completion_tokens_details":{"reasoning_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Reasoning), 10)
	return append(b, "}}"...)
}

// readUsage 读上游的 usage 对象。不是对象时返回 nil。
// 未缓存输入 = prompt_cache_miss_tokens（DeepSeek 写了时），否则 prompt_tokens − 缓存读；
// 缓存读 = prompt_tokens_details.cached_tokens，没有时 prompt_cache_hit_tokens，再没有时顶层 cached_tokens。
func readUsage(n *jsonv.Node) *ir.Usage {
	if n == nil || n.Kind() != jsonv.KindObject {
		return nil
	}
	prompt, _ := intField(n, "prompt_tokens")
	read, ok := intField(n.Get("prompt_tokens_details"), "cached_tokens")
	if !ok {
		if read, ok = intField(n, "prompt_cache_hit_tokens"); !ok {
			read, _ = intField(n, "cached_tokens")
		}
	}
	in := prompt - read
	if miss, ok := intField(n, "prompt_cache_miss_tokens"); ok {
		in = miss
	}
	out, _ := intField(n, "completion_tokens")
	reason, _ := intField(n.Get("completion_tokens_details"), "reasoning_tokens")
	return &ir.Usage{Input: max(in, 0), CacheRead: read, Output: out, Reasoning: reason}
}

// intField 读对象 n 的整数字段。n 为 nil、没有、不是整数时 ok 为假。
func intField(n *jsonv.Node, k string) (int, bool) {
	if n == nil || n.Kind() != jsonv.KindObject {
		return 0, false
	}
	v := n.Get(k)
	if v == nil || v.Kind() != jsonv.KindNumber {
		return 0, false
	}
	x, err := strconv.Atoi(v.Num())
	return x, err == nil
}

// finishReason 是中间格式停止原因写成的 chat finish_reason（照 CPA mapAnthropicStopReasonToOpenAI）。ok 为假：中间格式的原因
// chat 表示不了，写成 stop，计入改写次数。
func finishReason(s ir.StopReason) (string, bool) {
	switch s {
	case ir.StopEndTurn, ir.StopSequence, ir.StopPauseTurn, "":
		return "stop", true
	case ir.StopToolUse:
		return "tool_calls", true
	case ir.StopMaxTokens, ir.StopContextExceeded:
		return "length", true
	case ir.StopRefusal:
		return "content_filter", true
	}
	return "stop", false
}

// stopReason 是上游的 finish_reason 读成的停止原因。tool 为真（这次回复里有工具调用）时 stop 也当 tool_use：
// 有的兼容接口有工具调用时也写 stop（推断，照 CPA openai_claude_response.go 的做法）。
func stopReason(fr string, tool bool) ir.StopReason {
	switch fr {
	case "tool_calls", "function_call":
		return ir.StopToolUse
	case "length":
		return ir.StopMaxTokens
	case "content_filter":
		return ir.StopRefusal
	case "stop", "":
		if tool {
			return ir.StopToolUse
		}
		return ir.StopEndTurn
	}
	return ir.StopOther
}

// ---- 拼 JSON 和读树的小函数 ----

// appendKey 写 `,"k":`；first 为真时不写逗号。k 是本包写死的键名，不用转义。
func appendKey(dst []byte, first bool, k string) []byte {
	if !first {
		dst = append(dst, ',')
	}
	dst = append(dst, '"')
	dst = append(dst, k...)
	return append(dst, '"', ':')
}

// appendStr 写 `,"k":"v"`。
func appendStr(dst []byte, k, v string) []byte {
	return jsonw.AppendQuoted(appendKey(dst, false, k), v)
}

// strField 读对象 n 的字符串字段；没有或不是字符串返回 ""。
func strField(n *jsonv.Node, k string) string {
	if n == nil || n.Kind() != jsonv.KindObject {
		return ""
	}
	if c := n.Get(k); c != nil && c.Kind() == jsonv.KindString {
		return c.Str()
	}
	return ""
}

// rawOf 返回节点的 JSON 字节：没改过的是原文，改过的重新写。
func rawOf(n *jsonv.Node) json.RawMessage {
	if n == nil {
		return nil
	}
	if r := n.Raw(); r != nil {
		return r
	}
	return n.Encode(nil)
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
