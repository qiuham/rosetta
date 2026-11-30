package coretest

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"rosetta/core"
	"rosetta/sdk/testkit"
)

// ProfileRequest 是 SendProfile 发的一个上游请求。
type ProfileRequest struct {
	TLS       *core.TLSProfile
	Transport core.Transport // 零值当 TransportHTTP
	Method    string         // 空当 POST（WebSocket 时不用）
	Path      string         // 接在 https://服务的主机 后面，例："/v1/messages"
	Header    core.Header
	Body      []byte
}

// SendProfile 经真的核心（core.Server 和它的传输）向 srv 发一个请求，返回这条请求走的连接的记录。
// 写转换器的TLS 档案时用：不用整个转换器，也能拿档案对照官方样本（CompareConn）。
func SendProfile(t *testing.T, srv *testkit.TLSServer, r ProfileRequest) *testkit.ConnRecord {
	t.Helper()
	before := len(srv.Conns())
	if r.Transport == 0 {
		r.Transport = core.TransportHTTP
	}
	cl := srv.Client()
	up := profileUp{r: r}
	s := core.New(core.Config[struct{}, struct{}]{
		Clients:   map[string]core.Client[struct{}, struct{}]{"POST /x": profileEntry{}},
		Upstreams: map[string]core.Upstream[struct{}, struct{}]{"p": up},
		Callers:   callers{}, Credentials: fixedCreds(nil), Reporter: quiet{},
		HTTPClient: func(core.Endpoint) *http.Client { return cl }})
	defer s.CloseIdle()
	err := s.Apply(&core.Snapshot{Version: 1, Pools: []core.Pool{{Name: "p", Retry: core.RetryPolicy{MaxAttempts: 1}}},
		Routes:  []core.Route{{EntryPath: "POST /x", Pool: "p"}},
		Entries: EntriesFor("POST /x"),
		Nodes:   []core.Node{{ID: "n1", Pool: "p", Converter: "p", Weight: 1, Endpoint: core.Endpoint{BaseURL: "https://" + srv.Host}}}})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/x", nil))
	deadline := time.Now().Add(5 * time.Second)
	for len(srv.Conns()) == before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cs := srv.Conns()
	if len(cs) == before {
		t.Fatalf("服务没收到连接；客户端收到 %d %s", rec.Code, rec.Body.Bytes())
	}
	return cs[len(cs)-1]
}

type profileEntry struct{}

func (profileEntry) Format() string                                  { return "x" }
func (profileEntry) Inspect(*core.Req) (core.Inspect, error)         { return core.Inspect{}, nil }
func (profileEntry) Decode(*core.Req) (*struct{}, error)             { return &struct{}{}, nil }
func (profileEntry) Writer(core.Inspect) core.ClientWriter[struct{}] { return profileWriter{} }
func (profileWriter) Head(core.Out, int, core.Header) error          { return nil }
func (profileWriter) Write(core.Out, []struct{}) error               { return nil }
func (profileWriter) WriteRaw(core.Out, core.RawEvent) error         { return nil }
func (profileWriter) Fail(o core.Out, f core.Failure) error {
	o.Head(f.Status, nil)
	return o.Write([]byte(f.Message))
}
func (profileWriter) StreamError(core.Out, core.Failure) error { return nil }
func (profileWriter) Finish(o core.Out) error                  { return o.Write([]byte("ok")) }
func (p profileUp) Format() string                             { return "x" }
func (p profileUp) Mode(string, string, bool) core.Mode        { return core.Mode{} }
func (profileReader) ReadHead(int, core.Header) core.Head      { return core.Head{} }
func (profileReader) Classify(e *core.ErrReply) core.Verdict {
	return core.Verdict{Failure: core.Failure{Status: e.Status}}
}
func (profileReader) Finish(*core.Step[struct{}]) bool { return true }
func (profileReader) Feed(_ core.RawEvent, out *core.Step[struct{}]) {
	out.Flush, out.Done = true, true
}
func (p profileUp) Build(core.Input[struct{}], *core.Attempt) (*core.OutRequest, core.UpstreamReader[struct{}], error) {
	r := p.r
	return &core.OutRequest{Transport: r.Transport, Method: r.Method, Path: r.Path, Header: r.Header, Body: r.Body, TLS: r.TLS},
		profileReader{}, nil
}

type (
	profileWriter struct{}
	profileReader struct{}
	profileUp     struct{ r ProfileRequest }
)
