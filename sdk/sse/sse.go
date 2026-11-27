// Package sse 是 SSE（服务器发送的事件流）的分帧和写出（设计稿 plan-core-sdk.md 8.1）：按标准切事件，
// 处理 \r\n、多行 data、注释行；没改过的事件写回时照原样。
package sse

import (
	"bytes"
	"io"
	"unsafe"

	"rosetta/sdk/jsonv"
)

// Reader 从字节流里切出一条条 SSE 事件。
// 没收完的尾巴留在自己里面，每个调用点各用一个 Reader（照学第 6 条）。
//
// 切法按 SSE 标准：一个空行结束一条事件；行尾可以是 \n、\r\n、\r。
// 为了字节保真，下面这些也各算一条“事件”，原样交出去：
//   - 只有注释行（": ping"）的事件：注释放在 Extra 里。
//   - 连续的多余空行：每个空行是一条什么都没有的事件。
//   - 流结束时没有空行收尾的最后一段。
type Reader struct {
	r   io.Reader
	buf []byte
	off int // buf 里已经确认不含空行的前缀长度（下次从这里接着找）
	eof bool
	err error
}

// NewReader 包一个字节流。
func NewReader(r io.Reader) *Reader { return &Reader{r: r} }

const sseChunk = 32 << 10

// Next 返回下一条事件；流结束返回 io.EOF。
func (s *Reader) Next() (*Event, error) {
	for {
		if n, ok := s.cut(); ok {
			raw := append([]byte(nil), s.buf[:n]...)
			s.buf = s.buf[n:]
			s.off = 0
			return parseEvent(raw), nil
		}
		if s.eof {
			if len(s.buf) == 0 {
				if s.err != nil {
					return nil, s.err
				}
				return nil, io.EOF
			}
			raw := append([]byte(nil), s.buf...)
			s.buf, s.off = nil, 0
			return parseEvent(raw), nil
		}
		if cap(s.buf)-len(s.buf) < sseChunk {
			nb := make([]byte, len(s.buf), 2*cap(s.buf)+sseChunk)
			copy(nb, s.buf)
			s.buf = nb
		}
		n, err := s.r.Read(s.buf[len(s.buf):cap(s.buf)])
		s.buf = s.buf[:len(s.buf)+n]
		if err != nil {
			s.eof = true
			if err != io.EOF {
				s.err = err
			}
		}
	}
}

// cut 在 buf 里找第一条完整事件的结束位置（含结束空行）。
func (s *Reader) cut() (int, bool) {
	b := s.buf
	i := s.off
	for i < len(b) {
		j := bytes.IndexAny(b[i:], "\r\n")
		if j < 0 {
			return 0, false
		}
		end := i + j + 1
		if b[i+j] == '\r' {
			if end == len(b) && !s.eof {
				return 0, false // 可能后面紧跟 \n，等下一块
			}
			if end < len(b) && b[end] == '\n' {
				end++
			}
		}
		if j == 0 {
			return end, true // 空行：事件结束
		}
		i = end
		s.off = i
	}
	return 0, false
}

// sseLine 是原始事件里一行的种类，重新编码时按原顺序摆放。
type sseLine struct {
	kind byte // 'e' 事件名，'d' 数据，'x' 其余（Extra）
}

type sseOrig struct {
	raw      []byte
	name     string
	dataJSON *jsonv.Node
	dataRaw  []byte
	extra    []string
	lines    []sseLine
	eol      string
	sep      string // "event"/"data" 后面的分隔：": " 或 ":"
	blank    bool   // 原文有没有结束空行
}

// splitLines 把字节切成行，不含行尾。同时返回第一个行尾的写法。
func splitLines(b []byte) (lines [][]byte, eol string, blank bool) {
	for i := 0; i < len(b); {
		j := bytes.IndexAny(b[i:], "\r\n")
		if j < 0 {
			lines = append(lines, b[i:])
			break
		}
		line := b[i : i+j]
		end := i + j + 1
		e := "\n"
		if b[i+j] == '\r' {
			e = "\r"
			if end < len(b) && b[end] == '\n' {
				end++
				e = "\r\n"
			}
		}
		if eol == "" {
			eol = e
		}
		if len(line) == 0 {
			blank = true
			break
		}
		lines = append(lines, line)
		i = end
	}
	return lines, eol, blank
}

func bstr(b []byte) string { return unsafe.String(unsafe.SliceData(b), len(b)) }

// parseEvent 解析一条事件的原始字节（raw 归事件所有）。
func parseEvent(raw []byte) *Event {
	lines, eol, blank := splitLines(raw)
	o := &sseOrig{raw: raw, eol: eol, blank: blank, sep: ": "}
	if o.eol == "" {
		o.eol = "\n"
	}
	e := &Event{orig: o}
	var data [][]byte
	sepSet := false
	for _, line := range lines {
		f, value, hasColon := splitField(line)
		if (f == "event" || f == "data") && hasColon && !sepSet {
			sepSet = true
			if len(value) == 0 || value[0] != ' ' {
				o.sep = ":"
			}
		}
		if len(value) > 0 && value[0] == ' ' {
			value = value[1:]
		}
		switch {
		case len(line) > 0 && line[0] == ':', f != "event" && f != "data":
			e.Extra = append(e.Extra, bstr(line))
			o.lines = append(o.lines, sseLine{'x'})
		case f == "event":
			e.Name = bstr(value)
			o.lines = append(o.lines, sseLine{'e'})
		default:
			data = append(data, value)
			o.lines = append(o.lines, sseLine{'d'})
		}
	}
	e.Data = joinData(data)
	o.name = e.Name
	o.dataJSON = e.Data.JSON
	o.dataRaw = e.Data.Raw
	o.extra = append([]string(nil), e.Extra...)
	return e
}

// splitField 把一行切成字段名和值（冒号后面的部分，空格没去掉）。
func splitField(line []byte) (field string, value []byte, hasColon bool) {
	if k := bytes.IndexByte(line, ':'); k >= 0 {
		return bstr(line[:k]), line[k+1:], true
	}
	return bstr(line), nil, false
}

// joinData 把几行 data 用换行连起来，解析成 Body。
func joinData(data [][]byte) jsonv.Body {
	switch len(data) {
	case 0:
		return jsonv.Body{}
	case 1:
		return jsonv.ParseBody(data[0])
	}
	return jsonv.ParseBody(bytes.Join(data, []byte("\n")))
}

func sameBytes(a, b []byte) bool {
	return len(a) == len(b) && unsafe.SliceData(a) == unsafe.SliceData(b)
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// unchanged 报告事件和切出来时一样。JSON 树不可变，所以比指针就够了。
func (e *Event) unchanged() bool {
	o := e.orig
	return o != nil && e.Name == o.name && e.Data.JSON == o.dataJSON &&
		sameBytes(e.Data.Raw, o.dataRaw) && sameStrings(e.Extra, o.extra)
}

// EncodeEvent 把一条事件写成 SSE 字节，结尾带一个空行。
// 没改过的事件和原始字节完全相同（"event:"、"data:" 后面有没有空格照原样）。
// 改过的事件按原来的行顺序、行尾写法、冒号后空格重写；新建的事件用 "\n" 和 ": "。
func EncodeEvent(dst []byte, e *Event) []byte {
	if e.unchanged() {
		return append(dst, e.orig.raw...)
	}
	w := &sseWriter{dst: dst, e: e, eol: "\n", sep: ": "}
	layout := []sseLine{{'e'}, {'d'}}
	if o := e.orig; o != nil {
		w.eol, w.sep, layout = o.eol, o.sep, o.lines
	}
	w.hasData = !e.Data.IsEmpty()
	if w.hasData {
		w.data = e.Data.Bytes()
	}
	if !hasLine(layout, 'e') {
		w.name()
	}
	for _, l := range layout {
		switch l.kind {
		case 'e':
			w.name()
		case 'd':
			w.dataLines()
		case 'x':
			w.extra()
		}
	}
	for w.x < len(e.Extra) {
		w.extra()
	}
	w.dataLines()
	return append(w.dst, w.eol...)
}

// sseWriter 是 EncodeEvent 重写一条事件时的状态。名字和数据各只写一次。
type sseWriter struct {
	dst                []byte
	e                  *Event
	eol, sep           string
	data               []byte
	hasData            bool
	nameDone, dataDone bool
	x                  int // 下一条要写的 Extra
}

func (w *sseWriter) name() {
	if w.nameDone {
		return
	}
	w.nameDone = true
	if w.e.Name != "" {
		w.dst = append(w.dst, "event"...)
		w.dst = append(w.dst, w.sep...)
		w.dst = append(w.dst, w.e.Name...)
		w.dst = append(w.dst, w.eol...)
	}
}

func (w *sseWriter) dataLines() {
	if w.dataDone || !w.hasData {
		return
	}
	w.dataDone = true
	data := w.data
	for {
		k := bytes.IndexByte(data, '\n')
		line := data
		if k >= 0 {
			line = data[:k]
		}
		w.dst = append(w.dst, "data"...)
		if len(line) > 0 || w.sep == ": " {
			w.dst = append(w.dst, w.sep...)
		} else {
			w.dst = append(w.dst, ':')
		}
		w.dst = append(w.dst, line...)
		w.dst = append(w.dst, w.eol...)
		if k < 0 {
			return
		}
		data = data[k+1:]
	}
}

func (w *sseWriter) extra() {
	if w.x < len(w.e.Extra) {
		w.dst = append(w.dst, w.e.Extra[w.x]...)
		w.dst = append(w.dst, w.eol...)
		w.x++
	}
}

func hasLine(ls []sseLine, k byte) bool {
	for _, l := range ls {
		if l.kind == k {
			return true
		}
	}
	return false
}

// Event 是 SSE 的一条事件。
//
// Name 是 "event:" 行的值，没有这一行时为空。
// Data 是全部 "data:" 行拼起来的内容，能解析成 JSON 就是 JSON 树。
// Extra 原样保存其余的行（"id:"、"retry:"、注释行），序列化时照原顺序写回。
type Event struct {
	Name  string
	Data  jsonv.Body
	Extra []string

	// orig 记着从流里切出来时的样子，EncodeEvent 用它判断改没改过。
	// 自己新建的 Event 没有 orig，按默认格式写。
	orig *sseOrig
}

// Clone 复制事件。
func (e *Event) Clone() *Event {
	if e == nil {
		return nil
	}
	c := *e
	c.Extra = append([]string(nil), e.Extra...)
	return &c
}
