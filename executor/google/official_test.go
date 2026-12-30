package google

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/executor/oauth"
	"rosetta/sdk/cred"

	"rosetta/conv/antigravity"
	"rosetta/core"
	"rosetta/sdk/opt"
	"rosetta/sdk/testkit"
	"rosetta/sdk/testkit/perfcap"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// 第四关（设计稿 7.4）：刷新令牌的请求经核心真的传输（档案来自 antigravity 的 official.yaml 的 tls）发到本机只收字节的
// TLS 服务（证书签给 oauth2.googleapis.com），和官方 agy 1.5.18 的样本比（1.5.16 的相同）：请求行、头（名字、顺序、大小写、值）、表单、
// 连接层的 ClientHello，允许清单外 0 差异。只离线，不发真实请求；令牌全是假值。
//
// 样本：testdata/private/official/agy/1.5.18/refresh/expired/side/001-token.*、同目录的 conn.json（私有，不提交；没有时跳过）。

const tokenHost = "oauth2.googleapis.com"

// refreshAllow 是刷新请求的允许清单。
var refreshAllow = testkit.Rules{Allow: []testkit.Allow{
	{Path: "header.Content-Length", Compare: "type", Reason: "随凭据（refresh token）的长度变"},
	{Path: "body.client_secret", Compare: "type", Reason: "凭据（样本里打了码）"},
	{Path: "body.refresh_token", Compare: "type", Reason: "凭据（样本里打了码）"},
}}

func refreshDir() string {
	return filepath.Join(perfcap.PrivateDir("official"), "agy", "1.5.18", "refresh", "expired")
}

// officialRefresh 读样本里的刷新请求（表单换成 JSON 对象再比）和它的连接。
func officialRefresh(t *testing.T) (*testkit.Wire, *testkit.Conn) {
	t.Helper()
	side := filepath.Join(refreshDir(), "side", "001-token.req.")
	h, err := os.ReadFile(side + "headers")
	if err != nil {
		t.Skipf("没有样本 %s：没验证", refreshDir())
	}
	b, err := os.ReadFile(side + "body")
	if err != nil {
		t.Fatal(err)
	}
	w, err := testkit.ParseHeaderFile(h)
	if err != nil {
		t.Fatal(err)
	}
	w.Body = formJSON(t, b)
	cs, err := testkit.LoadConns(filepath.Join(refreshDir(), "conn.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.Hello.SNI == tokenHost {
			return w, c
		}
	}
	t.Fatalf("样本里没有 %s 的连接", tokenHost)
	return nil, nil
}

// formJSON 把表单写成同样顺序的 JSON 对象（值都是字符串），好按字段比。
func formJSON(t *testing.T, b []byte) []byte {
	t.Helper()
	out := []byte{'{'}
	for i, kv := range strings.Split(string(b), "&") {
		k, v, _ := strings.Cut(kv, "=")
		k, err1 := url.QueryUnescape(k)
		v, err2 := url.QueryUnescape(v)
		if err := errors.Join(err1, err2); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			out = append(out, ',')
		}
		kb, _ := json.Marshal(k)
		vb, _ := json.Marshal(v)
		out = append(append(append(out, kb...), ':'), vb...)
	}
	return append(out, '}')
}

// tokenServer 是本机的令牌服务：回 gzip 压过的 200（同样本的回复），记下每条连接。
func tokenServer(t *testing.T) *testkit.TLSServer {
	return testkit.NewTLSServer(t, tokenHost, []string{"h2", "http/1.1"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = io.WriteString(zw, `{"access_token":"test-ag-access-1","expires_in":3599,"scope":"openid","token_type":"Bearer","id_token":"test-id"}`)
		_ = zw.Close()
	}))
}

// refreshVia 用 client、档案 p、刷新请求头 hs（nil 是默认的）刷新一个令牌过期的号，返回执行器拿到的错误和刷新后的凭据。
func refreshVia(t *testing.T, client *http.Client, p *core.TLSProfile, hs []opt.Header) (store.Credential, error) {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c := store.Credential{AccessToken: "test-ag-access-0", RefreshToken: "1//0test-ag-refresh-0", ProjectID: "proj-1", State: store.StateOK}
	if err := st.AddAccount(context.Background(), store.Account{ID: "ag01", Platform: "ag", Auth: cred.AuthOAuth, Enabled: true}, c); err != nil {
		t.Fatal(err)
	}
	fetch := core.NewFetcher()
	ex := New(Options{Creds: st, NewTokens: oauth.Maker(st, func() time.Time { return t0 }), Fetch: fetch, Now: func() time.Time { return t0 },
		Settings: withSettings(func(o *antigravity.Options) {
			o.TLS = p
			if hs != nil {
				o.RefreshHeaders = hs
			}
		})})
	t.Cleanup(fetch.CloseIdle)
	_, err = ex.Credential(context.Background(), cred.Account{ID: "ag01", Auth: cred.AuthOAuth, Slot: "oauth"}, client)
	got, cerr := st.Credential(context.Background(), "ag01", "oauth")
	if cerr != nil {
		t.Fatal(cerr)
	}
	return got, err
}

// sendRefresh 刷新一次，返回线上的请求（表单换成 JSON）和连接。
func sendRefresh(t *testing.T, p *core.TLSProfile, hs []opt.Header) (*testkit.Wire, *testkit.Conn) {
	t.Helper()
	srv := tokenServer(t)
	c, err := refreshVia(t, srv.Client(), p, hs)
	if err != nil || c.AccessToken != "test-ag-access-1" {
		t.Fatalf("刷新：%v，令牌换了 %v", err, c.AccessToken == "test-ag-access-1")
	}
	cs := srv.Conns()
	if len(cs) != 1 {
		t.Fatalf("连接 %d 条，要 1 条", len(cs))
	}
	w, err := testkit.ParseWire(cs[0].Plain(), nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Body = formJSON(t, w.Body)
	return w, cs[0].Conn
}

func defaultTLS() *core.TLSProfile { return antigravity.Defaults().TLS }

// TestOfficialRefresh：刷新请求的请求行、头、表单和样本允许清单外 0 差异；连接层 0 差异（ClientHello、只报 http/1.1）。
func TestOfficialRefresh(t *testing.T) {
	off, offConn := officialRefresh(t)
	ours, conn := sendRefresh(t, defaultTLS(), nil)
	for _, d := range testkit.Compare(off, ours, refreshAllow) {
		t.Errorf("请求：%s", d)
	}
	for _, d := range testkit.CompareConn(offConn, conn, testkit.Rules{}, false) {
		t.Errorf("连接：%s", d)
	}
}

// TestOfficialRefreshCatches：反例。改 User-Agent、头顺序、一个套件、关掉档案，都要报差异。
func TestOfficialRefreshCatches(t *testing.T) {
	off, offConn := officialRefresh(t)
	saved := antigravity.Defaults().RefreshHeaders
	for name, h := range map[string][]opt.Header{
		"改 User-Agent": {saved[0], {Name: "User-Agent", Value: "Go-http-client/2.0"}, saved[2], saved[3], saved[4]},
		"头顺序":          {saved[0], saved[1], saved[3], saved[2], saved[4]},
	} {
		if ours, _ := sendRefresh(t, defaultTLS(), h); len(testkit.Compare(off, ours, refreshAllow)) == 0 {
			t.Errorf("%s：请求没报差异", name)
		}
	}
	cipher := defaultTLS()
	cipher.CipherSuites[0] = 0xc02c
	for name, p := range map[string]*core.TLSProfile{"换一个套件": cipher, "tls: null": nil} {
		if _, conn := sendRefresh(t, p, nil); len(testkit.CompareConn(offConn, conn, testkit.Rules{}, false)) == 0 {
			t.Errorf("%s：连接层没报差异", name)
		}
	}
}

// connectProxy 是本机的 HTTP 代理：收到 CONNECT 时，refuse 为假就接到 target（不管 CONNECT 的是哪里），为真就回 403。
// 返回代理地址和它收到的 CONNECT 行。
func connectProxy(t *testing.T, target string, refuse bool) (*url.URL, chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	seen := make(chan string, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				line, _ := br.ReadString('\n')
				for {
					if l, err := br.ReadString('\n'); err != nil || l == "\r\n" {
						break
					}
				}
				seen <- strings.TrimSpace(line)
				if refuse {
					_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
					return
				}
				up, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer func() { _ = up.Close() }()
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
				go func() { _, _ = io.Copy(up, br) }()
				_, _ = io.Copy(c, up)
			}()
		}
	}()
	return &url.URL{Scheme: "http", Host: ln.Addr().String()}, seen
}

// proxied 是经代理 p 的客户端（同本机走 HTTPS_PROXY 的样子），只认 srv 的根证书。
func proxied(srv *testkit.TLSServer, p *url.URL) *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(p), TLSClientConfig: &tls.Config{RootCAs: srv.Roots}}}
}

// TestRefreshThroughProxy：经本机的 HTTP 代理（CONNECT）刷新，隧道里的 ClientHello 是档案的样子；
// 代理拒绝 CONNECT 时算“刷新请求没发出去”（cred.ErrReusable），凭据的 state 不动。
func TestRefreshThroughProxy(t *testing.T) {
	srv := tokenServer(t)
	p, seen := connectProxy(t, srv.Addr, false)
	c, err := refreshVia(t, proxied(srv, p), defaultTLS(), nil)
	if err != nil || c.AccessToken != "test-ag-access-1" {
		t.Fatalf("经代理刷新：%v", err)
	}
	if l := <-seen; !strings.HasPrefix(l, "CONNECT "+tokenHost+":443 ") {
		t.Fatalf("代理收到 %q", l)
	}
	if cs := srv.Conns(); len(cs) != 1 || !slices.Equal(cs[0].Conn.Hello.Ciphers, defaultTLS().CipherSuites) ||
		!slices.Equal(cs[0].Conn.Hello.ALPN, []string{"http/1.1"}) {
		t.Fatal("经代理的 ClientHello 不是档案的样子")
	}

	p, _ = connectProxy(t, srv.Addr, true)
	c, err = refreshVia(t, proxied(srv, p), defaultTLS(), nil)
	if !errors.Is(err, cred.ErrReusable) || c.State != store.StateOK || c.AccessToken != "test-ag-access-0" {
		t.Fatalf("代理拒绝 CONNECT：%v，state %q", err, c.State)
	}
}

// TestOfficialLoadCodeAssistBody：开通项目时发的 loadCodeAssist 请求体和 agy 1.5.18 全部样本（*-v1internal:loadCodeAssist.req.body）
// 逐字节一样（v3-credits 11-27：以前多发 ideVersion、ideName）。头不比：这个请求走执行器自己的 HTTP 客户端，不走核心的传输
// （转换器发的同一个请求另在 conv/antigravity 的第四关比头）。反例：多一个字段要报差异。
func TestOfficialLoadCodeAssistBody(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(perfcap.PrivateDir("official"), "agy", "1.5.18", "*", "*", "side", "*-v1internal:loadCodeAssist.req.body"))
	if len(files) == 0 {
		t.Skip("没有官方样本 loadCodeAssist：没验证")
	}
	e := newEnv(t)
	e.fa.SetProject("proj-from-load")
	a := e.add(t, "ag01", t0.Add(time.Hour), "")
	if _, err := e.build(t, a); err != nil {
		t.Fatal(err)
	}
	got := e.fa.Calls("loadCodeAssist")[0].Body
	ours := &testkit.Wire{Body: got}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if d := testkit.Compare(&testkit.Wire{Body: b}, ours, testkit.Rules{}); len(d) != 0 || string(b) != string(got) {
			t.Errorf("%s：%v（我们发的 %s）", filepath.Base(f), d, got)
		}
	}
	bad := &testkit.Wire{Body: []byte(`{"metadata":{"ideType":"ANTIGRAVITY","ideName":"antigravity"}}`)}
	b0, _ := os.ReadFile(files[0])
	if len(testkit.Compare(&testkit.Wire{Body: b0}, bad, testkit.Rules{})) == 0 {
		t.Error("反例：多一个字段没报差异")
	}
	t.Logf("比了 %d 个样本", len(files))
}
