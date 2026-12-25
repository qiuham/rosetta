package antigravity

import (
	"bytes"
	"strings"
	"time"

	"rosetta/sdk/errtab"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/plugin"
)

// reasonBare429 是没有说明的 429 的信号原因（以前示例配置的规则名 ag.429-bare）。
const reasonBare429 = "ag.429-bare"

// classify 把 Antigravity 的错误翻成信号。先跑 Go 逻辑，没结论再查错误表（选项 errors），都没有就回错（Return）。
//
//  1. 没有说明的 429（error.details 没有或为空）：回错，不冷却、不换号。Antigravity 的假 429 就是这样（本机 11-15、11-19 实测），
//     换号也一样回 429。以前写在 examples/antigravity/rules/90-error.yaml 的 ag.429-bare。
//  2. 错误信息含 disable_messages 的片段：号被停用（预设 disable）。
//  3. 查错误表：错误码按顺序取 error.details[].reason，再取 error.status（例：RATE_LIMIT_EXCEEDED、RESOURCE_EXHAUSTED、
//     TOS_VIOLATION）。上游叫等多久按 RetryInfo 的 retryDelay → ErrorInfo 的 metadata.quotaResetDelay → Retry-After 头取
//     （照 CPA helps/json_retry_helpers.go 70-123），交给预设定冷却时长或同号等多久。
//
// status、h、body：非 2xx 时是上游的回复；流里失败时是推断的状态码、2xx 回复的头和包好的 {"error":{...}}。
func classify(status int, h plugin.Header, body []byte, o *Options, now time.Time, marks []string) plugin.Signal {
	e := errFields(body)
	if status == 429 && !e.details {
		return plugin.Signal{Then: plugin.Return, Reason: reasonBare429}
	}
	f := errtab.Facts{Now: now, Wait: e.wait(h, now), Marks: marks}
	r := o.Lookup(status, e.codes...)
	if r.Signal != llm.PresetDisable {
		if m, ok := o.Disabled(e.message); ok {
			r = errtab.Row{Signal: llm.PresetDisable, Code: m}
		}
	}
	if s, ok := o.Signal(r, f); ok {
		return s
	}
	return plugin.Signal{Then: plugin.Return}
}

// errField 是错误规则用到的字段。
type errField struct {
	details    bool     // error.details 是有元素的数组或对象（以前规则的 exists("error.details[*]")）
	codes      []string // error.details[].reason，再 error.status；空串不算
	message    string   // error.message
	retryDelay string   // RetryInfo 的 retryDelay（例："3.5s"）
	quotaReset string   // ErrorInfo 的 metadata.quotaResetDelay（例："1h2m3s"）
}

// wait 是上游叫等多久：retryDelay → quotaResetDelay → Retry-After 头；都没有是 -1（预设用自己的默认值）。
// 显式的 0 是马上（CPA conductor_cooldown.go 116-121）。
func (e errField) wait(h plugin.Header, now time.Time) time.Duration {
	for _, v := range []string{e.retryDelay, e.quotaReset} {
		if d, err := time.ParseDuration(strings.ToLower(strings.TrimSpace(v))); err == nil && d >= 0 {
			return min(d, plugin.MaxEject)
		}
	}
	if d, ok := llm.RetryAfter(h.Get("Retry-After"), now); ok {
		return d
	}
	return -1
}

// detail 读 error.details 的一项：reason 记进错误码；RetryInfo 的 retryDelay、ErrorInfo 的 metadata.quotaResetDelay 记下。
func (e *errField) detail(x *jsonv.Node) {
	if r := jsonv.StrField(x, "reason"); r != "" {
		e.codes = append(e.codes, r)
	}
	switch jsonv.StrField(x, "@type") {
	case "type.googleapis.com/google.rpc.RetryInfo":
		e.retryDelay = jsonv.StrField(x, "retryDelay")
	case "type.googleapis.com/google.rpc.ErrorInfo":
		if m := x.Get("metadata"); m != nil && m.Kind() == jsonv.KindObject {
			e.quotaReset = jsonv.StrField(m, "quotaResetDelay")
		}
	}
}

func errFields(body []byte) errField {
	var e errField
	n, err := jsonv.Parse(bytes.TrimSpace(body))
	if err != nil {
		return e
	}
	if n.Kind() == jsonv.KindArray { // Google 流式接口不带 alt=sse 时外面套一层数组：[{"error":{…}}]（同 errors.go）
		if n.Len() == 0 {
			return e
		}
		n = n.Index(0)
	}
	if n.Kind() != jsonv.KindObject {
		return e
	}
	o := n.Get("error")
	if o == nil || o.Kind() != jsonv.KindObject {
		return e
	}
	if d := o.Get("details"); d != nil && (d.Kind() == jsonv.KindArray || d.Kind() == jsonv.KindObject) && d.Len() > 0 {
		e.details = true
		if d.Kind() == jsonv.KindArray {
			for i := range d.Len() {
				if x := d.Index(i); x.Kind() == jsonv.KindObject {
					e.detail(x)
				}
			}
		}
	}
	if s := jsonv.StrField(o, "status"); s != "" {
		e.codes = append(e.codes, s)
	}
	e.message = jsonv.StrField(o, "message")
	return e
}
