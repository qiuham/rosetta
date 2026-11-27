package ir

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
)

// 中间格式的 JSON 写法，给 request、upstream 两个规则阶段当报文体（docs/host.md 17.6）。
// 键名和省略规则同 ir.go 的 json 标签（omitempty、omitzero），map 的键排序后写。
// 写和读都手写，不用 reflect：文字直接复制原文字节；读回时没改的部分直接用原来的值。

// Marshal 把请求写成 JSON。不转义 <、>、&，规则里的字面量和原文一致。
func Marshal(r *Request) ([]byte, error) { return AppendJSON(make([]byte, 0, sizeHint(r)), r), nil }

// Unmarshal 把规则改过的 JSON 读回请求。不认识的键报错：规则写错了键名要能发现。
func Unmarshal(b []byte) (*Request, error) {
	n, err := jsonv.Parse(b)
	if err != nil {
		return nil, err
	}
	return (&View{}).Read(n)
}

// View 是请求的 JSON 视图：Root 是写出的 JSON 树，规则在它上面改。
type View struct {
	Root *jsonv.Node
	r    *Request
}

// NewView 直接用节点搭出请求的 JSON 树，不写字节、不解析：文字用 Str 引用的节点，
// schema、参数、附加信息的值用 jsonv.Lazy 包原文，规则读到时才解析。树写出的字节和 AppendJSON 相同。
func NewView(r *Request) (*View, error) {
	return &View{Root: viewRequest(r), r: r}, nil
}

// Read 读回规则改过的树。n 就是 Root（没改）时直接返回原来的请求。
// 改了的：顶层的 system、messages、tools 里，节点没变的元素复制原来的值（Clone），变了的才从树上读。
// 不认识的键报错。返回的请求和原来的不共享可变部分。
func (v *View) Read(n *jsonv.Node) (*Request, error) {
	if v.Root != nil && n == v.Root {
		return v.r, nil
	}
	r := &Request{}
	err := readObject(n, func(k string, x *jsonv.Node) error {
		if f, ok := listFields[k]; ok {
			return f(v, r, x, v.old(k))
		}
		f, ok := reqFields[k]
		if !ok {
			return unknownKey(k)
		}
		return f(r, x)
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

// old 返回原树上顶层键 k 的节点；没有原树时返回 nil。
func (v *View) old(k string) *jsonv.Node {
	if v.Root == nil {
		return nil
	}
	return v.Root.Get(k)
}

// ---- 写 ----

// AppendJSON 把请求写成 JSON 追加到 dst。
func AppendJSON(dst []byte, r *Request) []byte {
	w := jw{b: dst}
	w.open()
	w.str("model", r.Model)
	if len(r.System) > 0 {
		w.key("system")
		w.blocks(r.System)
	}
	w.key("messages")
	w.messages(r.Messages)
	if len(r.Tools) > 0 {
		w.key("tools")
		w.tools(r.Tools)
	}
	if r.ToolChoice != (ToolChoice{}) {
		w.key("tool_choice")
		w.open()
		w.strOmit("mode", r.ToolChoice.Mode)
		w.strOmit("name", r.ToolChoice.Name)
		w.close()
	}
	if r.ParallelTools != nil {
		w.key("parallel_tools")
		w.b = strconv.AppendBool(w.b, *r.ParallelTools)
	}
	w.rawOmit("output_format", r.OutputFormat)
	w.thinking(r.Thinking)
	w.intOmit("max_tokens", r.MaxTokens)
	w.sampling(r.Sampling)
	if r.Stream {
		w.key("stream")
		w.b = append(w.b, "true"...)
	}
	w.strMap("session_cands", r.SessionCands)
	w.strOmit("session_id", r.SessionID)
	w.strOmit("upstream_session", r.UpstreamSession)
	w.strOmit("account", r.Account)
	w.strMap("tool_names", r.ToolNames)
	w.ext(r.Ext)
	w.close()
	return w.b
}

// ---- 搭树（NewView）----
// 每个函数和上面同名的写法一一对应：键、顺序、省略规则都相同。

// ob 攒一个对象的键和值。
type ob struct {
	keys []string
	vals []*jsonv.Node
}

func newOb(n int) *ob { return &ob{keys: make([]string, 0, n), vals: make([]*jsonv.Node, 0, n)} }

func (o *ob) set(k string, v *jsonv.Node) {
	o.keys = append(o.keys, k)
	o.vals = append(o.vals, v)
}

func (o *ob) str(k, s string) { o.set(k, jsonv.NewString(s)) }

func (o *ob) strOmit(k, s string) {
	if s != "" {
		o.str(k, s)
	}
}

func (o *ob) text(k string, s Str) {
	if !s.IsZero() {
		o.set(k, s.Node())
	}
}

func (o *ob) intOmit(k string, n int) {
	if n != 0 {
		o.set(k, jsonv.NewNumber(strconv.Itoa(n)))
	}
}

func (o *ob) rawOmit(k string, v json.RawMessage) {
	if len(v) > 0 {
		o.set(k, jsonv.Lazy(v))
	}
}

func (o *ob) node() *jsonv.Node { return jsonv.NewObject(o.keys, o.vals) }

func viewRequest(r *Request) *jsonv.Node {
	o := newOb(20)
	o.str("model", r.Model)
	if len(r.System) > 0 {
		o.set("system", viewBlocks(r.System))
	}
	o.set("messages", viewMessages(r.Messages))
	if len(r.Tools) > 0 {
		o.set("tools", viewTools(r.Tools))
	}
	if r.ToolChoice != (ToolChoice{}) {
		c := newOb(2)
		c.strOmit("mode", r.ToolChoice.Mode)
		c.strOmit("name", r.ToolChoice.Name)
		o.set("tool_choice", c.node())
	}
	if r.ParallelTools != nil {
		o.set("parallel_tools", jsonv.NewBool(*r.ParallelTools))
	}
	o.rawOmit("output_format", r.OutputFormat)
	if t := r.Thinking; t != (Thinking{}) {
		c := newOb(3)
		c.strOmit("mode", string(t.Mode))
		c.intOmit("budget", t.Budget)
		c.strOmit("effort", string(t.Effort))
		o.set("thinking", c.node())
	}
	o.intOmit("max_tokens", r.MaxTokens)
	if s := r.Sampling; s.Temperature != nil || s.TopP != nil || s.Stop != nil {
		c := newOb(3)
		if s.Temperature != nil {
			c.set("temperature", viewFloat(*s.Temperature))
		}
		if s.TopP != nil {
			c.set("top_p", viewFloat(*s.TopP))
		}
		if len(s.Stop) > 0 {
			vs := make([]*jsonv.Node, len(s.Stop))
			for i, x := range s.Stop {
				vs[i] = jsonv.NewString(x)
			}
			c.set("stop", jsonv.NewArray(vs))
		}
		o.set("sampling", c.node())
	}
	if r.Stream {
		o.set("stream", jsonv.NewBool(true))
	}
	o.strMap("session_cands", r.SessionCands)
	o.strOmit("session_id", r.SessionID)
	o.strOmit("upstream_session", r.UpstreamSession)
	o.strOmit("account", r.Account)
	o.strMap("tool_names", r.ToolNames)
	o.ext(r.Ext)
	return o.node()
}

// viewFloat 的写法同 jw.float。
func viewFloat(f float64) *jsonv.Node {
	w := jw{}
	w.float(f)
	if string(w.b) == "null" {
		return jsonv.Null()
	}
	return jsonv.NewNumber(string(w.b))
}

func viewMessages(ms []Message) *jsonv.Node {
	if ms == nil {
		return jsonv.Null()
	}
	vs := make([]*jsonv.Node, len(ms))
	for i := range ms {
		o := newOb(3)
		o.str("role", string(ms[i].Role))
		o.set("blocks", viewBlocks(ms[i].Blocks))
		o.ext(ms[i].Ext)
		vs[i] = o.node()
	}
	return jsonv.NewArray(vs)
}

func viewBlocks(bs []Block) *jsonv.Node {
	if bs == nil {
		return jsonv.Null()
	}
	vs := make([]*jsonv.Node, len(bs))
	for i := range bs {
		vs[i] = viewBlock(&bs[i])
	}
	return jsonv.NewArray(vs)
}

func viewBlock(b *Block) *jsonv.Node {
	o := newOb(4)
	o.str("kind", string(b.Kind))
	o.text("text", b.Text)
	o.strOmit("phase", b.Phase)
	if m := b.Media; m != nil {
		c := newOb(4)
		c.strOmit("media_type", m.MediaType)
		c.text("data", m.Data)
		c.strOmit("url", m.URL)
		c.strOmit("file_id", m.FileID)
		o.set("media", c.node())
	}
	if u := b.ToolUse; u != nil {
		c := newOb(3)
		c.str("id", u.ID)
		c.str("name", u.Name)
		c.rawOmit("input", u.Input)
		o.set("tool_use", c.node())
	}
	if t := b.ToolResult; t != nil {
		c := newOb(3)
		c.str("tool_use_id", t.ToolUseID)
		if len(t.Content) > 0 {
			c.set("content", viewBlocks(t.Content))
		}
		if t.IsError {
			c.set("is_error", jsonv.NewBool(true))
		}
		o.set("tool_result", c.node())
	}
	o.ext(b.Ext)
	return o.node()
}

func viewTools(ts []Tool) *jsonv.Node {
	vs := make([]*jsonv.Node, len(ts))
	for i := range ts {
		t := &ts[i]
		o := newOb(5)
		o.str("kind", string(t.Kind))
		o.str("name", t.Name)
		o.text("description", t.Description)
		o.rawOmit("schema", t.Schema)
		o.ext(t.Ext)
		vs[i] = o.node()
	}
	return jsonv.NewArray(vs)
}

func (o *ob) strMap(k string, m map[string]string) {
	if len(m) == 0 {
		return
	}
	c := newOb(len(m))
	for _, x := range sortedKeys(m) {
		c.str(x, m[x])
	}
	o.set(k, c.node())
}

func (o *ob) rawMap(k string, m map[string]json.RawMessage) {
	if len(m) == 0 {
		return
	}
	c := newOb(len(m))
	for _, x := range sortedKeys(m) {
		c.set(x, jsonv.Lazy(m[x]))
	}
	o.set(k, c.node())
}

func (o *ob) ext(x Ext) {
	if len(x) == 0 {
		return
	}
	fms := make([]string, 0, len(x))
	for f := range x {
		fms = append(fms, string(f))
	}
	sort.Strings(fms)
	c := newOb(len(fms))
	for _, f := range fms {
		d := x[llm.Format(f)]
		e := newOb(4)
		e.rawMap("known", d.Known)
		e.rawMap("unknown", d.Unknown)
		e.strMap("shape", d.Shape)
		e.strOmit("model", d.Model)
		c.set(f, e.node())
	}
	o.set("ext", c.node())
}

// sizeHint 估计 AppendJSON 写出的字节数，预先分配，免得 100 KB 的请求反复扩容。
// 大块内容（文字、schema、参数、附加信息的值）按原文长度算，别的按每项一个固定量估。
func sizeHint(r *Request) int {
	n := 512 + len(r.OutputFormat) + extSize(r.Ext)
	n += blocksSize(r.System)
	for i := range r.Messages {
		n += 48 + blocksSize(r.Messages[i].Blocks) + extSize(r.Messages[i].Ext)
	}
	for i := range r.Tools {
		t := &r.Tools[i]
		n += 64 + len(t.Name) + t.Description.size() + len(t.Schema) + extSize(t.Ext)
	}
	return n
}

func blocksSize(bs []Block) int {
	n := 2
	for i := range bs {
		b := &bs[i]
		n += 32 + b.Text.size() + extSize(b.Ext)
		if m := b.Media; m != nil {
			n += 96 + m.Data.size() + len(m.URL)
		}
		if u := b.ToolUse; u != nil {
			n += 64 + len(u.ID) + len(u.Name) + len(u.Input)
		}
		if t := b.ToolResult; t != nil {
			n += 48 + len(t.ToolUseID) + blocksSize(t.Content)
		}
	}
	return n
}

func extSize(x Ext) int {
	n := 0
	for _, d := range x {
		n += 64
		for k, v := range d.Known {
			n += len(k) + len(v) + 4
		}
		for k, v := range d.Unknown {
			n += len(k) + len(v) + 4
		}
		for k, v := range d.Shape {
			n += len(k) + len(v) + 6
		}
	}
	return n
}

// jw 往字节切片里写 JSON 对象。first 记当前对象还没写过键（要不要写逗号）。
type jw struct {
	b     []byte
	first bool
}

func (w *jw) open() { w.b, w.first = append(w.b, '{'), true }

func (w *jw) close() { w.b, w.first = append(w.b, '}'), false }

func (w *jw) key(k string) {
	if !w.first {
		w.b = append(w.b, ',')
	}
	w.first = false
	w.b = jsonw.AppendQuoted(w.b, k)
	w.b = append(w.b, ':')
}

// item 写数组元素之间的逗号。
func (w *jw) item(i int) {
	if i > 0 {
		w.b = append(w.b, ',')
	}
}

func (w *jw) str(k, s string) {
	w.key(k)
	w.b = jsonw.AppendQuoted(w.b, s)
}

func (w *jw) strOmit(k, s string) {
	if s != "" {
		w.str(k, s)
	}
}

func (w *jw) text(k string, s Str) {
	if !s.IsZero() {
		w.key(k)
		w.b = s.AppendJSON(w.b)
	}
}

func (w *jw) intOmit(k string, n int) {
	if n != 0 {
		w.key(k)
		w.b = strconv.AppendInt(w.b, int64(n), 10)
	}
}

func (w *jw) raw(v json.RawMessage) {
	if len(v) == 0 {
		w.b = append(w.b, "null"...)
		return
	}
	w.b = append(w.b, v...)
}

func (w *jw) rawOmit(k string, v json.RawMessage) {
	if len(v) > 0 {
		w.key(k)
		w.raw(v)
	}
}

// float 写法同 encoding/json：绝对值在 [1e-6, 1e21) 用 'f'，否则用 'e'，指数去掉多余的 0。
func (w *jw) float(f float64) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		w.b = append(w.b, "null"...)
		return
	}
	abs := math.Abs(f)
	fmtc := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		fmtc = 'e'
	}
	start := len(w.b)
	w.b = strconv.AppendFloat(w.b, f, fmtc, -1, 64)
	if fmtc == 'e' {
		n := len(w.b) - start
		if n >= 4 && w.b[len(w.b)-4] == 'e' && w.b[len(w.b)-3] == '-' && w.b[len(w.b)-2] == '0' {
			w.b[len(w.b)-2] = w.b[len(w.b)-1]
			w.b = w.b[:len(w.b)-1]
		}
	}
}

func (w *jw) messages(ms []Message) {
	if ms == nil {
		w.b = append(w.b, "null"...)
		return
	}
	w.b = append(w.b, '[')
	for i := range ms {
		w.item(i)
		w.open()
		w.str("role", string(ms[i].Role))
		w.key("blocks")
		w.blocks(ms[i].Blocks)
		w.ext(ms[i].Ext)
		w.close()
	}
	w.b = append(w.b, ']')
}

func (w *jw) blocks(bs []Block) {
	if bs == nil {
		w.b = append(w.b, "null"...)
		return
	}
	w.b = append(w.b, '[')
	for i := range bs {
		w.item(i)
		w.block(&bs[i])
	}
	w.b = append(w.b, ']')
}

func (w *jw) block(b *Block) {
	w.open()
	w.str("kind", string(b.Kind))
	w.text("text", b.Text)
	w.strOmit("phase", b.Phase)
	if m := b.Media; m != nil {
		w.key("media")
		w.open()
		w.strOmit("media_type", m.MediaType)
		w.text("data", m.Data)
		w.strOmit("url", m.URL)
		w.strOmit("file_id", m.FileID)
		w.close()
	}
	if u := b.ToolUse; u != nil {
		w.key("tool_use")
		w.open()
		w.str("id", u.ID)
		w.str("name", u.Name)
		w.rawOmit("input", u.Input)
		w.close()
	}
	if t := b.ToolResult; t != nil {
		w.key("tool_result")
		w.open()
		w.str("tool_use_id", t.ToolUseID)
		if len(t.Content) > 0 {
			w.key("content")
			w.blocks(t.Content)
		}
		if t.IsError {
			w.key("is_error")
			w.b = append(w.b, "true"...)
		}
		w.close()
	}
	w.ext(b.Ext)
	w.close()
}

func (w *jw) tools(ts []Tool) {
	w.b = append(w.b, '[')
	for i := range ts {
		t := &ts[i]
		w.item(i)
		w.open()
		w.str("kind", string(t.Kind))
		w.str("name", t.Name)
		w.text("description", t.Description)
		w.rawOmit("schema", t.Schema)
		w.ext(t.Ext)
		w.close()
	}
	w.b = append(w.b, ']')
}

func (w *jw) thinking(t Thinking) {
	if t == (Thinking{}) {
		return
	}
	w.key("thinking")
	w.open()
	w.strOmit("mode", string(t.Mode))
	w.intOmit("budget", t.Budget)
	w.strOmit("effort", string(t.Effort))
	w.close()
}

// sampling 照 omitzero：三个字段都是 nil 才省略（Stop 是非 nil 的空切片时写 {}，同 encoding/json）。
func (w *jw) sampling(s Sampling) {
	if s.Temperature == nil && s.TopP == nil && s.Stop == nil {
		return
	}
	w.key("sampling")
	w.open()
	if s.Temperature != nil {
		w.key("temperature")
		w.float(*s.Temperature)
	}
	if s.TopP != nil {
		w.key("top_p")
		w.float(*s.TopP)
	}
	if len(s.Stop) > 0 {
		w.key("stop")
		w.b = append(w.b, '[')
		for i, x := range s.Stop {
			w.item(i)
			w.b = jsonw.AppendQuoted(w.b, x)
		}
		w.b = append(w.b, ']')
	}
	w.close()
}

func (w *jw) strMap(k string, m map[string]string) {
	if len(m) == 0 {
		return
	}
	w.key(k)
	w.open()
	for _, x := range sortedKeys(m) {
		w.str(x, m[x])
	}
	w.close()
}

func (w *jw) rawMap(k string, m map[string]json.RawMessage) {
	if len(m) == 0 {
		return
	}
	w.key(k)
	w.open()
	for _, x := range sortedKeys(m) {
		w.key(x)
		w.raw(m[x])
	}
	w.close()
}

func (w *jw) ext(x Ext) {
	if len(x) == 0 {
		return
	}
	fms := make([]string, 0, len(x))
	for f := range x {
		fms = append(fms, string(f))
	}
	sort.Strings(fms)
	w.key("ext")
	w.open()
	for _, f := range fms {
		d := x[llm.Format(f)]
		w.key(f)
		w.open()
		w.rawMap("known", d.Known)
		w.rawMap("unknown", d.Unknown)
		w.strMap("shape", d.Shape)
		w.strOmit("model", d.Model)
		w.close()
	}
	w.close()
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// ---- 读 ----

func unknownKey(k string) error { return fmt.Errorf("不认识的键 %q", k) }

func wrongKind(want string, x *jsonv.Node) error {
	return fmt.Errorf("应该是%s，实际是 %s", want, x.Kind())
}

// readObject 逐个键读对象。null 当空对象。键出错时错误里带上键名。
func readObject(n *jsonv.Node, f func(k string, x *jsonv.Node) error) error {
	if n == nil || n.Kind() == jsonv.KindNull {
		return nil
	}
	if n.Kind() != jsonv.KindObject {
		return wrongKind("对象", n)
	}
	for i, l := 0, n.Len(); i < l; i++ {
		k := n.Key(i)
		if err := f(k, n.Index(i)); err != nil {
			return fmt.Errorf("%s：%w", k, err)
		}
	}
	return nil
}

// readArray 读数组。null 得 nil。
func readArray[T any](n *jsonv.Node, f func(*jsonv.Node) (T, error)) ([]T, error) {
	if n.Kind() == jsonv.KindNull {
		return nil, nil
	}
	if n.Kind() != jsonv.KindArray {
		return nil, wrongKind("数组", n)
	}
	out := make([]T, n.Len())
	for i := range out {
		v, err := f(n.Index(i))
		if err != nil {
			return nil, fmt.Errorf("[%d]：%w", i, err)
		}
		out[i] = v
	}
	return out, nil
}

// readList 读 system、messages、tools：和原树上同一个节点的元素复制原来的值，别的从树上读。
// 原树上第 i 个元素就是 prev[i]（AppendJSON 按顺序全写）。规则插入、删除元素时按节点指针对应。
func readList[T any](x, old *jsonv.Node, prev []T, cp func(T) T, f func(*jsonv.Node) (T, error)) ([]T, error) {
	if old == nil || old.Kind() != jsonv.KindArray || old.Len() != len(prev) {
		return readArray(x, f)
	}
	var idx map[*jsonv.Node]int
	return readArray(x, func(e *jsonv.Node) (T, error) {
		if idx == nil {
			idx = make(map[*jsonv.Node]int, len(prev))
			for i := range prev {
				idx[old.Index(i)] = i
			}
		}
		if i, ok := idx[e]; ok {
			return cp(prev[i]), nil
		}
		return f(e)
	})
}

func readStr(x *jsonv.Node) (string, error) {
	switch x.Kind() {
	case jsonv.KindString:
		return x.Str(), nil
	case jsonv.KindNull:
		return "", nil
	}
	return "", wrongKind("字符串", x)
}

func readText(x *jsonv.Node) (Str, error) {
	switch x.Kind() {
	case jsonv.KindString:
		return StrOf(x), nil
	case jsonv.KindNull:
		return Str{}, nil
	}
	return Str{}, wrongKind("字符串", x)
}

func readInt(x *jsonv.Node) (int, error) {
	if x.Kind() == jsonv.KindNull {
		return 0, nil
	}
	if x.Kind() != jsonv.KindNumber {
		return 0, wrongKind("整数", x)
	}
	return strconv.Atoi(x.Num())
}

func readBool(x *jsonv.Node) (bool, error) {
	switch x.Kind() {
	case jsonv.KindBool:
		return x.Bool(), nil
	case jsonv.KindNull:
		return false, nil
	}
	return false, wrongKind("布尔", x)
}

// readFloat 读数字。null 得 nil。
func readFloat(x *jsonv.Node) (*float64, error) {
	if x.Kind() == jsonv.KindNull {
		return nil, nil
	}
	if x.Kind() != jsonv.KindNumber {
		return nil, wrongKind("数字", x)
	}
	f, err := strconv.ParseFloat(x.Num(), 64)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// readRaw 取 JSON 原文：没改过的切原始字节，新写的编码一次。null 得 nil（同 encoding/json 对 omitempty 字段）。
func readRaw(x *jsonv.Node) json.RawMessage {
	if x.Kind() == jsonv.KindNull {
		return nil
	}
	if r := x.Raw(); r != nil {
		return r
	}
	return x.Encode(nil)
}

func readStrMap(x *jsonv.Node) (map[string]string, error) {
	if x.Kind() == jsonv.KindNull {
		return nil, nil
	}
	m := map[string]string{}
	err := readObject(x, func(k string, v *jsonv.Node) (err error) {
		m[k], err = readStr(v)
		return err
	})
	return m, err
}

// readRawMap 读值是任意 JSON 的对象。值是 null 的保留原文 null（同 encoding/json 对 RawMessage）。
func readRawMap(x *jsonv.Node) (map[string]json.RawMessage, error) {
	if x.Kind() == jsonv.KindNull {
		return nil, nil
	}
	m := map[string]json.RawMessage{}
	err := readObject(x, func(k string, v *jsonv.Node) error {
		if r := v.Raw(); r != nil {
			m[k] = r
		} else {
			m[k] = v.Encode(nil)
		}
		return nil
	})
	return m, err
}

// reqFields 是请求顶层的小字段：直接从树上读。
var reqFields = map[string]func(*Request, *jsonv.Node) error{
	"model":          func(r *Request, x *jsonv.Node) (err error) { r.Model, err = readStr(x); return },
	"tool_choice":    func(r *Request, x *jsonv.Node) error { return readToolChoice(&r.ToolChoice, x) },
	"parallel_tools": readParallel,
	"output_format":  func(r *Request, x *jsonv.Node) error { r.OutputFormat = readRaw(x); return nil },
	"thinking":       func(r *Request, x *jsonv.Node) error { return readThinking(&r.Thinking, x) },
	"max_tokens":     func(r *Request, x *jsonv.Node) (err error) { r.MaxTokens, err = readInt(x); return },
	"sampling":       func(r *Request, x *jsonv.Node) error { return readSampling(&r.Sampling, x) },
	"stream":         func(r *Request, x *jsonv.Node) (err error) { r.Stream, err = readBool(x); return },
	"session_cands":  func(r *Request, x *jsonv.Node) (err error) { r.SessionCands, err = readStrMap(x); return },
	"session_id":     func(r *Request, x *jsonv.Node) (err error) { r.SessionID, err = readStr(x); return },
	"upstream_session": func(r *Request, x *jsonv.Node) (err error) {
		r.UpstreamSession, err = readStr(x)
		return
	},
	"account":    func(r *Request, x *jsonv.Node) (err error) { r.Account, err = readStr(x); return },
	"tool_names": func(r *Request, x *jsonv.Node) (err error) { r.ToolNames, err = readStrMap(x); return },
	"ext":        func(r *Request, x *jsonv.Node) (err error) { r.Ext, err = readExt(x); return },
}

// listFields 是请求顶层的大字段：节点没变的元素用原来的值。
var listFields = map[string]func(v *View, r *Request, x, old *jsonv.Node) error{
	"system": func(v *View, r *Request, x, old *jsonv.Node) (err error) {
		r.System, err = readList(x, old, v.prev().System, Block.Clone, readBlock)
		return
	},
	"messages": func(v *View, r *Request, x, old *jsonv.Node) (err error) {
		r.Messages, err = readList(x, old, v.prev().Messages, Message.clone, readMessage)
		return
	},
	"tools": func(v *View, r *Request, x, old *jsonv.Node) (err error) {
		r.Tools, err = readList(x, old, v.prev().Tools, Tool.clone, readTool)
		return
	},
}

// prev 返回原来的请求；没有时返回空请求。
func (v *View) prev() *Request {
	if v.r == nil {
		return &Request{}
	}
	return v.r
}

func (m Message) clone() Message {
	return Message{Role: m.Role, Blocks: cloneBlocks(m.Blocks), Ext: m.Ext.Clone()}
}

func (t Tool) clone() Tool {
	t.Ext = t.Ext.Clone()
	return t
}

func readParallel(r *Request, x *jsonv.Node) error {
	if x.Kind() == jsonv.KindNull {
		r.ParallelTools = nil
		return nil
	}
	b, err := readBool(x)
	r.ParallelTools = &b
	return err
}

func readToolChoice(t *ToolChoice, x *jsonv.Node) error {
	return readObject(x, func(k string, v *jsonv.Node) (err error) {
		switch k {
		case "mode":
			t.Mode, err = readStr(v)
		case "name":
			t.Name, err = readStr(v)
		default:
			err = unknownKey(k)
		}
		return err
	})
}

func readThinking(t *Thinking, x *jsonv.Node) error {
	return readObject(x, func(k string, v *jsonv.Node) (err error) {
		var s string
		switch k {
		case "mode":
			s, err = readStr(v)
			t.Mode = ThinkMode(s)
		case "budget":
			t.Budget, err = readInt(v)
		case "effort":
			s, err = readStr(v)
			t.Effort = Effort(s)
		default:
			err = unknownKey(k)
		}
		return err
	})
}

func readSampling(s *Sampling, x *jsonv.Node) error {
	return readObject(x, func(k string, v *jsonv.Node) (err error) {
		switch k {
		case "temperature":
			s.Temperature, err = readFloat(v)
		case "top_p":
			s.TopP, err = readFloat(v)
		case "stop":
			s.Stop, err = readArray(v, readStr)
		default:
			err = unknownKey(k)
		}
		return err
	})
}

func readMessage(x *jsonv.Node) (Message, error) {
	var m Message
	err := readObject(x, func(k string, v *jsonv.Node) (err error) {
		var s string
		switch k {
		case "role":
			s, err = readStr(v)
			m.Role = Role(s)
		case "blocks":
			m.Blocks, err = readArray(v, readBlock)
		case "ext":
			m.Ext, err = readExt(v)
		default:
			err = unknownKey(k)
		}
		return err
	})
	return m, err
}

func readBlock(x *jsonv.Node) (Block, error) {
	var b Block
	err := readObject(x, b.setField)
	return b, err
}

// setField 读块的一个字段。
func (b *Block) setField(k string, x *jsonv.Node) (err error) {
	var s string
	switch k {
	case "kind":
		s, err = readStr(x)
		b.Kind = BlockKind(s)
	case "text":
		b.Text, err = readText(x)
	case "phase":
		b.Phase, err = readStr(x)
	case "media":
		b.Media, err = readMedia(x)
	case "tool_use":
		b.ToolUse, err = readToolUse(x)
	case "tool_result":
		b.ToolResult, err = readToolResult(x)
	case "ext":
		b.Ext, err = readExt(x)
	default:
		err = unknownKey(k)
	}
	return err
}

func readMedia(x *jsonv.Node) (*Media, error) {
	if x.Kind() == jsonv.KindNull {
		return nil, nil
	}
	m := &Media{}
	err := readObject(x, func(k string, v *jsonv.Node) (err error) {
		switch k {
		case "media_type":
			m.MediaType, err = readStr(v)
		case "data":
			m.Data, err = readText(v)
		case "url":
			m.URL, err = readStr(v)
		case "file_id":
			m.FileID, err = readStr(v)
		default:
			err = unknownKey(k)
		}
		return err
	})
	return m, err
}

func readToolUse(x *jsonv.Node) (*ToolUse, error) {
	if x.Kind() == jsonv.KindNull {
		return nil, nil
	}
	u := &ToolUse{}
	err := readObject(x, func(k string, v *jsonv.Node) (err error) {
		switch k {
		case "id":
			u.ID, err = readStr(v)
		case "name":
			u.Name, err = readStr(v)
		case "input":
			u.Input = readRaw(v)
		default:
			err = unknownKey(k)
		}
		return err
	})
	return u, err
}

func readToolResult(x *jsonv.Node) (*ToolResult, error) {
	if x.Kind() == jsonv.KindNull {
		return nil, nil
	}
	t := &ToolResult{}
	err := readObject(x, func(k string, v *jsonv.Node) (err error) {
		switch k {
		case "tool_use_id":
			t.ToolUseID, err = readStr(v)
		case "content":
			t.Content, err = readArray(v, readBlock)
		case "is_error":
			t.IsError, err = readBool(v)
		default:
			err = unknownKey(k)
		}
		return err
	})
	return t, err
}

func readTool(x *jsonv.Node) (Tool, error) {
	var t Tool
	err := readObject(x, func(k string, v *jsonv.Node) (err error) {
		var s string
		switch k {
		case "kind":
			s, err = readStr(v)
			t.Kind = ToolKind(s)
		case "name":
			t.Name, err = readStr(v)
		case "description":
			t.Description, err = readText(v)
		case "schema":
			t.Schema = readRaw(v)
		case "ext":
			t.Ext, err = readExt(v)
		default:
			err = unknownKey(k)
		}
		return err
	})
	return t, err
}

func readExt(x *jsonv.Node) (Ext, error) {
	if x.Kind() == jsonv.KindNull {
		return nil, nil
	}
	e := Ext{}
	err := readObject(x, func(f string, v *jsonv.Node) error {
		var d ExtData
		err := readObject(v, func(k string, y *jsonv.Node) (err error) {
			switch k {
			case "known":
				d.Known, err = readRawMap(y)
			case "unknown":
				d.Unknown, err = readRawMap(y)
			case "shape":
				d.Shape, err = readStrMap(y)
			case "model":
				d.Model, err = readStr(y)
			default:
				err = unknownKey(k)
			}
			return err
		})
		e[llm.Format(f)] = d
		return err
	})
	return e, err
}
