package compare1a

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// 回复流对照（WebSocket）：同一条 Codex 回复流改成 WebSocket 的消息发（每个 SSE 事件的 data 是一条消息；前面先回预热），
// 客户端看到的回复要和 HTTP 时（第 1 步存下的期望值）逐字节相同：WebSocket 回来的事件转成同样的中间事件，
// 回复直通时写成同样的 SSE。期望值和 TestStreamCompare 是同一份 streams.json。

// replayWS 是走 WebSocket 的对照转换器：读者是 codex.ReplayWS。
type replayWS struct{ replayConv }

func (c replayWS) Build(_ core.Input[ir.Request], a *core.Attempt) (*core.OutRequest, core.UpstreamReader[ir.Event], error) {
	raw := codex.Converter{}.Mode(a.Op, a.ClientFormat, a.ClientStream).RawReply
	h := core.Header{{Name: "Authorization", Slot: core.SlotRequired}, {Name: "Chatgpt-Account-Id", Slot: core.SlotOptional},
		{Name: "sec-websocket-extensions", Value: "permessage-deflate; client_max_window_bits"}}
	out := &core.OutRequest{Transport: core.TransportWebSocket, Path: "/responses", Header: h, Body: []byte(`{"generate":false}`)}
	return out, codex.ReplayWS(&ir.Request{Model: c.model, Account: c.account, ToolNames: c.names}, a, raw, []byte(`{}`)), nil
}

// wsUpstream 是假的 WebSocket 上游：第一条消息（预热）回 created、completed；第二条消息回 msgs，发完关连接。
type wsUpstream struct {
	srv  *httptest.Server
	msgs atomic.Pointer[[][]byte]
}

func newWSUpstream(t testing.TB) *wsUpstream {
	u := &wsUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := core.AcceptWebSocket(w, r, true, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
		_ = c.WriteMessage(core.WSText, []byte(`{"type":"response.created","response":{"id":"resp_prewarm"}}`))
		_ = c.WriteMessage(core.WSText, []byte(`{"type":"response.completed","response":{"id":"resp_prewarm","status":"completed","output":[]}}`))
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
		for _, m := range *u.msgs.Load() {
			if c.WriteMessage(core.WSText, m) != nil {
				return
			}
		}
		_ = c.CloseWith(1000, "")
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// wsMessages 把一条 SSE 回复流拆成 WebSocket 消息：每个事件的 data。
func wsMessages(b []byte) [][]byte {
	rd := sse.NewReader(bytes.NewReader(b))
	var out [][]byte
	for {
		ev, err := rd.Next()
		if errors.Is(err, io.EOF) || err != nil {
			return out
		}
		if d := ev.Data.Bytes(); len(d) > 0 {
			out = append(out, append([]byte(nil), d...))
		}
	}
}

func TestStreamCompareWS(t *testing.T) {
	cases := allStreams(t)
	g := loadPair[goldReply](t, "streams.json")
	up := newWSUpstream(t)
	pass, n, nPriv := 0, 0, 0
	var differ []string
	for _, c := range cases {
		if c.private {
			nPriv++
			if !g.hasPriv {
				continue
			}
		}
		msgs := wsMessages(c.sse)
		up.msgs.Store(&msgs)
		for _, m := range streamModes {
			w, ok := g.get(t, streamKey(c, m.entry, m.stream))
			if !ok {
				continue
			}
			n++
			s := newCore(t, replayWS{replayConv{model: c.model, account: c.account, names: c.names}}, up.srv.URL, 1)
			if got := do(s, m.entry, m.stream); got != w.reply() {
				differ = append(differ, streamKey(c, m.entry, m.stream))
				if !c.private {
					t.Logf("%s：\n旧 %d %s\n%s\n新 %d %s\n%s", streamKey(c, m.entry, m.stream), w.reply().status, w.reply().ctype,
						w.reply().body, got.status, got.ctype, got.body)
				}
				continue
			}
			pass++
		}
	}
	t.Logf("回复流对照（WebSocket）：%d 条流（真实 %d）× 4 种 = %d，逐字节相同 %d", len(cases), nPriv, n, pass)
	for _, k := range differ {
		if !wsInexpressible[k] {
			t.Errorf("不同：%s", k)
		}
	}
}

// wsInexpressible 是 WebSocket 表示不了的 SSE 流（每条写明原因），这些不要求相同。
// edge-name-from-event：事件的 data 里没有 type，只有 SSE 的事件名有；WebSocket 的消息没有事件名，只能靠 data 里的 type。
var wsInexpressible = map[string]bool{
	"edge-name-from-event claude stream=true": true, "edge-name-from-event claude stream=false": true,
	"edge-name-from-event responses stream=true": true, "edge-name-from-event responses stream=false": true,
}
