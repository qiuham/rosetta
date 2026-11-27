package core

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
)

// TestDecodeBR：Content-Encoding: br 的回复体核心自带解码（和 gzip、deflate 一样），解完去掉 Content-Encoding、Content-Length。
func TestDecodeBR(t *testing.T) {
	want := []byte(strings.Repeat(`{"type":"message","content":[{"type":"text","text":"391"}]}`, 50))
	var b bytes.Buffer
	w := brotli.NewWriter(&b)
	_, _ = w.Write(want)
	_ = w.Close()
	res := &http.Response{Header: http.Header{"Content-Encoding": {"br"}, "Content-Length": {"99"}}, Body: io.NopCloser(&b)}
	s := New(Config[int, int]{})
	if err := decodeBody(res, s.cfg.Decoders); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(res.Body)
	if err != nil || !bytes.Equal(got, want) || res.Header.Get("Content-Encoding") != "" || res.Header.Get("Content-Length") != "" {
		t.Fatalf("br 解出来不对：%v，%d 字节", err, len(got))
	}
}

// TestDecodePerfBR 量 br 和 gzip 解码的耗时：取官方 Claude Code 样本里服务端用 br 压过的回复（样本存的是解开以后的回复体，
// 这里用 brotli 第 5 档、gzip 默认档重新压一遍），各解 200 遍。只报大小和耗时，不打印内容。
// ROSETTA_PERF=1 才跑；没有样本时跳过。
func TestDecodePerfBR(t *testing.T) {
	if os.Getenv("ROSETTA_PERF") != "1" {
		t.Skip("ROSETTA_PERF=1 才跑")
	}
	root := filepath.Join("..", "testdata", "private", "official", "claude-code", "2.1.331")
	var bodies [][]byte
	_ = filepath.Walk(root, func(p string, _ os.FileInfo, err error) error {
		if err != nil || !strings.HasSuffix(p, ".resp.headers") {
			return nil
		}
		h, _ := os.ReadFile(p)
		if !bytes.Contains(h, []byte("Content-Encoding: br")) {
			return nil
		}
		if b, err := os.ReadFile(strings.TrimSuffix(p, ".headers") + ".body"); err == nil && len(b) > 0 {
			bodies = append(bodies, b)
		}
		return nil
	})
	if len(bodies) == 0 {
		t.Skip("没有 br 回复的样本")
	}
	type enc struct {
		name string
		comp func([]byte) []byte
		dec  func(io.Reader) (io.Reader, error)
	}
	encs := []enc{
		{"br", func(b []byte) []byte {
			var o bytes.Buffer
			w := brotli.NewWriterLevel(&o, 5)
			_, _ = w.Write(b)
			_ = w.Close()
			return o.Bytes()
		}, unbrotli},
		{"gzip", func(b []byte) []byte {
			var o bytes.Buffer
			w := gzip.NewWriter(&o)
			_, _ = w.Write(b)
			_ = w.Close()
			return o.Bytes()
		}, gunzip},
	}
	passes := 200
	raw := 0
	for _, b := range bodies {
		raw += len(b)
	}
	for _, e := range encs {
		var comp [][]byte
		size := 0
		for _, b := range bodies {
			c := e.comp(b)
			comp = append(comp, c)
			size += len(c)
		}
		t0 := time.Now()
		for range passes {
			for _, c := range comp {
				r, err := e.dec(bytes.NewReader(c))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.Copy(io.Discard, r); err != nil {
					t.Fatal(err)
				}
			}
		}
		d := time.Since(t0) / time.Duration(passes)
		t.Logf("%-4s：%d 个回复，原文 %.1f KB，压后 %.1f KB；解一遍 %.1f 微秒（%.0f MB/s 按原文算）",
			e.name, len(bodies), float64(raw)/1e3, float64(size)/1e3, float64(d.Nanoseconds())/1e3, float64(raw)/d.Seconds()/1e6)
	}
}
