package sse

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"rosetta/sdk/jsonv"
)

// 合成的流：各种写法都有，用来测字节保真。
var sseSample = "event: message_start\n" +
	"data: {\"type\":\"message_start\",\"message\":{\"model\":\"m-1\",\"usage\":{\"input_tokens\":10}}}\n\n" +
	": ping\n\n" +
	"event:content_block_delta\r\n" +
	"data:{\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hi\"}}\r\n\r\n" +
	"id: 7\nretry: 1000\ndata: line1\ndata: line2\n\n" +
	"\n" +
	"event: done\rdata: [DONE]\r\r" +
	"data: {\"tail\":true}\n" // 最后一段没有空行收尾

func readAll(t *testing.T, r io.Reader) []*Event {
	t.Helper()
	s := NewReader(r)
	var out []*Event
	for {
		e, err := s.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
}

func TestSSERoundTrip(t *testing.T) {
	readers := map[string]func() io.Reader{
		"整块":    func() io.Reader { return strings.NewReader(sseSample) },
		"一次一字节": func() io.Reader { return iotest.OneByteReader(strings.NewReader(sseSample)) },
		"一半一半":  func() io.Reader { return iotest.HalfReader(strings.NewReader(sseSample)) },
	}
	for name, mk := range readers {
		evs := readAll(t, mk())
		if len(evs) != 7 {
			t.Fatalf("%s: 切出 %d 条，应为 7", name, len(evs))
		}
		var out []byte
		for _, e := range evs {
			out = EncodeEvent(out, e)
		}
		if string(out) != sseSample {
			t.Errorf("%s: 往返不同：\n%q", name, out)
		}
		checkSSESample(t, name, evs)
	}
}

// checkSSESample 查 sseSample 切出的事件解析得对不对。
func checkSSESample(t *testing.T, name string, evs []*Event) {
	t.Helper()
	e := evs[0]
	if e.Name != "message_start" || e.Data.JSON.Get("message").Get("model").Str() != "m-1" {
		t.Errorf("%s: 第一条解析不对", name)
	}
	if evs[1].Extra[0] != ": ping" || !evs[1].Data.IsEmpty() {
		t.Errorf("%s: 注释行", name)
	}
	if evs[2].Name != "content_block_delta" || !evs[2].Data.IsJSON() {
		t.Errorf("%s: 冒号后无空格", name)
	}
	if string(evs[3].Data.Bytes()) != "line1\nline2" || len(evs[3].Extra) != 2 {
		t.Errorf("%s: 多行 data：%q %v", name, evs[3].Data.Bytes(), evs[3].Extra)
	}
	if evs[5].Name != "done" || string(evs[5].Data.Raw) != "[DONE]" {
		t.Errorf("%s: \\r 行尾", name)
	}
	if !evs[6].Data.IsJSON() {
		t.Errorf("%s: 没收尾的最后一段", name)
	}
}

func TestSSEEncodeChanged(t *testing.T) {
	evs := readAll(t, strings.NewReader(sseSample))
	cases := []struct {
		i    int
		edit func(e *Event)
		want string
	}{
		{0, func(e *Event) {
			m := e.Data.JSON.Get("message").SetKey("model", jsonv.NewString("shown"))
			e.Data = jsonv.JSONBody(e.Data.JSON.SetKey("message", m))
		}, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"shown\",\"usage\":{\"input_tokens\":10}}}\n\n"},
		{2, func(e *Event) { e.Name = "x" }, // 保留 \r\n 和冒号后无空格
			"event:x\r\ndata:{\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hi\"}}\r\n\r\n"},
		{3, func(e *Event) { e.Data = jsonv.Body{Raw: []byte("a\nb\nc")}; e.Extra = e.Extra[:1] },
			"id: 7\ndata: a\ndata: b\ndata: c\n\n"},
		{1, func(e *Event) { e.Name = "new"; e.Data = jsonv.Body{Raw: []byte("d")} },
			"event: new\n: ping\ndata: d\n\n"},
		{5, func(e *Event) { e.Name = "" }, "data: [DONE]\r\r"},
	}
	for _, c := range cases {
		e := evs[c.i].Clone()
		c.edit(e)
		if got := string(EncodeEvent(nil, e)); got != c.want {
			t.Errorf("第 %d 条：\n得到 %q\n应为 %q", c.i, got, c.want)
		}
		// 原件不受影响
		if got := string(EncodeEvent(nil, evs[c.i])); !strings.Contains(sseSample, got) {
			t.Errorf("第 %d 条：改副本影响了原件", c.i)
		}
	}
	// 新建的事件
	e := &Event{Name: "ping", Data: jsonv.ParseBody([]byte(`{"a":1}`))}
	if got := string(EncodeEvent(nil, e)); got != "event: ping\ndata: {\"a\":1}\n\n" {
		t.Errorf("新建事件：%q", got)
	}
}

type errReader struct{ n int }

func (r *errReader) Read(p []byte) (int, error) {
	if r.n == 0 {
		r.n++
		return copy(p, "data: x\n\ndata: y"), nil
	}
	return 0, errors.New("断了")
}

func TestSSEReadError(t *testing.T) {
	s := NewReader(&errReader{})
	if e, err := s.Next(); err != nil || string(e.Data.Raw) != "x" {
		t.Fatal("第一条", err)
	}
	if e, err := s.Next(); err != nil || string(e.Data.Raw) != "y" {
		t.Fatal("断之前收到的尾巴也要交出", err)
	}
	if _, err := s.Next(); err == nil || err == io.EOF {
		t.Fatal("应报读错误", err)
	}
}

func TestSSELargeEvent(t *testing.T) {
	big := `{"text":"` + strings.Repeat("x", 300<<10) + `"}`
	src := "data: " + big + "\n\nevent: end\ndata: {}\n\n"
	evs := readAll(t, iotest.HalfReader(strings.NewReader(src)))
	if len(evs) != 2 || evs[0].Data.JSON.Get("text").Len() != 0 || len(evs[0].Data.JSON.Get("text").Str()) != 300<<10 {
		t.Fatal("大事件切错")
	}
	var out []byte
	for _, e := range evs {
		out = EncodeEvent(out, e)
	}
	if !bytes.Equal(out, []byte(src)) {
		t.Fatal("大事件往返不同")
	}
}

func BenchmarkSSE(b *testing.B) {
	var src strings.Builder
	for i := 0; i < 1000; i++ {
		src.WriteString("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello world\"}}\n\n")
	}
	s := src.String()
	b.SetBytes(int64(len(s)))
	var out []byte
	for b.Loop() {
		r := NewReader(strings.NewReader(s))
		out = out[:0]
		for {
			e, err := r.Next()
			if err != nil {
				break
			}
			out = EncodeEvent(out, e)
		}
	}
}
