package testkit

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/netguard"
)

// 第四关的连接层（设计稿 7.4 扩到连接层）：经核心的传输连到本机只收字节的 TLS 服务，记下 ClientHello，
// 和官方样本（conn.json，抓包工具 _tools/summarize.py 写的）比：
//   - ClientHello：版本、加密套件、扩展（顺序）、supported_groups、签名算法、ALPN、JA3、JA4、长度（同一个 SNI 时可比）；
//   - 谈成的 ALPN。
// HTTP/2 的帧（SETTINGS、WINDOW_UPDATE、伪头顺序）不比：11-24 用户定不做 HTTP/2 指纹，核心用 x/net/http2 的标准实现。
// 样本这条连接是 HTTP/2 时，允许清单要写 conn.h2 这一行（写明不比的原因），没写就报差异。
//
// 不比的（随机值，样本里也没记）：随机数、会话编号、key_share 的公钥、会话票据。GREASE 值按 JA4 的规则不算（换成 0x0a0a 再比）。
// 允许清单（Rules.Allow）里路径以 "conn." 开头的行归这里：
//   - conn.tls.extensions#order：扩展顺序是每条连接随机的（例：rustls）。比集合，不比顺序；样本里至少两条连接的顺序不同才许用。
//   - conn.h2：HTTP/2 的帧不比（见上）。

// Hello 是解析出的 ClientHello。GREASE 值都换成 convert.GREASE。
type Hello struct {
	LegacyVersion uint16
	Versions      []uint16
	Ciphers       []uint16
	Extensions    []uint16
	Groups        []uint16
	SigAlgs       []uint16
	ALPN          []string
	JA3, JA4      string
	Len           int // 含 5 字节记录头（和样本的 raw_len 同口径）
	// 下面几项样本里没记，只在我们这边有（报告和单元测试用）。
	SNI          string
	PointFormats []uint8
	PSKModes     []uint8
	KeyShares    []uint16
	SigAlgsCert  []uint16
}

// Conn 是一条连接的连接层：ClientHello、谈成的 ALPN。
type Conn struct {
	Hello *Hello
	ALPN  string
	Path  string // 样本里 HTTP/2 连接第一个请求的 :path（挑连接用）
}

func isGREASE(v uint16) bool { return v&0x0f0f == 0x0a0a && v>>8 == v&0xff }

func greased(v uint16) uint16 {
	if isGREASE(v) {
		return convert.GREASE
	}
	return v
}

// ParseHello 解析一个 TLS 记录里的 ClientHello（raw 从记录头开始）。
func ParseHello(raw []byte) (*Hello, error) {
	if len(raw) < 9 || raw[0] != 0x16 {
		return nil, errors.New("不是 TLS 握手记录")
	}
	rl := int(binary.BigEndian.Uint16(raw[3:5]))
	if len(raw) < 5+rl {
		return nil, errors.New("TLS 记录不完整")
	}
	b := raw[5 : 5+rl]
	if b[0] != 1 {
		return nil, errors.New("不是 ClientHello")
	}
	h := &Hello{Len: 5 + rl}
	p := 4
	rd := func(n int) []byte {
		if p+n > len(b) {
			p = len(b) + 1
			return make([]byte, n)
		}
		x := b[p : p+n]
		p += n
		return x
	}
	u16 := func() int { return int(binary.BigEndian.Uint16(rd(2))) }
	h.LegacyVersion = uint16(u16())
	rd(32)
	rd(int(rd(1)[0]))
	cl := u16()
	for i := 0; i < cl; i += 2 {
		h.Ciphers = append(h.Ciphers, greased(uint16(u16())))
	}
	rd(int(rd(1)[0]))
	el := u16()
	end := p + el
	for p < end && p <= len(b) {
		t := uint16(u16())
		d := rd(u16())
		h.Extensions = append(h.Extensions, greased(t))
		h.extension(t, d)
	}
	if p > len(b) {
		return nil, errors.New("ClientHello 写坏了")
	}
	h.JA3, h.JA4 = fingerprints(h)
	return h, nil
}

// extension 读一个扩展的内容（只读比的和报告要的几个）。
func (h *Hello) extension(t uint16, d []byte) {
	u16s := func(from int) []uint16 {
		var out []uint16
		for i := from; i+1 < len(d); i += 2 {
			out = append(out, greased(binary.BigEndian.Uint16(d[i:])))
		}
		return out
	}
	switch t {
	case 0:
		if len(d) > 5 {
			h.SNI = string(d[5:])
		}
	case 10:
		h.Groups = u16s(2)
	case 11:
		h.PointFormats = bytesAfterLen(d)
	case 13:
		h.SigAlgs = u16s(2)
	case 50:
		h.SigAlgsCert = u16s(2)
	case 16:
		for q := 2; q < len(d); {
			n := int(d[q])
			h.ALPN = append(h.ALPN, string(d[q+1:q+1+n]))
			q += 1 + n
		}
	case 43:
		h.Versions = u16s(1)
	case 45:
		h.PSKModes = bytesAfterLen(d)
	case 51:
		for q := 2; q+4 <= len(d); {
			h.KeyShares = append(h.KeyShares, greased(binary.BigEndian.Uint16(d[q:])))
			q += 4 + int(binary.BigEndian.Uint16(d[q+2:]))
		}
	}
}

// bytesAfterLen 是一字节长度后面的那串字节（ec_point_formats、psk_key_exchange_modes 的写法）。
func bytesAfterLen(d []byte) []uint8 {
	if len(d) == 0 {
		return nil
	}
	return append([]uint8(nil), d[1:]...)
}

// fingerprints 照 _tools/summarize.py 算 JA3（GREASE 去掉）和 JA4。
func fingerprints(h *Hello) (string, string) {
	ng := func(xs []uint16) []uint16 {
		return slices.DeleteFunc(slices.Clone(xs), func(v uint16) bool { return v == convert.GREASE })
	}
	join := func(xs []uint16) string {
		s := make([]string, len(xs))
		for i, x := range xs {
			s[i] = strconv.Itoa(int(x))
		}
		return strings.Join(s, "-")
	}
	pf := make([]string, len(h.PointFormats))
	for i, x := range h.PointFormats {
		pf[i] = strconv.Itoa(int(x))
	}
	c, e := ng(h.Ciphers), ng(h.Extensions)
	ja3 := strings.Join([]string{strconv.Itoa(int(h.LegacyVersion)), join(c), join(e), join(ng(h.Groups)), strings.Join(pf, "-")}, ",")
	top := h.LegacyVersion
	if v := ng(h.Versions); len(v) > 0 {
		top = slices.Max(v)
	}
	ver := map[uint16]string{0x0304: "13", 0x0303: "12", 0x0302: "11", 0x0301: "10"}[top]
	if ver == "" {
		ver = "00"
	}
	sni := "i"
	if slices.Contains(e, 0) {
		sni = "d"
	}
	a := "00"
	if len(h.ALPN) > 0 && h.ALPN[0] != "" {
		a = h.ALPN[0][:1] + h.ALPN[0][len(h.ALPN[0])-1:]
	}
	hx := func(xs []uint16) []string {
		s := make([]string, len(xs))
		for i, x := range xs {
			s[i] = fmt.Sprintf("%04x", x)
		}
		return s
	}
	sum := func(s string) string { d := sha256.Sum256([]byte(s)); return hex.EncodeToString(d[:])[:12] }
	cs := hx(c)
	sort.Strings(cs)
	es := hx(slices.DeleteFunc(slices.Clone(e), func(v uint16) bool { return v == 0 || v == 16 }))
	sort.Strings(es)
	tail := strings.Join(es, ",")
	if sig := hx(h.SigAlgs); len(sig) > 0 {
		tail += "_" + strings.Join(sig, ",")
	}
	ja4 := fmt.Sprintf("t%s%s%02d%02d%s_%s_%s", ver, sni, min(len(c), 99), min(len(e), 99), a, sum(strings.Join(cs, ",")), sum(tail))
	return ja3, ja4
}

// ---- 官方样本（conn.json）----

type sampleConn struct {
	SNI         string `json:"sni"`
	ClientHello struct {
		LegacyVersion string   `json:"legacy_version"`
		Versions      []string `json:"supported_versions"`
		Ciphers       []string `json:"cipher_suites"`
		Extensions    []uint16 `json:"extensions_in_order"`
		Groups        []string `json:"supported_groups"`
		SigAlgs       []string `json:"signature_algorithms"`
		ALPN          []string `json:"alpn"`
		JA3           string   `json:"ja3"`
		JA4           string   `json:"ja4"`
		RawLen        int      `json:"raw_len"`
	} `json:"client_hello"`
	ALPN string `json:"negotiated_alpn"`
	H2   *struct {
		Blocks []struct {
			Headers [][2]string `json:"headers"`
		} `json:"header_blocks"`
	} `json:"h2"`
}

func hexes(xs []string) []uint16 {
	out := make([]uint16, len(xs))
	for i, x := range xs {
		v, _ := strconv.ParseUint(strings.TrimPrefix(x, "0x"), 16, 16)
		out[i] = greased(uint16(v))
	}
	return out
}

func (s *sampleConn) conn() *Conn {
	ch := s.ClientHello
	lv := hexes([]string{ch.LegacyVersion})[0]
	exts := make([]uint16, len(ch.Extensions))
	for i, e := range ch.Extensions {
		exts[i] = greased(e)
	}
	c := &Conn{ALPN: s.ALPN, Hello: &Hello{LegacyVersion: lv, Versions: hexes(ch.Versions), Ciphers: hexes(ch.Ciphers),
		Extensions: exts, Groups: hexes(ch.Groups), SigAlgs: hexes(ch.SigAlgs), ALPN: ch.ALPN, JA3: ch.JA3, JA4: ch.JA4,
		Len: ch.RawLen, SNI: s.SNI}}
	if c.Hello.ALPN == nil {
		c.Hello.ALPN = []string{}
	}
	if s.H2 != nil && len(s.H2.Blocks) > 0 {
		for _, kv := range s.H2.Blocks[0].Headers {
			if kv[0] == ":path" {
				c.Path = kv[1]
			}
		}
	}
	return c
}

// LoadConns 读一个样本目录的 conn.json：全部连接，照文件里的顺序。
func LoadConns(path string) ([]*Conn, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ss []sampleConn
	if err := json.Unmarshal(b, &ss); err != nil {
		return nil, err
	}
	out := make([]*Conn, len(ss))
	for i := range ss {
		out[i] = ss[i].conn()
	}
	return out, nil
}

// SampleConns 读 dir 下面全部样本（dir/*/*/conn.json、dir/*/*/*/conn.json）里的连接，挑 SNI 是 sni、ALPN（逗号连起来）
// 是 alpn 的。没有样本时跳过这个测试；有样本但没对上的连接时失败。例：dir 是 testdata/private/official/agy。
func SampleConns(t *testing.T, dir, sni, alpn string) []*Conn {
	t.Helper()
	a, _ := filepath.Glob(filepath.Join(dir, "*", "*", "conn.json"))
	b, _ := filepath.Glob(filepath.Join(dir, "*", "*", "*", "conn.json"))
	if len(a)+len(b) == 0 {
		t.Skipf("没有样本 %s：没验证", dir)
	}
	var out []*Conn
	for _, f := range append(a, b...) {
		cs, err := LoadConns(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs {
			if c.Hello.SNI == sni && strings.Join(c.Hello.ALPN, ",") == alpn {
				out = append(out, c)
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s 的样本里没有 %s（ALPN %q）的连接", dir, sni, alpn)
	}
	return out
}

// Shuffled 报告这些连接（同一个客户端、同一种 ALPN）的扩展顺序是不是随机的：扩展的集合相同、顺序至少有两种。
func Shuffled(cs []*Conn) bool {
	orders := map[string]bool{}
	var set string
	for _, c := range cs {
		e := slices.Clone(c.Hello.Extensions)
		orders[fmt.Sprint(e)] = true
		slices.Sort(e)
		if set != "" && set != fmt.Sprint(e) {
			return false
		}
		set = fmt.Sprint(e)
	}
	return len(orders) > 1
}

// CompareConn 比连接层。shuffledSample：官方样本里同一种连接的扩展顺序是随机的（Shuffled）。
// 允许清单 conn.tls.extensions#order 写了且样本确实随机时，扩展比集合；没写时比顺序。
func CompareConn(off, ours *Conn, r Rules, shuffledSample bool) []Diff {
	if ours.Hello == nil {
		return []Diff{{Path: "conn.tls", Kind: "没收到 ClientHello"}}
	}
	c := &cmp{r: r, used: map[string]bool{}}
	c.hello(off.Hello, ours.Hello, shuffledSample)
	if off.ALPN != ours.ALPN {
		c.add("conn.alpn", "谈成的协议不同")
	}
	if off.ALPN == "h2" {
		if a := c.allow("conn.h2"); a != nil {
			c.used[a.Path] = true
		} else {
			c.add("conn.h2", "样本是 HTTP/2，帧没比：允许清单要写这一行和原因")
		}
	}
	for _, a := range r.Allow {
		// conn.h2 只在样本是 HTTP/2 的连接上用得上（WebSocket 那条连接不算没用上）。
		if strings.HasPrefix(a.Path, "conn.") && !c.used[a.Path] && (a.Path != "conn.h2" || off.ALPN == "h2") {
			c.add(a.Path, "允许清单这一行没用上")
		}
	}
	return c.diffs
}

// hello 比 ClientHello。
func (c *cmp) hello(o, w *Hello, shuffledSample bool) {
	eqU := func(path string, a, b []uint16) {
		if !slices.Equal(a, b) {
			c.add(path, "值或顺序不同")
		}
	}
	if o.LegacyVersion != w.LegacyVersion {
		c.add("conn.tls.legacy_version", "值不同")
	}
	eqU("conn.tls.supported_versions", o.Versions, w.Versions)
	eqU("conn.tls.cipher_suites", o.Ciphers, w.Ciphers)
	eqU("conn.tls.supported_groups", o.Groups, w.Groups)
	eqU("conn.tls.signature_algorithms", o.SigAlgs, w.SigAlgs)
	if !slices.Equal(o.ALPN, w.ALPN) && !(len(o.ALPN) == 0 && len(w.ALPN) == 0) {
		c.add("conn.tls.alpn", "值或顺序不同")
	}
	ja3o, ja3w := o.JA3, w.JA3
	if a := c.allow("conn.tls.extensions#order"); a != nil {
		c.used[a.Path] = true
		if !shuffledSample {
			c.add(a.Path, "样本里扩展顺序不是随机的，这一行不许用")
		}
		so, sw := slices.Sorted(slices.Values(o.Extensions)), slices.Sorted(slices.Values(w.Extensions))
		eqU("conn.tls.extensions", so, sw)
		ja3o, ja3w = sortJA3Ext(ja3o), sortJA3Ext(ja3w)
	} else {
		eqU("conn.tls.extensions", o.Extensions, w.Extensions)
	}
	if ja3o != ja3w {
		c.add("conn.tls.ja3", "值不同")
	}
	if o.JA4 != w.JA4 {
		c.add("conn.tls.ja4", "值不同")
	}
	switch {
	case o.SNI != w.SNI:
		c.add("conn.tls.sni", "值不同（长度没法比）")
	case o.Len != w.Len:
		c.add("conn.tls.length", fmt.Sprintf("ClientHello 长度不同（官方 %d，我们 %d）", o.Len, w.Len))
	}
}

// sortJA3Ext 把 JA3 第三段（扩展）排好序。
func sortJA3Ext(ja3 string) string {
	p := strings.Split(ja3, ",")
	if len(p) != 5 {
		return ja3
	}
	e := strings.Split(p[2], "-")
	sort.Slice(e, func(i, j int) bool { a, _ := strconv.Atoi(e[i]); b, _ := strconv.Atoi(e[j]); return a < b })
	p[2] = strings.Join(e, "-")
	return strings.Join(p, ",")
}

// ---- 本机只收字节的 TLS 服务 ----

// TLSServer 是本机的 TLS 服务：证书签给 Host（自己生成的根证书），记下每条连接的 ClientHello、谈成的 ALPN、
// 客户端发的明文字节。谈成 h2 时用 net/http 的 HTTP/2，否则用 HTTP/1.1（能升级 WebSocket）。
type TLSServer struct {
	Host  string
	Roots *x509.CertPool
	Addr  string // 实际监听的 127.0.0.1:端口

	ln    net.Listener
	cfg   *tls.Config
	h     http.Handler
	mu    sync.Mutex
	conns []*ConnRecord
}

// ConnRecord 是一条连接记下的东西。
type ConnRecord struct {
	Conn  *Conn
	mu    sync.Mutex
	plain bytes.Buffer // 解密后客户端发的字节
}

// Plain 是到现在为止客户端发的明文字节。
func (r *ConnRecord) Plain() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Clone(r.plain.Bytes())
}

type recordKey struct{}

// RecordOf 取处理这个请求的连接的记录（在 TLSServer 的处理函数里用）。
func RecordOf(r *http.Request) *ConnRecord {
	v, _ := r.Context().Value(recordKey{}).(*ConnRecord)
	return v
}

// NewTLSServer 起服务；测试结束时关掉。alpn 是服务端认的协议（例：h2、http/1.1）。
func NewTLSServer(t testing.TB, host string, alpn []string, h http.Handler) *TLSServer {
	t.Helper()
	cert, roots := selfSigned(t, host)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &TLSServer{Host: host, Roots: roots, Addr: ln.Addr().String(), ln: ln, h: h,
		cfg: &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: alpn}}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

// Client 是连这个服务的客户端（给 convert.Config.Client）：不管地址是什么都拨到本服务，只认本服务的根证书，不走代理。
func (s *TLSServer) Client() *http.Client {
	tr := netguard.NewTransport()
	tr.Proxy, tr.ForceAttemptHTTP2, tr.TLSClientConfig = nil, false, &tls.Config{RootCAs: s.Roots}
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return netguard.Dial(ctx, "tcp", s.Addr)
	}
	return &http.Client{Transport: tr}
}

// Conns 是到现在为止的连接记录。
func (s *TLSServer) Conns() []*ConnRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.conns)
}

func (s *TLSServer) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(c)
	}
}

func (s *TLSServer) handle(raw net.Conn) {
	rc := &rawRec{Conn: raw}
	tc := tls.Server(rc, s.cfg)
	_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
	err := tc.Handshake()
	_ = tc.SetDeadline(time.Time{})
	rec := &ConnRecord{Conn: &Conn{}}
	if h, perr := ParseHello(rc.first()); perr == nil {
		rec.Conn.Hello = h
	}
	s.mu.Lock()
	s.conns = append(s.conns, rec)
	s.mu.Unlock()
	if err != nil {
		_ = raw.Close()
		return
	}
	rec.Conn.ALPN = tc.ConnectionState().NegotiatedProtocol
	pc := &plainRec{Conn: tc, r: rec}
	ctx := context.WithValue(context.Background(), recordKey{}, rec)
	// 解密后的连接交给 net/http：谈成 h2 时按不加密的 HTTP/2 读（连接前言开头），否则是 HTTP/1.1。
	var protos http.Protocols
	if rec.Conn.ALPN == "h2" {
		protos.SetUnencryptedHTTP2(true)
	} else {
		protos.SetHTTP1(true)
	}
	one := &oneConn{c: pc, done: make(chan struct{})}
	hs := &http.Server{Handler: s.h, Protocols: &protos, ConnContext: func(context.Context, net.Conn) context.Context { return ctx },
		ConnState: func(_ net.Conn, st http.ConnState) {
			if st == http.StateClosed || st == http.StateHijacked {
				one.close()
			}
		}}
	_ = hs.Serve(one)
}

// rawRec 记下握手时客户端发的第一个 TLS 记录。
type rawRec struct {
	net.Conn
	mu  sync.Mutex
	buf []byte
}

func (c *rawRec) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	if len(c.buf) < 1<<16 {
		c.buf = append(c.buf, p[:n]...)
	}
	c.mu.Unlock()
	return n, err
}

func (c *rawRec) first() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.buf)
}

// plainRec 记下解密后客户端发的字节。
type plainRec struct {
	net.Conn
	r *ConnRecord
}

func (c *plainRec) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.r.mu.Lock()
	c.r.plain.Write(p[:n])
	c.r.mu.Unlock()
	return n, err
}

// oneConn 是只交出一条连接的 net.Listener（给 http.Server 用）。
type oneConn struct {
	c    net.Conn
	once sync.Once
	gave bool
	mu   sync.Mutex
	done chan struct{}
}

func (l *oneConn) Accept() (net.Conn, error) {
	l.mu.Lock()
	if !l.gave {
		l.gave = true
		l.mu.Unlock()
		return l.c, nil
	}
	l.mu.Unlock()
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneConn) close()         { l.once.Do(func() { close(l.done) }) }
func (l *oneConn) Close() error   { l.close(); return nil }
func (l *oneConn) Addr() net.Addr { return l.c.LocalAddr() }

// selfSigned 生成一张根证书和签给 host 的服务端证书。
func selfSigned(t testing.TB, host string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "rosetta test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true,
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		leaf.DNSNames, leaf.IPAddresses = nil, []net.IP{ip}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}
