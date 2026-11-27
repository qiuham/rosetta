package claude

import (
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// 生成 claude 请求时直接拼 JSON 字节用的小函数（docs/host.md 17.5）。不建中间对象，不用 reflect。

// obj 是正在写的一个 JSON 对象：还没写过键时 first 为真；keys 记中间格式写了哪些键，补附加信息时查同名用。
type obj struct {
	first bool
	keys  [12]string
	n     int
}

func newObj() obj { return obj{first: true} }

// key 写 `"k":`，不是第一个键时前面加逗号，并记下 k。k 是本包写死的键名，不用转义。
func (e *reqWriter) key(o *obj, k string) {
	sep(&e.b, &o.first)
	o.keys[o.n] = k
	o.n++
	e.b = append(e.b, '"')
	e.b = append(e.b, k...)
	e.b = append(e.b, '"', ':')
}

// sep 不是对象或数组里的第一项时写逗号。
func sep(b *[]byte, first *bool) {
	if !*first {
		*b = append(*b, ',')
	}
	*first = false
}

// str 写 `"k":"v"`。
func (e *reqWriter) str(o *obj, k, v string) {
	e.key(o, k)
	e.b = jsonw.AppendQuoted(e.b, v)
}

// text 写 `"k":"…"`，文字引用原文的照搬原始字节。
func (e *reqWriter) text(o *obj, k string, s ir.Str) {
	e.key(o, k)
	e.b = s.AppendJSON(e.b)
}

// raw 写 `"k":值`。值是 JSON 原文，空的写 null。
func (e *reqWriter) raw(o *obj, k string, v json.RawMessage) {
	e.key(o, k)
	e.b = appendRaw(e.b, v)
}

func appendRaw(dst []byte, v json.RawMessage) []byte {
	if len(v) == 0 {
		return append(dst, "null"...)
	}
	return append(dst, v...)
}

// appendFloat 写数字，写法和 encoding/json 一样（'f' 或 'e'，最短；e-07 写成 e-7）。NaN、无穷写 null。
func appendFloat(dst []byte, f float64) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return append(dst, "null"...)
	}
	abs := math.Abs(f)
	fm := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		fm = 'e'
	}
	dst = strconv.AppendFloat(dst, f, fm, -1, 64)
	if fm == 'e' {
		n := len(dst)
		if n >= 4 && dst[n-4] == 'e' && dst[n-3] == '-' && dst[n-2] == '0' {
			dst[n-2] = dst[n-1]
			dst = dst[:n-1]
		}
	}
	return dst
}

func appendStrs(dst []byte, ss []string) []byte {
	dst = append(dst, '[')
	for i, s := range ss {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = jsonw.AppendQuoted(dst, s)
	}
	return append(dst, ']')
}

// ---- 附加信息 ----

// extEntry 是要写回的一个 Ext[claude] 字段：点号路径和 JSON 原文。
type extEntry struct {
	path string
	val  json.RawMessage
}

// objExt 是一个对象要处理的附加信息：claude 自己的条目按“Known 按键名排序、再 Unknown 按键名排序”排好，
// 别家的留着记丢弃清单。没有附加信息时是零值，不分配。
type objExt struct {
	ents []extEntry
	x    ir.Ext
}

func (e *reqWriter) objExt(x ir.Ext) objExt {
	if len(x) == 0 {
		return objExt{}
	}
	o := objExt{x: x}
	if d, ok := x[llm.FormatClaude]; ok && len(d.Known)+len(d.Unknown) > 0 {
		o.ents = make([]extEntry, 0, len(d.Known)+len(d.Unknown))
		o.ents = appendSorted(o.ents, d.Known)
		o.ents = appendSorted(o.ents, d.Unknown)
	}
	return o
}

func appendSorted(dst []extEntry, m map[string]json.RawMessage) []extEntry {
	start := len(dst)
	for k, v := range m {
		dst = append(dst, extEntry{k, v})
	}
	slices.SortFunc(dst[start:], func(a, b extEntry) int { return strings.Compare(a.path, b.path) })
	return dst
}

// merge 在对象的 '}' 之前补附加信息，规则和以前的“有顺序的对象表”一样：
//   - 只看路径以 prefix 开头的条目，这一层的键是去掉 prefix 后的第一段。
//   - 中间格式已经写了这个键（keys），不写：同名以中间格式为准。中间格式写的是对象时，
//     它的子条目已在写那个对象时补过（调用方对子对象再调一次 merge）。
//   - 前面的条目已经用了这个键，不写：先到的为准。
//   - 只有一段的写成值；多段的建一个新对象，把同一段开头的全部条目按顺序放进去（递归同样的规则）。
//
// first 是这个对象里还没写过键。prefix 取条目路径的前缀子串，不拼新字符串。
func (e *reqWriter) merge(ents []extEntry, prefix string, keys []string, first bool) {
	for i, en := range ents {
		rel, ok := strings.CutPrefix(en.path, prefix)
		if !ok {
			continue
		}
		seg, _, nested := strings.Cut(rel, ".")
		if hasKey(keys, seg) || usedBefore(ents[:i], prefix, seg) {
			continue
		}
		sep(&e.b, &first)
		e.b = jsonw.AppendQuoted(e.b, seg) // 键名来自请求，要转义
		e.b = append(e.b, ':')
		if !nested {
			e.b = appendRaw(e.b, en.val)
			continue
		}
		e.b = append(e.b, '{')
		e.merge(ents[i:], en.path[:len(prefix)+len(seg)+1], nil, true)
		e.b = append(e.b, '}')
	}
}

func hasKey(keys []string, k string) bool {
	for _, x := range keys {
		if x == k {
			return true
		}
	}
	return false
}

// usedBefore：前面的条目里有没有在这一层用过 seg 这个键。
func usedBefore(ents []extEntry, prefix, seg string) bool {
	for _, en := range ents {
		rel, ok := strings.CutPrefix(en.path, prefix)
		if !ok {
			continue
		}
		s, _, _ := strings.Cut(rel, ".")
		if s == seg {
			return true
		}
	}
	return false
}

// close 写完一个子对象：补附加信息里 prefix 开头的条目，写 '}'。
func (e *reqWriter) close(o *obj, ents []extEntry, prefix string) {
	e.merge(ents, prefix, o.keys[:o.n], o.first)
	e.b = append(e.b, '}')
}

// end 写完一个带附加信息的对象：补 claude 的附加信息，写 '}'，再把别家的附加信息记进丢弃清单（exempt 表里的除外）。
// 丢弃清单按格式名、键名排序，输出稳定。
func (e *reqWriter) end(o *obj, x objExt, path wpath) {
	e.close(o, x.ents, "")
	e.dropExt(x.x, path)
}

func (e *reqWriter) dropExt(x ir.Ext, path wpath) {
	if _, own := x[llm.FormatClaude]; len(x) == 0 || (len(x) == 1 && own) {
		return
	}
	var buf [4]string
	fms := buf[:0]
	for fm := range x {
		if fm != llm.FormatClaude {
			fms = append(fms, string(fm))
		}
	}
	sort.Strings(fms)
	for _, f := range fms {
		fm := llm.Format(f)
		d := x[fm]
		if !needsDrop(d.Known, exempt[fm]) && len(d.Unknown) == 0 {
			continue
		}
		for _, k := range sortedKeys(d.Known) {
			if !exempt[fm][k] {
				e.drop(path, "delete", f+"."+k, "claude 格式没有这个字段")
			}
		}
		for _, k := range sortedKeys(d.Unknown) {
			e.drop(path, "delete", f+"."+k, "别家格式的未知字段")
		}
	}
}

// needsDrop：Known 里有不在 exempt 表里的键。全在表里时不用排序，不分配。
func needsDrop(m map[string]json.RawMessage, ex map[string]bool) bool {
	for k := range m {
		if !ex[k] {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
