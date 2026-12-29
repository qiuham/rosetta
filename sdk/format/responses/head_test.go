package responses

import (
	"testing"

	"rosetta/sdk/convert"
)

type headOut struct{ h convert.Header }

func (o *headOut) Head(_ int, h convert.Header) { o.h = h }
func (o *headOut) Write([]byte) error           { return nil }

// 回复直通、客户端要流式：上游把 SSE 标成 text/plain（Codex 的 Responses Lite 实测如此）时，给客户端写 text/event-stream；
// 上游标对了、或客户端要非流式时照原样。
func TestRawHeadContentType(t *testing.T) {
	for _, c := range []struct {
		stream bool
		up     string
		want   string
	}{
		{true, "text/plain; charset=utf-8", "text/event-stream"},
		{true, "text/event-stream; charset=utf-8", "text/event-stream; charset=utf-8"},
		{false, "application/json", "application/json"},
	} {
		o := &headOut{}
		w := Client{}.Writer(convert.Inspect{ClientStream: c.stream})
		if err := w.Head(o, 200, convert.Header{{Name: "Content-Type", Value: c.up}, {Name: "X-Request-Id", Value: "r1"}}); err != nil {
			t.Fatal(err)
		}
		if got := o.h.Get("Content-Type"); got != c.want || o.h.Get("X-Request-Id") != "r1" {
			t.Errorf("stream=%v 上游 %q：客户端 %q，要 %q", c.stream, c.up, got, c.want)
		}
	}
}
