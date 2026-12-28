package core

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

type nopUp struct{}

func (nopUp) Format() string { return "x" }
func (nopUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return nil, nil, nil
}

type nopEntry struct{}

func (nopEntry) Format() string                   { return "x" }
func (nopEntry) Inspect(*Req) (Inspect, error)    { return Inspect{}, nil }
func (nopEntry) Decode(*Req) (*int, error)        { return nil, nil }
func (nopEntry) Writer(Inspect) ClientWriter[int] { return nil }

func newTestServer() *Server[int, int] {
	return New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": nopEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": nopUp{}}})
}

// 快照有一处引用不对就整份不要，旧的照用（5.5）。
func TestApplyRejects(t *testing.T) {
	s := newTestServer()
	good := &Snapshot{Pools: []Pool{{Name: "p"}}, Nodes: []Node{{ID: "a", Pool: "p", Converter: "conv", Weight: 1}},
		Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}}
	if err := s.Apply(good); err != nil {
		t.Fatal(err)
	}
	bad := &Snapshot{Pools: []Pool{{Name: "p"}}, Nodes: []Node{{ID: "ag03", Pool: "p", Converter: "antigravity", Weight: 1}}}
	err := s.Apply(bad)
	if err == nil || !strings.Contains(err.Error(), "节点 ag03：转换器 antigravity 不在本程序里") {
		t.Fatalf("要拒绝：%v", err)
	}
	if s.snap.Load().snap != good {
		t.Fatal("拒绝以后旧快照要照用")
	}
}

// Apply 一份 1,000 个节点的快照不超过 100 毫秒（10.2）。
func TestApply1000(t *testing.T) {
	s := newTestServer()
	snap := &Snapshot{Pools: []Pool{{Name: "p"}}, Entries: entriesFor("POST /x")}
	for i := range 1000 {
		snap.Nodes = append(snap.Nodes, Node{ID: "n" + strconv.Itoa(i), Pool: "p", Converter: "conv", Weight: 1})
		snap.Routes = append(snap.Routes, Route{EntryPath: "POST /x", Key: KeyMatch{Exact: "m" + strconv.Itoa(i)}, Pool: "p"})
	}
	t0 := time.Now()
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	d := time.Since(t0)
	t.Logf("Apply 1000 个节点、1000 条路由：%v", d)
	if d > 100*time.Millisecond {
		t.Fatalf("太慢：%v", d)
	}
}

// 粘性：同一组节点下，同一个粘性键总落在同一个节点；调用方不同就分开算；摘除后换到别的，恢复后回来（问题 2）。
func TestRendezvous(t *testing.T) {
	ps := &poolState{pool: Pool{Name: "p"}}
	for _, id := range []string{"cx01", "cx02", "cx03"} {
		ps.nodes = append(ps.nodes, &Node{ID: id, Weight: 1})
	}
	p := newPicker()
	now := time.Now()
	first := p.pick(ps, &Route{}, "k", nil, "alice\x00s1", now, "").node
	for range 10 {
		if n := p.pick(ps, &Route{}, "k", nil, "alice\x00s1", now, "").node; n != first {
			t.Fatalf("同一个粘性键换了节点：%s → %s", first.ID, n.ID)
		}
	}
	p.eject(first, "", now.Add(time.Minute), now)
	if n := p.pick(ps, &Route{}, "k", nil, "alice\x00s1", now, "").node; n == first {
		t.Fatal("摘除的节点还被挑中")
	}
	if n := p.pick(ps, &Route{}, "k", nil, "alice\x00s1", now.Add(2*time.Minute), "").node; n != first {
		t.Fatal("摘除到期以后要回到原节点")
	}
}

// TestHeaderOnly：白名单不分大小写、顺序不变、重复项都留；nil 原样返回，空表一个不留。
func TestHeaderOnly(t *testing.T) {
	h := Header{{Name: "Request-Id", Value: "a"}, {Name: "content-type", Value: "b"}, {Name: "Retry-After", Value: "1"}, {Name: "Retry-After", Value: "2"}}
	got := h.Only([]string{"Content-Type", "retry-after"})
	if len(got) != 3 || got[0].Value != "b" || got[1].Value != "1" || got[2].Value != "2" {
		t.Fatalf("得到 %v", got)
	}
	if len(h.Only(nil)) != 4 || len(h.Only([]string{})) != 0 {
		t.Fatal("nil 全留，空表全去")
	}
}

// 节点写了 Group 时，粘性散列用它代替池名：挪进别的池的节点，同一个粘性键还落在原来的节点上。
func TestRendezvousGroup(t *testing.T) {
	var old, moved []*Node
	for _, id := range []string{"cx01", "cx02", "cx03", "cx04"} {
		old = append(old, &Node{ID: id, Weight: 1})
		moved = append(moved, &Node{ID: id, Weight: 1, Group: "codex"})
	}
	for i := range 50 {
		key := fmt.Sprint("alice\x00s", i)
		if a, b := rendezvous(old, "codex", key), rendezvous(moved, "accounts", key); a.ID != b.ID {
			t.Fatalf("粘性键 %d：池 codex 里挑 %s，分组 codex 挪进池 accounts 后挑 %s", i, a.ID, b.ID)
		}
	}
}

// 节点按路由键筛（Keys、Except），按层挑：Tier 小的先用，层内轮流；这一层都摘除了才用下一层。
// 路由的 Need 只挑带这些属性的节点；池里没有节点能接这个键时路由不算匹配，看下一条（业务里：没有号接这个模型）。
func TestTiersAndKeys(t *testing.T) {
	a := Node{ID: "a", Pool: "p", Converter: "x", Weight: 1, Tier: 1, Keys: []KeyMatch{{Glob: "gpt-*"}}, Except: []KeyMatch{{Exact: "gpt-x"}}}
	b := Node{ID: "b", Pool: "p", Converter: "x", Weight: 1, Tier: 1, Keys: []KeyMatch{{Prefix: "gpt-"}}}
	c := Node{ID: "c", Pool: "p", Converter: "x", Weight: 1, Keys: []KeyMatch{{Exact: "claude-1"}}, Attrs: Attrs{"count": "upstream"}}
	d := Node{ID: "d", Pool: "p", Converter: "x", Weight: 1, Tier: 2, Keys: []KeyMatch{{Glob: "*"}}}
	idle := Node{ID: "idle", Pool: "p", Converter: "x", Weight: 0} // 不参加挑选：Keys 为 nil（都接）也不算
	snap := &Snapshot{Pools: []Pool{{Name: "p"}}, Nodes: []Node{a, b, c, d, idle}, Entries: entriesFor("POST /e"),
		Routes: []Route{{EntryPath: "POST /e", Pool: "p", Need: Attrs{"count": "upstream"}, Attrs: Attrs{"count": "upstream"}},
			{EntryPath: "POST /e", Pool: "p", Attrs: Attrs{"count": "local"}}}}
	cp, err := compile(snap, map[string]bool{"x": true}, map[string]bool{"POST /e": true})
	if err != nil {
		t.Fatal(err)
	}
	p, now := newPicker(), time.Now()
	pick := func(key string) string {
		r, ok := cp.route("POST /e", key, "")
		if !ok {
			return "-"
		}
		n := p.pick(cp.pools["p"], &r, key, nil, "", now, "").node
		if n == nil {
			return "?"
		}
		return n.ID
	}
	seq := func(key string, n int) string {
		s := ""
		for range n {
			s += pick(key)
		}
		return s
	}
	for _, c := range []struct{ key, want string }{
		{"gpt-5", "abab"},    // 第 1 层的 a、b 轮流；第 2 层的 d 不用
		{"gpt-x", "bbbb"},    // a 排除了 gpt-x
		{"claude-1", "cccc"}, // 第 0 层；Need 那条路由先匹配
		{"o3", "dddd"},       // 只有 d 接
	} {
		if got := seq(c.key, 4); got != c.want {
			t.Errorf("%s：挑到 %s，要 %s", c.key, got, c.want)
		}
	}
	if r, _ := cp.route("POST /e", "claude-1", ""); r.Attrs["count"] != "upstream" {
		t.Errorf("claude-1 要走带 Need 的路由：%+v", r)
	}
	if r, _ := cp.route("POST /e", "gpt-5", ""); r.Attrs["count"] != "local" {
		t.Errorf("gpt-5 没有带属性的节点，要走第二条路由：%+v", r)
	}
	for _, n := range []*Node{cp.nodes["a"], cp.nodes["b"]} {
		p.eject(n, "", now.Add(time.Minute), now)
	}
	if got := seq("gpt-5", 2); got != "dd" {
		t.Errorf("第 1 层都摘除了，要用第 2 层的 d：%s", got)
	}
	snap.Nodes = []Node{a, idle}
	cp, err = compile(snap, map[string]bool{"x": true}, map[string]bool{"POST /e": true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cp.route("POST /e", "claude-1", ""); ok {
		t.Error("没有节点接 claude-1，路由不该匹配（不参加挑选的节点不算）")
	}
}

// 带 Harness 的路由键只匹配那个客户端的请求（例：Antigravity 的 agy 网关 base 模型名不劫持普通客户端）。
func TestKeyMatchHarness(t *testing.T) {
	n := &Node{ID: "a", Weight: 1, Keys: []KeyMatch{{Exact: "gemini-4-neon", Harness: "agy"}}}
	if n.Accepts("gemini-4-neon") || n.AcceptsFor("gemini-4-neon", "claude_code") || !n.AcceptsFor("gemini-4-neon", "agy") {
		t.Fatal("Harness 不能匹配别的客户端")
	}
}

// 按路由键摘除：只挡这个模型，别的模型照常挑；本地摘除也分路由键。
func TestKeyedEjection(t *testing.T) {
	a := &Node{ID: "a", Weight: 1, Ejections: []Ejection{{Key: "m1", Until: time.Now().Add(time.Hour)}}}
	ps := &poolState{pool: Pool{Name: "p"}, nodes: []*Node{a}}
	p := newPicker()
	now := time.Now()
	if r := p.pick(ps, &Route{}, "m1", nil, "", now, ""); r.node != nil {
		t.Fatalf("m1 在冷却，不应挑到：%+v", r)
	}
	if r := p.pick(ps, &Route{}, "m2", nil, "", now, ""); r.node != a {
		t.Fatalf("m2 不受影响：%+v", r)
	}
	a.Ejections = nil
	p.eject(a, "m1", now.Add(time.Hour), now)
	if r := p.pick(ps, &Route{}, "m1", nil, "", now, ""); r.node != nil {
		t.Fatalf("本地按模型摘除：%+v", r)
	}
	if r := p.pick(ps, &Route{}, "m2", nil, "", now, ""); r.node != a {
		t.Fatalf("别的模型不受影响：%+v", r)
	}
}
