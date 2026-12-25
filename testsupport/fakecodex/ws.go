package fakecodex

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"rosetta/core"
)

// WebSocket（照真上游 Codex 0.180.0 的内置 provider，testdata/private/official/codex/0.180.0/exec-unset 的样本）：
// GET …/responses 升级。一条连接上：
//   - 预热帧（"generate":false）：回 response.created、response.completed（编号 resp_prewarm_N），不用排好的回复，不记请求。
//   - 别的 response.create：记一个请求（Header 是握手的头，Body 是这条消息），用排好的下一个回复：
//     200 时先回 codex.rate_limits（从回复头的 x-codex-primary-* 换来），再把每个事件的 data 当一条消息发；
//     不是 200 时回包着状态码的错误 {"type":"error","status":…,"error":{…},"headers":{…}}（照官方 responses_websocket.rs）。
//     200 且有 response.completed 时发完不关，接着收这条连接上的下一条消息（照真上游：交互式 Codex 一条连接发好几轮，
//     样本 tui-unset）；没有结束事件（测截断）、错误发完关连接；Hang 时等客户端断开。
//   - 排好的下一个回复是 401 或 426 时，握手就回对应的 HTTP 状态（401 令牌在握手时查；426 测整会话禁用 WebSocket），记一个没有请求体的请求；排空了时握手回 500。

// serveWS 处理一个 WebSocket 握手。
func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if len(s.replies) == 0 { // 排空了：握手就回 500（和 HTTP 时一样的回复）
		s.reqs = append(s.reqs, Recorded{Path: r.URL.Path, Header: r.Header.Clone()})
		s.mu.Unlock()
		http.Error(w, `{"error":{"message":"假服务的回复排空了"}}`, http.StatusInternalServerError)
		return
	}
	if st := s.replies[0].Status; st == http.StatusUnauthorized || st == http.StatusUpgradeRequired {
		rep := s.replies[0]
		s.replies = s.replies[1:]
		s.reqs = append(s.reqs, Recorded{Path: r.URL.Path, Header: r.Header.Clone()})
		s.mu.Unlock()
		s.write(w, r, rep)
		return
	}
	s.mu.Unlock()
	c, err := core.AcceptWebSocket(w, r, true, nil)
	if err != nil {
		return
	}
	defer func() { _ = c.Close() }()
	s.mu.Lock()
	s.wsConns++
	conn := s.wsConns
	s.mu.Unlock()
	for n := 1; ; n++ {
		_, p, err := c.ReadMessage()
		if err != nil {
			return
		}
		if bytes.Contains(p, []byte(`"generate":false`)) { // 预热帧（不整条解析：量性能时假服务少花时间）
			id := "resp_prewarm_" + strconv.Itoa(n)
			_ = c.WriteMessage(core.WSText, []byte(`{"type":"response.created","response":{"id":"`+id+`","status":"in_progress","output":[]}}`))
			s.mu.Lock()
			wts := s.warmTurnState
			s.mu.Unlock()
			if wts != "" {
				_ = c.WriteMessage(core.WSText, []byte(mustJSON(map[string]any{
					"type": "response.metadata", "headers": map[string]string{"x-codex-turn-state": wts}})))
			}
			_ = c.WriteMessage(core.WSText, []byte(`{"type":"response.completed","response":{"id":"`+id+`","status":"completed","output":[]}}`))
			continue
		}
		s.mu.Lock()
		s.reqs = append(s.reqs, Recorded{Path: r.URL.Path, Header: r.Header.Clone(), Body: p, Conn: conn})
		rep, ok := s.tooOld(p, r.Header.Get("Version"))
		if !ok {
			if len(s.replies) == 0 {
				rep = errorReply(http.StatusInternalServerError, map[string]any{"message": "假服务的回复排空了"})
			} else {
				rep, s.replies = s.replies[0], s.replies[1:]
			}
		}
		s.mu.Unlock()
		if !s.writeWS(c, rep) {
			return
		}
	}
}

// writeWS 照 WebSocket 发一个回复。返回真表示连接还开着、可以收下一条（200 的回复）；错误回复发完关连接，
// Hang 时等客户端断开。
func (s *Server) writeWS(c *core.WSConn, rep Reply) bool {
	status := rep.Status
	if status == 0 {
		status = http.StatusOK
	}
	if status != http.StatusOK || rep.Events == nil {
		var body struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal([]byte(rep.Body), &body)
		frame := map[string]any{"type": "error", "status": status, "error": body.Error}
		if len(rep.Header) > 0 {
			hs := map[string]string{}
			for k := range rep.Header {
				hs[strings.ToLower(k)] = rep.Header.Get(k)
			}
			frame["headers"] = hs
		}
		_ = c.WriteMessage(core.WSText, []byte(mustJSON(frame)))
		_ = c.CloseWith(1000, "")
		return false
	}
	if rep.TurnState != "" {
		_ = c.WriteMessage(core.WSText, []byte(mustJSON(map[string]any{
			"type": "response.metadata", "headers": map[string]string{"x-codex-turn-state": rep.TurnState}})))
	}
	if rl := rateLimits(rep.Header); rl != nil {
		_ = c.WriteMessage(core.WSText, []byte(mustJSON(rl)))
	}
	for _, ev := range rep.Events {
		if err := c.WriteMessage(core.WSText, []byte(ev.Data)); err != nil {
			return false
		}
	}
	if rep.Hang {
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				break
			}
		}
		s.mu.Lock()
		s.canceled++
		s.mu.Unlock()
		return false
	}
	for _, ev := range rep.Events {
		if strings.Contains(ev.Data, `"response.completed"`) {
			return true
		}
	}
	code := 1000
	if rep.CloseCode != 0 {
		code = rep.CloseCode
	}
	_ = c.CloseWith(code, "") // 没有结束事件（测截断 / 关闭码）：发完关连接
	return false
}

// rateLimits 把回复头的 x-codex-primary-*、x-codex-secondary-* 换成 codex.rate_limits 消息（照真上游的写法）；没有时 nil。
func rateLimits(h http.Header) map[string]any {
	win := func(k string) any {
		p := h.Get("X-Codex-" + k + "-Used-Percent")
		if p == "" {
			return nil
		}
		num := func(s string) any {
			if v, err := strconv.ParseFloat(s, 64); err == nil {
				return v
			}
			return nil
		}
		return map[string]any{"used_percent": num(p), "window_minutes": num(h.Get("X-Codex-" + k + "-Window-Minutes")),
			"reset_at": num(h.Get("X-Codex-" + k + "-Reset-At"))}
	}
	pr, se := win("Primary"), win("Secondary")
	if pr == nil && se == nil {
		return nil
	}
	return map[string]any{"type": "codex.rate_limits", "plan_type": h.Get("X-Codex-Plan-Type"),
		"rate_limits": map[string]any{"allowed": true, "limit_reached": false, "primary": pr, "secondary": se}}
}
