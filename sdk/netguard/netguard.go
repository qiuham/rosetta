// Package netguard 是“测试只准连本机”的保护（暂定名），也是 rosetta 拨上游连接的唯一入口。
//
// 打开条件：go test 的测试程序（testing.Testing()），或环境变量 ROSETTA_TEST_LOOPBACK_ONLY=1（e2e 起 rosetta serve 时设）。
// 打开时把环境变量也设上，测试里起的 rosetta 子进程跟着打开。生产程序两样都没有，不受影响。
//
// 打开时拦三处：
//  1. Dial：拨号前查地址，只准本机回环地址（127.0.0.0/8、::1、localhost、*.localhost），别的直接拒，不做 DNS 解析
//     （例：example.com、x.invalid、93.184.215.14 都拒，错误是“测试不准连外网：<主机>”）。
//  2. http.DefaultTransport：拨号换成 Dial，不用环境变量里的代理（否则经本机代理照样出网）。
//     http.DefaultClient、零值 http.Client、从它克隆的 Transport 都跟着受保护。
//  3. net.DefaultResolver：不连 DNS 服务器（只查 /etc/hosts）。自己新建 Transport、net.Dialer 的代码拿外网域名拨号时，
//     解析这一步就失败（“测试不准查外网域名”）。直接写外网 IP 又不经 Dial 的拨号拦不住，所以正式代码一律经 Dial、NewTransport
//     （scripts/check-netguard.sh 查）。
//
// 每个包的测试程序都要链接本包：sdk/convert（所有转换器都导入它）和核心、框架包导入本包，其余包在测试文件里导入，
// scripts/check-netguard.sh 逐个查。本包只用标准库。
package netguard

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// Env 是打开保护的环境变量（值为 1 时打开）。
const Env = "ROSETTA_TEST_LOOPBACK_ONLY"

var on bool

func init() {
	on = testing.Testing() || os.Getenv(Env) == "1"
	if !on {
		return
	}
	_ = os.Setenv(Env, "1")
	tr := http.DefaultTransport.(*http.Transport)
	tr.Proxy = nil
	tr.DialContext = Dial
	*net.DefaultResolver = net.Resolver{PreferGo: true, Dial: refuseDNS}
}

// On 说保护开没开。
func On() bool { return on }

// dialer 和标准库默认 Transport 原来的拨号参数一样（net/http/transport.go 的 DefaultTransport）。
var dialer = &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

// Dial 拨一个连接。保护打开时先查地址（Check），不是本机就拒。拨上游的地方（HTTP 连接池、带 TLS 档案的连接、
// WebSocket、代理的第一跳）都从这里拨。
func Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if on {
		if err := Check(network, addr); err != nil {
			return nil, err
		}
	}
	return dialer.DialContext(ctx, network, addr)
}

// NewTransport 返回一个新的 http.Transport：照标准库默认 Transport 的参数，拨号用 Dial。保护打开时不用环境变量里的代理。
// 要自己建 Transport 的地方都从这里拿，再改连接池大小、代理、TLS。
func NewTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = Dial
	if on {
		tr.Proxy = nil
	}
	return tr
}

// Check 查 addr（主机:端口）是不是本机回环地址；不是时返回“测试不准连外网：<主机>”。unix 套接字放行。
func Check(network, addr string) error {
	if strings.HasPrefix(network, "unix") {
		return nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return nil
	}
	return fmt.Errorf("测试不准连外网：%s", host)
}

// refuseDNS 是保护打开时解析器连 DNS 服务器用的拨号：一律拒。
func refuseDNS(_ context.Context, _, addr string) (net.Conn, error) {
	return nil, fmt.Errorf("测试不准查外网域名（DNS 服务器 %s）", addr)
}
