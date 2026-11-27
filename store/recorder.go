package store

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
)

// RecorderBuffer 是 Recorder 的队列长度：4096 条。
const RecorderBuffer = 4096

// Recorder 把请求记录和用量异步写进数据库，不拖慢请求：Record、RecordUsage 只往带缓冲的队列里放，
// 一个后台 goroutine 攒一批写一次。队列满了就丢，记下丢了几条，下一次写完时记一条 Warn。
type Recorder struct {
	st      Store
	log     *slog.Logger
	ch      chan record
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
	dropped atomic.Int64
}

// record 是队列里的一项：一行请求记录，或一个账号的几个窗口的用量，或一个账号的重置卡。
type record struct {
	req     RequestRecord
	usage   []Usage  // 不为空时这一项是用量
	credits *Credits // 不为 nil 时这一项是重置卡
	plan    *Plan    // 不为 nil 时这一项是订阅套餐
}

// NewRecorder 建一个 Recorder，起后台 goroutine。用完调 Close。log 为 nil 时不写日志。
func NewRecorder(st Store, log *slog.Logger) *Recorder {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	r := &Recorder{st: st, log: log, ch: make(chan record, RecorderBuffer), stop: make(chan struct{}), done: make(chan struct{})}
	go r.run()
	return r
}

// Record 放一行请求记录。不阻塞。
func (r *Recorder) Record(rr RequestRecord) { r.put(record{req: rr}) }

// RecordUsage 放一个账号的用量。不阻塞。us 为空时不放。
func (r *Recorder) RecordUsage(us []Usage) {
	if len(us) > 0 {
		r.put(record{usage: us})
	}
}

// RecordCredits 放一个账号的重置卡。不阻塞。
func (r *Recorder) RecordCredits(c Credits) { r.put(record{credits: &c}) }

// RecordPlan 放一个账号的订阅套餐。不阻塞。
func (r *Recorder) RecordPlan(p Plan) { r.put(record{plan: &p}) }

func (r *Recorder) put(x record) {
	select {
	case r.ch <- x:
	default:
		r.dropped.Add(1)
	}
}

// Close 写完队列里剩下的，停掉后台 goroutine。之后再放的都丢掉。调几次都行。
func (r *Recorder) Close() {
	r.once.Do(func() { close(r.stop) })
	<-r.done
}

func (r *Recorder) run() {
	defer close(r.done)
	for {
		select {
		case x := <-r.ch:
			r.write(r.batch(x))
		case <-r.stop:
			for {
				select {
				case x := <-r.ch:
					r.write(r.batch(x))
				default:
					r.reportDropped()
					return
				}
			}
		}
	}
}

// maxBatch 是一批最多几项。
const maxBatch = 256

// batch 从 first 起，把队列里已有的取出来，最多 maxBatch 项。
func (r *Recorder) batch(first record) []record {
	b := []record{first}
	for len(b) < maxBatch {
		select {
		case x := <-r.ch:
			b = append(b, x)
		default:
			return b
		}
	}
	return b
}

func (r *Recorder) write(b []record) {
	var reqs []RequestRecord
	var usage []Usage
	var credits []Credits
	var plans []Plan
	for _, x := range b {
		switch {
		case x.plan != nil:
			plans = append(plans, *x.plan)
		case x.credits != nil:
			credits = append(credits, *x.credits)
		case x.usage != nil:
			usage = append(usage, x.usage...)
		default:
			reqs = append(reqs, x.req)
		}
	}
	ctx := context.Background()
	if len(reqs) > 0 {
		if err := r.st.AddRequests(ctx, reqs); err != nil {
			r.log.Warn("请求记录没写进数据库", "rows", len(reqs), "err", err)
		}
	}
	if len(usage) > 0 {
		if err := r.st.SaveUsage(ctx, usage); err != nil {
			r.log.Warn("用量没写进数据库", "rows", len(usage), "err", err)
		}
	}
	if len(credits) > 0 {
		if err := r.st.SaveCredits(ctx, credits); err != nil {
			r.log.Warn("重置卡没写进数据库", "rows", len(credits), "err", err)
		}
	}
	if len(plans) > 0 {
		if err := r.st.SavePlans(ctx, plans); err != nil {
			r.log.Warn("订阅套餐没写进数据库", "rows", len(plans), "err", err)
		}
	}
	r.reportDropped()
}

func (r *Recorder) reportDropped() {
	if n := r.dropped.Swap(0); n > 0 {
		r.log.Warn("记录队列满了，丢了几条请求记录或用量", "dropped", n)
	}
}
