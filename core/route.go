package core

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// KeyMatch 是路由键的匹配：精确、通配或前缀，只写一个。
type KeyMatch struct {
	Exact  string
	Glob   string // 文件名式通配（path.Match 的写法），例："gpt-5*"
	Prefix string // Exact、Glob 都空时用；空前缀匹配所有键
}

func (k KeyMatch) match(key string) bool {
	switch {
	case k.Exact != "":
		return key == k.Exact
	case k.Glob != "":
		ok, err := path.Match(k.Glob, key)
		return err == nil && ok
	}
	return strings.HasPrefix(key, k.Prefix)
}

// 挑选策略（Route.Strategy）。空串按 StrategyRoundRobin。
const (
	StrategyFillFirst          = "fill_first"           // 按声明顺序用第一个能用的目标、节点，不轮转
	StrategyRoundRobin         = "round_robin"          // 目标之间等权轮转
	StrategyWeightedRoundRobin = "weighted_round_robin" // 目标之间按权重平滑轮转
)

// 会话绑定的节点失败、换节点成功以后改不改绑（SessionPolicy.RebindOn）。空串按 RebindQuota。
const (
	RebindAny   = "any"   // 任何节点级失败都改绑
	RebindQuota = "quota" // 限流、额度、鉴权、键不支持、停用改绑；其余（5xx、容量、网络）只是这次借用别的节点
	RebindNever = "never" // 绑定了就不换节点：只在同一个节点上重试、刷新，不行就报错
)

// SessionPolicy 是一条路由的会话粘性。
type SessionPolicy struct {
	RebindOn string
	Affinity bool          // 为假时不查也不记绑定，每个请求都按策略挑
	TTL      time.Duration // 最后一次成功以后多久绑定作废；0 表示用 Config.SessionTTL
}

// Route 是入口路径 + 路由键 → 候选计划。同一入口的路由按先后匹配，第一条键匹配的就锁定：它的候选都不能用时报错，不看后面的路由。
type Route struct {
	ID        string // 同一入口里不许重复；轮转状态按（入口、ID、阶段）分开记
	EntryPath string // 例："POST /v1/messages"（http.ServeMux 的写法）
	Key       KeyMatch
	Pool      string // 重试、超时用这个池的；Stages 里的节点都要在这个池里
	Attrs     Attrs
	Need      Attrs // 只挑 Attrs 含这些键值的节点；nil 表示不限。选路由键时不看它
	// Stages 按先后用：前一阶段没有能用的节点才用下一阶段。一个阶段都没写时是池里全部节点按快照的先后、同一个目标；
	// 写了阶段但目标、节点是空的，就是没有候选。Apply 以后同一个节点只留第一次出现的那处。
	Stages   []Stage
	Strategy string
	Session  SessionPolicy
	// Expand 在锁定规则之后展开候选键，按本条计划中的节点和快照生成。
	Expand func(Caller, Inspect) ([]string, func(node, key string) bool)
	// allowKey 约束展开后的键可用于哪些节点；原名使用普通 Scope 判断。
	allowKey func(node, key string) bool
	// Local 非空时，接这个键但缺 Need 的节点可供本地处理。每阶段先试能转发的节点，
	// 用尽后按声明顺序取本阶段第一个本地候选。回调不取凭据、不发上游。
	Local LocalHandler
}

// LocalHandler 用本阶段候选的配置在本地答复请求。
type LocalHandler func(req *Req, key, node string, out Out) (model string, failure *Failure)

// Stage 是一个优先级里的目标。
type Stage struct {
	Targets []StageTarget
	// Fallback 为真表示这一阶段是候选都不能用时才兜底的：展开出多个路由键时，先看别的阶段接哪个，都不接才看这里。
	Fallback bool
}

// StageTarget 是一组同等的节点：策略先挑目标，再在目标里等权轮转（fill_first 时取第一个能用的）。
type StageTarget struct {
	Nodes  []string
	Weight uint32 // 只有 weighted_round_robin 用；0 当 1
}

// Contains 报告节点 id 是不是这条路由的候选（任一阶段）。
func (r *Route) Contains(id string) bool {
	for _, st := range r.Stages {
		for _, t := range st.Targets {
			if slices.Contains(t.Nodes, id) {
				return true
			}
		}
	}
	return false
}

// whole 是池里全部节点一个阶段、一个目标；没写 Stages 的路由共用一份。
func (p *poolState) whole() []Stage {
	if p.all == nil {
		ids := make([]string, len(p.nodes))
		for i, n := range p.nodes {
			ids[i] = n.ID
		}
		p.all = []Stage{{Targets: []StageTarget{{Nodes: ids, Weight: 1}}}}
	}
	return p.all
}

// normalize 查路由的引用和枚举，补上默认值，阶段另存一份并去掉重复的节点。
func (c *compiled) normalize(r Route) (Route, error) {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("路由 %s（%s）："+format, append([]any{r.ID, r.EntryPath}, a...)...))
	}
	if _, err := path.Match(r.Key.Glob, ""); err != nil {
		bad("通配 %q 写法不对", r.Key.Glob)
	}
	if c.entries[r.EntryPath] == nil {
		bad("本程序没有这个入口")
	}
	if _, dup := c.byID[routeID{r.EntryPath, r.ID}]; dup {
		bad("编号写了两次")
	}
	switch r.Strategy {
	case "":
		r.Strategy = StrategyRoundRobin
	case StrategyFillFirst, StrategyRoundRobin, StrategyWeightedRoundRobin:
	default:
		bad("没有策略 %q", r.Strategy)
	}
	switch r.Session.RebindOn {
	case "":
		r.Session.RebindOn = RebindQuota
	case RebindAny, RebindQuota, RebindNever:
	default:
		bad("没有改绑方式 %q", r.Session.RebindOn)
	}
	ps := c.pools[r.Pool]
	if ps == nil {
		bad("池 %s 不存在", r.Pool)
		return r, errors.Join(errs...)
	}
	in := r.Stages
	if len(in) == 0 {
		r.Stages = ps.whole()
		return r, errors.Join(errs...)
	}
	seen := map[string]bool{}
	r.Stages = make([]Stage, len(in))
	for i, st := range in {
		out := Stage{Fallback: st.Fallback, Targets: make([]StageTarget, len(st.Targets))}
		for j, t := range st.Targets {
			nt := StageTarget{Weight: max(t.Weight, 1)}
			for _, id := range t.Nodes {
				if n := c.nodes[id]; n == nil || n.Pool != r.Pool {
					bad("节点 %s 不在池 %s 里", id, r.Pool)
					continue
				}
				if !seen[id] {
					seen[id] = true
					nt.Nodes = append(nt.Nodes, id)
				}
			}
			out.Targets[j] = nt
		}
		r.Stages[i] = out
	}
	return r, errors.Join(errs...)
}

// keyFor 先看规则内目标，再看兜底；摘除和所需能力不会让规则失效。
func (c *compiled) keyFor(r *Route, keys []string) string {
	for _, fallback := range []bool{false, true} {
		for _, key := range keys {
			for _, st := range r.Stages {
				if st.Fallback != fallback {
					continue
				}
				for _, t := range st.Targets {
					for _, id := range t.Nodes {
						if n := c.nodes[id]; !n.Paused && r.accepts(n, key) {
							return key
						}
					}
				}
			}
		}
	}
	return keys[0]
}

func (r *Route) accepts(n *Node, key string) bool {
	return n.Accepts(key) && (r.allowKey == nil || r.allowKey(n.ID, key))
}
