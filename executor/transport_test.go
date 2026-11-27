package executor

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestNewClient：没写的字段用默认值（照 sub2api），写了的照写的；每次建的连接池是新的，不和别的执行器共用。
func TestNewClient(t *testing.T) {
	cases := []struct {
		name string
		in   Transport
		want Transport
	}{
		{"全用默认值", Transport{}, Transport{2560, 120, 1024, 90 * time.Second}},
		{"只改每个主机的空闲连接", Transport{MaxIdleConnsPerHost: 8}, Transport{2560, 8, 1024, 90 * time.Second}},
		{"全写", Transport{10, 5, 20, time.Second}, Transport{10, 5, 20, time.Second}},
	}
	for _, c := range cases {
		tr := NewClient(c.in).Transport.(*http.Transport)
		got := Transport{tr.MaxIdleConns, tr.MaxIdleConnsPerHost, tr.MaxConnsPerHost, tr.IdleConnTimeout}
		if got != c.want {
			t.Errorf("%s：得到 %+v，要 %+v", c.name, got, c.want)
		}
	}
	a, b := NewClient(Transport{}), NewClient(Transport{})
	if a.Transport == b.Transport || a.Transport == http.DefaultTransport {
		t.Error("每次要建新的连接池")
	}
}

// TestHTTP1Client：上游支持 HTTP/2 时，NewHTTP1Client 也只用 HTTP/1.1（Antigravity，plan-antigravity.md 2.5）；NewClient 用 HTTP/2。
func TestHTTP1Client(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Proto)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	for _, c := range []struct {
		client *http.Client
		want   string
	}{{NewHTTP1Client(DefaultTransport), "HTTP/1.1"}, {NewClient(DefaultTransport), "HTTP/2.0"}} {
		// 只加测试证书，保留复制来的其余 TLS 设置（含 ALPN 声明）。以前这里整个换成新的 tls.Config，
		// 把“复制来的设置里带着 h2”这个问题盖住了（11-21 连真 Antigravity 才发现）。
		tr := c.client.Transport.(*http.Transport)
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{}
		}
		tr.TLSClientConfig.RootCAs = pool
		resp, err := c.client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(b) != c.want {
			t.Errorf("协议 %s，要 %s", b, c.want)
		}
	}
}
