package convert

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// TLS 档案（名字暂定）：按官方客户端的样子写 TLS ClientHello。核心不认识任何上游，只照档案写（core/profile.go）。
// 档案是值：转换器的通用选项 tls（sdk/opt 的 Base，所有转换器都有）就是这个类型。第 1 层默认值写在转换器的 official.yaml 里
// （例：Codex 0.180.0 的档案），运维能在上游层、账号层改，改了下一条新连接就生效，不用编译（11-24 用户定，照 sub2api）。
// 转换器在 OutRequest.TLS 里给这次的档案；没写 tls 时为 nil，用 Go 标准库。
//
// 用 utls（github.com/refraction-networking/utls）写 ClientHello；证书照常校验（只用节点客户端的根证书，
// 不认 InsecureSkipVerify），不做会话恢复（不带 pre_shared_key）。档案只管 TLS：
//   - HTTP/1.1（含 WebSocket 握手）由核心自己写请求行和头块，头照转换器给的顺序（h1.go、websocket_dial.go）；
//   - ALPN 谈成 h2 时用 golang.org/x/net/http2 的标准实现跑在这条 TLS 连接上（照 CPA 的 utls_client.go），
//     SETTINGS、WINDOW_UPDATE、伪头顺序、头的顺序都是 x/net/http2 的（11-24 用户定不做 HTTP/2 指纹）。

// GREASE 是 GREASE 值（RFC 8701）的占位：写在 cipher_suites、extensions、curves、key_share_groups、supported_versions 里，
// 每条连接换成随机的 GREASE 值。写在哪，GREASE 就在哪；不写就没有 GREASE（例：rustls、Node、Go 都不写）。
const GREASE uint16 = 0x0a0a

// TLSProfile 是 ClientHello 的样子。值都是线上的编号，照抓包写，顺序就是线上的顺序。YAML 里编号可以写十六进制（0x1301）。
// 字段名照 sub2api 的 TLSProfileConfig，补了 rustls、Go 要的几项（shuffle_extensions、signature_algorithms_cert、
// websocket_alpn_protocols、cert_compression_algorithms）。
type TLSProfile struct {
	SupportedVersions []uint16 `yaml:"supported_versions" jsonschema:"title=TLS 版本,description=扩展 43 的值"`
	CipherSuites      []uint16 `yaml:"cipher_suites" jsonschema:"title=加密套件,description=按线上顺序"`
	Extensions        []uint16 `yaml:"extensions" jsonschema:"title=扩展,description=按线上顺序；含 GREASE"`
	// ShuffleExtensions：每条连接把扩展的顺序随机打乱（例：rustls 就这样，JA3 每条连接都不同、JA4 不变）。
	ShuffleExtensions       bool     `yaml:"shuffle_extensions" jsonschema:"title=打乱扩展,description=每条连接随机排序扩展"`
	Curves                  []uint16 `yaml:"curves" jsonschema:"title=曲线组,description=扩展 10 的值"`
	KeyShareGroups          []uint16 `yaml:"key_share_groups" jsonschema:"title=密钥共享组,description=扩展 51 里带公钥的组"`
	SignatureAlgorithms     []uint16 `yaml:"signature_algorithms" jsonschema:"title=签名算法,description=扩展 13 的值"`
	SignatureAlgorithmsCert []uint16 `yaml:"signature_algorithms_cert" jsonschema:"title=证书签名算法,description=扩展 50 的值"`
	// ALPNProtocols 是 HTTP 连接报的 ALPN；WebSocketALPNProtocols 是 WebSocket 连接报的（不许 h2）。
	// 扩展 16 在 extensions 里只说位置：这种连接的列表为空时不写扩展 16（例：Codex 的 WebSocket 连接不带 ALPN）。
	ALPNProtocols             []string `yaml:"alpn_protocols" jsonschema:"title=ALPN,description=HTTP 连接用：h2、http/1.1"`
	WebSocketALPNProtocols    []string `yaml:"websocket_alpn_protocols" jsonschema:"title=WebSocket ALPN,description=仅支持 http/1.1，留空则不发送"`
	PointFormats              []uint16 `yaml:"point_formats" jsonschema:"title=点格式,description=扩展 11 的值"`
	PSKModes                  []uint16 `yaml:"psk_modes" jsonschema:"title=PSK 模式,description=扩展 45 的值"`
	CertCompressionAlgorithms []uint16 `yaml:"cert_compression_algorithms" jsonschema:"title=证书压缩,description=扩展 27 的算法"`
}

// Clone 返回一份深拷贝（选项分层加载时不改第 1 层默认值）。
func (t *TLSProfile) Clone() *TLSProfile {
	if t == nil {
		return nil
	}
	c := *t
	for _, l := range []*[]uint16{&c.SupportedVersions, &c.CipherSuites, &c.Extensions, &c.Curves, &c.KeyShareGroups,
		&c.SignatureAlgorithms, &c.SignatureAlgorithmsCert, &c.PointFormats, &c.PSKModes, &c.CertCompressionAlgorithms} {
		*l = slices.Clone(*l)
	}
	c.ALPNProtocols, c.WebSocketALPNProtocols = slices.Clone(t.ALPNProtocols), slices.Clone(t.WebSocketALPNProtocols)
	return &c
}

// 核心只认它会写的值；别的在加载时报错。

// knownCiphers 是档案能写的加密套件：utls 实现了的、不算不安全的（不许 RC4、3DES、NULL、匿名、出口级），加上
// TLS_EMPTY_RENEGOTIATION_INFO_SCSV（0x00ff，rustls 写）和 GREASE。
var knownCiphers = set(
	0x1301, 0x1302, 0x1303, // TLS 1.3
	0xc02b, 0xc02f, 0xc02c, 0xc030, 0xcca9, 0xcca8, // ECDHE + AEAD
	0xc009, 0xc013, 0xc00a, 0xc014, 0xc023, 0xc027, // ECDHE + CBC
	0x009c, 0x009d, 0x002f, 0x0035, 0x003c, // RSA 密钥交换
	0x00ff, GREASE)

// knownCurves 是 curves 能写的组；keyShareCurves 是 key_share 能生成公钥的组（utls 会算的）。
var (
	knownCurves    = set(0x001d, 0x0017, 0x0018, 0x0019, 0x11ec, 0x11eb, 0x11ed, GREASE)
	keyShareCurves = set(0x001d, 0x0017, 0x0018, 0x0019, 0x11ec, GREASE)
)

// knownSigAlgs 是签名算法能写的值：ECDSA、RSA-PSS、RSA PKCS#1、EdDSA、ML-DSA（0x0904–0x0906）和 SHA1 的旧值。
var knownSigAlgs = set(0x0403, 0x0503, 0x0603, 0x0804, 0x0805, 0x0806, 0x0807, 0x0808, 0x0809, 0x080a, 0x080b,
	0x0401, 0x0501, 0x0601, 0x0201, 0x0203, 0x0904, 0x0905, 0x0906)

// Extensions 是核心会写的扩展的编号（核心的 tlsExtensions 一项一项对应，core 的测试查两边一样）。
var Extensions = set(GREASE, 0, 5, 10, 11, 13, 16, 18, 21, 22, 23, 27, 35, 43, 45, 50, 51, 65281)

func set(vs ...uint16) map[uint16]bool {
	m := make(map[uint16]bool, len(vs))
	for _, v := range vs {
		m[v] = true
	}
	return m
}

// Check 查档案写得对不对：选项加载时合完三层以后查一次；核心发请求前也查（每份只查一次）。
// 不认识的扩展、套件、组、签名算法，1.2 以下的版本，ALPN 和扩展 16 对不上，都报错。
func (t *TLSProfile) Check() error {
	var errs []error
	if len(t.CipherSuites) == 0 || len(t.Extensions) == 0 {
		errs = append(errs, errors.New("没写加密套件或扩展"))
	}
	errs = append(errs, unknown("加密套件", t.CipherSuites, knownCiphers), unknown("curves", t.Curves, knownCurves),
		unknown("key_share_groups", t.KeyShareGroups, keyShareCurves), unknown("签名算法", t.SignatureAlgorithms, knownSigAlgs),
		unknown("证书签名算法", t.SignatureAlgorithmsCert, knownSigAlgs), t.checkValues())
	has := map[uint16]bool{}
	for _, e := range t.Extensions {
		if e != GREASE && has[e] {
			errs = append(errs, fmt.Errorf("扩展 %d 写了两次", e))
		}
		has[e] = true
		if !Extensions[e] {
			errs = append(errs, fmt.Errorf("扩展 %d 核心不支持", e))
		}
	}
	if has[16] != (len(t.ALPNProtocols) > 0 || len(t.WebSocketALPNProtocols) > 0) {
		errs = append(errs, errors.New("alpn_protocols、websocket_alpn_protocols 有值时扩展 16 要写，都没值时不写"))
	}
	if !has[43] {
		errs = append(errs, errors.New("没写 supported_versions（扩展 43）"))
	}
	return errors.Join(errs...)
}

// unknown 报 vs 里不在 known 里的值。
func unknown(what string, vs []uint16, known map[uint16]bool) error {
	var bad []string
	for _, v := range vs {
		if !known[v] {
			bad = append(bad, fmt.Sprintf("0x%04x", v))
		}
	}
	if bad == nil {
		return nil
	}
	return fmt.Errorf("%s %s 核心不认识（或不安全）", what, strings.Join(bad, "、"))
}

// checkValues 查版本、ALPN、点格式、PSK 模式、证书压缩算法的值。
func (t *TLSProfile) checkValues() error {
	var errs []error
	for _, v := range t.SupportedVersions {
		if v != GREASE && v != 0x0303 && v != 0x0304 {
			errs = append(errs, fmt.Errorf("版本 0x%04x 不认（只认 0x0303、0x0304）", v))
		}
	}
	for _, a := range t.ALPNProtocols {
		if a != "h2" && a != "http/1.1" {
			errs = append(errs, fmt.Errorf("alpn_protocols 只认 h2、http/1.1：%q", a))
		}
	}
	for _, a := range t.WebSocketALPNProtocols {
		if a != "http/1.1" {
			errs = append(errs, fmt.Errorf("websocket_alpn_protocols 只认 http/1.1（WebSocket 只走 HTTP/1.1）：%q", a))
		}
	}
	errs = append(errs, unknown("point_formats", t.PointFormats, set(0, 1, 2)), unknown("psk_modes", t.PSKModes, set(0, 1)),
		unknown("cert_compression_algorithms", t.CertCompressionAlgorithms, set(1, 2, 3)))
	return errors.Join(errs...)
}
