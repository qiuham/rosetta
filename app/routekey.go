package app

import (
	"strings"

	"rosetta/core"
	"rosetta/sdk/jsonv"
)

// agyRouteKeyer 是选项能按 agy 网关的 base 模型名 + reasoning_effort 算目标模型（conv/antigravity 实现）。
type agyRouteKeyer interface {
	AgyRouteTarget(model, effort string) (string, bool)
}

// routeKeys 是核心的 RouteKeys 钩子：agy 网关把模型和思考档位拆开（model=gemini-4-neon、reasoning_effort=high）时，
// 先按合成出来的目标模型路由（选到真正支持这个档位的号），没有号接再退回原来的 base 键（该号的最高档回落）。
func (g *Gateway) routeKeys(caller core.Caller, req *core.Req, key string) []string {
	if caller.Harness != "agy" || key == "" || req == nil || len(req.Body) == 0 {
		return nil
	}
	body, ok := req.Memo.(jsonv.Body)
	if !ok {
		body = jsonv.ParseBody(req.Body)
	}
	if body.JSON == nil {
		return nil
	}
	effort := strings.TrimSpace(jsonv.StrField(body.JSON, "reasoning_effort"))
	if effort == "" {
		return nil
	}
	m := g.nodes.Load()
	if m == nil {
		return nil
	}
	for _, n := range *m {
		if r, ok := n.node.Opts.(agyRouteKeyer); ok {
			if target, ok := r.AgyRouteTarget(key, effort); ok {
				return []string{target, key}
			}
		}
	}
	return nil
}

// routeFor 按 RouteKeys 的候选键顺序选第一条有路由的（和核心 serve 里的选法一致）；count 等不走核心尝试循环的入口也用它。
func (g *Gateway) routeFor(entryPath string, caller core.Caller, req *core.Req, ins *core.Inspect) (core.Route, bool) {
	keys := []string{ins.RouteKey}
	if ks := g.routeKeys(caller, req, ins.RouteKey); len(ks) > 0 {
		keys = ks
	}
	for _, k := range keys {
		if rt, ok := g.Core.RouteFor(entryPath, k, caller.Harness); ok {
			ins.RouteKey = k
			return rt, true
		}
	}
	return core.Route{}, false
}
