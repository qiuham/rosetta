package codex_test

import (
	"slices"
	"testing"

	"rosetta/sdk/testkit"
)

// TestOfficialConnCatches：连接层改错一处都要报差异（WebSocket 连接和 HTTP/2 连接各一段）。
// 经核心真的传输改档案的反例在 sdk/testkit 的 TestProfileCatches。HTTP/2 的帧不比（用户定不做，允许清单 conn.h2）。
func TestOfficialConnCatches(t *testing.T) {
	for _, s := range []sample{wsSample(t, "exec-unset", "plain"), httpSamples(t, "exec-custom", "plain")[0]} {
		r := rules(t, s.ws)
		ours := send(t, s, "claude", nil).Conn
		if d := testkit.CompareConn(s.conn, ours, r, shuffled(t, s.ws)); len(d) != 0 {
			t.Fatalf("%s：没改时就有差异 %v", s.name, d)
		}
		muts := map[string]func(c *testkit.Conn){
			"换一个套件":      func(c *testkit.Conn) { c.Hello.Ciphers[0] = 0x1301 },
			"少一个扩展":      func(c *testkit.Conn) { c.Hello.Extensions = c.Hello.Extensions[1:] },
			"groups 换顺序": func(c *testkit.Conn) { g := c.Hello.Groups; g[0], g[1] = g[1], g[0] },
			"签名算法少一个":    func(c *testkit.Conn) { c.Hello.SigAlgs = c.Hello.SigAlgs[1:] },
			"长度不同":       func(c *testkit.Conn) { c.Hello.Len++ },
			"JA4 不同":     func(c *testkit.Conn) { c.Hello.JA4 += "x" },
			"谈成的协议不同":    func(c *testkit.Conn) { c.ALPN = "http/1.1" },
		}
		for name, f := range muts {
			c := cloneConn(ours)
			f(c)
			if len(testkit.CompareConn(s.conn, c, r, shuffled(t, s.ws))) == 0 {
				t.Errorf("%s %s：连接层没报差异", s.name, name)
			}
		}
		// 样本的扩展顺序要是不随机，允许清单那一行就不许用。
		if len(testkit.CompareConn(s.conn, ours, r, false)) == 0 {
			t.Errorf("%s：样本不随机时 conn.tls.extensions#order 要报差异", s.name)
		}
	}
}

// TestOfficialConnShuffled：我们的扩展顺序也是每条连接随机的（两次发同一个请求，顺序不同）。
func TestOfficialConnShuffled(t *testing.T) {
	s := wsSample(t, "exec-unset", "plain")
	orders := map[string]bool{}
	for range 6 {
		orders[fmtExt(send(t, s, "claude", nil).Conn.Hello.Extensions)] = true
	}
	if len(orders) < 2 {
		t.Fatal("6 条连接的扩展顺序都一样，要每条连接随机")
	}
}

func fmtExt(e []uint16) string {
	b := make([]byte, 0, len(e)*3)
	for _, x := range e {
		b = append(b, byte(x>>8), byte(x), ',')
	}
	return string(b)
}

func cloneConn(c *testkit.Conn) *testkit.Conn {
	h := *c.Hello
	h.Ciphers, h.Extensions, h.Groups, h.SigAlgs = slices.Clone(h.Ciphers), slices.Clone(h.Extensions), slices.Clone(h.Groups), slices.Clone(h.SigAlgs)
	return &testkit.Conn{Hello: &h, ALPN: c.ALPN}
}
