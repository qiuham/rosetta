package compare1a

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
)

// 新链路的测试架子：真的核心（core.Server）+ 新转换器，上游是本机的假服务，回固定的字节。

const testReqID = "req0123456789abc"

var testStart = time.Unix(1763600000, 0)

// replayConv 是对照用的上游转换器：请求体随便发；读回复用 codex.Replay，模型名、账号、工具名反向表取样例的。
// 回复直通时照 codex 转换器原样做。
type replayConv struct {
	model, account string
	names          map[string]string
}

func (replayConv) Format() string { return codex.Converter{}.Format() }

func (replayConv) Mode(op, entry string, stream bool) core.Mode {
	return codex.Converter{}.Mode(op, entry, stream)
}

func (c replayConv) Build(in core.Input[ir.Request], a *core.Attempt) (*core.OutRequest, core.UpstreamReader[ir.Event], error) {
	if (codex.Converter{}).Mode(a.Op, a.ClientFormat, a.ClientStream).RawReply {
		return codex.Converter{}.Build(in, a) // 回复直通：照 codex 转换器原样做
	}
	out := &core.OutRequest{Transport: core.TransportHTTP, Method: http.MethodPost, Path: "/responses", Body: []byte(`{}`),
		Header: core.Header{{Name: "Authorization", Slot: core.SlotRequired}, {Name: "Chatgpt-Account-Id", Slot: core.SlotOptional}}}
	return out, codex.Replay(&ir.Request{Model: c.model, Account: c.account, ToolNames: c.names}, a), nil
}

type fakeCallers struct{}

func (fakeCallers) Lookup(*http.Request, *core.Entry) (core.Caller, *core.Failure) {
	return core.Caller{Name: caller, Strip: []string{"X-Api-Key", "Authorization"}}, nil
}

// fakeCreds 给固定的令牌；refresh 记刷新次数，刷新后版本加 1。
type fakeCreds struct {
	version atomic.Uint64
	refresh atomic.Int32
}

func (f *fakeCreds) Get(context.Context, string, uint64) (core.Credential, error) {
	v := f.version.Load()
	return core.Credential{Version: v, Header: core.Header{{Name: "Authorization", Value: "Bearer tok" + itoa(int(v))}}}, nil
}

func (f *fakeCreds) Invalid(ctx context.Context, n string, g, v uint64) core.InvalidResult {
	f.refresh.Add(1)
	f.version.CompareAndSwap(v, v+1)
	c, _ := f.Get(ctx, n, g)
	return core.InvalidResult{Kind: core.Fresh, Cred: c}
}

type nopReporter struct{}

func (nopReporter) Eject(string, uint64, time.Time, string) {}
func (nopReporter) Meter(string, uint64, []core.Meter)      {}
func (nopReporter) Record(core.Record)                      {}
func (nopReporter) Log(int, string, ...any)                 {}

// upstream 是假上游：回 body 里的字节，状态码 status，内容类型 ctype。
type upstream struct {
	srv    *httptest.Server
	body   atomic.Pointer[[]byte]
	status atomic.Int32
	ctype  atomic.Pointer[string]
	hits   atomic.Int32
}

func newUpstream(t testing.TB) *upstream {
	u := &upstream{}
	u.status.Store(200)
	ct := "text/event-stream"
	u.ctype.Store(&ct)
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		u.hits.Add(1)
		w.Header().Set("Content-Type", *u.ctype.Load())
		w.WriteHeader(int(u.status.Load()))
		if b := u.body.Load(); b != nil {
			_, _ = w.Write(*b)
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) set(status int, ctype string, body []byte) {
	u.status.Store(int32(status))
	u.ctype.Store(&ctype)
	u.body.Store(&body)
}

// newCore 建一个核心：入口 Claude、Responses，上游转换器 up，一个节点指向假上游。
func newCore(t testing.TB, up core.Upstream[ir.Request, ir.Event], base string, maxAttempts int) *core.Server[ir.Request, ir.Event] {
	s := core.New(core.Config[ir.Request, ir.Event]{
		Clients: map[string]core.Client[ir.Request, ir.Event]{
			"POST /v1/messages":  claude.Client{},
			"POST /v1/responses": responses.Client{},
		},
		Upstreams:   map[string]core.Upstream[ir.Request, ir.Event]{"codex": up},
		Callers:     fakeCallers{},
		Credentials: &fakeCreds{},
		Reporter:    nopReporter{},
		NewID:       func() string { return testReqID },
		Now:         func() time.Time { return testStart },
	})
	err := s.Apply(&core.Snapshot{Version: 1,
		Pools:   []core.Pool{{Name: "codex", Retry: core.RetryPolicy{MaxAttempts: maxAttempts}}},
		Nodes:   []core.Node{{ID: node, Pool: "codex", Endpoint: core.Endpoint{BaseURL: base}, Converter: "codex", Weight: 1}},
		Entries: coretest.EntriesFor("POST /v1/messages", "POST /v1/responses"),
		Routes: []core.Route{{EntryPath: "POST /v1/messages", Pool: "codex"},
			{EntryPath: "POST /v1/responses", Pool: "codex"}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// reply 是写给客户端的回复：状态码、内容类型、报文体。
type reply struct {
	status int
	ctype  string
	body   string
}

// clientBody 是发给入口的最小请求。
func clientBody(entry string, stream bool) string {
	s := "false"
	if stream {
		s = "true"
	}
	if entry == "responses" {
		return `{"model":"gpt-5.5","stream":` + s + `,"input":"hi"}`
	}
	return `{"model":"gpt-5.5","max_tokens":10,"stream":` + s + `,"messages":[{"role":"user","content":"hi"}]}`
}

// do 把一个请求交给核心，返回写给客户端的回复。
func do(s *core.Server[ir.Request, ir.Event], entry string, stream bool) reply {
	path := "/v1/messages"
	if entry == "responses" {
		path = "/v1/responses"
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(clientBody(entry, stream)))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return reply{status: rec.Code, ctype: rec.Header().Get("Content-Type"), body: rec.Body.String()}
}
