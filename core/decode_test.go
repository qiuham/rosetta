package core

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// 回复体按 Content-Encoding 解码：gzip 核心自带；别的用 Config.Decoders；没有解码器时照原样。
func TestDecodeBody(t *testing.T) {
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	_, _ = zw.Write([]byte("hello"))
	_ = zw.Close()
	rev := func(r io.Reader) (io.Reader, error) {
		b, _ := io.ReadAll(r)
		slices.Reverse(b)
		return bytes.NewReader(b), nil
	}
	dec := map[string]func(io.Reader) (io.Reader, error){"gzip": gunzip, "rev": rev}
	for _, c := range []struct{ enc, body, want string }{{"gzip", zb.String(), "hello"}, {"rev", "olleh", "hello"}, {"br", "xx", "xx"}, {"", "a", "a"}} {
		res := &http.Response{Header: http.Header{"Content-Encoding": {c.enc}, "Content-Length": {"9"}}, Body: io.NopCloser(strings.NewReader(c.body))}
		if err := decodeBody(res, dec); err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		if string(b) != c.want {
			t.Errorf("%s：%q", c.enc, b)
		}
		if dec[c.enc] != nil && (res.Header.Get("Content-Encoding") != "" || res.Header.Get("Content-Length") != "") {
			t.Errorf("%s：解码后还留着 Content-Encoding、Content-Length", c.enc)
		}
	}
}
