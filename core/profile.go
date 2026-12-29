package core

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	utls "github.com/refraction-networking/utls"
)

// 按 TLS 档案（convert.TLSProfile）写 ClientHello。档案的类型、Check 在 sdk/convert（tls.go）；这里是写法。
// alpn 是这种连接报的 ALPN（ws 为真时是 WebSocket 连接）。
func alpnOf(t *TLSProfile, ws bool) []string {
	if ws {
		return t.WebSocketALPNProtocols
	}
	return t.ALPNProtocols
}

// key 是档案的内容写成的字符串：连接池按它分。同样内容的档案共用连接（每次换快照都重新加载选项、指针会变）；
// 档案改了，下一条新连接就用新的。
func profileKey(t *TLSProfile) string {
	var b []byte
	for _, l := range [][]uint16{t.SupportedVersions, t.CipherSuites, t.Extensions, t.Curves, t.KeyShareGroups, t.SignatureAlgorithms,
		t.SignatureAlgorithmsCert, t.PointFormats, t.PSKModes, t.CertCompressionAlgorithms} {
		for _, v := range l {
			b = strconv.AppendUint(b, uint64(v), 16)
			b = append(b, ',')
		}
		b = append(b, '|')
	}
	b = strconv.AppendBool(b, t.ShuffleExtensions)
	return string(b) + "|" + strings.Join(t.ALPNProtocols, ",") + "|" + strings.Join(t.WebSocketALPNProtocols, ",")
}

// hello 是建一条连接的 ClientHello 要的值：档案加上这种连接的 ALPN。
type hello struct {
	*TLSProfile
	alpn []string
}

// tlsExtensions 是核心支持的扩展：编号 → 按档案建。值都照档案，档案没写的内容用协议里的空值或标准写法。
// 每次新建（utls 会往里写每条连接的值）。
var tlsExtensions = map[uint16]func(h hello) utls.TLSExtension{
	GREASE: func(hello) utls.TLSExtension { return &utls.UtlsGREASEExtension{} },
	0:      func(hello) utls.TLSExtension { return &utls.SNIExtension{} },
	5:      func(hello) utls.TLSExtension { return &utls.StatusRequestExtension{} },
	10:     func(h hello) utls.TLSExtension { return &utls.SupportedCurvesExtension{Curves: curves(h.Curves)} },
	11: func(h hello) utls.TLSExtension {
		return &utls.SupportedPointsExtension{SupportedPoints: bytesOf(h.PointFormats)}
	},
	13: func(h hello) utls.TLSExtension {
		return &utls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: schemes(h.SignatureAlgorithms)}
	},
	16: func(h hello) utls.TLSExtension { return &utls.ALPNExtension{AlpnProtocols: h.alpn} },
	18: func(hello) utls.TLSExtension { return &utls.SCTExtension{} },
	21: func(hello) utls.TLSExtension {
		return &utls.UtlsPaddingExtension{GetPaddingLen: utls.BoringPaddingStyle}
	},
	22: func(hello) utls.TLSExtension { return &utls.GenericExtension{Id: 22} }, // encrypt_then_mac：空
	23: func(hello) utls.TLSExtension { return &utls.ExtendedMasterSecretExtension{} },
	27: func(h hello) utls.TLSExtension {
		algs := make([]utls.CertCompressionAlgo, len(h.CertCompressionAlgorithms))
		for i, a := range h.CertCompressionAlgorithms {
			algs[i] = utls.CertCompressionAlgo(a)
		}
		return &utls.UtlsCompressCertExtension{Algorithms: algs}
	},
	35: func(hello) utls.TLSExtension { return &utls.SessionTicketExtension{} },
	43: func(h hello) utls.TLSExtension {
		return &utls.SupportedVersionsExtension{Versions: h.SupportedVersions}
	},
	45: func(h hello) utls.TLSExtension { return &utls.PSKKeyExchangeModesExtension{Modes: bytesOf(h.PSKModes)} },
	50: func(h hello) utls.TLSExtension {
		return &utls.SignatureAlgorithmsCertExtension{SupportedSignatureAlgorithms: schemes(h.SignatureAlgorithmsCert)}
	},
	51: func(h hello) utls.TLSExtension {
		ks := make([]utls.KeyShare, len(h.KeyShareGroups))
		for i, g := range h.KeyShareGroups {
			ks[i] = utls.KeyShare{Group: utls.CurveID(g)}
			if g == GREASE {
				ks[i].Data = []byte{0}
			}
		}
		return &utls.KeyShareExtension{KeyShares: ks}
	},
	65281: func(hello) utls.TLSExtension {
		return &utls.RenegotiationInfoExtension{Renegotiation: utls.RenegotiateOnceAsClient}
	},
}

func curves(ids []uint16) []utls.CurveID {
	out := make([]utls.CurveID, len(ids))
	for i, g := range ids {
		out[i] = utls.CurveID(g)
	}
	return out
}

func schemes(ids []uint16) []utls.SignatureScheme {
	out := make([]utls.SignatureScheme, len(ids))
	for i, s := range ids {
		out[i] = utls.SignatureScheme(s)
	}
	return out
}

// bytesOf 把点格式、PSK 模式换成一字节一个（Check 查过值都小于 256）。
func bytesOf(vs []uint16) []uint8 {
	out := make([]uint8, len(vs))
	for i, v := range vs {
		out[i] = uint8(v) //nolint:gosec // 见上
	}
	return out
}

// spec 是一条连接的 ClientHello（ws 为真时是 WebSocket 连接）：这种连接的 ALPN 为空时不写扩展 16；
// shuffle_extensions 时扩展的顺序这里打乱。
func specOf(t *TLSProfile, ws bool) (*utls.ClientHelloSpec, error) {
	h := hello{TLSProfile: t, alpn: alpnOf(t, ws)}
	exts := make([]utls.TLSExtension, 0, len(t.Extensions))
	for _, id := range t.Extensions {
		if id == 16 && len(h.alpn) == 0 {
			continue
		}
		f := tlsExtensions[id]
		if f == nil {
			return nil, fmt.Errorf("TLS 档案的扩展 %d 核心不支持", id)
		}
		exts = append(exts, f(h))
	}
	if t.ShuffleExtensions {
		for i := len(exts) - 1; i > 0; i-- {
			j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
			if err != nil {
				return nil, err
			}
			exts[i], exts[j.Int64()] = exts[j.Int64()], exts[i]
		}
	}
	lo, hi := uint16(0xffff), uint16(0)
	for _, v := range t.SupportedVersions {
		if v != GREASE {
			lo, hi = min(lo, v), max(hi, v)
		}
	}
	return &utls.ClientHelloSpec{CipherSuites: slices.Clone(t.CipherSuites), CompressionMethods: []uint8{0}, Extensions: exts,
		TLSVersMin: lo, TLSVersMax: hi}, nil
}
