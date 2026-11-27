package core

import "net/http"

// out 是 Out 的实现：回复头攒到第一次写才写出，每次写完冲一次。
type out struct {
	w       http.ResponseWriter
	g       *guard
	slot    *slot // 写给客户端的网络时间不算在转换器里
	status  int
	hdr     Header
	headSet bool
	written bool // 回复头写出了：从这时起算已提交
	err     error
}

func (o *out) Head(status int, h Header) {
	if o.written {
		return
	}
	o.status, o.hdr, o.headSet = status, h, true
}

func (o *out) Write(p []byte) error {
	if o.err != nil {
		return o.err
	}
	in := int64(0)
	if o.slot != nil {
		in = o.slot.in.Swap(0)
	}
	defer func() {
		if in != 0 {
			o.g.enter(o.slot)
		}
	}()
	o.writeHead()
	if _, err := o.w.Write(p); err != nil {
		o.err = err
		return err
	}
	if fl, ok := o.w.(http.Flusher); ok {
		fl.Flush()
	}
	return nil
}

func (o *out) writeHead() {
	if o.written {
		return
	}
	o.written = true
	if !o.headSet {
		o.status = http.StatusOK
	}
	h := o.w.Header()
	for _, f := range o.hdr {
		h[f.Name] = append(h[f.Name], f.Value)
	}
	o.w.WriteHeader(o.status)
}

func (o *out) committed() bool { return o.written }

// finish 在请求结束时调：定过回复头、一个字节都没写的，把头写出去。
func (o *out) finish() {
	if o.headSet && !o.written && o.err == nil {
		o.writeHead()
	}
}
