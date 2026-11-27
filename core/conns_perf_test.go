package core

import (
	"io"
	"net/http"
	"os"
	"sort"
	"testing"
	"time"
)

// 建连开销（ROSETTA_PERF=1 才跑）：本机回环 TLS 服务，每次新建一条连接发一个小请求，比三种做法的中位数：
// TLS 档案（utls 写 ClientHello + x/net/http2）、Go 标准库（crypto/tls + net/http 的 HTTP/2）；HTTP/1.1 时档案（utls + 核心写的
// HTTP/1.1）对标准库。再比同一条连接上复用时每个请求的时间。
func TestProfileDialCost(t *testing.T) {
	if os.Getenv("ROSETTA_PERF") != "1" {
		t.Skip("ROSETTA_PERF=1 才跑")
	}
	srv, _ := h2Server(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	cl := srv.Client()
	const n = 300
	measure := func(f func()) time.Duration {
		ds := make([]time.Duration, n)
		for i := range ds {
			t0 := time.Now()
			f()
			ds[i] = time.Since(t0)
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		return ds[n/2]
	}
	fresh := func(p *TLSProfile) func() {
		return func() {
			cs := newConns()
			doProfile(t, cs, cl, p, "GET", srv.URL+"/", nil, nil, false)
			cs.closeIdle()
		}
	}
	std := func() {
		tr := cl.Transport.(*http.Transport).Clone()
		res, err := (&http.Client{Transport: tr}).Get(srv.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(res.Body)
		_ = res.Body.Close()
		tr.CloseIdleConnections()
	}
	reused := newConns()
	stdReused := &http.Client{Transport: cl.Transport.(*http.Transport).Clone()}
	for round := range 3 {
		t.Logf("第 %d 轮 新建连接（h2）：档案 %v，标准库 %v；新建连接（http/1.1）：档案 %v；复用连接（h2）：档案 %v，标准库 %v", round+1,
			measure(fresh(testProfile)), measure(std), measure(fresh(h1Profile)),
			measure(func() { doProfile(t, reused, cl, testProfile, "GET", srv.URL+"/", nil, nil, false) }),
			measure(func() {
				res, err := stdReused.Get(srv.URL + "/")
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.ReadAll(res.Body)
				_ = res.Body.Close()
			}))
	}
}
