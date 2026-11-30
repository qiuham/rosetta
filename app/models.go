package app

import (
	"net/http"
	"strconv"

	"rosetta/core"
)

// 应用路由（设计稿 4.4：模型清单、本地数 token 不发上游，不走尝试循环）的回复写法。

// tokenCountBody 是 count_tokens 的回复体：{"input_tokens":N}。
func tokenCountBody(n int) []byte {
	return append(strconv.AppendInt([]byte(`{"input_tokens":`), int64(n), 10), '}')
}

// respOut 是应用路由用的 core.Out：入口转换器的写者往这里写错误回复。回复头攒到第一次写才写出。
type respOut struct {
	w       http.ResponseWriter
	status  int
	hdr     core.Header
	written bool
}

func (o *respOut) Head(status int, h core.Header) {
	if !o.written {
		o.status, o.hdr = status, h
	}
}

func (o *respOut) Write(p []byte) error {
	if !o.written {
		o.written = true
		for _, f := range o.hdr {
			o.w.Header()[f.Name] = append(o.w.Header()[f.Name], f.Value)
		}
		if o.status == 0 {
			o.status = http.StatusOK
		}
		o.w.WriteHeader(o.status)
	}
	_, err := o.w.Write(p)
	return err
}

// finish 定过回复头、一个字节都没写时把头写出去。
func (o *respOut) finish() {
	if !o.written && o.status != 0 {
		_ = o.Write(nil)
	}
}
