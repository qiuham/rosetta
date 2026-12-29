package llm

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/convert"
)

// ModelScope 是一个号接哪些模型、每个模型发给上游叫什么：由号的模型清单和选项 models、exclude_models、model_map 编成，编好不再变，
// 并发安全。路由准入、模型列表、模拟、换模型名都用它。三个名字分开：客户端写的（convert.ClientInfo.Model）、
// 路由键（选中的候选，见 RouteKeys）、上游的（Resolve）。
//
// 规则：先按 model_map 换名，再看换名以后的模型接不接——写了白名单按白名单，没写按清单；客户端的名字或换名以后的名字被排除就不接。
type ModelScope struct {
	c      Common // 只有 Models、ModelMap、ExcludeModels，都是自己的一份
	listed map[string]time.Time
}

var (
	_ convert.KeyScope    = (*ModelScope)(nil)
	_ convert.KeyResolver = (*ModelScope)(nil)
)

// NewModelScope 用选项 c 和号的模型清单 listed 编一份。c、listed 之后再改不影响它。
func NewModelScope(c *Common, listed []convert.Model) *ModelScope {
	s := &ModelScope{c: Common{Models: slices.Clone(c.Models), ModelMap: maps.Clone(c.ModelMap), ExcludeModels: slices.Clone(c.ExcludeModels)},
		listed: make(map[string]time.Time, len(listed))}
	for _, m := range listed {
		s.listed[m.ID] = m.Created
	}
	return s
}

// Resolve 是路由键 key 发给上游的模型名（按 model_map 换一次，没有映射时就是 key）；ok 报告这个号接不接它。
func (s *ModelScope) Resolve(key string) (upstream string, ok bool) {
	upstream = s.c.MapModel(key)
	if matchAny(s.c.ExcludeModels, key) || matchAny(s.c.ExcludeModels, upstream) {
		return upstream, false
	}
	if len(s.c.Models) > 0 {
		return upstream, matchAny(s.c.Models, upstream)
	}
	_, ok = s.listed[upstream]
	return upstream, ok
}

// Accepts 报告这个号接不接路由键 key。
func (s *ModelScope) Accepts(key string) bool {
	_, ok := s.Resolve(key)
	return ok
}

// List 是能列给客户端看的模型，按名字排：清单、白名单、别名里不带通配、这个号又接的名字。Created 是上游那个模型的。
// 通配接的名字列不全，接不接要问 Accepts。
func (s *ModelScope) List() []convert.Model {
	names := map[string]bool{}
	for m := range s.listed {
		names[m] = true
	}
	for _, m := range s.c.Models {
		names[m] = !strings.ContainsAny(m, `*?[\`)
	}
	for m := range s.c.ModelMap {
		names[m] = !strings.HasSuffix(m, "*")
	}
	out := make([]convert.Model, 0, len(names))
	for m, plain := range names {
		if up, ok := s.Resolve(m); plain && ok {
			out = append(out, convert.Model{ID: m, Created: s.listed[up]})
		}
	}
	slices.SortFunc(out, func(a, b convert.Model) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

func matchAny(pats []string, s string) bool {
	return slices.ContainsFunc(pats, func(p string) bool { return MatchGlob(p, s) })
}

// UpstreamModel 是这次尝试发给上游的模型名：核心解析好的 a.Model。为空时（没有路由键的请求、单测）把 requested 按 model_map 换一次。
func UpstreamModel(a *convert.Attempt, c *Common, requested string) string {
	if a.Model != "" {
		return a.Model
	}
	return c.MapModel(requested)
}

// PassModel 是请求直通时原文 body 里的 model 要换成的名字；空串表示不用换（这时不解析 body）。
func PassModel(a *convert.Attempt, c *Common, body []byte) string {
	switch {
	case a.Model != "" && a.Model == a.Client.Model, a.Model == "" && len(c.ModelMap) == 0:
		return ""
	case a.Model != "":
		return a.Model
	}
	_, m := bodyModel(body)
	if m == nil {
		return ""
	}
	if to := c.MapModel(m.Str()); to != m.Str() {
		return to
	}
	return ""
}

// ListFor 给支持档位展开的客户端补原名；能否请求还要按命中规则选出的键确认。
func (s *ModelScope) ListFor(client string, x RouteKeyExpander) []convert.Model {
	out := s.List()
	if x == nil || client == "" || x.RouteClient() != client {
		return out
	}
	seen := map[string]bool{}
	for _, m := range out {
		seen[m.ID] = true
	}
	for _, m := range out {
		base, effort, ok := SplitEffort(m.ID)
		if !ok || seen[base] || matchAny(s.c.ExcludeModels, base) {
			continue
		}
		if key, ok := x.RouteTarget(base, effort); ok && key == m.ID {
			seen[base] = true
			out = append(out, convert.Model{ID: base, Created: m.Created})
		}
	}
	slices.SortFunc(out, func(a, b convert.Model) int { return cmp.Compare(a.ID, b.ID) })
	return out
}
