package core

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type versionCreds struct {
	cur     atomic.Uint64
	mu      sync.Mutex
	invalid []uint64
}

func (c *versionCreds) Get(context.Context, string, uint64) (Credential, error) {
	return Credential{Version: c.cur.Load(), Header: Header{{Name: "authorization", Value: "Bearer t"}}}, nil
}

func (c *versionCreds) Invalid(_ context.Context, _ string, _ uint64, version uint64) InvalidResult {
	c.mu.Lock()
	c.invalid = append(c.invalid, version)
	c.mu.Unlock()
	if cur := c.cur.Load(); cur != version {
		return InvalidResult{Kind: Fresh, Cred: Credential{Version: cur, Header: Header{{Name: "authorization", Value: "Bearer t"}}}}
	}
	return InvalidResult{Kind: Later, Reason: "credential"}
}

type versionUp struct{}

func (versionUp) Format() string { return "x" }
func (versionUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/",
		Header: Header{{Name: "authorization", Slot: SlotRequired}}, Body: []byte("{}")}, versionReader{}, nil
}

type versionReader struct{}

func (versionReader) ReadHead(int, Header) Head { return Head{Framer: WholeBody} }
func (versionReader) Feed(_ RawEvent, out *Step[int]) {
	out.Events, out.Flush, out.Done = append(out.Events, 1), true, true
}
func (versionReader) Finish(*Step[int]) bool { return true }
func (versionReader) Classify(e *ErrReply) Verdict {
	return Verdict{Signal: Signal{Then: RetrySame, Times: 1, CredentialInvalid: true, Reason: "cred"}}
}

// 并发请求已经刷新到下一版时，401 刷新要按这次实际发出去的版本报失效，不能重读库把新版本再刷一次。
func TestCredentialInvalidUsesSentVersion(t *testing.T) {
	creds := &versionCreds{}
	creds.cur.Store(1)
	var n atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			creds.cur.Store(2) // 模拟另一个请求已经把凭据刷到第 2 版
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer up.Close()
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": contractEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": versionUp{}}, Callers: anyCaller{}, Credentials: creds, Reporter: &ejectLog{}})
	if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 3, MaxWait: time.Millisecond}}},
		Nodes:   []Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: up.URL}}},
		Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	defer s.CloseIdle()
	res, err := http.Post(ts.URL+"/x", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("状态 %d", res.StatusCode)
	}
	creds.mu.Lock()
	defer creds.mu.Unlock()
	if len(creds.invalid) != 1 || creds.invalid[0] != 1 {
		t.Fatalf("Invalid 应报实际发出的版本 1：%v", creds.invalid)
	}
}
