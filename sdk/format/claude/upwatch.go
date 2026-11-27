package claude

import (
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// watcher 读 Anthropic Messages 的流事件（https://platform.claude.com/docs/en/build-with-claude/streaming）
// 或整包的非流式回复。只认要看的：块开始（内容开了）、message_stop（流完整）、error（失败）、用量（顺路读 usage，
// 挂在 message_delta 或整包的 message_stop 上，读者按它交出 token 计量）。以前 codec/claude 的 WatchStream。
type watcher struct {
	done  bool        // 见过 message_stop，或认出了整包回复
	fail  *ir.Failure // 见过 error 事件或整包的错误体
	usage ir.Usage    // message_start、message_delta 的用量合起来（有值的字段覆盖）
}

// Feed 认一个事件。认不出的事件产出 EvRaw（原样转给客户端）。
func (w *watcher) Feed(ev *sse.Event) []ir.Event {
	out := w.events(ev)
	if len(out) == 0 {
		return []ir.Event{{Kind: ir.EvRaw}}
	}
	return out
}

// events 按事件名认事件；事件名为空时是整包的非流式回复，按报文体的 type 认。
func (w *watcher) events(ev *sse.Event) []ir.Event {
	data := ev.Data.JSON
	switch ev.Name {
	case "message_start":
		readUsage(data.Get("message").Get("usage"), &w.usage)
		return []ir.Event{{Kind: ir.EvMessageStart}}
	case "content_block_start":
		return []ir.Event{{Kind: ir.EvBlockStart, Block: &ir.Block{Kind: blockKind(data.Get("content_block").Get("type").Str())}}}
	case "content_block_delta":
		return []ir.Event{{Kind: ir.EvBlockDelta}}
	case "content_block_stop":
		return []ir.Event{{Kind: ir.EvBlockStop}}
	case "message_delta":
		readUsage(data.Get("usage"), &w.usage)
		return []ir.Event{{Kind: ir.EvMessageDelta, Usage: &w.usage}}
	case "message_stop":
		w.done = true
		return []ir.Event{{Kind: ir.EvMessageStop}}
	case "ping":
		return []ir.Event{{Kind: ir.EvPing}}
	case "error":
		return w.failed(ev)
	case "":
		return w.whole(ev)
	}
	return nil
}

// whole 认整包回复：{"type":"message",…} 或 {"type":"error",…}。
func (w *watcher) whole(ev *sse.Event) []ir.Event {
	data := ev.Data.JSON
	switch data.Get("type").Str() {
	case "message":
		w.done = true
		out := []ir.Event{{Kind: ir.EvMessageStart}}
		if data.Get("content").Len() > 0 {
			out = append(out, ir.Event{Kind: ir.EvBlockStart, Block: &ir.Block{Kind: blockKind(data.Get("content").Index(0).Get("type").Str())}})
		}
		stop := ir.Event{Kind: ir.EvMessageStop}
		if u := data.Get("usage"); u != nil {
			readUsage(u, &w.usage)
			stop.Usage = &w.usage
		}
		return append(out, stop)
	case "error":
		return w.failed(ev)
	}
	return nil
}

// failed 记下错误：{"type":"error","error":{"type":"overloaded_error","message":"…"}}。
// 状态码按错误类型推断（overloaded_error 是 529）；报文体就是上游原文。
func (w *watcher) failed(ev *sse.Event) []ir.Event {
	e := ev.Data.JSON.Get("error")
	info := ir.ErrorInfo{Type: errTypeOf(e.Get("type").Str()), Message: e.Get("message").Str()}
	info.Status = errorStatus(info)
	w.fail = &ir.Failure{Status: info.Status, Body: ev.Data.Bytes()}
	return []ir.Event{{Kind: ir.EvError, Err: &info}}
}

// blockKind 是 Anthropic 内容块类型对应的中间格式块种类；只看有没有块，种类只给日志看。
func blockKind(t string) ir.BlockKind {
	switch t {
	case "text":
		return ir.KindText
	case "thinking", "redacted_thinking":
		return ir.KindThinking
	case "tool_use", "server_tool_use", "mcp_tool_use":
		return ir.KindToolUse
	}
	return ir.KindOpaque
}

// claudeErrTypes 是 Claude 错误类型到中间格式错误种类。
var claudeErrTypes = map[string]ir.ErrType{
	"invalid_request_error": ir.ErrInvalidRequest,
	"authentication_error":  ir.ErrAuth,
	"permission_error":      ir.ErrPermission,
	"not_found_error":       ir.ErrNotFound,
	"request_too_large":     ir.ErrTooLarge,
	"rate_limit_error":      ir.ErrRateLimit,
	"overloaded_error":      ir.ErrOverloaded,
	"api_error":             ir.ErrAPI,
}

// errTypeOf 是 Claude 错误类型对应的中间格式错误种类；不认识的算 api_error。
func errTypeOf(t string) ir.ErrType {
	if k, ok := claudeErrTypes[t]; ok {
		return k
	}
	return ir.ErrAPI
}
