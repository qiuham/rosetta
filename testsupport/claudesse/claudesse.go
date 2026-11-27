// Package claudesse 严格检查 claude 格式的流式回复（Messages 的 SSE）。验收测试用。
//
// 它不用 rosetta 自己的 SSE 解析和 claude 格式包，按 Anthropic 文档写的流程独立检查：
//
//	message_start → (content_block_start → content_block_delta* → content_block_stop)* →
//	message_delta → message_stop
//
// ping 可以出现在 message_start 之后、message_stop 之前的任何位置。error 事件只能是最后一个。
// 任何不认识的事件名、块种类、增量种类、多出来的字段，都算不合法。
package claudesse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Event 是一条 SSE 事件。
type Event struct {
	Name string
	Data []byte
}

// Parse 把 SSE 字节切成事件。严格：每条事件恰好一行 event: 和一行 data:，以空行结束。
func Parse(b []byte) ([]Event, error) {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	if s != "" && !strings.HasSuffix(s, "\n\n") {
		return nil, errors.New("流没有以空行结束")
	}
	var out []Event
	for i, chunk := range strings.Split(strings.TrimSuffix(s, "\n\n"), "\n\n") {
		if chunk == "" {
			continue
		}
		lines := strings.Split(chunk, "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "event: ") || !strings.HasPrefix(lines[1], "data: ") {
			return nil, fmt.Errorf("第 %d 条事件不是 event: 加 data: 两行：%q", i, short(chunk))
		}
		out = append(out, Event{Name: strings.TrimPrefix(lines[0], "event: "), Data: []byte(strings.TrimPrefix(lines[1], "data: "))})
	}
	return out, nil
}

// Block 是拼回来的一个内容块。
type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  *string         `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
}

// Message 是拼回来的整条回复。Err 不为空表示流以 error 事件结束。
type Message struct {
	ID         string
	Model      string
	Content    []Block
	StopReason string
	Err        map[string]any
	Pings      int
}

// Validate 检查事件序列，合法时返回拼好的回复。
func Validate(evs []Event) (*Message, error) {
	v := &validator{msg: &Message{}, open: -1}
	for i, ev := range evs {
		if v.done {
			return nil, fmt.Errorf("第 %d 条 %s：流已经结束，后面不能再有事件", i, ev.Name)
		}
		if err := v.one(ev); err != nil {
			return nil, fmt.Errorf("第 %d 条 %s：%w", i, ev.Name, err)
		}
	}
	if !v.done {
		return nil, errors.New("流没有以 message_stop 或 error 结束")
	}
	return v.msg, nil
}

type validator struct {
	msg      *Message
	started  bool
	delta    bool // message_delta 来过
	done     bool
	open     int // 开着的块序号，-1 表示没有
	args     strings.Builder
	sigSeen  bool
	hasTools bool
}

func (v *validator) one(ev Event) error {
	var m map[string]any
	if err := strictJSON(ev.Data, &m); err != nil {
		return err
	}
	if m["type"] != ev.Name {
		return fmt.Errorf("data.type 是 %v，和事件名不同", m["type"])
	}
	if ev.Name == "error" {
		return v.errorEvent(m)
	}
	if !v.started && ev.Name != "message_start" {
		return errors.New("第一条事件必须是 message_start")
	}
	switch ev.Name {
	case "message_start":
		return v.start(m)
	case "ping":
		v.msg.Pings++
		return keys(m, "type")
	case "content_block_start":
		return v.blockStart(m)
	case "content_block_delta":
		return v.blockDelta(m)
	case "content_block_stop":
		return v.blockStop(m)
	case "message_delta":
		return v.messageDelta(m)
	case "message_stop":
		return v.messageStop(m)
	}
	return errors.New("不认识的事件名")
}

func (v *validator) errorEvent(m map[string]any) error {
	e, ok := m["error"].(map[string]any)
	if !ok || !isString(e["type"]) || !isString(e["message"]) {
		return errors.New("error 事件要有 error.type 和 error.message")
	}
	v.msg.Err, v.done = e, true
	return keys(m, "type", "error")
}

func (v *validator) start(m map[string]any) error {
	if v.started {
		return errors.New("message_start 出现了两次")
	}
	v.started = true
	msg, ok := m["message"].(map[string]any)
	if !ok {
		return errors.New("没有 message 对象")
	}
	if err := keys(msg, "id", "type", "role", "model", "content", "stop_reason", "stop_sequence", "usage"); err != nil {
		return err
	}
	c, ok := msg["content"].([]any)
	switch {
	case msg["type"] != "message" || msg["role"] != "assistant":
		return errors.New("message.type 要是 message、role 要是 assistant")
	case !nonEmpty(msg["id"]) || !nonEmpty(msg["model"]):
		return errors.New("message.id、message.model 要是非空字符串")
	case !ok || len(c) != 0:
		return errors.New("message.content 要是空数组")
	case msg["stop_reason"] != nil:
		return errors.New("message_start 里 stop_reason 要是 null")
	}
	v.msg.ID, v.msg.Model = msg["id"].(string), msg["model"].(string)
	return usage(msg["usage"], true)
}

// usage 查用量对象：output_tokens 必须有；input 为真时 input_tokens 也必须有。数都是非负整数。
func usage(u any, input bool) error {
	m, ok := u.(map[string]any)
	if !ok {
		return errors.New("没有 usage 对象")
	}
	need := []string{"output_tokens"}
	if input {
		need = append(need, "input_tokens")
	}
	for _, k := range need {
		if _, ok := m[k]; !ok {
			return fmt.Errorf("usage 缺 %s", k)
		}
	}
	for k, x := range m {
		if x == nil {
			continue
		}
		if n, ok := x.(float64); (!ok || n < 0 || n != float64(int64(n))) && k != "server_tool_use" && k != "service_tier" && k != "cache_creation" {
			return fmt.Errorf("usage.%s 不是非负整数：%v", k, x)
		}
	}
	return nil
}

func (v *validator) blockStart(m map[string]any) error {
	if v.open >= 0 {
		return fmt.Errorf("块 %d 还没结束就开了新块", v.open)
	}
	if v.delta {
		return errors.New("message_delta 之后不能再开块")
	}
	if idx, ok := index(m); !ok || idx != len(v.msg.Content) {
		return fmt.Errorf("index 要是 %d，实际 %v", len(v.msg.Content), m["index"])
	}
	if err := keys(m, "type", "index", "content_block"); err != nil {
		return err
	}
	cb, ok := m["content_block"].(map[string]any)
	if !ok {
		return errors.New("没有 content_block 对象")
	}
	b, err := newBlock(cb)
	if err != nil {
		return err
	}
	v.hasTools = v.hasTools || b.Type == "tool_use"
	v.msg.Content = append(v.msg.Content, b)
	v.open = len(v.msg.Content) - 1
	v.args.Reset()
	v.sigSeen = false
	return nil
}

// newBlock 查 content_block_start 里的块：内容字段都要是空的，后面靠增量补。
func newBlock(cb map[string]any) (Block, error) {
	b := Block{}
	b.Type, _ = cb["type"].(string)
	switch b.Type {
	case "text":
		if cb["text"] != "" {
			return b, errors.New("text 块开头的 text 要是空串")
		}
		return b, keys(cb, "type", "text")
	case "thinking":
		if cb["thinking"] != "" || (cb["signature"] != nil && cb["signature"] != "") {
			return b, errors.New("thinking 块开头的 thinking、signature 要是空串")
		}
		empty := ""
		b.Thinking = &empty
		return b, keys(cb, "type", "thinking", "signature")
	case "redacted_thinking":
		b.Data, _ = cb["data"].(string)
		if b.Data == "" {
			return b, errors.New("redacted_thinking 块要有 data")
		}
		return b, keys(cb, "type", "data")
	case "tool_use":
		in, ok := cb["input"].(map[string]any)
		if !nonEmpty(cb["id"]) || !nonEmpty(cb["name"]) || !ok || len(in) != 0 {
			return b, errors.New("tool_use 块要有非空的 id、name，input 是空对象")
		}
		b.ID, b.Name = cb["id"].(string), cb["name"].(string)
		return b, keys(cb, "type", "id", "name", "input")
	}
	return b, fmt.Errorf("不认识的块种类 %q", b.Type)
}

func (v *validator) blockDelta(m map[string]any) error {
	if idx, ok := index(m); !ok || idx != v.open || v.open < 0 {
		return fmt.Errorf("index %v 不是开着的块 %d", m["index"], v.open)
	}
	if err := keys(m, "type", "index", "delta"); err != nil {
		return err
	}
	d, ok := m["delta"].(map[string]any)
	if !ok {
		return errors.New("没有 delta 对象")
	}
	b := &v.msg.Content[v.open]
	typ, _ := d["type"].(string)
	field := deltaField(b.Type, typ)
	if field == "" {
		return fmt.Errorf("%s 块不能有 %s 增量", b.Type, typ)
	}
	s, ok := d[field].(string)
	if !ok {
		return fmt.Errorf("%s 的 %s 要是字符串", typ, field)
	}
	if err := keys(d, "type", field); err != nil {
		return err
	}
	return v.apply(b, typ, s)
}

// deltaField 返回块种类允许的增量种类对应的字段名。不允许时返回空串。
func deltaField(block, delta string) string {
	switch {
	case block == "text" && delta == "text_delta":
		return "text"
	case block == "thinking" && delta == "thinking_delta":
		return "thinking"
	case block == "thinking" && delta == "signature_delta":
		return "signature"
	case block == "tool_use" && delta == "input_json_delta":
		return "partial_json"
	}
	return ""
}

func (v *validator) apply(b *Block, typ, s string) error {
	switch typ {
	case "text_delta":
		b.Text += s
	case "thinking_delta":
		if v.sigSeen {
			return errors.New("signature_delta 之后不能再有 thinking_delta")
		}
		*b.Thinking += s
	case "signature_delta":
		if v.sigSeen || s == "" {
			return errors.New("signature_delta 只能有一次，且不能为空")
		}
		v.sigSeen, b.Signature = true, s
	case "input_json_delta":
		v.args.WriteString(s)
	}
	return nil
}

func (v *validator) blockStop(m map[string]any) error {
	if idx, ok := index(m); !ok || idx != v.open || v.open < 0 {
		return fmt.Errorf("index %v 不是开着的块 %d", m["index"], v.open)
	}
	if err := keys(m, "type", "index"); err != nil {
		return err
	}
	b := &v.msg.Content[v.open]
	v.open = -1
	switch b.Type {
	case "thinking":
		if b.Signature == "" {
			return errors.New("thinking 块结束时没有签名，客户端下一轮带不回去")
		}
	case "tool_use":
		args := v.args.String()
		if args == "" {
			args = "{}"
		}
		var obj map[string]any
		if err := strictJSON([]byte(args), &obj); err != nil {
			return fmt.Errorf("工具参数拼起来不是 JSON 对象：%w", err)
		}
		b.Input = json.RawMessage(args)
	}
	return nil
}

var stopReasons = map[string]bool{"end_turn": true, "max_tokens": true, "stop_sequence": true,
	"tool_use": true, "pause_turn": true, "refusal": true, "model_context_window_exceeded": true}

func (v *validator) messageDelta(m map[string]any) error {
	switch {
	case v.open >= 0:
		return fmt.Errorf("块 %d 还没结束", v.open)
	case v.delta:
		return errors.New("message_delta 出现了两次")
	}
	v.delta = true
	if err := keys(m, "type", "delta", "usage"); err != nil {
		return err
	}
	d, ok := m["delta"].(map[string]any)
	if !ok {
		return errors.New("没有 delta 对象")
	}
	sr, _ := d["stop_reason"].(string)
	if !stopReasons[sr] {
		return fmt.Errorf("stop_reason %v 不合法", d["stop_reason"])
	}
	if ss := d["stop_sequence"]; ss != nil && !isString(ss) {
		return errors.New("stop_sequence 要是 null 或字符串")
	}
	if (sr == "tool_use") != v.hasTools {
		return fmt.Errorf("stop_reason 是 %s，但有没有 tool_use 块：%v", sr, v.hasTools)
	}
	v.msg.StopReason = sr
	if err := keys(d, "stop_reason", "stop_sequence"); err != nil {
		return err
	}
	return usage(m["usage"], false)
}

func (v *validator) messageStop(m map[string]any) error {
	if !v.delta {
		return errors.New("message_stop 之前要有 message_delta")
	}
	v.done = true
	return keys(m, "type")
}

// strictJSON 解一个 JSON 对象，后面不能有多余的字节。
func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("data 不是 JSON 对象：%w", err)
	}
	if dec.More() {
		return errors.New("data 后面有多余的内容")
	}
	return nil
}

// keys 查对象只有允许的键。
func keys(m map[string]any, allowed ...string) error {
	for k := range m {
		ok := false
		for _, a := range allowed {
			ok = ok || k == a
		}
		if !ok {
			return fmt.Errorf("多出来的字段 %q", k)
		}
	}
	return nil
}

func index(m map[string]any) (int, bool) {
	f, ok := m["index"].(float64)
	return int(f), ok && f == float64(int(f))
}

func isString(v any) bool { _, ok := v.(string); return ok }

func nonEmpty(v any) bool { s, ok := v.(string); return ok && s != "" }

func short(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}
