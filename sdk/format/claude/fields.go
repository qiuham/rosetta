package claude

import (
	"encoding/json"
	"fmt"
	"strconv"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// at 是报错用的位置，例如 messages[3].content[0]。只在报错时才拼成字符串，平时不分配。
type at struct {
	up   *at
	name string // 不为空时：这一段是 .name（第一段不带点）
	idx  int    // name 为空时：这一段是 [idx]
}

func (a *at) String() string {
	if a == nil {
		return ""
	}
	up := a.up.String()
	if a.name == "" {
		return up + "[" + strconv.Itoa(a.idx) + "]"
	}
	if up == "" {
		return a.name
	}
	return up + "." + a.name
}

// fields 是请求里的一个 JSON 对象。解析时取走（take）认识的键，剩下的进附加信息（rest）。
// 取走按键名记：重复键全部算取走，和以前“解析成 map 再删”一样。
type fields struct {
	n     *jsonv.Node
	taken [12]string
	nt    int
	more  []string // taken 放不下时
}

// asObj 把节点当对象读。不是对象（包括 null、nil）报错。
func asObj(n *jsonv.Node, where *at) (fields, error) {
	if n == nil || n.Kind() != jsonv.KindObject {
		return fields{}, fmt.Errorf("%s 应该是 JSON 对象", where.String())
	}
	return fields{n: n}, nil
}

// arr 把节点当数组读。
func arr(n *jsonv.Node, where *at) error {
	if n == nil || n.Kind() != jsonv.KindArray {
		return fmt.Errorf("%s 应该是数组", where.String())
	}
	return nil
}

func (f *fields) mark(k string) {
	if f.nt < len(f.taken) {
		f.taken[f.nt] = k
		f.nt++
		return
	}
	f.more = append(f.more, k)
}

func (f *fields) isTaken(k string) bool {
	for _, t := range f.taken[:f.nt] {
		if t == k {
			return true
		}
	}
	for _, t := range f.more {
		if t == k {
			return true
		}
	}
	return false
}

// get 读一个键，不取走。值是 null 的当作没有。
func (f *fields) get(k string) *jsonv.Node {
	v := f.n.Get(k)
	if v == nil || v.Kind() == jsonv.KindNull {
		return nil
	}
	return v
}

// take 取走一个键。值是 null 的当作没有，也一并取走。
func (f *fields) take(k string) *jsonv.Node {
	v := f.n.Get(k)
	if v == nil {
		return nil
	}
	f.mark(k)
	if v.Kind() == jsonv.KindNull {
		return nil
	}
	return v
}

// str 取走一个字符串字段。ok=false 表示没有这个字段（或值是 null）。
func (f *fields) str(k string, where *at) (string, bool, error) {
	v := f.take(k)
	if v == nil {
		return "", false, nil
	}
	if v.Kind() != jsonv.KindString {
		return "", false, fmt.Errorf("%s.%s 应该是字符串", where.String(), k)
	}
	return v.Str(), true, nil
}

// text 取走一个字符串字段，引用原文。
func (f *fields) text(k string, where *at) (ir.Str, error) {
	v := f.take(k)
	if v == nil {
		return ir.Str{}, nil
	}
	if v.Kind() != jsonv.KindString {
		return ir.Str{}, fmt.Errorf("%s.%s 应该是字符串", where.String(), k)
	}
	return ir.StrOf(v), nil
}

// intField 取走一个整数字段。
func (f *fields) intField(k string, where *at) (int, bool, error) {
	v := f.take(k)
	if v == nil {
		return 0, false, nil
	}
	n, err := strconv.Atoi(v.Num())
	if err != nil {
		return 0, false, fmt.Errorf("%s.%s 应该是整数", where.String(), k)
	}
	return n, true, nil
}

// boolField 取走一个布尔字段。
func (f *fields) boolField(k string, where *at) (val, ok bool, err error) {
	v := f.take(k)
	if v == nil {
		return false, false, nil
	}
	if v.Kind() != jsonv.KindBool {
		return false, false, fmt.Errorf("%s.%s 应该是 true 或 false", where.String(), k)
	}
	return v.Bool(), true, nil
}

// floatField 取走一个数字字段。
func (f *fields) floatField(k string, where *at) (*float64, error) {
	v := f.take(k)
	if v == nil {
		return nil, nil
	}
	if v.Kind() != jsonv.KindNumber {
		return nil, fmt.Errorf("%s.%s 应该是数字", where.String(), k)
	}
	x, err := strconv.ParseFloat(v.Num(), 64)
	if err != nil {
		return nil, fmt.Errorf("%s.%s 应该是数字", where.String(), k)
	}
	return &x, nil
}

// rawOf 返回节点的 JSON 原文：没改过的直接切原始字节，规则新写的才编码一次。
func rawOf(n *jsonv.Node) json.RawMessage {
	if r := n.Raw(); r != nil {
		return r
	}
	return n.Encode(nil)
}

// extb 攒一个对象的 Ext[claude]。
type extb struct{ d ir.ExtData }

func (e *extb) known(k string, v json.RawMessage) {
	if e.d.Known == nil {
		e.d.Known = map[string]json.RawMessage{}
	}
	e.d.Known[k] = v
}

func (e *extb) unknown(k string, v json.RawMessage) {
	if e.d.Unknown == nil {
		e.d.Unknown = map[string]json.RawMessage{}
	}
	e.d.Unknown[k] = v
}

func (e *extb) shape(k, v string) {
	if e.d.Shape == nil {
		e.d.Shape = map[string]string{}
	}
	e.d.Shape[k] = v
}

// rest 把 f 里没取走的键分进 Known（known 里列的）和 Unknown。prefix 是点号路径的前缀，例如 "thinking."。
// 重复键按顺序写，后面的覆盖前面的，结果是最后一个。
func (e *extb) rest(f *fields, known map[string]bool, prefix string) {
	e.restAll(f, known, false, prefix)
}

// restKnown 把 f 里没取走的键全部放进 Known。服务端工具、opaque 块是 claude 格式自己的东西，字段都算认识。
func (e *extb) restKnown(f *fields, prefix string) { e.restAll(f, nil, true, prefix) }

func (e *extb) restAll(f *fields, known map[string]bool, allKnown bool, prefix string) {
	for i, n := 0, f.n.Len(); i < n; i++ {
		k := f.n.Key(i)
		if f.isTaken(k) {
			continue
		}
		p := k
		if prefix != "" {
			p = prefix + k
		}
		if allKnown || known[k] {
			e.known(p, rawOf(f.n.Index(i)))
		} else {
			e.unknown(p, rawOf(f.n.Index(i)))
		}
	}
}

// ext 返回攒好的附加信息；什么都没有时返回 nil。
func (e *extb) ext() ir.Ext {
	if e.d.Known == nil && e.d.Unknown == nil && e.d.Shape == nil {
		return nil
	}
	return ir.Ext{llm.FormatClaude: e.d}
}

func set(ks ...string) map[string]bool {
	m := make(map[string]bool, len(ks))
	for _, k := range ks {
		m[k] = true
	}
	return m
}
