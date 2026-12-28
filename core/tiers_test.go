package core

import (
	"testing"
	"time"
)

// TestRouteTiers：Route.Tiers 给出只收哪些节点和层，与 Node.Tier 无关；Restrict 路由命中但没有能接的节点时不往后掉。
func TestRouteTiers(t *testing.T) {
	a := Node{ID: "a", Pool: "p", Converter: "x", Weight: 1, Tier: 9, Keys: []KeyMatch{{Exact: "m1"}}, Ejections: []Ejection{{Key: "m1", Until: time.Now().Add(time.Hour)}}}
	b := Node{ID: "b", Pool: "p", Converter: "x", Weight: 1, Tier: 0, Keys: []KeyMatch{{Exact: "m1"}}}
	c := Node{ID: "c", Pool: "p", Converter: "x", Weight: 1, Tier: 0, Keys: []KeyMatch{{Exact: "m1"}}}
	d := Node{ID: "d", Pool: "p", Converter: "x", Weight: 1, Tier: 0}
	snap := &Snapshot{Pools: []Pool{{Name: "p"}}, Nodes: []Node{a, b, c, d}, Entries: entriesFor("POST /e"),
		Routes: []Route{
			{EntryPath: "POST /e", Pool: "p", Key: KeyMatch{Exact: "m2"}, Tiers: map[string]int{"a": 0}, Restrict: true},
			{EntryPath: "POST /e", Pool: "p", Key: KeyMatch{Exact: "m1"}, Tiers: map[string]int{"a": 0, "b": 1}},
			{EntryPath: "POST /e", Pool: "p"},
		}}
	cp, err := compile(snap, map[string]bool{"x": true}, map[string]bool{"POST /e": true})
	if err != nil {
		t.Fatal(err)
	}
	r, ok := cp.route("POST /e", "m1", "")
	if !ok || len(r.Tiers) != 2 {
		t.Fatalf("m1 应走带 Tiers 的路由：%+v %v", r, ok)
	}
	p, now := newPicker(), time.Now()
	// a 在层 0 但被按模型摘除；b 在层 1，应该挑 b（c 不在 Tiers 里，哪怕它在第 0 层）。
	if got := p.pick(cp.pools["p"], &r, "m1", nil, "", now, "").node; got == nil || got.ID != "b" {
		t.Fatalf("应挑 Tiers 里的 b：%+v", got)
	}
	// m2 的规则只收 a，但 a 不接 m2：Restrict 让它算命中，不能掉到最后一条全班路由。
	if r2, ok := cp.route("POST /e", "m2", ""); !ok || !r2.Restrict {
		t.Fatalf("m2 应停在 Restrict 路由：%+v %v", r2, ok)
	}
	// 不在任何路由键里的模型走最后一条全班路由。
	if r3, ok := cp.route("POST /e", "m3", ""); !ok || r3.Restrict {
		t.Fatalf("m3 应走全班路由：%+v %v", r3, ok)
	}
}

// TestRouteWeights：Route.Weights 生效于同层轮流（5:1 → 6 次里 5 次 a、1 次 b）。
func TestRouteWeights(t *testing.T) {
	a := &Node{ID: "a", Weight: 1}
	b := &Node{ID: "b", Weight: 1}
	r := &Route{Tiers: map[string]int{"a": 0, "b": 0}, Weights: map[string]uint32{"a": 5, "b": 1}}
	p := newPicker()
	count := map[string]int{}
	for range 6 {
		n := p.roundRobin([]*Node{a, b}, r)
		if n == nil {
			t.Fatal("roundRobin 没挑到")
		}
		count[n.ID]++
	}
	if count["a"] != 5 || count["b"] != 1 {
		t.Fatalf("权重 5:1 的 6 次分配：%v", count)
	}
}

// 多候选路由键（agy 目标模型 → base 模型）：先试有可用节点的非 Restrict 路由，都没有才用命中的 Restrict 路由。
func TestMatchKeysPrefersServing(t *testing.T) {
	a := Node{ID: "a", Pool: "p", Converter: "x", Weight: 1, Keys: []KeyMatch{{Exact: "k2"}}}
	snap := &Snapshot{Pools: []Pool{{Name: "p"}}, Nodes: []Node{a}, Entries: entriesFor("POST /e"),
		Routes: []Route{
			{EntryPath: "POST /e", Pool: "p", Key: KeyMatch{Exact: "k1"}, Tiers: map[string]int{"a": 0}, Restrict: true},
			{EntryPath: "POST /e", Pool: "p", Key: KeyMatch{Exact: "k2"}, Tiers: map[string]int{"a": 0}},
		}}
	cp, err := compile(snap, map[string]bool{"x": true}, map[string]bool{"POST /e": true})
	if err != nil {
		t.Fatal(err)
	}
	if r, key, ok := cp.matchKeys("POST /e", []string{"k1", "k2"}, ""); !ok || key != "k2" || r.Restrict {
		t.Fatalf("应选有节点的 k2 路由：%+v %q %v", r, key, ok)
	}
	if r, key, ok := cp.matchKeys("POST /e", []string{"k1"}, ""); !ok || key != "k1" || !r.Restrict {
		t.Fatalf("没有可用键时应落到 Restrict：%+v %q %v", r, key, ok)
	}
}
