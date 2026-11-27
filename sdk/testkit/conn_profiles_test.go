package testkit

import (
	"crypto/tls"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"rosetta/sdk/testkit/perfcap"
)

// 三家的 TLS 档案（选项 tls）写在各转换器的 official.yaml 里，连接层的第四关在各转换器包里跑
// （conv/codex、conv/anthropic、conv/antigravity 的 TestOfficialConn*）。这里只留一个只记日志的对照：Go 默认的 ClientHello
// 和 Claude Code、agy 的样本差多少（报告用）。
//
// 样本：testdata/private/official/{claude-code/2.1.331,agy/1.5.16}/*/*/conn.json（私有，不提交；没有时跳过）。

// goCase 是一种连接：哪个客户端、服务的主机名、样本的 ALPN。
type goCase struct {
	name, client, sni string
	alpn              []string
}

var goCases = []goCase{
	{"Claude Code /v1/messages", "claude-code", "api.anthropic.com", []string{"http/1.1"}},
	{"agy cloudcode-pa", "agy", "cloudcode-pa.googleapis.com", []string{"http/1.1"}},
	{"agy play（HTTP/2）", "agy", "play.googleapis.com", []string{"h2", "http/1.1"}},
}

// TestGoDefaultVsSamples：拿当前 Go（go.mod 的版本）的 crypto/tls 默认 ClientHello 和 Claude Code、agy 的样本比
// （agy 是 Go crypto/tls 写的）。差异只记日志（报告用），不算失败。
func TestGoDefaultVsSamples(t *testing.T) {
	for _, c := range goCases {
		alpn := strings.Join(c.alpn, ",")
		off := SampleConns(t, filepath.Join(perfcap.PrivateDir("official"), c.client), c.sni, alpn)[0]
		srv := NewTLSServer(t, c.sni, []string{"h2", "http/1.1"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = w.Write([]byte("{}"))
		}))
		tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: srv.Roots, NextProtos: c.alpn}, ForceAttemptHTTP2: alpn != "http/1.1",
			DialContext: srv.Client().Transport.(*http.Transport).DialContext}
		res, err := (&http.Client{Transport: tr}).Post("https://"+c.sni+"/x", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		tr.CloseIdleConnections()
		ours := srv.Conns()[0].Conn
		var r Rules
		if off.ALPN == "h2" {
			r = Rules{Allow: []Allow{{Path: "conn.h2", Reason: "HTTP/2 不比"}}}
		}
		d := CompareConn(off, ours, r, false)
		h := ours.Hello
		t.Logf("Go 默认细节：ext %v groups %x ks %x sig %x sigcert %x pf %v psk %v vers %x ciphers %x", h.Extensions, h.Groups, h.KeyShares, h.SigAlgs, h.SigAlgsCert, h.PointFormats, h.PSKModes, h.Versions, h.Ciphers)
		t.Logf("%s：Go 默认 JA4 %s，样本 %s；长度 %d / %d；差异 %d 处 %v", c.name, ours.Hello.JA4, off.Hello.JA4, ours.Hello.Len, off.Hello.Len, len(d), d)
	}
}
