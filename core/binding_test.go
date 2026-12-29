package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/sdk/convert"
)

// bindReader 把上游非 2xx 回成 RetryOther 信号：429 是限流（要改绑），5xx 是容量（临时换号不改绑）。
type bindReader struct{ status int }

func (r *bindReader) ReadHead(status int, _ Header) Head { r.status = status; return Head{} }
func (r *bindReader) Feed(_ RawEvent, out *Step[int]) {
	out.Events, out.Flush = append(out.Events, 1), true
}
func (r *bindReader) Finish(*Step[int]) bool { return true }
func (r *bindReader) Classify(e *ErrReply) Verdict {
	switch {
	case e.Status == http.StatusTooManyRequests:
		return Verdict{Signal: Signal{Then: RetryOther, Kind: convert.KindRateLimit}, Failure: Failure{Status: e.Status}}
	case e.Status >= 500:
		return Verdict{Signal: Signal{Then: RetryOther, Kind: convert.KindCapacity}, Failure: Failure{Status: e.Status}}
	}
	return Verdict{Signal: Signal{Then: Return}, Failure: Failure{Status: e.Status, Message: "x"}}
}

type bindUp struct{}

func (bindUp) Format() string { return "b" }
func (bindUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/up",
		Header: Header{{Name: "authorization", Slot: SlotRequired}}}, &bindReader{}, nil
}

// TestBindingTable：绑定的取、覆盖、过期、满了丢最久没用的。
func TestBindingTable(t *testing.T) {
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	s := newSessions(2, time.Minute, 0, 0)
	node := func(id string) nodeKey { return nodeKey{id, 1} }
	get := func(key string, at, ttl time.Duration) string {
		k, _ := s.bound(key, now.Add(at), ttl)
		return k.id
	}
	s.bind("a", node("n1"), now)
	s.bind("a", node("n2"), now.Add(time.Second))
	if got := get("a", time.Second, 0); got != "n2" {
		t.Fatalf("覆盖后得到 %q", got)
	}
	s.bind("b", node("n3"), now.Add(2*time.Second))
	_ = get("a", 2*time.Second, 0) // a 最近用过
	s.bind("c", node("n4"), now.Add(3*time.Second))
	if get("b", 3*time.Second, 0) != "" || get("a", 3*time.Second, 0) != "n2" {
		t.Fatal("满了应该丢最久没用的 b")
	}
	if get("c", 2*time.Minute, time.Hour) != "n4" {
		t.Fatal("给了 ttl 要按给的算")
	}
	if get("c", 2*time.Minute, 0) != "" || get("c", 3*time.Second, 0) != "" {
		t.Fatal("过期要删掉")
	}
}

// bindCreds 记每次取凭据时节点是不是不许换；busy 里的节点回“并发满”。
type bindCreds struct {
	tokenCreds
	rig *bindRig
}

func (c bindCreds) Get(ctx context.Context, node string, gen uint64) (Credential, error) {
	c.rig.mu.Lock()
	c.rig.pinned = append(c.rig.pinned, PinnedFrom(ctx))
	busy := c.rig.busy[node]
	c.rig.mu.Unlock()
	if busy {
		return Credential{}, &CredError{Kind: Later, Err: errors.New("busy"), SignalKind: convert.KindCapacity, Reason: "concurrency",
			Failure: Failure{Status: http.StatusTooManyRequests}}
	}
	return c.tokenCreds.Get(ctx, node, gen)
}

// bindRig 是测会话绑定的一套：n1、n2 两个节点各在一个阶段，上游按 fail 回状态码。
type bindRig struct {
	t      *testing.T
	s      *Server[int, int]
	ts, up *httptest.Server
	policy SessionPolicy

	mu     sync.Mutex
	paths  []string
	pinned []bool
	fail   map[string]int
	busy   map[string]bool
}

func newBindRig(t *testing.T, rebind string) *bindRig {
	b := &bindRig{t: t, policy: SessionPolicy{Affinity: true, RebindOn: rebind}, fail: map[string]int{}, busy: map[string]bool{}}
	b.up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		node := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/up")
		b.mu.Lock()
		b.paths = append(b.paths, node)
		st := b.fail[node]
		b.mu.Unlock()
		if st != 0 {
			w.WriteHeader(st)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(b.up.Close)
	b.s = New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": stickyEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": bindUp{}}, Callers: anyCaller{}, Credentials: bindCreds{rig: b}})
	b.ts = httptest.NewServer(b.s.Handler())
	t.Cleanup(b.ts.Close)
	b.apply("n1", "n2")
	return b
}

// apply 按 order 的先后一个节点一个阶段；mod 改快照。
func (b *bindRig) apply(first, second string, mod ...func(*Snapshot)) {
	b.t.Helper()
	snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 2, MaxWait: time.Millisecond}}}, Entries: entriesFor("POST /x"),
		Routes: []Route{{EntryPath: "POST /x", Pool: "p", Strategy: StrategyFillFirst, Session: b.policy,
			Stages: []Stage{{Targets: []StageTarget{{Nodes: []string{first}}}}, {Targets: []StageTarget{{Nodes: []string{second}}}}}}},
		Nodes: []Node{{ID: "n1", Gen: 1, Pool: "p", Converter: "conv", Endpoint: Endpoint{BaseURL: b.up.URL + "/n1"}},
			{ID: "n2", Gen: 1, Pool: "p", Converter: "conv", Endpoint: Endpoint{BaseURL: b.up.URL + "/n2"}}}}
	for _, f := range mod {
		f(snap)
	}
	if err := b.s.Apply(snap); err != nil {
		b.t.Fatal(err)
	}
}

// want 发一个会话 s 的请求，查状态码和依次发到的节点。
func (b *bindRig) want(why string, code int, nodes string) {
	b.t.Helper()
	b.mu.Lock()
	b.paths, b.pinned = nil, nil
	b.mu.Unlock()
	req, _ := http.NewRequest("POST", b.ts.URL+"/x", strings.NewReader("{}"))
	req.Header.Set("X-Session", "s")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	_, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	b.mu.Lock()
	defer b.mu.Unlock()
	if got := strings.Join(b.paths, ","); res.StatusCode != code || got != nodes {
		b.t.Fatalf("%s：得到 %d %q，要 %d %q", why, res.StatusCode, got, code, nodes)
	}
}

func eject(kind convert.Kind) func(*Snapshot) {
	return func(s *Snapshot) {
		s.Nodes[0].Ejections = []Ejection{{Until: time.Now().Add(time.Hour), Kind: kind}}
	}
}

// 成功后绑定；阶段变了仍用绑定的节点；5xx、并发满只借用；429 改绑。
func TestRebindQuota(t *testing.T) {
	b := newBindRig(t, "")
	b.want("第一次", 200, "n1")
	b.apply("n2", "n1")
	b.want("绑定优先于阶段", 200, "n1")
	b.fail["n1"] = 503
	b.want("503 借用 n2", 200, "n1,n2")
	delete(b.fail, "n1")
	b.want("5xx 不改绑", 200, "n1")
	b.busy["n1"] = true
	b.want("并发满借用 n2", 200, "n2")
	delete(b.busy, "n1")
	b.want("并发满不改绑", 200, "n1")
	b.fail["n1"] = 429
	b.want("429 换到 n2", 200, "n1,n2")
	delete(b.fail, "n1")
	b.apply("n1", "n2")
	b.want("429 改绑到 n2", 200, "n2")
}

// 绑定的节点进来时就在摘除：按摘除的大类定借用还是改绑。
func TestRebindEjected(t *testing.T) {
	for _, c := range []struct {
		rebind string
		kind   convert.Kind
		after  string
	}{
		{RebindQuota, convert.KindCapacity, "n1"},
		{RebindQuota, convert.KindQuota, "n2"},
		{RebindAny, convert.KindCapacity, "n2"},
	} {
		b := newBindRig(t, c.rebind)
		b.want("第一次", 200, "n1")
		b.apply("n1", "n2", eject(c.kind))
		b.want("摘除中用 n2", 200, "n2")
		b.apply("n1", "n2")
		b.want(c.rebind+" "+string(c.kind)+" 恢复以后", 200, c.after)
	}
}

// any：5xx 也改绑。
func TestRebindAny(t *testing.T) {
	b := newBindRig(t, RebindAny)
	b.want("第一次", 200, "n1")
	b.fail["n1"] = 503
	b.want("503 换到 n2", 200, "n1,n2")
	delete(b.fail, "n1")
	b.want("改绑到 n2", 200, "n2")
}

// never：没绑定时可以换；绑定以后失败、摘除、并发满都不换，取凭据时看得到不许换。
func TestRebindNever(t *testing.T) {
	b := newBindRig(t, RebindNever)
	b.fail["n1"] = 429
	b.want("没绑定可以换", 200, "n1,n2")
	if b.pinned[0] || b.pinned[1] {
		t.Fatal("没绑定不该是不许换")
	}
	delete(b.fail, "n1")
	b.want("绑在 n2", 200, "n2")
	if len(b.pinned) != 1 || !b.pinned[0] {
		t.Fatalf("绑定以后要看得到不许换：%v", b.pinned)
	}
	b.fail["n2"] = 429
	b.want("429 报错不换", 429, "n2")
	b.fail["n2"] = 503
	b.want("503 报错不换", 503, "n2")
	delete(b.fail, "n2")
	b.busy["n2"] = true
	b.want("并发满报错不换", 429, "")
	delete(b.busy, "n2")
	b.apply("n1", "n2", func(s *Snapshot) { s.Nodes[1].Ejections = []Ejection{{Until: time.Now().Add(time.Hour)}} })
	b.want("摘除中报错不换", 429, "")
	b.apply("n1", "n2")
	b.want("还绑在 n2", 200, "n2")
}

// 绑定作废：世代变了、暂停、不在候选里、不接这个键。连 never 也重新挑。
func TestBindingInvalid(t *testing.T) {
	for name, mod := range map[string]func(*Snapshot){
		"世代变了":  func(s *Snapshot) { s.Nodes[1].Gen = 2 },
		"暂停":    func(s *Snapshot) { s.Nodes[1].Paused = true },
		"不在候选里": func(s *Snapshot) { s.Routes[0].Stages = s.Routes[0].Stages[:1] },
		"不接这个键": func(s *Snapshot) { s.Nodes[1].Scope = keySet{"别的": ""} },
	} {
		b := newBindRig(t, RebindNever)
		b.apply("n2", "n1")
		b.want("第一次", 200, "n2")
		b.apply("n1", "n2", mod)
		b.want(name, 200, "n1")
		b.apply("n1", "n2")
		b.want(name+"以后绑在 n1", 200, "n1")
	}
}

// 绑定的节点没有这种请求要的属性：只借用，不动会话的绑定。Affinity 关着时不粘。
func TestBindingNeedAndAffinity(t *testing.T) {
	b := newBindRig(t, RebindNever)
	b.want("第一次", 200, "n1")
	b.apply("n1", "n2", func(s *Snapshot) {
		s.Routes[0].Need = Attrs{"count": "upstream"}
		s.Nodes[1].Attrs = Attrs{"count": "upstream"}
	})
	b.want("借用有属性的 n2", 200, "n2")
	b.apply("n2", "n1")
	b.want("还绑在 n1", 200, "n1")
	b.policy.Affinity = false
	b.apply("n2", "n1")
	b.want("不粘", 200, "n2")
}
