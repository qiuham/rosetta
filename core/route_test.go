package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rosetta/sdk/convert"
)

// keySet 是测试用的 Scope：路由键 → 上游的名字。
type keySet map[string]string

func (k keySet) Accepts(key string) bool           { _, ok := k[key]; return ok }
func (k keySet) Resolve(key string) (string, bool) { v, ok := k[key]; return v, ok }

func keys(ks ...string) keySet {
	out := keySet{}
	for _, k := range ks {
		out[k] = "up-" + k
	}
	return out
}

func stage(ts ...StageTarget) Stage { return Stage{Targets: ts} }

func group(weight uint32, ids ...string) StageTarget { return StageTarget{Nodes: ids, Weight: weight} }

// routeServer 建一个只挑节点、不发请求的 Server：节点 a～d，入口 POST /x。
func routeServer(t *testing.T, routes []Route, mod ...func(*Snapshot)) *Server[int, int] {
	t.Helper()
	s := newTestServer()
	applyRoutes(t, s, routes, mod...)
	return s
}

func applyRoutes(t *testing.T, s *Server[int, int], routes []Route, mod ...func(*Snapshot)) {
	t.Helper()
	snap := &Snapshot{Pools: []Pool{{Name: "p"}}, Entries: entriesFor("POST /x")}
	for _, id := range []string{"a", "b", "c", "d"} {
		snap.Nodes = append(snap.Nodes, Node{ID: id, Pool: "p", Converter: "conv"})
	}
	for _, r := range routes {
		r.EntryPath, r.Pool = "POST /x", "p"
		snap.Routes = append(snap.Routes, r)
	}
	for _, f := range mod {
		f(snap)
	}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
}

// picks 连挑 n 次，把节点编号接起来；每次先查 Explain 说的下一个和真挑的一样。
func picks(t *testing.T, s *Server[int, int], key string, n int) string {
	t.Helper()
	out := ""
	for range n {
		p, ok := s.View().Explain("POST /x", Caller{}, Inspect{RouteKey: key})
		if !ok {
			t.Fatal("没有路由")
		}
		res := s.picker.pick(s.snap.Load(), &p.Route, p.Key, nil, time.Now())
		if res.node == nil {
			return out + "-"
		}
		if p.Next != res.node.ID {
			t.Fatalf("Explain 说下一个是 %s，挑到 %s", p.Next, res.node.ID)
		}
		out += p.Next
	}
	return out
}

func TestStrategies(t *testing.T) {
	ejectA := func(s *Snapshot) { s.Nodes[0].Ejections = []Ejection{{Until: time.Now().Add(time.Hour)}} }
	for _, c := range []struct {
		name, strategy string
		stages         []Stage
		mod            func(*Snapshot)
		want           string
	}{
		{"先满：目标、节点都按声明顺序", StrategyFillFirst, []Stage{stage(group(1, "b", "a"), group(9, "c"))}, nil, "bbbb"},
		{"先满：第一个用不了", StrategyFillFirst, []Stage{stage(group(1, "a", "c"), group(1, "b"))}, ejectA, "cccc"},
		{"轮转：目标等权、不看权重，目标里再轮", StrategyRoundRobin, []Stage{stage(group(5, "a", "b"), group(1, "c"))}, nil, "acbcacbc"},
		{"不写策略按轮转", "", []Stage{stage(group(5, "a"), group(1, "b"))}, nil, "abab"},
		{"加权：和目标里几个节点无关", StrategyWeightedRoundRobin, []Stage{stage(group(3, "a"), group(1, "b", "c"))}, nil, "aabaaaca"},
		{"加权：权重 0 当 1", StrategyWeightedRoundRobin, []Stage{stage(group(0, "a"), group(1, "b"))}, nil, "abab"},
		{"全不能用的目标不参加", StrategyWeightedRoundRobin, []Stage{stage(group(9, "a"), group(1, "b"), group(1, "c"))}, ejectA, "bcbc"},
		{"前一阶段都不能用才到下一阶段", "", []Stage{stage(group(1, "a")), stage(group(1, "b"), group(1, "c"))}, ejectA, "bcbc"},
		{"重复的节点只算第一次", "", []Stage{stage(group(1, "a", "b"), group(1, "b")), stage(group(1, "a"))}, nil, "abab"},
		{"没写阶段是整个池", "", nil, nil, "abcdab"},
		{"空的阶段没有候选", "", []Stage{stage(group(1))}, nil, "-"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var mods []func(*Snapshot)
			if c.mod != nil {
				mods = append(mods, c.mod)
			}
			s := routeServer(t, []Route{{ID: "r", Strategy: c.strategy, Stages: c.stages}}, mods...)
			if got := picks(t, s, "m", len(c.want)); got != c.want {
				t.Fatalf("挑到 %s，要 %s", got, c.want)
			}
		})
	}
}

// 轮转状态按路由分开；换快照阶段没变就接着轮，变了重新来。
func TestTurnState(t *testing.T) {
	rs := func(second string) []Route {
		return []Route{{ID: "1", Key: KeyMatch{Exact: "m1"}, Stages: []Stage{stage(group(1, "a"), group(1, second))}},
			{ID: "2", Stages: []Stage{stage(group(1, "a"), group(1, "b"))}}}
	}
	s := routeServer(t, rs("b"))
	if got := picks(t, s, "m1", 1) + picks(t, s, "m2", 1); got != "aa" {
		t.Fatalf("两条路由各轮各的：%s", got)
	}
	applyRoutes(t, s, rs("b"))
	if got := picks(t, s, "m1", 1); got != "b" {
		t.Fatalf("换快照接着轮：%s", got)
	}
	_ = picks(t, s, "m1", 1)
	applyRoutes(t, s, rs("c"))
	if got := picks(t, s, "m1", 2); got != "ac" {
		t.Fatalf("阶段变了重新轮：%s", got)
	}
	applyRoutes(t, s, rs("c")[1:])
	if len(s.picker.turns) != 1 {
		t.Fatalf("删掉的路由要清掉轮转状态：%d", len(s.picker.turns))
	}
}

// 路由只按客户端原来的键（最后一项）锁定，锁定后不看后面的；再在它的候选里选键。
func TestMatchRoute(t *testing.T) {
	routes := []Route{
		{ID: "rule", Key: KeyMatch{Exact: "g"}, Need: Attrs{"count": "upstream"}, Stages: []Stage{stage(group(1, "a")), {Fallback: true, Targets: []StageTarget{group(1, "b")}}}},
		{ID: "high", Key: KeyMatch{Exact: "g-high"}},
		{ID: "all"},
	}
	for _, c := range []struct {
		name            string
		a, b            Node
		keys            []string
		route, key, why string
	}{
		{"先用展开的键", Node{Scope: keys("g", "g-high")}, Node{}, []string{"g-high", "g"}, "rule", "g-high", ""},
		{"展开的没人接用原来的", Node{Scope: keys("g")}, Node{Scope: keys()}, []string{"g-high", "g"}, "rule", "g", ""},
		{"兜底的号接展开的键也不抢", Node{Scope: keys("g")}, Node{Scope: keys("g-high")}, []string{"g-high", "g"}, "rule", "g", ""},
		{"规则的号都不接才看兜底", Node{Scope: keys()}, Node{Scope: keys("g")}, []string{"g-high", "g"}, "rule", "g", ""},
		{"暂停的不算接", Node{Scope: keys("g-high"), Paused: true}, Node{Scope: keys("g")}, []string{"g-high", "g"}, "rule", "g", ""},
		{"都不接用第一个键，不掉到后面的路由", Node{Scope: keys()}, Node{Scope: keys()}, []string{"g-high", "g"}, "rule", "g-high", ExplainNoNode},
		{"别的键走后面的路由", Node{}, Node{}, []string{"o3"}, "all", "o3", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := routeServer(t, routes, func(sn *Snapshot) {
				for i := range sn.Routes {
					sn.Routes[i].Expand = func(Caller, Inspect) ([]string, func(string, string) bool) { return c.keys, nil }
				}
				for i, n := range []Node{c.a, c.b} {
					sn.Nodes[i].Scope, sn.Nodes[i].Paused = n.Scope, n.Paused
					sn.Nodes[i].Attrs = Attrs{"count": "upstream"}
				}
			})

			r, key, ok := s.View().MatchRoute("POST /x", Caller{}, Inspect{RouteKey: c.keys[len(c.keys)-1]})
			if !ok || r.ID != c.route || key != c.key {
				t.Fatalf("得到 %s %s %v，要 %s %s", r.ID, key, ok, c.route, c.key)
			}
			if res := s.picker.pick(s.snap.Load(), &r, key, nil, time.Now()); res.why != c.why {
				t.Fatalf("why 得到 %q，要 %q", res.why, c.why)
			}
		})
	}
	s := routeServer(t, routes[:1])
	if _, _, ok := s.View().MatchRoute("POST /x", Caller{}, Inspect{RouteKey: "o3"}); ok {
		t.Fatal("原来的键没有路由就是没有，不看展开的键")
	}
	if r, _, _ := s.View().MatchRoute("POST /x", Caller{}, Inspect{RouteKey: "g"}); !r.Contains("a") || !r.Contains("b") || r.Contains("c") {
		t.Fatal("Contains 要看全部阶段")
	}
}

// Candidates 说每个候选为什么不能用；按键摘除只挡这个键。
func TestCandidates(t *testing.T) {
	until := time.Now().Add(time.Hour).Round(0)
	s := routeServer(t, []Route{{ID: "r", Need: Attrs{"k": "v"}, Stages: []Stage{stage(group(2, "a", "b")), stage(group(1, "c", "d"))}}}, func(sn *Snapshot) {
		for i := range sn.Nodes {
			sn.Nodes[i].Attrs = Attrs{"k": "v"}
		}
		sn.Nodes[0].Paused = true
		sn.Nodes[1].Scope = keys("别的")
		sn.Nodes[2].Attrs = nil
		sn.Nodes[3].Ejections = []Ejection{{Key: "m", Until: until, Kind: convert.KindQuota, Reason: "usage_limit"},
			{Until: until.Add(-time.Minute), Kind: convert.KindCapacity}}
	})
	p, ok := s.View().Explain("POST /x", Caller{}, Inspect{RouteKey: "m"})
	if !ok || p.Next != "" || len(p.Candidates) != 4 {
		t.Fatalf("得到 %+v", p)
	}
	for i, skip := range []string{SkipPaused, SkipKey, SkipNeed, SkipEjected} {
		if x := p.Candidates[i]; x.Skip != skip || x.Stage != i/2 {
			t.Errorf("第 %d 个得到 %+v，要 %s", i, x, skip)
		}
	}
	if x := p.Candidates[3]; !x.Until.Equal(until) || x.Kind != convert.KindQuota || x.Reason != "usage_limit" {
		t.Errorf("要给恢复得最晚的那条：%+v", x)
	}
	d := s.snap.Load().nodes["d"]
	if len(s.picker.blocked(d, "m2", time.Now())) != 1 {
		t.Error("按键摘除不该挡别的键")
	}
	s.picker.eject(d, Ejection{Key: "m3", Until: until}, time.Now())
	if len(s.picker.blocked(d, "m3", time.Now())) != 2 || len(s.picker.blocked(d, "m2", time.Now())) != 1 {
		t.Error("本地摘除也分键")
	}
}

func TestRouteErrors(t *testing.T) {
	for want, r := range map[string]Route{
		"没有策略":   {Strategy: "random"},
		"没有改绑方式": {Session: SessionPolicy{RebindOn: "x"}},
		"节点 zz":  {Stages: []Stage{stage(group(1, "zz"))}},
		"编号写了两次": {ID: "dup"},
		"通配":     {Key: KeyMatch{Glob: "["}},
	} {
		r.EntryPath, r.Pool = "POST /x", "p"
		err := newTestServer().Apply(&Snapshot{Pools: []Pool{{Name: "p"}}, Entries: entriesFor("POST /x"),
			Routes: []Route{{ID: "dup", EntryPath: "POST /x", Pool: "p"}, r}})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("要说 %s：%v", want, err)
		}
	}
}

// keyedEntry 的路由键、模型名是 X-Model 头。
type keyedEntry struct{ lineEntry }

func (keyedEntry) Inspect(r *Req) (Inspect, error) {
	m := r.Header.Get("X-Model")
	return Inspect{RouteKey: m, Client: convert.ClientInfo{Model: m}}, nil
}

// attemptLog 记每次 Build 看到的 Attempt。
type attemptLog struct {
	nodeUp
	got *[]Attempt
}

func (u attemptLog) Build(in Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	*u.got = append(*u.got, *a)
	return u.nodeUp.Build(in, a)
}

// 展开的键里原来的键不在最后也按它锁定路由；选中的键按节点解析成 Attempt.Model，客户端写的名字不变；
// Side 走同一条路，没给路由键时 Model 是空的。
func TestAttemptModel(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) }))
	defer up.Close()
	var got []Attempt
	var before string
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": keyedEntry{}}, Callers: anyCaller{}, Credentials: tokenCreds{},
		Upstreams:     map[string]Upstream[int, int]{"conv": attemptLog{got: &got}},
		BeforeAttempt: func(_ context.Context, a *Attempt) { before = a.Model }})
	if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"),
		Nodes: []Node{{ID: "a", Pool: "p", Converter: "conv", Scope: keys("g-low"), Endpoint: Endpoint{BaseURL: up.URL}}},
		Routes: []Route{{ID: "low", EntryPath: "POST /x", Pool: "p", Key: KeyMatch{Exact: "g-low"}, Stages: []Stage{{}}}, {ID: "g", EntryPath: "POST /x", Pool: "p", Key: KeyMatch{Exact: "g"}, Expand: func(_ Caller, i Inspect) ([]string, func(string, string) bool) {
			return []string{i.RouteKey + "-high", i.RouteKey, i.RouteKey + "-low"}, nil
		}}}}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	req, _ := http.NewRequest("POST", ts.URL+"/x", strings.NewReader("{}"))
	req.Header.Set("X-Model", "g")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 200 || len(got) != 1 || got[0].Model != "up-g-low" || got[0].Client.Model != "g" || before != "up-g-low" {
		t.Fatalf("得到 %d %+v，BeforeAttempt 看到 %q", res.StatusCode, got, before)
	}
	for key, want := range map[string]string{"g-low": "up-g-low", "": ""} {
		got = nil
		if _, err := s.Send(context.Background(), Side[int, int]{Node: "a", Mid: new(int), RouteKey: key}); err != nil || got[0].Model != want {
			t.Fatalf("Side %q：%v %+v", key, err, got)
		}
	}
}

func TestStrategyChangeResetsTurn(t *testing.T) {
	for _, viaFill := range []bool{false, true} {
		rs := []Route{{ID: "r", Strategy: StrategyWeightedRoundRobin, Stages: []Stage{stage(group(100, "a"), group(1, "b"))}}}
		s := routeServer(t, rs)
		_ = picks(t, s, "m", 30)
		if viaFill {
			rs[0].Strategy = StrategyFillFirst
			applyRoutes(t, s, rs)
			_ = picks(t, s, "m", 1)
		}
		rs[0].Strategy = StrategyRoundRobin
		applyRoutes(t, s, rs)
		if got := picks(t, s, "m", 6); got != "ababab" {
			t.Fatalf("经过 fill_first=%t：%s", viaFill, got)
		}
	}
}

// 同一请求取得入口后切快照，规则、展开后的键、准入和实际处理都必须仍来自旧视图。
func TestViewKeepsMatchedSnapshot(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok\n")) }))
	defer up.Close()
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": keyedEntry{}}, Callers: anyCaller{}, Credentials: tokenCreds{}, Upstreams: map[string]Upstream[int, int]{"conv": nodeUp{}}})
	defer s.CloseIdle()
	routes := []Route{{ID: "old", Stages: []Stage{stage(group(1, "a", "b"))}, Expand: func(Caller, Inspect) ([]string, func(string, string) bool) {
		return []string{"m-high", "m"}, func(id, key string) bool { return id == "a" }
	}}}
	applyRoutes(t, s, routes, func(sn *Snapshot) { sn.Nodes[0].Endpoint.BaseURL = up.URL; sn.Nodes[0].Scope = keys("m-high") })
	req := httptest.NewRequest("POST", "/x", strings.NewReader("{}"))
	req.Header.Set("X-Model", "m")
	view := s.View()
	e, ok := view.Entry(req)
	if !ok {
		t.Fatal("缺入口")
	}
	applyRoutes(t, s, []Route{{ID: "new", Stages: []Stage{{}}}})
	plan, ok := view.Explain(e.Path, Caller{}, Inspect{RouteKey: "m"})
	if !ok || plan.Route.ID != "old" || plan.Key != "m-high" || plan.Next != "a" || !view.Accepts(plan.Route, plan.Key, "a") || view.Accepts(plan.Route, plan.Key, "b") {
		t.Fatalf("混用了新旧快照或展开约束失效：%+v", plan)
	}
	w := httptest.NewRecorder()
	view.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("旧入口应继续使用旧节点：%d %s", w.Code, w.Body.String())
	}
}
