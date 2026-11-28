package core

import (
	"bytes"
	"encoding/json"
)

// maxEvents 是一次尝试最多记几条消息的种类（日志和请求记录的 Events，查 502 用）。
const maxEvents = 24

// noteEvent 记下这次尝试收到的一条消息的种类（最多 maxEvents 条）。
func (c *call[M, E]) noteEvent(frame []byte, ws bool) {
	if len(c.events) < maxEvents {
		c.events = append(c.events, eventType(frame, ws))
	}
}

// eventType 是一条消息的种类，只记种类、不记内容，最长 64 字：
//   - WebSocket：消息是 JSON 对象时取顶层的 type（例 response.created）。
//   - SSE：取 event: 行的名字；没有 event: 行时取 data: 里 JSON 顶层的 type。
//   - 一次回完的正文（整个正文是一个事件）：JSON 顶层的 type（例 Claude 的 message）。
//
// 都取不到时是 -。
func eventType(frame []byte, ws bool) string {
	if ws {
		return jsonType(frame)
	}
	var data []byte
	for line := range bytes.SplitSeq(frame, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if v, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			if t := string(bytes.TrimSpace(v)); t != "" {
				return clip(t, 64)
			}
		}
		if v, ok := bytes.CutPrefix(line, []byte("data:")); ok && data == nil {
			data = bytes.TrimSpace(v)
		}
	}
	if data != nil {
		return jsonType(data)
	}
	return jsonType(frame)
}

// jsonType 是 JSON 对象顶层的 type 字段；不是 JSON 对象、没有 type 时是 -。
func jsonType(b []byte) string {
	var v struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(b, &v) != nil || v.Type == "" {
		return "-"
	}
	return clip(v.Type, 64)
}
