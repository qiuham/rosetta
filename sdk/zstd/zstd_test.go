package zstd

import (
	"bytes"
	"io"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestReader(t *testing.T) {
	in := bytes.Repeat([]byte("event: response.output_text.delta\ndata: {\"delta\":\"你好\"}\n\n"), 1000)
	e, _ := zstd.NewWriter(nil)
	z := e.EncodeAll(in, nil)
	r, err := Reader(bytes.NewReader(z))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(in, out) {
		t.Fatalf("边读边解不对：%v", err)
	}
	if out, err := Decode(z); err != nil || !bytes.Equal(in, out) {
		t.Fatalf("整段解不对：%v", err)
	}
	// 没读完就关。
	r, _ = Reader(bytes.NewReader(z))
	_, _ = r.Read(make([]byte, 10))
	if err := r.(io.Closer).Close(); err != nil {
		t.Fatal(err)
	}
}
