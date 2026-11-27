package core

import (
	"sync"
	"sync/atomic"
	"time"
)

// guard 是转换器的看门狗（设计稿 9.2、5.8）：Go 不能杀掉一个协程，所以核心记每个请求“进转换器的时刻”，
// 一个请求卡在转换器里超过上限（默认 5 秒），就调 Config.Stuck，由业务包报给主进程（工作进程卡死：强杀、退回上一份程序）。
//
// 时刻用粗粒度的计数（每 100 毫秒加 1），进出转换器只是两次原子写，不读时钟。写给客户端的网络时间不算在转换器里。
type guard struct {
	limit int64 // 上限，按计数
	stuck func(requestID string, d time.Duration)
	tick  atomic.Int64

	mu    sync.Mutex
	slots map[*slot]struct{}
}

// slot 是一个请求在看门狗里的格子。in 是进转换器时的计数，0 表示不在转换器里。
type slot struct {
	in       atomic.Int64
	id       string
	reported bool // 只在看门狗的协程里读写
}

const guardEvery = 100 * time.Millisecond

func newGuard(limit time.Duration, stuck func(string, time.Duration)) *guard {
	if stuck == nil {
		return nil
	}
	if limit <= 0 {
		limit = 5 * time.Second
	}
	g := &guard{limit: int64(limit / guardEvery), stuck: stuck, slots: map[*slot]struct{}{}}
	g.tick.Store(1)
	go g.run()
	return g
}

func (g *guard) run() {
	t := time.NewTicker(guardEvery)
	defer t.Stop()
	for range t.C {
		now := g.tick.Add(1)
		var late []*slot
		g.mu.Lock()
		for s := range g.slots {
			if in := s.in.Load(); in != 0 && now-in > g.limit && !s.reported {
				s.reported = true
				late = append(late, s)
			}
		}
		g.mu.Unlock()
		for _, s := range late {
			g.stuck(s.id, time.Duration(now-s.in.Load())*guardEvery)
		}
	}
}

// open 给一个请求开格子；看门狗没开时返回 nil。
func (g *guard) open(id string) *slot {
	if g == nil {
		return nil
	}
	s := &slot{id: id}
	g.mu.Lock()
	g.slots[s] = struct{}{}
	g.mu.Unlock()
	return s
}

func (g *guard) close(s *slot) {
	if s == nil {
		return
	}
	g.mu.Lock()
	delete(g.slots, s)
	g.mu.Unlock()
}

// enter、leave 是进、出转换器。
func (g *guard) enter(s *slot) {
	if s != nil {
		s.in.Store(g.tick.Load())
	}
}

func (g *guard) leave(s *slot) {
	if s != nil {
		s.in.Store(0)
	}
}
