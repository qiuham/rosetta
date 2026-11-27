package app_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"

	"rosetta/app"
	"rosetta/sdk/testkit"
	"rosetta/testsupport/fakecodex"
)

// TLS 档案是选项（opt.Base 的 tls）：只改 rosetta.yaml 里插件设置的 tls，不编译，重新加载以后下一条新连接就用新档案；
// 档案写错时整份配置不生效，旧配置（旧档案）照用。
//
// 上游是本机的 TLS 服务（证书签给 chatgpt.test，记下每条连接的 ClientHello），收到的请求转给假 Codex。
// 走 HTTP 形状（transport: http），连接由核心按档案拨（core/conns.go）。
func TestTLSOptionReload(t *testing.T) {
	r := newTLSReload(t)
	// 第 1 次：上游层只换套件的顺序（TLS 1.3 的三个倒过来），别的照 Codex 的第 1 层默认值（official.yaml）。
	orderA := []uint16{0x1303, 0x1301, 0x1302, 0xc02c, 0xc02b, 0xcca9, 0xc030, 0xc02f, 0xcca8, 0x00ff}
	orderB := []uint16{0x1301, 0x1302, 0x1303, 0xc02b, 0xc02c, 0xcca9, 0xc030, 0xc02f, 0xcca8, 0x00ff}
	r.e.write("rosetta.yaml", r.conf(cipherLine(orderA)))
	r.e.seed([]string{"a1"}, nil)
	r.e.start(app.Options{Poll: -1, Client: r.srv.Client()})
	r.ask("第 1 次")
	c := r.last()
	if !slices.Equal(c.Hello.Ciphers, orderA) {
		t.Fatalf("套件 %x，要上游层写的 %x", c.Hello.Ciphers, orderA)
	}
	if want := []uint16{0x11ec, 0x001d, 0x0017, 0x0018}; !slices.Equal(c.Hello.Groups, want) || c.ALPN != "h2" {
		t.Fatalf("没写的字段要照第 1 层默认值：curves %x（要 %x），谈成 %q", c.Hello.Groups, want, c.ALPN)
	}
	n := len(r.srv.Conns())

	// 第 2 次：改 rosetta.yaml 换一个顺序，重新加载（不编译），下一条新连接就用新档案（原来的连接还空着也不用）。
	r.reload(cipherLine(orderB))
	r.ask("改了档案以后")
	if len(r.srv.Conns()) != n+1 || !slices.Equal(r.last().Hello.Ciphers, orderB) {
		t.Fatalf("改了档案以后要新开一条连接、用新套件：连接 %d → %d，套件 %x", n, len(r.srv.Conns()), r.last().Hello.Ciphers)
	}
	// 档案没变再发：复用这条连接（每次换快照都重新加载选项，档案的内容没变就不新开）。
	if err := r.e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	r.ask("档案没变")
	if len(r.srv.Conns()) != n+1 {
		t.Fatalf("档案没变要复用连接：连接 %d", len(r.srv.Conns()))
	}

	// 第 3 次：写错的档案（不安全的套件 RC4、核心不认识的扩展）：加载报错，旧配置照用。
	r.e.write("rosetta.yaml", r.conf("    tls: {cipher_suites: [0x0005], extensions: [43, 10, 0, 999]}\n"))
	err := r.e.gw.Loader.Reload()
	if err == nil || !strings.Contains(err.Error(), "tls") || !strings.Contains(err.Error(), "0x0005") || !strings.Contains(err.Error(), "999") {
		t.Fatalf("写错的档案要拒绝加载：%v", err)
	}
	r.ask("写错以后")
	if !slices.Equal(r.last().Hello.Ciphers, orderB) {
		t.Fatalf("写错以后要照旧用上一份档案：套件 %x", r.last().Hello.Ciphers)
	}

	// 第 4 次：tls: null 关掉档案，用 Go 标准库（套件是 Go 的，和档案不同）。
	r.reload("    tls: null\n")
	r.ask("tls: null")
	if got := r.last().Hello.Ciphers; slices.Equal(got, orderB) || slices.Equal(got, orderA) {
		t.Fatalf("tls: null 要用 Go 标准库：套件 %x", got)
	}
}

// tlsReload 是 TestTLSOptionReload 的环境：上游是本机的 TLS 服务（证书签给 chatgpt.test，记下每条连接的 ClientHello），
// 收到的请求转给假 Codex。
type tlsReload struct {
	t   *testing.T
	e   *env
	srv *testkit.TLSServer
}

func newTLSReload(t *testing.T) *tlsReload {
	e := &env{t: t, fc: fakecodex.New(t), dir: t.TempDir()}
	target, _ := url.Parse(e.fc.URL)
	srv := testkit.NewTLSServer(t, "chatgpt.test", []string{"h2", "http/1.1"}, httputil.NewSingleHostReverseProxy(target))
	return &tlsReload{t: t, e: e, srv: srv}
}

// conf 是 rosetta.yaml：插件 codex 走 HTTP 形状，插件设置里另加 tls 这几行。
func (r *tlsReload) conf(tls string) string {
	return fmt.Sprintf("listen: 127.0.0.1:0\ndatabase: data/rosetta.db\n"+
		"plugin_settings:\n  openai:\n    models: [\"gpt-*\"]\n"+
		"    base_url: https://chatgpt.test/backend-api/codex\n    token_url: %q\n"+
		"    model_map: {\"claude-*\": gpt-6.1-sol}\n    transport: http\n%s"+
		"limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s}\n", r.e.fc.URL+"/oauth/token", tls)
}

// reload 改 rosetta.yaml 的 tls 几行，重新加载。
func (r *tlsReload) reload(tls string) {
	r.t.Helper()
	r.e.write("rosetta.yaml", r.conf(tls))
	if err := r.e.gw.Loader.Reload(); err != nil {
		r.t.Fatal(err)
	}
}

// ask 发一个流式请求，要 200、完整结束。
func (r *tlsReload) ask(what string) {
	r.t.Helper()
	r.e.fc.Push(fakecodex.Text("resp_1", "好。"))
	res := r.e.post(context.Background(), `{"model":"claude-x","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(b), "message_stop") {
		r.t.Fatalf("%s：%d %s", what, res.StatusCode, b)
	}
}

// last 是上游收到的最后一条连接。
func (r *tlsReload) last() *testkit.Conn {
	r.t.Helper()
	cs := r.srv.Conns()
	if len(cs) == 0 {
		r.t.Fatal("上游没收到连接")
	}
	return cs[len(cs)-1].Conn
}

// cipherLine 是插件设置里只写套件顺序的 tls 一行。
func cipherLine(order []uint16) string {
	s := make([]string, len(order))
	for i, c := range order {
		s[i] = fmt.Sprintf("0x%04x", c)
	}
	return "    tls: {cipher_suites: [" + strings.Join(s, ", ") + "]}\n"
}
