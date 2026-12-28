package core

import (
	"container/list"
	"sync"
	"time"
)

// 会话状态（11-24 用户定：通用能力，放在粘性旁边；同一个键还可以留一条上游 WebSocket 连接，见 held.go）：转换器给一段自己的字节，核心按（调用方、粘性键、节点）存在内存里，
// 下一个同会话、同节点的请求在 Attempt.Session 里交还。核心不懂内容（例：Anthropic 存上游最后一条消息的编号和已发出的历史的
// 摘要，下一个请求能接上就只发新消息；Codex 以后存 previous_response_id）。
//
// 规矩：
//   - 成功完成（回复写完）时记读者最后一次在 Step.Session 给的值。
//   - 这次尝试失败（上游错误、截断、超时、客户端走了）时默认忘掉这条会话在这个节点上的状态，下一个请求从头来。
//     例外是转换器的通用出口（attempt.settle）：Signal.Session 明确给新状态时写它；OutRequest.KeepSession 为真且没有
//     Signal.Session 时保留旧状态。两者都仍关掉借出/留着的连接；失败步里提前写的 Step.Session 不落盘。
//   - 换节点时拿不到别的节点的状态（键里有节点）。
//   - 有上限（条数）和过期（最后一次记下以后多久不用就丢）；满了丢最久不用的。
//   - 只在内存里：换进程（设计稿 5.8）不迁移，新进程第一次请求拿不到状态，转换器照“没有状态”处理（例：Anthropic 新开会话）。

// 会话状态的默认上限：10 万条、1 小时没用就丢。
const (
	defaultSessionMax = 100000
	defaultSessionTTL = time.Hour
)

type sessionEntry struct {
	key string
	s   Session
}

// sessions 是会话状态表：键 → 链表里的一项（最近用的在前）。并发安全。
// 留着的连接另放一张表（held、heldLRU，见 held.go），同一把锁。
type bindingEntry struct {
	key, node string
	at        time.Time
}

type sessions struct {
	mu  sync.Mutex
	m   map[string]*list.Element
	lru *list.List
	max int
	ttl time.Duration

	// 粘性键 → 账号节点编号：成功后绑定，失败按信号决定改绑；TTL、上限同会话状态。
	bindings map[string]*list.Element
	bindLRU  *list.List

	held     map[string]*list.Element // 键 → *heldEntry（最近留下的在前）
	heldLRU  *list.List
	heldMax  int
	heldIdle time.Duration
	heldOff  bool // 交班了（closeHeld）：不再留
	log      func(level int, msg string, kv ...any)
}

func newSessions(limit int, ttl time.Duration, heldMax int, heldIdle time.Duration) *sessions {
	if limit <= 0 {
		limit = defaultSessionMax
	}
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}
	t := &sessions{m: map[string]*list.Element{}, lru: list.New(), max: limit, ttl: ttl,
		bindings: map[string]*list.Element{}, bindLRU: list.New()}
	newHeldTable(t, heldMax, heldIdle)
	return t
}

// sessionKey 是一条会话在一个节点上的键。粘性键为空时没有会话（返回空串）。
func sessionKey(caller, sticky, node string) string {
	if sticky == "" {
		return ""
	}
	return caller + "\x00" + sticky + "\x00" + node
}

// get 取状态；没有或过期时返回 nil（过期的顺手删掉）。
func (t *sessions) get(key string, now time.Time) *Session {
	if key == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.m[key]
	if e == nil {
		return nil
	}
	en := e.Value.(*sessionEntry)
	if now.Sub(en.s.At) > t.ttl {
		t.lru.Remove(e)
		delete(t.m, key)
		return nil
	}
	t.lru.MoveToFront(e)
	s := en.s
	return &s
}

// put 记下状态（覆盖旧的）；满了丢最久没用的。
func (t *sessions) put(key string, data []byte, now time.Time) {
	if key == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.m[key]; e != nil {
		e.Value.(*sessionEntry).s = Session{Data: data, At: now}
		t.lru.MoveToFront(e)
		return
	}
	t.m[key] = t.lru.PushFront(&sessionEntry{key: key, s: Session{Data: data, At: now}})
	for t.lru.Len() > t.max {
		old := t.lru.Back()
		t.lru.Remove(old)
		delete(t.m, old.Value.(*sessionEntry).key)
	}
}

// forget 删掉状态，关掉留着的连接。
func (t *sessions) forget(key string) {
	if key == "" {
		return
	}
	t.mu.Lock()
	if e := t.m[key]; e != nil {
		t.lru.Remove(e)
		delete(t.m, key)
	}
	t.mu.Unlock()
	t.forgetHeld(key)
}

// len 是现在存着几条（测试用）。
func (t *sessions) len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lru.Len()
}

// bound 取粘性键绑定的节点编号；没有或过期返回空串（过期的顺手删掉）。
func (t *sessions) bound(sticky string, now time.Time) string {
	if sticky == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.bindings[sticky]
	if e == nil {
		return ""
	}
	b := e.Value.(*bindingEntry)
	if now.Sub(b.at) > t.ttl {
		t.bindLRU.Remove(e)
		delete(t.bindings, sticky)
		return ""
	}
	t.bindLRU.MoveToFront(e)
	return b.node
}

// bindSticky 绑定粘性键到节点；满了丢最久没用的。
func (t *sessions) bindSticky(sticky, node string, now time.Time) {
	if sticky == "" || node == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.bindings[sticky]; e != nil {
		b := e.Value.(*bindingEntry)
		b.node, b.at = node, now
		t.bindLRU.MoveToFront(e)
		return
	}
	t.bindings[sticky] = t.bindLRU.PushFront(&bindingEntry{key: sticky, node: node, at: now})
	for t.bindLRU.Len() > t.max {
		old := t.bindLRU.Back()
		t.bindLRU.Remove(old)
		delete(t.bindings, old.Value.(*bindingEntry).key)
	}
}

// unbindSticky 删掉粘性键的绑定。
func (t *sessions) unbindSticky(sticky string) {
	if sticky == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.bindings[sticky]; e != nil {
		t.bindLRU.Remove(e)
		delete(t.bindings, sticky)
	}
}
