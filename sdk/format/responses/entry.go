package responses

import (
	"bytes"
	"errors"
	"fmt"

	"rosetta/sdk/convert"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// 本文件是不建中间格式的部分：peek、会话标识候选、流里的错误事件。
// 入口路由是 POST /v1/responses（OpenAI Responses，pi、Codex 命令行发的）。

// errPrevious 是请求带 previous_response_id 时回的错：rosetta 不存回复，接不上上一轮（设计稿 9.7）。
var errPrevious = errors.New("rosetta 不支持 previous_response_id，请发完整对话")

// requestInfo 是 peek 读出的东西。
type requestInfo struct {
	Model        string
	Stream       bool
	Effort       string // reasoning.effort
	SessionCands map[string]string
}

// peek 只读 model、stream 和会话标识候选。带 previous_response_id（不是 null）回错。
func (Codec) peek(body jsonv.Body, h convert.Header) (requestInfo, error) {
	n, err := topObject(body)
	if err != nil {
		return requestInfo{}, err
	}
	model, err := requestModel(n)
	if err != nil {
		return requestInfo{}, err
	}
	stream, err := optBool(n, "stream")
	if err != nil {
		return requestInfo{}, err
	}
	return requestInfo{Model: model, Stream: stream, Effort: StrField(n.Get("reasoning"), "effort"), SessionCands: sessionCands(n, h)}, nil
}

// topObject 取请求体的 JSON 对象。不是 JSON 对象时回错，错误文字给客户端看。
func topObject(body jsonv.Body) (*jsonv.Node, error) {
	if body.JSON == nil {
		t := bytes.TrimLeft(body.Raw, " \t\r\n")
		if len(t) == 0 || t[0] != '{' {
			return nil, errors.New("请求体应该是 JSON 对象")
		}
		_, err := jsonv.Parse(body.Raw)
		return nil, fmt.Errorf("请求体不是合法的 JSON：%v", err)
	}
	if body.JSON.Kind() != jsonv.KindObject {
		return nil, errors.New("请求体应该是 JSON 对象")
	}
	return body.JSON, nil
}

// requestModel 读 model，并拒掉 previous_response_id。
func requestModel(n *jsonv.Node) (string, error) {
	if p := n.Get("previous_response_id"); p != nil && p.Kind() != jsonv.KindNull {
		return "", errPrevious
	}
	m := n.Get("model")
	if m == nil || m.Kind() != jsonv.KindString || m.Str() == "" {
		return "", errors.New("请求缺少 model")
	}
	return m.Str(), nil
}

// optBool 读一个可以不写的布尔字段；写了但不是布尔回错。
func optBool(n *jsonv.Node, k string) (bool, error) {
	v := n.Get(k)
	switch {
	case v == nil || v.Kind() == jsonv.KindNull:
		return false, nil
	case v.Kind() != jsonv.KindBool:
		return false, fmt.Errorf("请求.%s 应该是布尔值", k)
	}
	return v.Bool(), nil
}

// SessionOrder 是会话标识候选名的顺序，取第一个有值的。照 sub2api openai_gateway_scheduling.go 第 31 到 39、147 到 184 行的先后。
func (Codec) SessionOrder() []string {
	return []string{"header.session_id", "header.conversation_id", "header.x-session-affinity", "body.prompt_cache_key"}
}

// sessionHeaders 是会话标识候选名和它认的请求头，按先后取第一个有值的。
// session_id 也认 session-id；x-session-affinity 也认 OpenCode 的 x-session-id、x-opencode-session（同 sub2api）。
var sessionHeaders = []struct {
	name    string
	headers []string
}{
	{"header.session_id", []string{"Session_id", "Session-Id"}},
	{"header.conversation_id", []string{"Conversation_id"}},
	{"header.x-session-affinity", []string{"X-Session-Affinity", "X-Session-Id", "X-Opencode-Session"}},
}

// sessionCands 读会话标识候选：几个请求头和 body.prompt_cache_key。
func sessionCands(n *jsonv.Node, h convert.Header) map[string]string {
	var c map[string]string
	put := func(k, v string) {
		if c == nil {
			c = map[string]string{}
		}
		c[k] = v
	}
	for _, s := range sessionHeaders {
		for _, hn := range s.headers {
			if v := h.Get(hn); v != "" {
				put(s.name, v)
				break
			}
		}
	}
	if v := StrField(n, "prompt_cache_key"); v != "" {
		put("body.prompt_cache_key", v)
	}
	return c
}

// ErrorEvent：直接转发时，写过内容以后 rosetta 自己产生的错误写成 response.failed 事件。
// Codex 命令行这类严格的客户端只认 response.completed、failed、incomplete 当结束事件，
// 通用的 error 事件会让它报“流没结束就断了”（sub2api handler/stream_error_event.go 第 47 到 58 行）。
// 这时不知道上游给的回复编号，id 写空串。
func (Codec) ErrorEvent(e ir.ErrorInfo) *sse.Event {
	b := append(make([]byte, 0, 192+len(e.Message)), `{"type":"response.failed","sequence_number":0,"response":{"id":"","object":"response","created_at":0,"status":"failed","output":[],"error":`...)
	b = appendFailedError(b, e)
	b = append(b, "}}"...)
	return &sse.Event{Name: "response.failed", Data: jsonv.ParseBodyTrusted(b)}
}
