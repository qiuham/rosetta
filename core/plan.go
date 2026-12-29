package core

import (
	"context"
	"net/http"
	"time"

	"rosetta/sdk/convert"
)

// 候选节点现在不能用的原因（Candidate.Skip）。
const (
	SkipPaused  = "paused"  // 节点暂停了
	SkipKey     = "key"     // 不接这个路由键
	SkipNeed    = "need"    // 没有路由要的属性（Route.Need）
	SkipEjected = "ejected" // 在摘除，见 Until、Kind、Reason
)

// Candidate 是路由里的一个候选节点和它现在能不能用。
type Candidate struct {
	Node   string
	Gen    uint64
	Stage  int // 在 Route.Stages 里的下标
	Target int // 在 Stage.Targets 里的下标
	Weight uint32
	Skip   string // 空表示现在能用
	// Until、Kind、Reason 在 Skip 是 SkipEjected 时有：恢复得最晚的那条摘除。
	Until  time.Time
	Kind   convert.Kind
	Reason string
}

// Plan 是一个请求会怎么走：锁定的路由、用的路由键、全部候选。
type Plan struct {
	Route      Route
	Key        string
	Candidates []Candidate // 按阶段、目标、节点声明的先后
	Next       string      // 现在来一个没绑定会话的请求会挑的节点；空表示没有能用的
}

// View 固定一次请求使用的入口、节点和规则；热更新只影响随后取得的视图。
type View struct {
	snap   *compiled
	picker *picker
	now    func() time.Time
}

func (s *Server[M, E]) View() View { return View{s.snap.Load(), s.picker, s.cfg.Now} }
func (v View) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if v.snap == nil {
		http.NotFound(w, r)
		return
	}
	v.snap.mux.ServeHTTP(w, r)
}

// match 先按原名锁定规则，再让业务包在这条规则内展开候选键。实际请求和模拟走相同路径。
func (c *compiled) match(path string, caller Caller, ins Inspect) (Route, string, bool) {
	for _, r := range c.routes[path] {
		if !r.Key.match(ins.RouteKey) {
			continue
		}
		if r.Expand != nil {
			if keys, allow := r.Expand(caller, ins); len(keys) > 0 {
				r.allowKey = allow
				return r, c.keyFor(&r, keys), true
			}
		}
		return r, ins.RouteKey, true
	}
	return Route{}, "", false
}

// MatchRoute 只匹配规则和路由键，不选号。
func (v View) MatchRoute(path string, caller Caller, ins Inspect) (Route, string, bool) {
	c := v.snap
	if c == nil {
		return Route{}, "", false
	}
	return c.match(path, caller, ins)
}

// Accepts 按选定的键核对节点归属、暂停状态和展开约束。列表不因临时冷却而变化。
func (v View) Accepts(r Route, key, id string) bool {
	if v.snap == nil {
		return false
	}
	n := v.snap.nodes[id]
	return n != nil && r.Contains(id) && n.skip(&r, key) == ""
}

// Remaining 是本次请求还能换到的节点。不把已经失败的节点算作空闲备选。
func (s *Server[M, E]) Remaining(ctx context.Context) ([]Candidate, bool) {
	info, ok := ctx.Value(routeKeyKey{}).(routeInfo)
	if !ok {
		return nil, false
	}
	cs := s.picker.explain(info.snap, &info.route, info.key, s.cfg.Now())
	exclude, _ := ctx.Value(excludeKey{}).(map[nodeKey]bool)
	out := cs[:0]
	for _, c := range cs {
		if c.Skip == SkipNeed && info.route.Local != nil {
			// 本地处理不用占名额，不能因为上游号满而排队或跨过它。
			out = append(out, c)
			break
		}
		if c.Skip == "" && !exclude[nodeKey{c.Node, c.Gen}] {
			out = append(out, c)
		}
	}
	return out, true
}

// Explain 说明入口 entryPath 上指定客户端和路由键的请求会怎么走。不写绑定或推进轮转。
func (v View) Explain(entryPath string, caller Caller, ins Inspect) (Plan, bool) {
	c := v.snap
	if c == nil {
		return Plan{}, false
	}
	r, key, ok := c.match(entryPath, caller, ins)
	if !ok {
		return Plan{}, false
	}
	now := v.now()
	p := Plan{Route: r, Key: key, Candidates: v.picker.explain(c, &r, key, now)}
	if res := v.picker.peek(c, &r, key, now); res.node != nil {
		p.Next = res.node.ID
	}
	return p, true
}
