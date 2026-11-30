package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// baseUp 的请求写 OutRequest.Base：地址不接节点地址，接 Base。
type baseUp struct{ base string }

func (baseUp) Format() string                 { return "b" }
func (baseUp) Mode(string, string, bool) Mode { return Mode{} }
func (u baseUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return &OutRequest{Transport: TransportHTTP, Method: "GET", Base: u.base, Path: "/wham/usage",
		Header: Header{{Name: "authorization", Slot: SlotRequired}}}, &sessReader{}, nil
}

// TestOutRequestBase：Base 不为空时请求发到 Base + Path（例：Codex 的查额度接口不在节点地址 …/codex 下面）；为空时照旧接节点地址。
// 带 TLS 档案的路径（core 自己的连接）由 conv/codex 的第四关 TestOfficialQuota 走到。
func TestOutRequestBase(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	}))
	defer up.Close()
	for _, base := range []string{up.URL + "/backend-api", ""} {
		s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": stickyEntry{}},
			Upstreams: map[string]Upstream[int, int]{"conv": baseUp{base: base}}, Callers: anyCaller{}, Credentials: tokenCreds{}})
		snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
			Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: up.URL + "/backend-api/codex"}}}}
		if err := s.Apply(snap); err != nil {
			t.Fatal(err)
		}
		if res, err := s.Send(context.Background(), Side[int, int]{Node: "n1", Mid: new(int)}); err != nil || res.Status != 200 {
			t.Fatalf("Send：%d %v", res.Status, err)
		}
	}
	if want := "GET /backend-api/wham/usage,GET /backend-api/codex/wham/usage"; strings.Join(paths, ",") != want {
		t.Fatalf("上游收到 %v，要 %s", paths, want)
	}
}

// entriesFor 是测试用的入口：每个路径一个，客户端转换器的名字就是这个路径（测试把 Config.Clients 的键写成路径）。
func entriesFor(paths ...string) []Entry {
	out := make([]Entry, 0, len(paths))
	for _, p := range paths {
		out = append(out, Entry{Path: p, Client: p})
	}
	return out
}
