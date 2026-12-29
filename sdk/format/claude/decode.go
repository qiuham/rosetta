package claude

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"rosetta/sdk/convert"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
)

// 顶层：claude 格式懂、中间格式没有的字段，进 Ext[claude].Known。其余不认识的进 Unknown。
// diagnostics 不在 Anthropic 文档里，但 Claude Code 每个请求都带，所以算认识。
var topKnown = set("metadata", "context_management", "speed", "service_tier", "container",
	"mcp_servers", "top_k", "diagnostics", "inference_geo")

// 各种块里 claude 格式懂、中间格式没有的字段。
var (
	textKnown    = set("cache_control", "citations")
	mediaKnown   = set("cache_control", "title", "context", "citations")
	toolUseKnown = set("cache_control", "caller")
	resultKnown  = set("cache_control")
	toolKnown    = set("cache_control", "defer_loading", "strict", "eager_input_streaming", "input_examples", "allowed_callers")
)

// 报错位置的几个起点。
var (
	atBody     = &at{name: "请求体"}
	atReq      = &at{name: "请求"}
	atMessages = &at{name: "messages"}
	atSystem   = &at{name: "system"}
	atTools    = &at{name: "tools"}
)

// DecodeRequest 见 codec.Entry。会话标识候选：metadata.user_id.session_id、header.x-claude-code-session-id、
// header.x-session-affinity（docs/host.md 6.3）。
// 返回的错误是客户端的错（回 400），文字给客户端看。
//
// 直接读 server 解析好的树（docs/host.md 17.4）：文字引用原文（ir.StrOf），原样搬的值切原始字节（rawOf），
// 只解码要判断的字段。
func (Codec) DecodeRequest(body jsonv.Body, h convert.Header) (*ir.Request, error) {
	if body.JSON == nil {
		return nil, notJSON(body.Raw)
	}
	f, err := asObj(body.JSON, atBody)
	if err != nil {
		return nil, err
	}
	r := &ir.Request{}
	e := &extb{}
	if err := decodeTop(r, &f, e); err != nil {
		return nil, err
	}
	r.SessionCands = sessionCands(f.get("metadata"), h)
	e.rest(&f, topKnown, "")
	r.Ext = e.ext()
	return r, nil
}

// notJSON 是请求体不是 JSON 时的错误：像对象但解析不了的报语法错，其余报“应该是 JSON 对象”。
func notJSON(b []byte) error {
	t := bytes.TrimLeft(b, " \t\r\n")
	if len(t) == 0 || t[0] != '{' {
		return fmt.Errorf("%s 应该是 JSON 对象", atBody.String())
	}
	_, err := jsonv.Parse(b)
	return fmt.Errorf("%s 不是合法的 JSON：%v", atBody.String(), err)
}

// decodeTop 读顶层字段。
func decodeTop(r *ir.Request, f *fields, e *extb) error {
	model, ok, err := f.str("model", atReq)
	if err != nil {
		return err
	}
	if !ok || model == "" {
		return errors.New("请求缺少 model")
	}
	r.Model = model
	mv := f.take("messages")
	if mv == nil {
		return errors.New("请求缺少 messages")
	}
	if r.Messages, err = decodeMessages(mv); err != nil {
		return err
	}
	if v := f.take("system"); v != nil {
		if r.System, err = decodeContent(v, atSystem, e, "system"); err != nil {
			return err
		}
	}
	if v := f.take("tools"); v != nil {
		if r.Tools, err = decodeTools(v); err != nil {
			return err
		}
	}
	for _, step := range []func(*ir.Request, *fields, *extb) error{decodeToolChoice, decodeThinking, decodeOutputConfig, decodeSampling} {
		if err := step(r, f, e); err != nil {
			return err
		}
	}
	return nil
}

// decodeContent 读字符串或块数组。字符串变成一个 text 块，写法记进 Shape[key]。
func decodeContent(v *jsonv.Node, where *at, e *extb, key string) ([]ir.Block, error) {
	if v.Kind() == jsonv.KindString {
		e.shape(key, "string")
		return []ir.Block{{Kind: ir.KindText, Text: ir.StrOf(v)}}, nil
	}
	if err := arr(v, where); err != nil {
		return nil, err
	}
	e.shape(key, "array")
	n := v.Len()
	out := make([]ir.Block, 0, n)
	for i := range n {
		w := at{up: where, idx: i}
		d, err := decodeBlock(v.Index(i), &w)
		if err != nil {
			return nil, err
		}
		out = append(out, d.Block)
	}
	return out, nil
}

func decodeMessages(v *jsonv.Node) ([]ir.Message, error) {
	if err := arr(v, atMessages); err != nil {
		return nil, err
	}
	n := v.Len()
	out := make([]ir.Message, n)
	for i := range n {
		where := at{up: atMessages, idx: i}
		if err := decodeMessage(&out[i], v.Index(i), &where); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func decodeMessage(m *ir.Message, v *jsonv.Node, where *at) error {
	f, err := asObj(v, where)
	if err != nil {
		return err
	}
	role, _, err := f.str("role", where)
	if err != nil {
		return err
	}
	switch ir.Role(role) {
	case ir.RoleUser, ir.RoleAssistant, ir.RoleSystem:
	default:
		return fmt.Errorf("%s.role 不认识：%q", where.String(), role)
	}
	m.Role = ir.Role(role)
	e := &extb{}
	cv := f.take("content")
	if cv == nil {
		return fmt.Errorf("%s 缺少 content", where.String())
	}
	cw := at{up: where, name: "content"}
	if m.Blocks, err = decodeMessageContent(cv, &cw, e); err != nil {
		return err
	}
	e.rest(&f, nil, "")
	m.Ext = e.ext()
	return nil
}

// decodeMessageContent 读消息内容，再把“只有签名的思考块”挂到它指的块上（docs/host.md 第八节）。
func decodeMessageContent(v *jsonv.Node, where *at, e *extb) ([]ir.Block, error) {
	if v.Kind() == jsonv.KindString {
		return decodeContent(v, where, e, "content")
	}
	if err := arr(v, where); err != nil {
		return nil, err
	}
	e.shape("content", "array")
	n := v.Len()
	out := make([]ir.Block, n)
	var sigs []sigInfo // 只在遇到只有签名的思考块时才建
	for i := range n {
		w := at{up: where, idx: i}
		d, err := decodeBlock(v.Index(i), &w)
		if err != nil {
			return nil, err
		}
		out[i] = d.Block
		if d.sigOnly {
			if sigs == nil {
				sigs = make([]sigInfo, n)
			}
			sigs[i] = d.sigInfo
		}
	}
	if sigs == nil {
		return out, nil
	}
	return attachSigOnly(out, sigs), nil
}

// sessionCands 读会话标识候选。metadata.user_id 有两种写法：
// 新版是 JSON 字符串，取 session_id；老版是 user_<…>_account_<…>_session_<编号>，取最后一段。
func sessionCands(meta *jsonv.Node, h convert.Header) map[string]string {
	var c map[string]string
	put := func(k, v string) {
		if c == nil {
			c = map[string]string{}
		}
		c[k] = v
	}
	if uid := userID(meta); uid != "" {
		if sid, ok := sessionInUserID(uid); ok {
			if sid != "" {
				put("metadata.user_id.session_id", sid)
			}
		} else if i := strings.LastIndex(uid, "_session_"); i >= 0 && i+9 < len(uid) {
			put("metadata.user_id.session_id", uid[i+9:])
		}
	}
	if v := h.Get("X-Claude-Code-Session-Id"); v != "" {
		put("header.x-claude-code-session-id", v)
	}
	if v := h.Get("X-Session-Affinity"); v != "" {
		put("header.x-session-affinity", v)
	}
	return c
}

// userID 取 metadata.user_id。metadata 不是对象、user_id 不是字符串时返回空串（以前 json.Unmarshal 失败也是忽略）。
func userID(meta *jsonv.Node) string {
	if meta == nil || meta.Kind() != jsonv.KindObject {
		return ""
	}
	return meta.Get("user_id").Str()
}

// sessionInUserID 把 user_id 当 JSON 读 session_id。ok=false 表示它不是新版写法（不是对象，或 session_id 不是字符串）。
func sessionInUserID(uid string) (string, bool) {
	if !strings.HasPrefix(strings.TrimLeft(uid, " \t\r\n"), "{") {
		return "", strings.TrimSpace(uid) == "null"
	}
	n, err := jsonv.Parse([]byte(uid))
	if err != nil {
		return "", false
	}
	sid := n.Get("session_id")
	if sid == nil || sid.Kind() == jsonv.KindNull {
		return "", true
	}
	if sid.Kind() != jsonv.KindString {
		return "", false
	}
	return sid.Str(), true
}
