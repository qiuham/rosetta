package antigravity_test

import (
	"io"
	"net/http"
	"path/filepath"
	"testing"

	"rosetta/conv/antigravity"
	"rosetta/core/coretest"
	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/testkit"
	"rosetta/sdk/testkit/perfcap"
	"rosetta/testsupport/fakeag"
)

// 第四关的连接层（设计稿 7.4）：antigravity 经核心的传输（档案来自 official.yaml 的 tls）发到本机只收字节的 TLS 服务
// （证书签给 cloudcode-pa.googleapis.com），和 agy 1.5.18 的样本比（和 1.5.16 相同） ClientHello，允许清单外 0 差异。
// 请求层这次不比（请求“照官方”是第 4 步）。只离线，不发真实请求。
//
// 样本：testdata/private/official/agy/1.5.18/*/*/conn.json（私有，不提交；没有时跳过）。

const officialHost = "cloudcode-pa.googleapis.com"

func agyConns(t *testing.T, sni, alpn string) []*testkit.Conn {
	return testkit.SampleConns(t, filepath.Join(perfcap.PrivateDir("official"), "agy"), sni, alpn)
}

// sendConn 经转换器和真的核心发一个 Claude 入口请求，返回这次请求走的连接。
func sendConn(t *testing.T, opts *antigravity.Options) *testkit.Conn {
	t.Helper()
	if err := opts.SetResources(map[string][]byte{opts.Agy.Prompt: []byte(fakeag.Prompt)}); err != nil {
		t.Fatal(err)
	}
	r := &coretest.Official[ir.Request, ir.Event]{
		Entries:  map[string]convert.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}},
		Upstream: antigravity.Converter{}, Opts: opts, Host: officialHost, Attrs: convert.Attrs{antigravity.AttrProject: "p-1"}}
	w, _, _ := r.Send(t, "POST /v1/messages", nil,
		[]byte(`{"model":"claude-x","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	return w.Conn
}

// TestOfficialConn：默认档案和样本里每条 cloudcode-pa 的连接（只报 http/1.1）都 0 差异。
func TestOfficialConn(t *testing.T) {
	offs := agyConns(t, officialHost, "http/1.1")
	t.Logf("样本里对上的连接 %d 条", len(offs))
	d := antigravity.Defaults()
	ours := sendConn(t, &d)
	for i, off := range offs {
		for _, x := range testkit.CompareConn(off, ours, testkit.Rules{}, false) {
			t.Errorf("对样本第 %d 条连接：%s", i+1, x)
		}
	}
	if testkit.Shuffled(offs) {
		t.Error("样本的扩展顺序是随机的，档案要写 shuffle_extensions")
	}
}

// h2Allow 是样本连接是 HTTP/2 时要写的允许清单行。
var h2Allow = testkit.Rules{Allow: []testkit.Allow{{Path: "conn.h2", Reason: "11-24 用户定不做 HTTP/2 指纹，HTTP/2 用 x/net/http2 的标准实现"}}}

// playProfile 是 agy 连 play.googleapis.com 的档案：默认档案再叠一层只改 ALPN（转换器不发这条，只证明选项表达得出）。
func playProfile(t *testing.T) *convert.TLSProfile {
	o, err := opt.Load(antigravity.Defaults(), []byte("tls: {alpn_protocols: [h2, http/1.1]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return o.TLS
}

// sendPlay 拿档案 p 经核心发到证书签给 play.googleapis.com、认 serverALPN 的本机服务。
func sendPlay(t *testing.T, p *convert.TLSProfile, serverALPN []string) *testkit.Conn {
	t.Helper()
	srv := testkit.NewTLSServer(t, "play.googleapis.com", serverALPN, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte("{}"))
	}))
	return coretest.SendProfile(t, srv, coretest.ProfileRequest{TLS: p, Path: "/x", Header: convert.Header{{Name: "x-a", Value: "1"}},
		Body: []byte("{}")}).Conn
}

// TestOfficialConnPlay：play.googleapis.com（报 h2）那条连接，TLS 0 差异（HTTP/2 的帧照旧不比）。
func TestOfficialConnPlay(t *testing.T) {
	off := agyConns(t, "play.googleapis.com", "h2,http/1.1")[0]
	for _, d := range testkit.CompareConn(off, sendPlay(t, playProfile(t), []string{"h2", "http/1.1"}), h2Allow, false) {
		t.Error(d)
	}
}

// TestOfficialConnCatches：反例。经核心真的传输，档案改一个套件、两个扩展换位置、curves 换顺序、ALPN 只报 h1，
// 关掉档案（Go 默认握手），连接层都报差异；服务端只认 http/1.1、样本是 h2 而允许清单没写 conn.h2，也都报。
func TestOfficialConnCatches(t *testing.T) {
	off := agyConns(t, officialHost, "http/1.1")[0]
	layer := func(y string) *antigravity.Options {
		o, err := opt.Load(antigravity.Defaults(), []byte(y))
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	for name, o := range map[string]*antigravity.Options{
		"换一个套件": layer("tls: {cipher_suites: [0xc02c, 0xc02f, 0xc02c, 0xc030, 0xcca9, 0xcca8, 0xc009, 0xc013, 0xc00a, 0xc014, " +
			"0x1301, 0x1302, 0x1303]}\n"),
		"两个扩展换位置":    layer("tls: {extensions: [0, 65281, 11, 23, 18, 5, 10, 13, 50, 16, 43, 51]}\n"),
		"curves 换顺序": layer("tls: {curves: [0x11eb, 0x11ec, 0x11ed, 0x001d, 0x0017, 0x0018, 0x0019]}\n"),
		"ALPN 报 h2":  layer("tls: {alpn_protocols: [h2, http/1.1]}\n"),
		"tls: null":  layer("tls: null\n"),
	} {
		if len(testkit.CompareConn(off, sendConn(t, o), testkit.Rules{}, false)) == 0 {
			t.Errorf("%s：连接层没报差异", name)
		}
	}
	play := agyConns(t, "play.googleapis.com", "h2,http/1.1")[0]
	if len(testkit.CompareConn(play, sendPlay(t, playProfile(t), []string{"http/1.1"}), h2Allow, false)) == 0 {
		t.Error("谈成 http/1.1：连接层没报差异")
	}
	if d := testkit.CompareConn(play, sendPlay(t, playProfile(t), []string{"h2", "http/1.1"}), testkit.Rules{}, false); len(d) != 1 || d[0].Path != "conn.h2" {
		t.Errorf("没写 conn.h2 要报一处：%v", d)
	}
}
