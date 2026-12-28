package core

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"sync"
	"time"
)

// picker 挑节点（设计稿 5.5 的挑节点顺序），记本地的摘除。
type picker struct {
	mu      sync.Mutex
	ejected map[ejectKey]ejection // 本地摘除；业务包记进快照以后清掉
	current map[nodeKey]int64     // 平滑加权轮转的当前值
}

// ejection 是一次本地摘除：到什么时候，什么时候摘的。
type ejection struct {
	until, at time.Time
}

type nodeKey struct {
	id  string
	gen uint64
}

type ejectKey struct {
	node nodeKey
	key  string // 空表示整个节点；非空表示只摘这个路由键
}

func newPicker() *picker {
	return &picker{ejected: map[ejectKey]ejection{}, current: map[nodeKey]int64{}}
}

// eject 本地摘除，只延长不缩短，最多 MaxEject。key 为空摘整个节点；非空只摘这个路由键。
func (p *picker) eject(n *Node, key string, until, now time.Time) time.Time {
	until = minTime(until, now.Add(MaxEject))
	k := ejectKey{node: nodeKey{n.ID, n.Gen}, key: key}
	p.mu.Lock()
	defer p.mu.Unlock()
	if old := p.ejected[k]; old.until.After(until) {
		return old.until
	}
	p.ejected[k] = ejection{until: until, at: now}
	return until
}

// reset 换快照时调：快照的 Taken 以前的本地摘除，业务包拼快照时已经看到了（记进了 Node.EjectedUntil/Ejections，
// 或者有意撤掉了），清掉；之后的留着，免得这一下又挑到刚摘除的节点。
func (p *picker) reset(c *compiled) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, e := range p.ejected {
		if c.snap.Taken.IsZero() || e.at.Before(c.snap.Taken) {
			delete(p.ejected, k)
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// pickResult 是挑节点的结果。node 为 nil 时看 why。
type pickResult struct {
	node     *Node
	why      string    // ExplainNoNode、ExplainAllEjected、ExplainNoAvailable
	earliest time.Time // 都在摘除时最早恢复的时刻
}

// pick 挑一个节点：只看在路由 r 下能接路由键 key 的（Node.serves），去掉排除的、摘除没到期的；剩下的只留 Tier 最小的一层；
// 有粘性键按加权最高随机权重散列挑，否则平滑加权轮转。
func (p *picker) pick(ps *poolState, r *Route, key string, exclude map[nodeKey]bool, sticky string, now time.Time, harness string) pickResult {
	return p.pickBound(ps, r, key, exclude, sticky, now, harness, "")
}

// pickBound 同 pick；preferred 是粘性会话绑定的节点编号，它仍然接这个键、没排除、没摘除时就用它（哪怕它在下一层：
// 粘性绑定优先于层级，保护上游缓存）。不可用时照常按层挑。
func (p *picker) pickBound(ps *poolState, r *Route, key string, exclude map[nodeKey]bool, sticky string, now time.Time, harness string, preferred string) pickResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	if preferred != "" {
		for _, n := range ps.nodes {
			if n.ID != preferred || !n.serves(r, key, harness) || exclude[nodeKey{n.ID, n.Gen}] {
				continue
			}
			if _, ok := r.tierOf(n); !ok {
				continue
			}
			if !p.ejectedUntil(n, key).After(now) {
				return pickResult{node: n}
			}
		}
	}
	cand, res := p.candidates(ps, r, key, exclude, now, harness)
	if len(cand) == 0 {
		return res
	}
	if sticky != "" {
		return pickResult{node: rendezvousFor(cand, ps.pool.Name, sticky, r)}
	}
	return pickResult{node: p.roundRobin(cand, r)}
}

// ejectedUntil 是节点 n 当前对路由键 key 的摘除到什么时候（业务快照的账号级、按键级和核心本地摘除取最晚）。
// 调用方拿着 p.mu。
func (p *picker) ejectedUntil(n *Node, key string) time.Time {
	k := nodeKey{n.ID, n.Gen}
	until := n.EjectedUntil
	for _, e := range n.Ejections {
		if e.Key == key && e.Until.After(until) {
			until = e.Until
		}
	}
	if e := p.ejected[ejectKey{node: k}]; e.until.After(until) {
		until = e.until
	}
	if key != "" {
		if e := p.ejected[ejectKey{node: k, key: key}]; e.until.After(until) {
			until = e.until
		}
	}
	return until
}

// candidates 是能挑的节点：在路由 r 下接路由键 key、没排除、没摘除，只留 Tier 最小的一层。一个也没有时 res 说原因：
// 没有节点接这个键（ExplainNoNode）、都在摘除（ExplainAllEjected，带最早恢复的时刻）、别的（ExplainNoAvailable）。
// 调用方拿着 p.mu。
func (p *picker) candidates(ps *poolState, r *Route, key string, exclude map[nodeKey]bool, now time.Time, harness string) (cand []*Node, res pickResult) {
	var earliest time.Time
	ejectedAll, served := true, false
	topTier := 0
	for _, n := range ps.nodes {
		if !n.serves(r, key, harness) {
			continue
		}
		tier, ok := r.tierOf(n)
		if !ok {
			continue
		}
		served = true
		k := nodeKey{n.ID, n.Gen}
		if exclude[k] {
			continue
		}
		until := p.ejectedUntil(n, key)
		if until.After(now) {
			if earliest.IsZero() || until.Before(earliest) {
				earliest = until
			}
			continue
		}
		ejectedAll = false
		switch {
		case len(cand) == 0:
			cand, topTier = append(cand, n), tier
		case tier == topTier:
			cand = append(cand, n)
		case tier < topTier:
			cand, topTier = append(cand[:0], n), tier
		}
	}
	switch {
	case len(cand) > 0:
	case !served:
		res.why = ExplainNoNode
	case ejectedAll && !earliest.IsZero():
		res.why, res.earliest = ExplainAllEjected, earliest
	default:
		res.why = ExplainNoAvailable
	}
	return cand, res
}

// roundRobin 是平滑加权轮转（nginx 的做法）：每个节点加上自己的权重，挑最大的，再减去总权重。
func (p *picker) roundRobin(cand []*Node, r *Route) *Node {
	var best *Node
	var total int64
	var bestCur int64
	for _, n := range cand {
		k := nodeKey{n.ID, n.Gen}
		w := int64(r.weightOf(n))
		total += w
		p.current[k] += w
		if c := p.current[k]; best == nil || c > bestCur {
			best, bestCur = n, c
		}
	}
	p.current[nodeKey{best.ID, best.Gen}] -= total
	return best
}

// rendezvous 是加权最高随机权重散列：分数 = -权重 / ln(u)，u 由“分组、粘性键、节点”散列成 (0,1) 的数。
// 散列的输入和算法写死（问题 2）：sha256(分组 + "\x00" + 粘性键 + "\x00" + 节点编号) 的前 8 个字节；分组是节点的 Group，
// 没写时是池名。粘性键由核心先拼上调用方。
func rendezvous(cand []*Node, pool, sticky string) *Node {
	return rendezvousFor(cand, pool, sticky, nil)
}

func rendezvousFor(cand []*Node, pool, sticky string, r *Route) *Node {
	var best *Node
	bestScore := math.Inf(-1)
	for _, n := range cand {
		g := n.Group
		if g == "" {
			g = pool
		}
		h := sha256.Sum256([]byte(g + "\x00" + sticky + "\x00" + n.ID))
		u := (float64(binary.BigEndian.Uint64(h[:8])>>11) + 0.5) / (1 << 53)
		score := -float64(r.weightOf(n)) / math.Log(u)
		if score > bestScore {
			best, bestScore = n, score
		}
	}
	return best
}
