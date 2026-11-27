// Package zstd 是回复体的 zstd 解码（HTTP 的 Content-Encoding: zstd）。
//
// 核心只用标准库，压缩库不进 core：业务包把 Reader 接进 core.Config.Decoders["zstd"]。
// 官方 Codex 0.172.0 的自定义 provider 发 accept-encoding: zstd,gzip，上游可能回 zstd 压的回复（gzip 核心自带）。
// 用 github.com/klauspost/compress/zstd（Go 里常用的纯 Go 实现）。
package zstd

import (
	"io"

	"github.com/klauspost/compress/zstd"
)

var dec, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))

// Name 是这种编码在 Content-Encoding 和 core.Config.Decoders 里的名字。
const Name = "zstd"

// Reader 边读边解 r（core.Config.Decoders 用）。返回的读者读到结尾或出错后释放解码器；
// 也实现 io.Closer，没读完就不要了时由核心关掉。
func Reader(r io.Reader) (io.Reader, error) {
	d, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
	if err != nil {
		return nil, err
	}
	return &reader{d: d}, nil
}

type reader struct{ d *zstd.Decoder }

func (r *reader) Read(p []byte) (int, error) {
	if r.d == nil {
		return 0, io.EOF
	}
	n, err := r.d.Read(p)
	if err != nil {
		r.d.Close()
		r.d = nil
	}
	return n, err
}

func (r *reader) Close() error {
	if r.d != nil {
		r.d.Close()
		r.d = nil
	}
	return nil
}

// Decode 解一整段（测试用）。并发安全。
func Decode(b []byte) ([]byte, error) {
	return dec.DecodeAll(b, nil)
}
