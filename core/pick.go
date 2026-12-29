package core

import (
	"slices"
	"sync"
	"time"

	"rosetta/sdk/convert"
)

// picker 按路由的阶段和策略挑节点，记本地的摘除和轮转状态。
type picker struct {
	mu      sync.Mutex
	ejected map[ejectKey]localEjection // 本地摘除；业务包记进快照以后清掉
	turns   map[turnKey]*turn
}

// localEjection 是一次本地摘除，at 是什么时候摘的。
type localEjection struct {
	Ejection
	at time.Time
}

type nodeKey struct {
	id  string
	gen uint64
}

func keyOf(n *Node) nodeKey { return nodeKey{n.ID, n.Gen} }

type ejectKey struct {
	node nodeKey
	key  string // 空表示整个节点；非空表示只摘这个路由键
}

type turnKey struct {
	route routeID
	stage int
}

// turn 是一个阶段的平滑加权轮转（nginx 的做法）的当前值：目标之间一份，每个目标里的节点各一份。
type turn struct {
	strategy string
	of       Stage // 按哪个阶段记的；阶段变了就重新记
	targets  []int64
	nodes    [][]int64
}

func newTurn(st Stage, strategy string) *turn {
	t := &turn{strategy: strategy, of: st, targets: make([]int64, len(st.Targets)), nodes: make([][]int64, len(st.Targets))}
	for i, tg := range st.Targets {
		t.nodes[i] = make([]int64, len(tg.Nodes))
	}
	return t
}

func sameStage(a, b Stage) bool {
	return slices.EqualFunc(a.Targets, b.Targets, func(x, y StageTarget) bool {
		return x.Weight == y.Weight && slices.Equal(x.Nodes, y.Nodes)
	})
}

func newPicker() *picker {
	return &picker{ejected: map[ejectKey]localEjection{}, turns: map[turnKey]*turn{}}
}

// eject 本地摘除（e.Key 为空摘整个节点），只延长不缩短，最多 MaxEject。返回摘到什么时候。
func (p *picker) eject(n *Node, e Ejection, now time.Time) time.Time {
	e.Until = minTime(e.Until, now.Add(MaxEject))
	k := ejectKey{node: keyOf(n), key: e.Key}
	p.mu.Lock()
	defer p.mu.Unlock()
	if old := p.ejected[k]; old.Until.After(e.Until) {
		return old.Until
	}
	p.ejected[k] = localEjection{e, now}
	return e.Until
}

// reset 换快照时调：快照的 Taken 以前的本地摘除，业务包拼快照时已经看到了（记进了 Node.Ejections，或者有意撤掉了），清掉；
// 之后的留着，免得这一下又挑到刚摘除的节点。不在新快照里的路由，轮转状态也清掉。
func (p *picker) reset(c *compiled) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, e := range p.ejected {
		if c.snap.Taken.IsZero() || e.at.Before(c.snap.Taken) {
			delete(p.ejected, k)
		}
	}
	for k, t := range p.turns {
		r := c.byID[k.route]
		if k.stage >= len(r.Stages) || t.strategy != r.Strategy {
			delete(p.turns, k)
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// pickResult 是挑节点的结果。优先转发，其次本地处理，都没有时看 why。
type pickResult struct {
	node     *Node
	local    *Node     // 本阶段的本地备选，不占轮转或并发名额
	why      string    // ExplainNoNode、ExplainAllEjected、ExplainNoAvailable
	earliest time.Time // 都在摘除时最早恢复的时刻
}

// pick 按路由 r 挑一个接路由键 key 的节点，跳过 exclude 里的和在摘除的；推进轮转。
func (p *picker) pick(c *compiled, r *Route, key string, exclude map[nodeKey]bool, now time.Time) pickResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.next(c, r, key, exclude, now, true)
}

// peek 说现在 pick 会挑哪个，不推进轮转。
func (p *picker) peek(c *compiled, r *Route, key string, now time.Time) pickResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.next(c, r, key, nil, now, false)
}

// next 用第一个有能用节点的阶段。一个也没有时说原因：没有节点接这个键（ExplainNoNode）、都在摘除（ExplainAllEjected，
// 带最早恢复的时刻）、别的（ExplainNoAvailable）。调用方拿着 p.mu。
func (p *picker) next(c *compiled, r *Route, key string, exclude map[nodeKey]bool, now time.Time, advance bool) pickResult {
	res := pickResult{why: ExplainNoNode}
	for si, st := range r.Stages {
		usable := make([][]bool, len(st.Targets))
		found := false
		for ti, t := range st.Targets {
			usable[ti] = make([]bool, len(t.Nodes))
			for ni, id := range t.Nodes {
				n := c.nodes[id]
				if skip := n.skip(r, key); skip != "" {
					if skip == SkipNeed && r.Local != nil && res.local == nil {
						res.local = n
					}
					continue
				}
				if res.why == ExplainNoNode {
					res.why = ExplainNoAvailable
				}
				if exclude[keyOf(n)] {
					continue
				}
				if until := latest(p.ejections(n, key, now)).Until; !until.IsZero() {
					if res.earliest.IsZero() || until.Before(res.earliest) {
						res.why, res.earliest = ExplainAllEjected, until
					}
					continue
				}
				usable[ti][ni], found = true, true
			}
		}
		if found {
			ti, ni := p.choose(r, si, usable, advance)
			return pickResult{node: c.nodes[st.Targets[ti].Nodes[ni]]}
		}
		if res.local != nil {
			return res
		}
	}
	return res
}

// choose 在阶段 si 里按策略挑目标、再挑目标里的节点；没有能用节点的目标不参加这一轮。usable 里至少有一个能用。
// 调用方拿着 p.mu。
func (p *picker) choose(r *Route, si int, usable [][]bool, advance bool) (target, node int) {
	if r.Strategy == StrategyFillFirst {
		for ti, us := range usable {
			if ni := slices.Index(us, true); ni >= 0 {
				return ti, ni
			}
		}
	}
	st := r.Stages[si]
	k := turnKey{routeID{r.EntryPath, r.ID}, si}
	t := p.turns[k]
	if t == nil || t.strategy != r.Strategy || !sameStage(t.of, st) {
		t = newTurn(st, r.Strategy)
		if advance {
			p.turns[k] = t
		}
	}
	tw := make([]int64, len(usable))
	for ti, us := range usable {
		if slices.Contains(us, true) {
			tw[ti] = 1
			if r.Strategy == StrategyWeightedRoundRobin {
				tw[ti] = int64(st.Targets[ti].Weight)
			}
		}
	}
	target = heaviest(t.targets, tw)
	nw := make([]int64, len(usable[target]))
	for ni, ok := range usable[target] {
		if ok {
			nw[ni] = 1
		}
	}
	node = heaviest(t.nodes[target], nw)
	if advance {
		step(t.targets, tw, target)
		step(t.nodes[target], nw, node)
	}
	return target, node
}

// heaviest 是平滑加权轮转这一轮轮到的下标：当前值加上权重以后最大的，一样大取靠前的。权重 0 的不参加。
func heaviest(cur, weight []int64) int {
	best := -1
	for i, w := range weight {
		if w > 0 && (best < 0 || cur[i]+w > cur[best]+weight[best]) {
			best = i
		}
	}
	return best
}

// step 推进一轮：参加的都加上自己的权重，挑中的再减去总权重。
func step(cur, weight []int64, chosen int) {
	var total int64
	for i, w := range weight {
		cur[i] += w
		total += w
	}
	cur[chosen] -= total
}

// ejections 是节点 n 现在挡住路由键 key 的摘除（快照里的和本地的，整个节点的和这个键的）。调用方拿着 p.mu。
func (p *picker) ejections(n *Node, key string, now time.Time) []Ejection {
	var out []Ejection
	for _, e := range n.Ejections {
		if (e.Key == "" || e.Key == key) && e.Until.After(now) {
			out = append(out, e)
		}
	}
	if e := p.ejected[ejectKey{node: keyOf(n)}]; e.Until.After(now) {
		out = append(out, e.Ejection)
	}
	if key != "" {
		if e := p.ejected[ejectKey{node: keyOf(n), key: key}]; e.Until.After(now) {
			out = append(out, e.Ejection)
		}
	}
	return out
}

// blocked 同 ejections，自己拿锁。
func (p *picker) blocked(n *Node, key string, now time.Time) []Ejection {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ejections(n, key, now)
}

// latest 是恢复得最晚的那条；没有时是零值。
func latest(es []Ejection) Ejection {
	var out Ejection
	for _, e := range es {
		if e.Until.After(out.Until) {
			out = e
		}
	}
	return out
}

// explain 列出各阶段候选，供模拟和并发准入使用。
func (p *picker) explain(c *compiled, r *Route, key string, now time.Time) []Candidate {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []Candidate
	for si, st := range r.Stages {
		for ti, t := range st.Targets {
			for _, id := range t.Nodes {
				n := c.nodes[id]
				if n == nil {
					continue
				}
				x := Candidate{Node: id, Gen: n.Gen, Stage: si, Target: ti, Weight: t.Weight, Skip: n.skip(r, key)}
				if x.Skip == "" {
					if e := latest(p.ejections(n, key, now)); !e.Until.IsZero() {
						x.Skip, x.Until, x.Kind, x.Reason = SkipEjected, e.Until, e.Kind, e.Reason
					}
				}
				out = append(out, x)
			}
		}
	}
	return out
}

// rebinds 报告绑定的节点因为 kind 不能用、换到别的节点成功以后，按 on（SessionPolicy.RebindOn）要不要改绑。
func rebinds(on string, kind convert.Kind) bool {
	switch on {
	case RebindAny:
		return true
	case RebindNever:
		return false
	}
	switch kind {
	case convert.KindRateLimit, convert.KindQuota, convert.KindAuth, convert.KindModelMissing, convert.KindDisabled:
		return true
	}
	return false
}
