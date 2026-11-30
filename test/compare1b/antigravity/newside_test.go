package agcompare

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"rosetta/conv/antigravity"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/testsupport/fakeag"
)

// 新的一边：core.Server + conv/antigravity + 假凭据（带项目编号），选项和示例配置等价：
// 第 1 层默认值（删计费头、401 刷新）+ 第 2 层 model_map（以前 10-inbound.yaml 的 map-claude-models）。

// upstreamOptions 是第 2 层选项（rosetta.yaml 的 upstreams[].options）。
const upstreamOptions = `model_map: {"claude-*": gemini-4-neon-high}`

type newEnv struct {
	fa  *fakeag.Server
	srv *httptest.Server
}

func (e *newEnv) fake() *fakeag.Server { return e.fa }
func (e *newEnv) url() string          { return e.srv.URL }

func newSide(t testing.TB) side {
	t.Helper()
	e := &newEnv{fa: fakeag.New(t)}
	e.fa.AddToken("test-ag-access-0", "test-ag-refresh-0")
	o, err := opt.Load(antigravity.Defaults(), []byte(upstreamOptions))
	if err == nil {
		err = o.SetResources(map[string][]byte{o.Agy.Prompt: []byte(fakeag.Prompt)}) // 合成的官方原文
	}
	if err != nil {
		t.Fatal(err)
	}
	s := core.New(core.Config[ir.Request, ir.Event]{
		Clients:     map[string]core.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}, "POST /v1/responses": responses.Client{}},
		Upstreams:   map[string]core.Upstream[ir.Request, ir.Event]{antigravity.Name: antigravity.Converter{}},
		Callers:     callers{},
		Credentials: &creds{fa: e.fa},
		Reporter:    quiet{},
		NewID:       func() string { return fixedID },
	})
	snap := &core.Snapshot{Version: 1,
		Pools: []core.Pool{{Name: "antigravity", Retry: core.RetryPolicy{MaxAttempts: 4, MaxWait: time.Second},
			Timeouts: core.Timeouts{FirstByte: 5 * time.Second, Idle: 5 * time.Second}}},
		Nodes: []core.Node{{ID: "ag01", Gen: 1, Pool: "antigravity", Endpoint: core.Endpoint{BaseURL: e.fa.URL, HTTP1Only: true},
			Converter: antigravity.Name, Opts: o, Weight: 1}},
		Entries: coretest.EntriesFor("POST /v1/messages", "POST /v1/responses"),
		Routes:  []core.Route{{EntryPath: "POST /v1/messages", Pool: "antigravity"}, {EntryPath: "POST /v1/responses", Pool: "antigravity"}},
	}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(s.Handler())
	t.Cleanup(e.srv.Close)
	return e
}

type callers struct{}

func (callers) Lookup(r *http.Request, _ *core.Entry) (core.Caller, *core.Failure) {
	if r.Header.Get("X-Api-Key") != testKey {
		return core.Caller{}, &core.Failure{Status: http.StatusUnauthorized, Code: core.CodeAuth, Message: "key 不对"}
	}
	return core.Caller{Name: "tester", User: "tester", Strip: []string{"X-Api-Key", "Authorization"}}, nil
}

// creds 是假凭据：令牌 test-ag-access-<版本>，和假服务发的一样；项目编号随凭据来。刷新时版本加 1，把新令牌登记到假服务。
type creds struct {
	fa      *fakeag.Server
	mu      sync.Mutex
	version uint64
}

func (c *creds) cred() core.Credential {
	return core.Credential{Version: c.version,
		Header: core.Header{{Name: "Authorization", Value: "Bearer test-ag-access-" + strconv.FormatUint(c.version, 10)}},
		Attrs:  core.Attrs{antigravity.AttrProject: project}}
}

func (c *creds) Get(context.Context, string, uint64) (core.Credential, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cred(), nil
}

func (c *creds) Invalid(_ context.Context, _ string, _, v uint64) core.InvalidResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.version == v {
		c.version++
		c.fa.AddToken("test-ag-access-"+strconv.FormatUint(c.version, 10), "")
	}
	return core.InvalidResult{Kind: core.Fresh, Cred: c.cred()}
}

type quiet struct{}

func (quiet) Eject(string, uint64, time.Time, string) {}
func (quiet) Meter(string, uint64, []core.Meter)      {}
func (quiet) Record(core.Record)                      {}
func (quiet) Log(int, string, ...any)                 {}
