// Package testkit 是写转换器用的测试工具（设计稿 plan-core-sdk.md 8.4）。1A 先做 Attempt：一次尝试的合同。
package coretest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/core"
	"rosetta/sdk/zstd"
)

// Reply 是假上游的一次回复。From 不是 nil 时按收到的请求现做（例：回复里要用请求里缩短过的工具名）。
type Reply struct {
	Status int
	Header http.Header
	Body   []byte
	From   func(r Recorded) Reply
}

// Recorded 是假上游收到的一个请求。
type Recorded struct {
	Node   string // 发给哪个节点
	Path   string
	Header http.Header
	Body   []byte
}

// AttemptCase 是一个合同样例：一个客户端请求，假上游按顺序回 Replies（不论发给哪个节点）。
type AttemptCase struct {
	Name      string
	EntryPath string // 例："POST /v1/messages"
	Body      []byte
	Nodes     int // 池里几个节点，0 当 1
	Replies   []Reply
	// Check 看结果；可以是 nil（只查通用的合同）。
	Check func(t *testing.T, r *AttemptResult)
}

// AttemptResult 是一个样例跑完看到的东西。
type AttemptResult struct {
	Status   int
	Header   http.Header
	Body     []byte
	Upstream []Recorded
	Builds   int   // Build 调了几次
	Heads    []int // 每次 Build 交出的读者 ReadHead 被调了几次
}

// Attempt 跑一组合同样例。每个样例都用真的核心（core.Server），上游是本机的假服务。除了样例自己的 Check，每个样例都查：
//  1. 回复头只交一次：每个拿到回复的读者，ReadHead 正好调 1 次；没发出去的读者 0 次。
//  2. 中间值只读：Build 前后，中间值（按 JSON 写出来比）不变。
//  3. 每次尝试重新生成：Build 次数等于上游收到的请求数（Build 出错的除外），每次交出的读者是新的。
func Attempt[M, E any](t *testing.T, entries map[string]core.Client[M, E], up core.Upstream[M, E], opts func(node string) any, cases []AttemptCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			r := runAttempt(t, entries, up, opts, c)
			if r.Builds != len(r.Upstream) {
				t.Errorf("Build 调了 %d 次，上游收到 %d 个请求：每次尝试要重新生成", r.Builds, len(r.Upstream))
			}
			for i, n := range r.Heads {
				want := 0
				if i < len(r.Upstream) {
					want = 1
				}
				if n != want {
					t.Errorf("第 %d 次尝试的读者 ReadHead 调了 %d 次，要 %d 次", i+1, n, want)
				}
			}
			if c.Check != nil {
				c.Check(t, r)
			}
		})
	}
}

func runAttempt[M, E any](t *testing.T, entries map[string]core.Client[M, E], up core.Upstream[M, E], opts func(string) any, c AttemptCase) *AttemptResult {
	res := &AttemptResult{}
	var mu sync.Mutex
	next := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") == zstd.Name {
			if d, err := zstd.Decode(b); err == nil {
				b = d // 记解压后的请求体
			}
		}
		mu.Lock()
		node := strings.TrimPrefix(r.URL.Path[:strings.Index(r.URL.Path[1:], "/")+1], "/")
		got := Recorded{Node: node, Path: r.URL.Path, Header: r.Header.Clone(), Body: b}
		res.Upstream = append(res.Upstream, got)
		rep := Reply{Status: http.StatusInternalServerError, Body: []byte(`{"error":{"message":"假上游没有排好的回复"}}`)}
		if next < len(c.Replies) {
			rep = c.Replies[next]
			next++
		}
		mu.Unlock()
		if rep.From != nil {
			rep = rep.From(got)
		}
		for k, vs := range rep.Header {
			w.Header()[k] = vs
		}
		w.WriteHeader(rep.Status)
		_, _ = w.Write(rep.Body)
	}))
	defer srv.Close()
	inst := &instrumented[M, E]{up: up, t: t, res: res}
	ups := map[string]core.Upstream[M, E]{"conv": inst}
	n := max(c.Nodes, 1)
	snap := &core.Snapshot{Version: 1, Pools: []core.Pool{{Name: "p", Retry: core.RetryPolicy{MaxAttempts: 4, MaxWait: time.Millisecond}}}}
	for i := range n {
		id := "n" + string(rune('1'+i))
		var o any
		if opts != nil {
			o = opts(id)
		}
		snap.Nodes = append(snap.Nodes, core.Node{ID: id, Pool: "p", Converter: "conv", Weight: 1, Opts: o,
			Endpoint: core.Endpoint{BaseURL: srv.URL + "/" + id}})
	}
	for p := range entries {
		snap.Routes = append(snap.Routes, core.Route{EntryPath: p, Pool: "p"})
		snap.Entries = append(snap.Entries, EntriesFor(p)...)
	}
	s := core.New(core.Config[M, E]{Clients: entries, Upstreams: ups, Callers: callers{}, Credentials: creds{}, Reporter: quiet{},
		Decoders: map[string]func(io.Reader) (io.Reader, error){zstd.Name: zstd.Reader}})
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	method, path, _ := strings.Cut(c.EntryPath, " ")
	req := httptest.NewRequest(method, path, bytes.NewReader(c.Body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	res.Status, res.Header, res.Body = rec.Code, rec.Header(), rec.Body.Bytes()
	for _, r := range inst.readers {
		res.Heads = append(res.Heads, r.heads)
	}
	return res
}

// instrumented 包着被测的上游转换器：数 Build、查中间值只读、数每个读者的 ReadHead。
type instrumented[M, E any] struct {
	up      core.Upstream[M, E]
	t       *testing.T
	res     *AttemptResult
	readers []*countReader[E]
}

func (x *instrumented[M, E]) Format() string { return x.up.Format() }

func (x *instrumented[M, E]) Once(op, entry string) bool {
	if o, ok := x.up.(core.Once); ok {
		return o.Once(op, entry)
	}
	return false
}

func (x *instrumented[M, E]) Build(in core.Input[M], a *core.Attempt) (*core.OutRequest, core.UpstreamReader[E], error) {
	var raw []byte
	if in.Raw != nil {
		raw = append([]byte(nil), in.Raw.Body...)
	}
	var before []byte
	var decoded *M
	wrapped := core.NewInput[M](in.Raw, func() (*M, error) {
		m, err := in.Request()
		if err != nil {
			return nil, err
		}
		decoded = m
		before, _ = json.Marshal(m)
		return m, nil
	})
	out, rd, err := x.up.Build(wrapped, a)
	if decoded != nil {
		if after, _ := json.Marshal(decoded); !bytes.Equal(before, after) {
			x.t.Errorf("第 %d 次尝试：Build 改了中间值", a.N)
		}
	}
	if in.Raw != nil && !bytes.Equal(raw, in.Raw.Body) {
		x.t.Errorf("第 %d 次尝试：Build 改了客户端原文", a.N)
	}
	if err != nil {
		return nil, nil, err
	}
	x.res.Builds++
	for _, r := range x.readers {
		if r.inner == rd {
			x.t.Errorf("第 %d 次尝试：Build 交出了上一次尝试的读者", a.N)
		}
	}
	cr := &countReader[E]{inner: rd}
	x.readers = append(x.readers, cr)
	return out, cr, nil
}

type countReader[E any] struct {
	inner core.UpstreamReader[E]
	heads int
}

func (r *countReader[E]) ReadHead(status int, h core.Header) core.Head {
	r.heads++
	return r.inner.ReadHead(status, h)
}
func (r *countReader[E]) Feed(ev core.RawEvent, out *core.Step[E]) { r.inner.Feed(ev, out) }
func (r *countReader[E]) Finish(out *core.Step[E]) bool            { return r.inner.Finish(out) }
func (r *countReader[E]) Classify(e *core.ErrReply) core.Verdict   { return r.inner.Classify(e) }

type callers struct{}

func (callers) Lookup(*http.Request, *core.Entry) (core.Caller, *core.Failure) {
	return core.Caller{Name: "testkit", Strip: []string{"Authorization", "X-Api-Key"}}, nil
}

// creds 给每个节点一个假凭据：Authorization 和 Chatgpt-Account-Id 两项（没留可省槽的转换器忽略第二项会报错，所以只给必填的）。
type creds struct{}

func (creds) Get(_ context.Context, node string, _ uint64) (core.Credential, error) {
	return core.Credential{Version: 1, Header: core.Header{{Name: "Authorization", Value: "Bearer test-" + node}}}, nil
}

func (c creds) Invalid(ctx context.Context, node string, gen, _ uint64) core.InvalidResult {
	cr, _ := c.Get(ctx, node, gen)
	cr.Version = 2
	return core.InvalidResult{Kind: core.Fresh, Cred: cr}
}

type quiet struct{}

func (quiet) Eject(string, uint64, time.Time, string) {}
func (quiet) Meter(string, uint64, []core.Meter)      {}
func (quiet) Record(core.Record)                      {}
func (quiet) Log(int, string, ...any)                 {}

// EntriesFor 是测试用的入口：每个路径一个，客户端转换器的名字就是这个路径（测试把 Config.Clients 的键写成路径）。
func EntriesFor(paths ...string) []core.Entry {
	out := make([]core.Entry, 0, len(paths))
	for _, p := range paths {
		out = append(out, core.Entry{Path: p, Client: p})
	}
	return out
}
