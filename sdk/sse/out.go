package sse

import (
	"strings"

	"rosetta/sdk/convert"
)

// Out 把写者的输出写到核心的 convert.Out：回复头是 text/event-stream 就按 SSE 写事件，否则只写事件的报文体
// （非流式回复整个报文体算一个事件）。写错误记在 Err 里，后面的写都跳过。
type Out struct {
	O   convert.Out
	Err error
	sse bool
}

// Head 定回复头，只调一次，在第一个 Event 之前。
func (o *Out) Head(status int, h convert.Header) {
	o.sse = strings.HasPrefix(h.Get("Content-Type"), "text/event-stream")
	o.O.Head(status, h)
}

// Event 写一个事件。
func (o *Out) Event(ev *Event) {
	if o.Err != nil {
		return
	}
	var b []byte
	if o.sse {
		b = EncodeEvent(nil, ev)
	} else {
		b = ev.Data.Bytes()
	}
	o.Err = o.O.Write(b)
}
