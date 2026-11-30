package anthropic_test

import (
	"path/filepath"
	"testing"

	"rosetta/conv/anthropic"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/testkit"
	"rosetta/sdk/testkit/perfcap"
)

// 第四关的连接层（设计稿 7.4）：anthropic-sub、anthropic-key 经核心的传输（档案来自 official.yaml 的 tls）发到本机只收字节的
// TLS 服务（证书签给 api.anthropic.com），和 Claude Code 2.1.331 的样本比 ClientHello，允许清单外 0 差异。
// 请求层这次不比（请求“照官方”另做）。只离线，不发真实请求。
//
// 样本：testdata/private/official/claude-code/2.1.331/*/conn.json（私有，不提交；没有时跳过）。

const officialHost = "api.anthropic.com"

// claudeReq 是一个最小的 Claude 入口请求。
var claudeReq = []byte(`{"model":"claude-x","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)

// sampleConns 是样本里 Claude Code 发 /v1/messages 的那套 TLS 的连接（只报 http/1.1）。
func sampleConns(t *testing.T) []*testkit.Conn {
	return testkit.SampleConns(t, filepath.Join(perfcap.PrivateDir("official"), "claude-code"), officialHost, "http/1.1")
}

// sendConn 经转换器和真的核心发一个 Claude 入口请求，返回这次请求走的连接。
func sendConn(t *testing.T, up plugin.Upstream[ir.Request, ir.Event], opts any, cred plugin.Header) *testkit.Conn {
	t.Helper()
	r := &coretest.Official[ir.Request, ir.Event]{
		Entries:  map[string]plugin.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}},
		Upstream: up, Opts: opts, Host: officialHost, Cred: cred}
	w, _, _ := r.Send(t, "POST /v1/messages", nil, claudeReq)
	return w.Conn
}

var (
	subCred = plugin.Header{{Name: "Authorization", Value: "Bearer test"}}
	keyCred = plugin.Header{{Name: "X-Api-Key", Value: "test"}}
)

// TestOfficialConn：两个转换器的默认档案和样本里每条对上的连接（同 SNI、报 http/1.1）都 0 差异。
func TestOfficialConn(t *testing.T) {
	offs := sampleConns(t)
	t.Logf("样本里对上的连接 %d 条", len(offs))
	sub, key := anthropic.SubDefaults(), anthropic.KeyDefaults()
	for name, ours := range map[string]*testkit.Conn{
		"anthropic-sub": sendConn(t, anthropic.Sub{}, &sub, subCred),
		"anthropic-key": sendConn(t, anthropic.Key{}, &key, keyCred),
	} {
		for i, off := range offs {
			for _, d := range testkit.CompareConn(off, ours, testkit.Rules{}, false) {
				if d.Path == "conn.alpn" && off.ALPN == "" {
					continue // 样本里这条连接没谈成 ALPN（抓包记的是空的，推断是没发请求就关了），只比 ClientHello
				}
				t.Errorf("%s 对样本第 %d 条连接：%s", name, i+1, d)
			}
		}
	}
	if testkit.Shuffled(offs) {
		t.Error("样本的扩展顺序是随机的，档案要写 shuffle_extensions")
	}
}

// TestOfficialConnCatches：反例。上游层换一个套件的顺序、关掉档案（Go 默认握手）、claude 格式的通用上游（claude.Upstream，不写档案），连接层都报差异。
func TestOfficialConnCatches(t *testing.T) {
	off := sampleConns(t)[0]
	swapped, err := opt.Load(anthropic.SubDefaults(), []byte("tls: {cipher_suites: [0x1302, 0x1301, 0x1303, 0xc02b, 0xc02f, 0xc02c, "+
		"0xc030, 0xcca9, 0xcca8, 0xc009, 0xc013, 0xc00a, 0xc014, 0x009c, 0x009d, 0x002f, 0x0035]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	off2, err := opt.Load(anthropic.SubDefaults(), []byte("tls: null\n"))
	if err != nil {
		t.Fatal(err)
	}
	compat := claude.DefaultOptions()
	for name, ours := range map[string]*testkit.Conn{
		"换套件顺序":           sendConn(t, anthropic.Sub{}, swapped, subCred),
		"tls: null":       sendConn(t, anthropic.Sub{}, off2, subCred),
		"claude.Upstream": sendConn(t, claude.Upstream{}, &compat, keyCred),
	} {
		if len(testkit.CompareConn(off, ours, testkit.Rules{}, false)) == 0 {
			t.Errorf("%s：连接层没报差异", name)
		}
	}
}
