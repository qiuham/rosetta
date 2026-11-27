// Package executor 是框架给执行器的连接池：每个插件的执行器（替号刷新、取资料、拉清单）用自己的 http.Transport。
// 执行器的接口和工具在 SDK 的 rosetta/sdk/cred；令牌的读写、刷新租约、合并刷新在 executor/oauth。
package executor

import (
	"net/http"
	"time"

	"rosetta/sdk/netguard"
)

// Transport 是执行器连上游用的连接池配置（rosetta.yaml 顶层 transport）。每个执行器建一个自己的 http.Transport，
// 不用 Go 的默认客户端：默认每个主机只留 2 条空闲连接，大并发时每个请求都要新建 TLS 连接。
// 零值字段用 DefaultTransport 里的值。只在启动时读，改了要重启。
type Transport struct {
	MaxIdleConns        int           `yaml:"max_idle_conns"`          // 全部主机加起来最多留几条空闲连接
	MaxIdleConnsPerHost int           `yaml:"max_idle_conns_per_host"` // 每个主机最多留几条空闲连接
	MaxConnsPerHost     int           `yaml:"max_conns_per_host"`      // 每个主机最多几条连接（含正在用的），满了新请求排队
	IdleConnTimeout     time.Duration `yaml:"idle_conn_timeout"`       // 空闲连接留多久
}

// DefaultTransport 是连接池的默认值，照 sub2api（backend/internal/config/config.go 第 2595 到 2598 行）：
// 空闲连接共 2560 条，每个主机 120 条；每个主机最多 1024 条连接；空闲 90 秒关掉。
var DefaultTransport = Transport{
	MaxIdleConns:        2560,
	MaxIdleConnsPerHost: 120,
	MaxConnsPerHost:     1024,
	IdleConnTimeout:     90 * time.Second,
}

// Filled 返回补齐默认值的配置：零值或负数的字段换成 DefaultTransport 里的。
func (t Transport) Filled() Transport {
	d := DefaultTransport
	if t.MaxIdleConns <= 0 {
		t.MaxIdleConns = d.MaxIdleConns
	}
	if t.MaxIdleConnsPerHost <= 0 {
		t.MaxIdleConnsPerHost = d.MaxIdleConnsPerHost
	}
	if t.MaxConnsPerHost <= 0 {
		t.MaxConnsPerHost = d.MaxConnsPerHost
	}
	if t.IdleConnTimeout <= 0 {
		t.IdleConnTimeout = d.IdleConnTimeout
	}
	return t
}

// NewClient 建一个用自己连接池的客户端。其余参数（代理取环境变量、拨号和 TLS 握手超时、HTTP/2）照 Go 的默认 Transport。
// 不设整体超时：流式回复可能持续很久，超时由 pipeline 的看门狗管。
func NewClient(t Transport) *http.Client {
	t = t.Filled()
	tr := netguard.NewTransport()
	tr.MaxIdleConns = t.MaxIdleConns
	tr.MaxIdleConnsPerHost = t.MaxIdleConnsPerHost
	tr.MaxConnsPerHost = t.MaxConnsPerHost
	tr.IdleConnTimeout = t.IdleConnTimeout
	return &http.Client{Transport: tr}
}

// NewHTTP1Client 同 NewClient，但只用 HTTP/1.1，不协商 HTTP/2。Antigravity 用它：CPA 说真客户端就是 HTTP/1.1
// （antigravity_executor.go 第 115 到 120 行、第 285 到 300 行，docs/plan-antigravity.md 2.5）。
//
// 两件都要做：Protocols 只开 HTTP/1.1；TLS 设置里写明的 NextProtos 清掉，让 ALPN 按 Protocols 声明。
// 从 DefaultTransport 复制来的 TLS 设置写明了 NextProtos = ["h2", "http/1.1"]，写明的值优先，
// 不清掉的话握手照样谈成 HTTP/2，而连接按 HTTP/1.1 读，真上游回“malformed HTTP response”
// （11-21 连真 Antigravity 时发现；以前只把 TLSNextProto 设成空表，同样的问题）。
func NewHTTP1Client(t Transport) *http.Client {
	c := NewClient(t)
	tr := c.Transport.(*http.Transport)
	var p http.Protocols
	p.SetHTTP1(true)
	tr.Protocols = &p
	if tr.TLSClientConfig != nil {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
		tr.TLSClientConfig.NextProtos = nil
	}
	return c
}
