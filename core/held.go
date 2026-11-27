package core

import (
	"container/list"
	"errors"
	"strings"
	"sync"
	"time"
)

// 留着的上游 WebSocket 连接（11-24 用户定：长连接是核心的通用能力，核心不认识 Codex）。
//
// 和会话状态（session.go）的关系：两样东西用同一个键（调用方、粘性键、节点），规矩一样——尝试成功才留、失败就丢、
// 换节点拿不到、换进程不迁移。分两张表是因为代价不同：状态只是几十字节，连接要占一个套接字和压缩器（约 1 MB），
// 所以连接另有自己的上限（Config.HeldMax）和空闲超时（Config.HeldIdle），丢连接不丢状态。
//
// 怎么用（转换器看 Attempt.Session.Held、写 OutRequest.Reuse、OutRequest.Keep）：
//  1. 尝试开始时，这条会话在这个节点上留着连接的话，核心把它借给这次尝试（别的请求借不到），Attempt.Session.Held 为真。
//  2. 转换器要用它：OutRequest.Transport = TransportWebSocket、Reuse = true。核心不握手，在这条连接上发 Body；
//     读者的 ReadHead 收到的是这条连接当初握手的回复。
//     转换器不用它（例：换了形状、走 HTTP）：核心把连接放回去，照常新建。
//  3. OutRequest.Keep 为真、而且这次尝试成功（回复读完）：核心不关连接，留给这条会话的下一个请求；不然照旧关掉。
//  4. 留着的时候核心有一个协程一直读这条连接：ping 照回（照官方 Codex 的读协程），对方关了、出错了、发来不该有的消息、
//     空闲超过 HeldIdle，就关掉丢掉（记一条日志：节点、关闭码或错误种类，不记内容）。满了（HeldMax）关最久没用的。
//  5. Server.CloseHeld（交班时调）：关掉全部留着的连接，之后成功的尝试也不再留。
//
// 读：留着的连接从建好起就由一个读协程（pump）读，尝试里的读者从它那里拿消息；这样借出、放回时不用打断一个正在读的协程。

// 留着的连接的默认上限：256 条、空闲 10 分钟。
const (
	defaultHeldMax  = 256
	defaultHeldIdle = 10 * time.Minute
)

// wsMsg 是读协程读到的一条消息或错误。
type wsMsg struct {
	kind WSKind
	p    []byte
	err  error
}

// heldWS 是一条可以留着的上游 WebSocket 连接（OutRequest.Keep 时建）。
type heldWS struct {
	conn *WSConn
	res  *wsResponse // 握手的回复：复用时交给读者的 ReadHead
	msgs chan wsMsg  // 读协程交出的消息；读协程退出前最后交一个错误
	quit chan struct{}
	once sync.Once

	// 留着时由看门协程（watch）看着：stop 叫它停，done 是它停下时连接还好不好（缓冲 1）。
	stop chan struct{}
	done chan bool
}

func newHeldWS(conn *WSConn, res *wsResponse) *heldWS {
	h := &heldWS{conn: conn, res: res, msgs: make(chan wsMsg), quit: make(chan struct{})}
	go h.pump()
	return h
}

// pump 是读协程：一直读到出错（含对方的关闭帧），每条交给 msgs；连接被关时退出。
func (h *heldWS) pump() {
	for {
		k, p, err := h.conn.ReadMessage()
		select {
		case h.msgs <- wsMsg{kind: k, p: p, err: err}:
		case <-h.quit:
			return
		}
		if err != nil {
			return
		}
	}
}

// read 是尝试里读下一条消息（wsFrames 用）。
func (h *heldWS) read() (WSKind, []byte, error) {
	select {
	case m := <-h.msgs:
		return m.kind, m.p, m.err
	case <-h.quit:
		return 0, nil, errHeldClosed
	}
}

// close 关连接（code > 0 时先发关闭帧），只关一次。
func (h *heldWS) close(code int) {
	h.once.Do(func() {
		if code > 0 {
			_ = h.conn.CloseWith(code, "")
		} else {
			_ = h.conn.Close()
		}
		close(h.quit)
	})
}

// watch 是留着时的看门协程：叫停时报“还好”；空闲到点、对方来了消息或断了时关掉连接、从表里拿掉，报“不好”。
func (h *heldWS) watch(t *sessions, key string, idle time.Duration) {
	tm := time.NewTimer(idle)
	defer tm.Stop()
	select {
	case <-h.stop:
		h.done <- true
		return
	case m := <-h.msgs:
		t.dropHeld(key, h)
		code := 1000
		kv := []any{"node", nodeOf(key)}
		var ce *WSCloseError
		switch {
		case errors.As(m.err, &ce):
			code = 0
			kv = append(kv, "kind", "close", "close_code", ce.Code, "close_reason", clip(ce.Reason, 123))
		case m.err != nil:
			code = 0
			kv = append(kv, "kind", wsEndKind(m.err, false, false), "err", errString(m.err))
		default:
			kv = append(kv, "kind", "unexpected_message", "bytes", len(m.p))
		}
		h.close(code)
		t.logf(LevelInfo, "留着的上游 WebSocket 断了，丢掉", kv...)
	case <-tm.C:
		t.dropHeld(key, h)
		h.close(1000)
		t.logf(LevelInfo, "留着的上游 WebSocket 空闲到点，关掉", "node", nodeOf(key), "idle", idle)
	}
	h.done <- false
}

// nodeOf 是会话键里的节点（日志只记节点，不记调用方和粘性键）。
func nodeOf(key string) string {
	if i := strings.LastIndexByte(key, 0); i >= 0 {
		return key[i+1:]
	}
	return key
}

// logf 记日志（核心的 Reporter；没有时不记）。
func (t *sessions) logf(level int, msg string, kv ...any) {
	if t.log != nil {
		t.log(level, msg, kv...)
	}
}

// take 叫看门协程停下，返回连接还好不好（不好时已经关了）。
func (h *heldWS) take() bool {
	close(h.stop)
	return <-h.done
}

// errHeldClosed 是留着的连接已经被关（例：客户端走了、看门狗到点）时读的错误。
var errHeldClosed = errClosedConn{}

type errClosedConn struct{}

func (errClosedConn) Error() string { return "上游 WebSocket 连接已关" }

// heldEntry 是表里的一项。
type heldEntry struct {
	key string
	h   *heldWS
}

// takeHeld 借出这条会话在这个节点上留着的连接；没有或刚好断了时返回 nil。
func (t *sessions) takeHeld(key string) *heldWS {
	if key == "" {
		return nil
	}
	t.mu.Lock()
	e := t.held[key]
	if e != nil {
		t.heldLRU.Remove(e)
		delete(t.held, key)
	}
	t.mu.Unlock()
	if e == nil {
		return nil
	}
	h := e.Value.(*heldEntry).h
	if !h.take() {
		return nil
	}
	return h
}

// putHeld 留下连接（借出后没用上的放回去、成功的尝试留下）：这条会话原来留着的关掉；满了关最久没用的；交班以后不留，直接关。
func (t *sessions) putHeld(key string, h *heldWS) {
	if key == "" {
		h.close(1000)
		return
	}
	var drop []*heldWS
	t.mu.Lock()
	if t.heldOff {
		t.mu.Unlock()
		h.close(1000)
		return
	}
	if e := t.held[key]; e != nil {
		t.heldLRU.Remove(e)
		drop = append(drop, e.Value.(*heldEntry).h)
	}
	h.stop, h.done = make(chan struct{}), make(chan bool, 1)
	t.held[key] = t.heldLRU.PushFront(&heldEntry{key: key, h: h})
	for t.heldLRU.Len() > t.heldMax {
		old := t.heldLRU.Back()
		t.heldLRU.Remove(old)
		en := old.Value.(*heldEntry)
		delete(t.held, en.key)
		drop = append(drop, en.h)
	}
	idle := t.heldIdle
	t.mu.Unlock()
	go h.watch(t, key, idle)
	for _, d := range drop {
		if d.take() {
			d.close(1000)
		}
	}
}

// dropHeld 从表里拿掉 h（还是它的话）。看门协程用。
func (t *sessions) dropHeld(key string, h *heldWS) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.held[key]; e != nil && e.Value.(*heldEntry).h == h {
		t.heldLRU.Remove(e)
		delete(t.held, key)
	}
}

// forgetHeld 关掉这条会话留着的连接。
func (t *sessions) forgetHeld(key string) {
	if h := t.takeHeld(key); h != nil {
		h.close(1000)
	}
}

// closeHeld 关掉全部留着的连接，之后不再留（交班）。
func (t *sessions) closeHeld() {
	t.mu.Lock()
	t.heldOff = true
	var all []*heldWS
	for k, e := range t.held {
		all = append(all, e.Value.(*heldEntry).h)
		delete(t.held, k)
	}
	t.heldLRU.Init()
	t.mu.Unlock()
	for _, h := range all {
		if h.take() {
			h.close(1000)
		}
	}
}

// heldLen 是现在留着几条（测试用）。
func (t *sessions) heldLen() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.heldLRU.Len()
}

func newHeldTable(t *sessions, limit int, idle time.Duration) {
	if limit <= 0 {
		limit = defaultHeldMax
	}
	if idle <= 0 {
		idle = defaultHeldIdle
	}
	t.held, t.heldLRU, t.heldMax, t.heldIdle = map[string]*list.Element{}, list.New(), limit, idle
}
