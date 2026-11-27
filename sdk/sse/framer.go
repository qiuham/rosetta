package sse

import (
	"io"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/plugin"
)

// Framer 是 SSE 分帧器，实现 plugin.Framer：每条事件交出原始帧的字节，Value 是 *Event。
func Framer(r io.Reader) plugin.FrameReader { return &framer{rd: NewReader(r)} }

type framer struct{ rd *Reader }

func (f *framer) Next() (plugin.RawEvent, error) {
	ev, err := f.rd.Next()
	if err != nil {
		return plugin.RawEvent{}, err
	}
	return plugin.RawEvent{Frame: ev.orig.raw, Value: ev}, nil
}

// Of 取出分帧器交出的事件。整段分帧器（plugin.WholeBody）交出的事件没有名字，报文体是整个回复体。
func Of(ev plugin.RawEvent) *Event {
	if e, ok := ev.Value.(*Event); ok {
		return e
	}
	return &Event{Data: jsonv.ParseBody(ev.Frame)}
}
