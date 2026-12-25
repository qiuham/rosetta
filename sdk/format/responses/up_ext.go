package responses

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// notCarried 是别家格式里“按设计不带”的字段，生成 responses 请求时不写、也不进丢弃清单（设计稿 9.8）。
//   - cache_control：上游按前缀自己管缓存，这个字段没有意义。
//   - metadata：里面的 user_id 已经变成会话键。
//   - signature、data：思考块的签名，已经按 thinking.signature 单独记了一条（见 input.go）。
var notCarried = map[string]bool{
	"cache_control": true,
	"metadata":      true,
	"signature":     true,
	"data":          true,
}

func (e *Encoder) Format() llm.Format { return llm.FormatResponses }

// loc 是中间格式 JSON 里的一个位置，只在真要记丢弃时才拼成字符串（省掉每块一次的拼接）。
// 例子：{top: messages, i: 3, j: 0, k: -1} → messages[3].blocks[0]。
type Loc struct {
	top     string // system、tools、messages；空串表示顶层
	i, j, k int    // 下标；-1 表示没有这一层
}

func At(top string, i int) Loc { return Loc{top: top, i: i, j: -1, k: -1} }

func (l Loc) Block(j int) Loc   { l.j = j; return l }
func (l Loc) content(k int) Loc { l.k = k; return l }

// String 写成路径。j 是 messages 的 blocks 下标，k 是 tool_result.content 下标。
func (l Loc) String() string {
	if l.top == "" {
		return ""
	}
	s := l.top + "[" + strconv.Itoa(l.i) + "]"
	if l.j >= 0 {
		s += ".blocks[" + strconv.Itoa(l.j) + "]"
	}
	if l.k >= 0 {
		s += ".tool_result.content[" + strconv.Itoa(l.k) + "]"
	}
	return s
}

// sub 返回 l 下面的一个字段路径。例子：messages[2].role。
func (l Loc) Sub(k string) string { return join(l.String(), k) }

// dropExt 把别家格式的附加信息记进丢弃清单（设计稿 9.3“生成别家格式时的 Ext”）。
// Ext[responses] 不在这里处理。path 是这个对象在中间格式 JSON 里的位置，顶层是零值。
// 常见的只有 cache_control（不进清单），这时不排序、不分配。
func (e *Encoder) DropExt(path Loc, x ir.Ext) {
	if !e.anyDrop(x) {
		return
	}
	for _, f := range sortedFormats(x) {
		if f == e.Format() {
			continue
		}
		d := x[f]
		for _, k := range SortedKeys(d.Known) {
			if !notCarried[k] {
				e.Drop(path.Sub("ext."+string(f)+".known."+k), "delete", string(f)+"."+k, "responses 格式没有这个字段")
			}
		}
		for _, k := range SortedKeys(d.Unknown) {
			e.Drop(path.Sub("ext."+string(f)+".unknown."+k), "delete", string(f)+"."+k, "rosetta 不认识这个字段")
		}
	}
}

// anyDrop 报告 x 里有没有要进丢弃清单的字段。
func (e *Encoder) anyDrop(x ir.Ext) bool {
	for f, d := range x {
		if f == e.Format() {
			continue
		}
		if len(d.Unknown) > 0 {
			return true
		}
		for k := range d.Known {
			if !notCarried[k] {
				return true
			}
		}
	}
	return false
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

func sortedFormats(x ir.Ext) []llm.Format {
	fs := make([]llm.Format, 0, len(x))
	for f := range x {
		fs = append(fs, f)
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i] < fs[j] })
	return fs
}

func SortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func itoa(i int) string { return strconv.Itoa(i) }

// ---- 顶层 Ext[responses] 放回请求体（同格式放回，设计稿 9.3） ----

// extObj 是要放回的字段按点号路径排成的对象。ours 的项是本包已经写的字段：
// 中间格式已经写了的字段不覆盖（规则改的是中间格式，规则的改动必须生效）。
// 例子：reasoning.summary 放进本包写的 reasoning 对象，排在 effort 后面。
type extObj struct {
	keys []string
	vals []extVal
}

type extVal struct {
	raw  json.RawMessage // 叶子的值
	obj  *extObj         // 对象（本包的或放回时新建的）
	ours bool
}

func (o *extObj) find(k string) int {
	for i, x := range o.keys {
		if x == k {
			return i
		}
	}
	return -1
}

// child 返回键 k 的对象，没有就新建（ours 标记）。
func (o *extObj) child(k string, ours bool) *extObj {
	if i := o.find(k); i >= 0 {
		return o.vals[i].obj
	}
	c := &extObj{}
	o.keys = append(o.keys, k)
	o.vals = append(o.vals, extVal{obj: c, ours: ours})
	return c
}

func (o *extObj) leaf(k string) {
	o.keys = append(o.keys, k)
	o.vals = append(o.vals, extVal{ours: true})
}

// setMissing 按点号路径放一个值，路径上已经有值就不放。路径中间不是对象时不放。
func (o *extObj) setMissing(path string, v json.RawMessage) {
	head, rest, nested := strings.Cut(path, ".")
	i := o.find(head)
	if !nested {
		if i < 0 {
			o.keys = append(o.keys, head)
			o.vals = append(o.vals, extVal{raw: v})
		}
		return
	}
	if i < 0 {
		o.child(head, false).setMissing(rest, v)
		return
	}
	if c := o.vals[i].obj; c != nil {
		c.setMissing(rest, v)
	}
}

// buildExt 建放回用的对象：只按这次实际写出或明确丢弃的字段占位，
// 再按键名排序放 Known、Unknown。没有 Ext[responses] 时返回 nil。
// 显式 IR 决定删或降级的字段不会再被同名 Ext 补回来；没由 IR 表达、也没被禁止的扩展保留。
func (e *Encoder) buildExt() *extObj {
	x, ok := e.Req.Ext[e.Format()]
	if !ok || len(x.Known)+len(x.Unknown) == 0 {
		return nil
	}
	top := &extObj{}
	for _, k := range []string{"model", "input", "store", "stream", "stop", "previous_response_id"} {
		top.leaf(k)
	}
	if e.wroteInstructions || len(e.Req.System) > 0 {
		top.leaf("instructions")
	}
	if len(e.Req.Tools) > 0 {
		top.leaf("tools")
	}
	if e.wroteToolChoice || e.Req.ToolChoice.Mode != "" {
		top.leaf("tool_choice")
	}
	if e.Req.ParallelTools != nil {
		top.leaf("parallel_tool_calls")
	}
	if e.Req.MaxTokens != 0 {
		top.leaf("max_output_tokens")
	}
	if e.Req.Sampling.Temperature != nil {
		top.leaf("temperature")
	}
	if e.Req.Sampling.TopP != nil {
		top.leaf("top_p")
	}
	if e.hasInclude {
		top.leaf("include")
	}
	if e.hasReasoning {
		top.child("reasoning", true).leaf("effort")
	}
	if e.Req.UpstreamSession != "" {
		top.leaf("prompt_cache_key")
	}
	if len(e.Req.OutputFormat) > 0 {
		f := top.child("text", true).child("format", true)
		for _, k := range []string{"type", "name", "strict", "schema"} {
			f.leaf(k)
		}
	}
	known := filterReasoningExt(x.Known, e.hasReasoning)
	unknown := filterReasoningExt(x.Unknown, e.hasReasoning)
	for _, k := range SortedKeys(known) {
		top.setMissing(k, known[k])
	}
	for _, k := range SortedKeys(unknown) {
		top.setMissing(k, unknown[k])
	}
	return top
}

// filterReasoningExt 把顶层扩展里完整的 reasoning 对象按成员拆成点号路径（IR 写的 effort 优先），
// 本次不写 reasoning.effort 时删掉 Known/Unknown 里的 reasoning.effort 和对象里的 effort；
// 其它字段（如 reasoning.summary）保留。
func filterReasoningExt(m map[string]json.RawMessage, keepEffort bool) map[string]json.RawMessage {
	if len(m) == 0 {
		return m
	}
	var out map[string]json.RawMessage
	put := func(k string, v json.RawMessage) {
		if out == nil {
			out = make(map[string]json.RawMessage, len(m))
		}
		out[k] = v
	}
	for k, v := range m {
		if !keepEffort && k == "reasoning.effort" {
			continue
		}
		if k == "reasoning" {
			if n, err := jsonv.Parse(v); err == nil && n.Kind() == jsonv.KindObject {
				for i := range n.Len() {
					mk := n.Key(i)
					if !keepEffort && mk == "effort" {
						continue
					}
					put("reasoning."+mk, RawOf(n.Index(i)))
				}
				continue
			}
		}
		put(k, v)
	}
	if out == nil {
		return map[string]json.RawMessage{}
	}
	return out
}

// sub 返回本包对象 k 下面的放回对象；o 为 nil 时返回 nil。
func (o *extObj) sub(k string) *extObj {
	if o == nil {
		return nil
	}
	if i := o.find(k); i >= 0 {
		return o.vals[i].obj
	}
	return nil
}

// appendExtras 写 o 里不是本包写的字段（每个前面带逗号）。first 为真时第一个不带逗号。
func appendExtras(dst []byte, o *extObj, first bool) []byte {
	if o == nil {
		return dst
	}
	for i, k := range o.keys {
		v := o.vals[i]
		if v.ours {
			continue
		}
		dst = appendKeyQuoted(dst, first, k)
		first = false
		if v.obj != nil {
			dst = append(dst, '{')
			dst = appendExtras(dst, v.obj, true)
			dst = append(dst, '}')
			continue
		}
		dst = AppendCompact(dst, v.raw)
	}
	return dst
}
