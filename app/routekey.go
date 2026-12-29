package app

import (
	"rosetta/core"
	"rosetta/sdk/llm"
)

// 入口已经提取模型和档位；按快照中的固定顺序展开，不再读请求体。
func routeKeys(expanders []llm.RouteKeyExpander, nodes map[string]nodeInfo) func(core.Caller, core.Inspect) ([]string, func(string, string) bool) {
	return func(caller core.Caller, ins core.Inspect) ([]string, func(string, string) bool) {
		info := ins.Client
		info.Model = ins.RouteKey
		keys := llm.RouteKeys(caller.Harness, info, expanders)
		if len(keys) <= 1 {
			return nil, nil
		}
		return keys, func(id, key string) bool {
			n, ok := nodes[id]
			if !ok {
				return false
			}
			x, _ := n.node.Opts.(llm.RouteKeyExpander)
			return n.scope.AcceptsExpanded(x, info.Model, key)
		}
	}
}
