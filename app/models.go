package app

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"rosetta/core"
	"rosetta/sdk/jsonw"
)

// 应用路由（设计稿 4.4：模型清单、本地数 token 不发上游，不走尝试循环）的回复写法。

// modelInfo 是模型清单里的一个模型。
type modelInfo struct {
	ID      string
	Created time.Time // 上次拉到它的时刻；配置里直接写的模型名为零值
}

// wantsClaudeModels：请求带 anthropic-version 头，或 User-Agent 以 claude-cli 开头时按 Anthropic 的写法回
// （CPA server_routes.go 第 641 到 646 行，docs/plan-features.md 7.6）；别的按 OpenAI 的写法。
func wantsClaudeModels(h http.Header) bool {
	return h.Get("Anthropic-Version") != "" || strings.HasPrefix(h.Get("User-Agent"), "claude-cli")
}

// claudeModelList 是 Anthropic 的 GET /v1/models 写法（https://platform.claude.com/docs/en/api/models/list）：
// {"data":[{"type":"model","id","display_name","created_at"}],"has_more":false,"first_id","last_id"}。
// display_name 等于 id；分页参数不看，只回一页。
func claudeModelList(models []modelInfo) []byte {
	b := []byte(`{"data":[`)
	for i, m := range models {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, `{"type":"model","id":`...)
		b = jsonw.AppendQuoted(b, m.ID)
		b = append(b, `,"display_name":`...)
		b = jsonw.AppendQuoted(b, m.ID)
		b = append(b, `,"created_at":`...)
		created := m.Created
		if created.IsZero() {
			created = time.Unix(0, 0) // 配置里直接写的模型名：没有拉到的时刻，写 1970-01-01，和 OpenAI 写法的 0 一样
		}
		b = jsonw.AppendQuoted(b, created.UTC().Format(time.RFC3339))
		b = append(b, '}')
	}
	b = append(b, `],"has_more":false,"first_id":`...)
	b = appendEnd(b, models, 0)
	b = append(b, `,"last_id":`...)
	b = appendEnd(b, models, len(models)-1)
	return append(b, '}')
}

// appendEnd 写第 i 个模型的 id；没有模型时写 null。
func appendEnd(b []byte, models []modelInfo, i int) []byte {
	if len(models) == 0 {
		return append(b, "null"...)
	}
	return jsonw.AppendQuoted(b, models[i].ID)
}

// openAIModelList 是 OpenAI 的 GET /v1/models 写法 {"object":"list","data":[{"id","object":"model","created","owned_by"}]}
// （CPA sdk/api/handlers/openai/openai_handlers.go 第 65 到 109 行）。created 是 Unix 秒，owned_by 写 rosetta。
func openAIModelList(models []modelInfo) []byte {
	b := []byte(`{"object":"list","data":[`)
	for i, m := range models {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, `{"id":`...)
		b = jsonw.AppendQuoted(b, m.ID)
		b = append(b, `,"object":"model","created":`...)
		var created int64
		if !m.Created.IsZero() {
			created = m.Created.Unix()
		}
		b = strconv.AppendInt(b, created, 10)
		b = append(b, `,"owned_by":"rosetta"}`...)
	}
	return append(b, "]}"...)
}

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
