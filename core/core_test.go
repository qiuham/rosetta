package core

import (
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
	good := &Snapshot{Pools: []Pool{{Name: "p"}}, Nodes: []Node{{ID: "a", Pool: "p", Converter: "conv"}},
		Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}}
	if err := s.Apply(good); err != nil {
		t.Fatal(err)
	}
	bad := &Snapshot{Pools: []Pool{{Name: "p"}}, Nodes: []Node{{ID: "ag03", Pool: "p", Converter: "antigravity"}}}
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
		snap.Nodes = append(snap.Nodes, Node{ID: "n" + strconv.Itoa(i), Pool: "p", Converter: "conv"})
		snap.Routes = append(snap.Routes, Route{ID: strconv.Itoa(i), EntryPath: "POST /x", Key: KeyMatch{Exact: "m" + strconv.Itoa(i)}, Pool: "p"})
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
