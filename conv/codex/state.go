package codex

import (
	"encoding/json"
	"time"

	"rosetta/sdk/convert"
)

// wsState 是记在会话状态里的东西：交互式 WebSocket 的增量续传状态，加上传输层临时回退/整会话禁用。
type wsState struct {
	Resp     string `json:"r,omitempty"`  // 上一个回复的编号（response.completed 的 response.id）
	RespTurn string `json:"rt,omitempty"` // Resp 属于哪一轮；同轮继续才写 predecessor_response_ids
	N        int    `json:"n,omitempty"`  // 上一个请求的完整 input 有几项
	Hist     string `json:"h,omitempty"`  // 这几项的摘要（histOf）
	Reply    string `json:"a,omitempty"`  // 回答的摘要（replyTracker）
	Props    string `json:"p,omitempty"`  // input 以外的参数的摘要（propsOf）
	// HTTPUntilMS 是临时回退到 HTTP 的截止时刻（Unix 毫秒）：a.Start 早于它时走 HTTP，等于或晚于它恢复 WebSocket。
	HTTPUntilMS int64 `json:"http_until_ms,omitempty"`
	// WSDisabled 是 WebSocket 握手 426 后的整会话禁用（这个节点上的会话）。
	WSDisabled bool `json:"ws_disabled,omitempty"`
	// Turn 是本轮（逻辑用户轮）的 turn_id，只在 TurnState 非空时写。
	Turn string `json:"turn,omitempty"`
	// TurnState 是本轮首次收到并要回放的 x-codex-turn-state（OnceLock 语义）。
	TurnState string `json:"turn_state,omitempty"`
}

func decodeState(s *convert.Session) wsState {
	if s == nil || len(s.Data) == 0 {
		return wsState{}
	}
	var st wsState
	if json.Unmarshal(s.Data, &st) != nil {
		return wsState{}
	}
	return st
}

func (s wsState) bytes() []byte {
	b, _ := json.Marshal(s)
	return b
}

func (s wsState) hasFallback() bool { return s.WSDisabled || s.HTTPUntilMS != 0 }

func (s wsState) fallbackActive(now time.Time) bool {
	return s.WSDisabled || s.HTTPUntilMS > 0 && now.UnixMilli() < s.HTTPUntilMS
}

func (s *wsState) clearFallback() {
	s.HTTPUntilMS, s.WSDisabled = 0, false
}

func (s *wsState) clearTUI() {
	s.Resp, s.RespTurn, s.N, s.Hist, s.Reply, s.Props = "", "", 0, "", "", ""
}

// setTempFallback 记一次临时 HTTP 回退：清旧的 TUI 续传状态（连接连续性断了），设新的截止时刻。
func (s *wsState) setTempFallback(now time.Time, cooldown time.Duration) {
	s.clearTUI()
	s.WSDisabled = false
	s.HTTPUntilMS = now.Add(cooldown).UnixMilli()
}

// setDisabled 记握手 426 的整会话禁用（清 TUI 续传状态，压过临时回退）。
func (s *wsState) setDisabled() {
	s.clearTUI()
	s.WSDisabled = true
	s.HTTPUntilMS = 0
}

// turnTracker 管一次请求的 turn 会话状态：base 是按当前 turn 同步后的完整状态（保留 TUI/fallback 字段），
// token 是本轮已接受的 x-codex-turn-state（OnceLock，空时才接受新值）。dirty 表示有状态需要写回。
type turnTracker struct {
	base      wsState
	turn      string
	token     string
	dirty     bool // 成功要写回（含换轮清 token、采用 mark）
	failDirty bool // 失败也要写回（新接受 token 或 fallback/TUI 字段实际变化）
}

func newTurnTracker(a *convert.Attempt, turn string, owns bool) *turnTracker {
	if !owns {
		return nil
	}
	st := decodeState(a.Session)
	dirty := false
	if st.TurnState != "" && (turn == "" || st.Turn != turn) {
		st.Turn, st.TurnState = "", ""
		if turn != "" {
			dirty = true
		}
	} else if st.Turn != "" && st.Turn != turn {
		st.Turn = ""
		if turn != "" {
			dirty = true
		}
	}
	t := &turnTracker{base: st, turn: turn, dirty: dirty}
	if st.Turn == turn && st.TurnState != "" {
		t.token = st.TurnState
	}
	if t.token == "" {
		if mark := turnStateOf(a.Marks); mark != "" {
			t.token = mark
			if turn != "" {
				t.base.Turn = turn
				t.base.TurnState = mark
				t.dirty = true // 采用 mark 只影响成功写回，不算本次失败新拿到的 token
			}
		}
	}
	return t
}

func (t *turnTracker) observe(tok string) bool {
	if t == nil || tok == "" || t.token != "" {
		return false
	}
	t.token = tok
	if t.turn != "" {
		t.base.Turn = t.turn
		t.base.TurnState = tok
		t.dirty = true
		t.failDirty = true
	}
	return true
}

// setResp 记下成功回复的编号和所属轮次（下一请求同轮时写 predecessor_response_ids）。
func (t *turnTracker) setResp(resp string) {
	if t == nil || resp == "" {
		return
	}
	if t.base.Resp != resp || t.base.RespTurn != t.turn {
		t.base.Resp, t.base.RespTurn = resp, t.turn
		t.dirty = true
	}
}

func (t *turnTracker) bytes() []byte {
	if t == nil {
		return nil
	}
	return t.base.bytes()
}

func (t *turnTracker) shouldWriteSuccess() bool {
	return t != nil && (t.dirty || t.base.TurnState != "" || t.base.hasFallback())
}

func (t *turnTracker) failureBytes() []byte {
	if t == nil || !t.failDirty {
		return nil
	}
	st := t.base
	st.clearTUI() // 失败后连接/续传状态不再保留；保留 turn 和 fallback 字段
	return st.bytes()
}

func (t *turnTracker) setTempFallback(now time.Time, cooldown time.Duration) {
	if t == nil {
		return
	}
	old := t.base
	t.base.setTempFallback(now, cooldown)
	if t.base != old {
		t.dirty, t.failDirty = true, true
	}
}

func (t *turnTracker) setDisabled() {
	if t == nil {
		return
	}
	old := t.base
	t.base.setDisabled()
	if t.base != old {
		t.dirty, t.failDirty = true, true
	}
}

func (t *turnTracker) clearFallback() {
	if t == nil {
		return
	}
	old := t.base
	t.base.clearFallback()
	if t.base != old {
		t.dirty = true
	}
}

func (t *turnTracker) clearTUI() {
	if t == nil {
		return
	}
	old := t.base
	t.base.clearTUI()
	if t.base != old {
		t.dirty = true
	}
}

func (t *turnTracker) setTUI(p *wsPlan, resp, reply string) []byte {
	if t == nil {
		return nil
	}
	t.clearFallback()
	old := t.base
	t.base.Resp, t.base.RespTurn, t.base.N, t.base.Hist, t.base.Reply, t.base.Props =
		resp, t.turn, len(p.digests), histOf(p.digests, len(p.digests)), reply, p.props
	if t.base != old {
		t.dirty = true
	}
	t.dirty = true // TUI 成功总要交 Step.Session
	return t.base.bytes()
}
