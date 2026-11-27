package responses

import (
	"encoding/json"

	"rosetta/sdk/jsonv"
)

// 下面是 codex 流事件 data 里用到的字段。名字照 CPA codex_claude_response.go、
// sub2api 的解析代码（推断，没用真实抓包核对）。
//
// 直接读内核已经解析好的 JSON 树（ev.Data.JSON），只取要用的字段，不用 encoding/json（docs/host.md 17.7）。
// 字符串不复制：引用事件的原始字节（事件不可变）。

// wireEvent 是一个流事件的 data。
type wireEvent struct {
	Type      string
	Index     int // output_index
	HasIndex  bool
	ItemID    string
	Delta     string
	Arguments string
	HasItem   bool
	Item      wireItem
	HasPart   bool
	Part      wirePart
	data      *jsonv.Node // 整个 data；response、error 用到时再读
}

// readEvent 读一个事件里属于输出项的字段。
func readEvent(n *jsonv.Node, w *wireEvent) {
	w.data = n
	w.Type = StrField(n, "type")
	w.Index, w.HasIndex = intField(n, "output_index")
	w.ItemID = StrField(n, "item_id")
	w.Delta = StrField(n, "delta")
	w.Arguments = StrField(n, "arguments")
	if it := ObjField(n, "item"); it != nil {
		w.HasItem = true
		readItem(it, &w.Item)
	}
	if p := ObjField(n, "part"); p != nil {
		w.HasPart = true
		w.Part = readPart(p)
	}
}

// wireItem 是一个输出项：message、reasoning、function_call 等。summary、content 用到时从 n 读。
type wireItem struct {
	Type             string
	ID               string
	Phase            string
	CallID           string
	Name             string
	Arguments        string
	EncryptedContent string
	n                *jsonv.Node
}

func readItem(n *jsonv.Node, x *wireItem) {
	*x = wireItem{
		Type:             StrField(n, "type"),
		ID:               StrField(n, "id"),
		Phase:            StrField(n, "phase"),
		CallID:           StrField(n, "call_id"),
		Name:             StrField(n, "name"),
		Arguments:        StrField(n, "arguments"),
		EncryptedContent: StrField(n, "encrypted_content"),
		n:                n,
	}
}

// parts 依次给出 summary 或 content 数组里的部分。
func (x *wireItem) parts(key string, f func(wirePart)) {
	if x.n == nil {
		return
	}
	arr := x.n.Get(key)
	if arr == nil || arr.Kind() != jsonv.KindArray {
		return
	}
	for i := range arr.Len() {
		if p := arr.Index(i); p.Kind() == jsonv.KindObject {
			f(readPart(p))
		}
	}
}

// wirePart 是内容部分或摘要部分。
type wirePart struct {
	Type    string // output_text、refusal、summary_text、reasoning_text
	Text    string
	Refusal string
}

func readPart(n *jsonv.Node) wirePart {
	return wirePart{Type: StrField(n, "type"), Text: StrField(n, "text"), Refusal: StrField(n, "refusal")}
}

// partText 返回内容部分的文字；refusal 部分的文字在 refusal 字段。
func (p wirePart) partText() string {
	if p.Type == "refusal" && p.Refusal != "" {
		return p.Refusal
	}
	return p.Text
}

// isTextPart 说明这个内容部分要不要变成文字块。
func isTextPart(t string) bool { return t == "output_text" || t == "refusal" }

// wireResponse 是 response.* 事件里的 response 对象。
type wireResponse struct {
	ID         string
	Model      string
	Created    int64 // created_at（Unix 秒）
	Status     string
	Incomplete string      // incomplete_details.reason
	Usage      *wireUsage  // nil 表示没有 usage
	output     *jsonv.Node // output 数组；没有时为 nil
	Error      json.RawMessage
}

// response 读事件的 response 对象；没有时返回 nil。
func (w *wireEvent) response() *wireResponse {
	n := ObjField(w.data, "response")
	if n == nil {
		return nil
	}
	r := &wireResponse{
		ID:     StrField(n, "id"),
		Model:  StrField(n, "model"),
		Status: StrField(n, "status"),
		Error:  RawOf(n.Get("error")),
	}
	if c, ok := intField(n, "created_at"); ok {
		r.Created = int64(c)
	}
	if d := ObjField(n, "incomplete_details"); d != nil {
		r.Incomplete = StrField(d, "reason")
	}
	if u := ObjField(n, "usage"); u != nil {
		r.Usage = readUsage(u)
	}
	if o := n.Get("output"); o != nil && o.Kind() == jsonv.KindArray {
		r.output = o
	}
	return r
}

// outputLen 是 response.output 的项数。
func (r *wireResponse) outputLen() int { return r.output.Len() }

// wireUsage 是用量。
type wireUsage struct {
	InputTokens     int
	OutputTokens    int
	CachedTokens    int // input_tokens_details.cached_tokens
	ReasoningTokens int // output_tokens_details.reasoning_tokens
}

// 字段照样本（codex/0.172.0 exec-custom/tool/011）：input_tokens 含缓存，input_tokens_details.cached_tokens 是缓存读取；
// input_tokens_details.cache_write_tokens 样本里都是 0，不单列（推断它也算在 input_tokens 里，当未缓存输入记，命中率不受影响）。
// DeepSeek 的 prompt_cache_hit_tokens、prompt_cache_miss_tokens 出现时也认（推断：没有样本）：命中算缓存读取，
// 没写 input_tokens 时输入是命中加没命中。
func readUsage(n *jsonv.Node) *wireUsage {
	u := &wireUsage{}
	u.InputTokens, _ = intField(n, "input_tokens")
	u.OutputTokens, _ = intField(n, "output_tokens")
	if d := ObjField(n, "input_tokens_details"); d != nil {
		u.CachedTokens, _ = intField(d, "cached_tokens")
	}
	if hit, ok := intField(n, "prompt_cache_hit_tokens"); ok {
		u.CachedTokens = hit
		if miss, ok := intField(n, "prompt_cache_miss_tokens"); ok && n.Get("input_tokens") == nil {
			u.InputTokens = hit + miss
		}
	}
	if d := ObjField(n, "output_tokens_details"); d != nil {
		u.ReasoningTokens, _ = intField(d, "reasoning_tokens")
	}
	return u
}

// item 返回事件的 item；没有时返回 nil。
func (w *wireEvent) item() *wireItem {
	if !w.HasItem {
		return nil
	}
	return &w.Item
}

// part 返回事件的 part；没有时返回 nil。
func (w *wireEvent) part() *wirePart {
	if !w.HasPart {
		return nil
	}
	return &w.Part
}
