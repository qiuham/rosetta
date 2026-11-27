// Package schema 是工具 schema 的清洗：把客户端给的 JSON Schema 改成上游收的写法。
// 清洗结果按原文缓存（cache.go）。放在 llm 层，是因为缓存要锁：转换器不许用 sync（设计稿 9.2）。
package schema

import (
	"bytes"
	"slices"
	"strings"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
)

// Gemini 的清洗（docs/plan-antigravity.md 3.4）。照 CPA util/gemini_schema.go 的做法，写法简化：
//
//  1. 只写 Gemini 收的 8 个键：type、nullable、description、enum、properties、required、items、anyOf，按这个顺序。
//  2. 本 schema 里 $defs、definitions 的 $ref 就地展开（自己写了的键优先）；allOf 的各支合进来；展不开的 $ref 写进说明。
//  3. anyOf、oneOf 合成 anyOf：去掉 null 的一支（记 nullable）；只剩一支就合进来；
//     还有几支时 Gemini 模型保留，Claude 模型只留最“强”的一支（Claude 那一侧不收多支的 union，CPA issue 3662）。
//  4. type 写成大写（照 agy 1.5.16 的写法，Gemini 的 Type 枚举名：OBJECT、STRING…）；["string","null"] 写成 STRING 加 nullable；
//     没写时按 properties、items、enum 推断，都没有算 OBJECT（照 sub2api）。
//  5. const 换成单值 enum；enum 的值都写成字符串，有不是字符串的值时 type 改成 string（照 sub2api）。
//  6. 约束（minLength、pattern、format、default、minimum 等，见 hintKeys）写进 description 后面的括号里。
//  7. type 是 object 而没有属性时只写 type（照 agy 1.5.16：不写 toolConfig，不用 CPA、sub2api 为 VALIDATED 模式补的 reason 属性）。
//     type 是 array 而 items 缺、不是对象、是空对象时补 {"type":"STRING"}；元组写法取第一个。
//  8. required 只留 properties 里有的名字。
//  9. 嵌套超过 maxSchemaDepth 层的子 schema 写成 {"type":"STRING"}。
//  10. properties 按属性名排好（照 agy：protojson 写映射按键排序）。
//
// 只清洗 schema 本身，不碰对话里的工具参数（CPA 第 20 到 27 行的警告：参数里叫 title、format 的键会被误删）。
// 和 CPA 的差异：不加 CPA 给 Claude 模型的嵌套对象补的 "_" 占位属性；enum 不删（CPA 对 Antigravity 工具删掉全部 enum）。

// maxSchemaDepth 是子 schema 的最大嵌套层数。推断上游不收太深的 schema；60 个抓包最深的远小于它。
const maxSchemaDepth = 32

// maxRefDepth 是 $ref 连环展开的最大次数，防止自己引用自己。
const maxRefDepth = 8

// hintKeys 是搬进 description 的约束关键字（CPA 第 1657 到 1671 行）。
var hintKeys = map[string]bool{
	"minLength": true, "maxLength": true, "exclusiveMinimum": true, "exclusiveMaximum": true,
	"pattern": true, "minItems": true, "maxItems": true, "uniqueItems": true, "contains": true,
	"format": true, "default": true, "examples": true, "minimum": true, "maximum": true, "multipleOf": true,
}

// stringSchema 是补的、或写不了的子 schema。
const stringSchema = `{"type":"STRING"}`

// Gemini 返回按 Gemini 函数声明收的写法清洗过的 schema（不可变，多个请求共享；调用方不能改）。
// oneBranch 为真时，多支的 anyOf 只留最“强”的一支（经 Antigravity 的 Claude 模型要这样）。
// 结果按原文和 oneBranch 缓存（cache.go）。
func Gemini(raw []byte, oneBranch bool) []byte {
	t := bytes.TrimSpace(raw)
	i := 0
	if oneBranch {
		i = 1
	}
	return gemini[i].Do(t, func(t []byte) ([]byte, bool) { return cleanSlow(t, oneBranch), false })
}

// cleanSlow 真的清洗一遍。
func cleanSlow(raw []byte, oneBranch bool) []byte {
	root, err := jsonv.Parse(raw)
	if err != nil || root.Kind() != jsonv.KindObject {
		root = jsonv.NewObject(nil, nil)
	}
	c := &cleaner{flatten: oneBranch}
	for _, k := range []string{"$defs", "definitions"} {
		if d := root.Get(k); d != nil && d.Kind() == jsonv.KindObject {
			if c.defs == nil {
				c.defs = map[string]*jsonv.Node{}
			}
			for i := range d.Len() {
				if _, dup := c.defs[d.Key(i)]; !dup {
					c.defs[d.Key(i)] = d.Index(i)
				}
			}
		}
	}
	return c.schema(make([]byte, 0, len(raw)), root, 0)
}

type cleaner struct {
	flatten bool                   // Claude 模型：多支的 anyOf 只留一支
	defs    map[string]*jsonv.Node // $defs、definitions 里的定义，按名字
}

// view 是一个 schema 合并（$ref、allOf、只剩一支的 anyOf）以后的样子。
type view struct {
	keys     []string // 别的关键字，按第一次出现的顺序
	vals     []*jsonv.Node
	props    []prop
	hasProps bool
	req      []string
	unions   []*jsonv.Node // anyOf、oneOf 的各支
	hints    []string
	nullable bool
}

type prop struct {
	name string
	val  *jsonv.Node
}

func (v *view) get(k string) *jsonv.Node {
	for i, x := range v.keys {
		if x == k {
			return v.vals[i]
		}
	}
	return nil
}

func (v *view) hasProp(name string) bool {
	for _, p := range v.props {
		if p.name == name {
			return true
		}
	}
	return false
}

// absorb 把对象 n 的关键字合进 v；v 里已经有的不覆盖。refDepth 是 $ref 已经展开了几层。
// 顺序：自己的关键字，再 $ref 指的定义，再 allOf 的各支。
func (c *cleaner) absorb(v *view, n *jsonv.Node, refDepth int) {
	var ref string
	var allOf *jsonv.Node
	for i := range n.Len() {
		k, x := n.Key(i), n.Index(i)
		switch k {
		case "$ref":
			if x.Kind() == jsonv.KindString {
				ref = x.Str()
			}
		case "allOf":
			allOf = x
		case "$defs", "definitions":
		default:
			v.add(k, x)
		}
	}
	if ref != "" {
		c.absorbRef(v, ref, refDepth)
	}
	if allOf != nil && allOf.Kind() == jsonv.KindArray {
		for j := range allOf.Len() {
			if b := allOf.Index(j); b.Kind() == jsonv.KindObject {
				c.absorb(v, b, refDepth)
			}
		}
	}
}

// absorbRef 展开本 schema 里的 $ref（#/$defs/名字、#/definitions/名字）；展不开的写进说明。
func (c *cleaner) absorbRef(v *view, ref string, refDepth int) {
	def := c.defs[ref[strings.LastIndexByte(ref, '/')+1:]]
	switch {
	case def == nil || def.Kind() != jsonv.KindObject || !strings.HasPrefix(ref, "#/"):
		v.hints = append(v.hints, "$ref: "+ref)
	case refDepth >= maxRefDepth:
		v.hints = append(v.hints, "$ref: "+ref+" (too deep)")
	default:
		c.absorb(v, def, refDepth+1)
	}
}

// add 合进一个关键字：properties、required 取并集，anyOf、oneOf 的各支记下，别的已经有就不放。
func (v *view) add(k string, x *jsonv.Node) {
	switch k {
	case "properties":
		if x.Kind() != jsonv.KindObject {
			return
		}
		v.hasProps = true
		for j := range x.Len() {
			if name := x.Key(j); !v.hasProp(name) {
				v.props = append(v.props, prop{name, x.Index(j)})
			}
		}
	case "required":
		for j := range x.Len() {
			if s := x.Index(j); s.Kind() == jsonv.KindString && !contains(v.req, s.Str()) {
				v.req = append(v.req, s.Str())
			}
		}
	case "anyOf", "oneOf":
		if x.Kind() == jsonv.KindArray {
			for j := range x.Len() {
				v.unions = append(v.unions, x.Index(j))
			}
		}
	default:
		if v.get(k) == nil {
			v.keys = append(v.keys, k)
			v.vals = append(v.vals, x)
		}
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// isNullSchema 报告 n 是不是只表示 null 的一支（{"type":"null"}）。
func isNullSchema(n *jsonv.Node) bool {
	return n.Kind() == jsonv.KindObject && n.Len() == 1 && strField(n, "type") == "null"
}

// strength 是 anyOf 一支的“强弱”：有属性的对象最强（属性越多越强），其次数组，再次别的有 type 的。
func strength(n *jsonv.Node) int {
	if n.Kind() != jsonv.KindObject {
		return 0
	}
	if p := n.Get("properties"); p != nil && p.Kind() == jsonv.KindObject {
		return 3 + p.Len()
	}
	switch {
	case strField(n, "type") == "array" || n.Get("items") != nil:
		return 2
	case n.Get("type") != nil || n.Get("$ref") != nil:
		return 1
	}
	return 0
}

// unions 处理 anyOf：返回要保留的几支（只有 Gemini 模型、多于一支时才有）。
func (c *cleaner) unions(v *view, refDepth int) []*jsonv.Node {
	var rest []*jsonv.Node
	for _, u := range v.unions {
		if isNullSchema(u) {
			v.nullable = true
			continue
		}
		if u.Kind() == jsonv.KindObject {
			rest = append(rest, u)
		}
	}
	v.unions = nil
	switch {
	case len(rest) == 1:
		c.absorb(v, rest[0], refDepth)
		return nil
	case len(rest) > 1 && c.flatten:
		best := rest[0]
		for _, u := range rest[1:] {
			if strength(u) > strength(best) {
				best = u
			}
		}
		c.absorb(v, best, refDepth)
		return nil
	}
	return rest
}

// schema 写一个子 schema。
func (c *cleaner) schema(dst []byte, n *jsonv.Node, depth int) []byte {
	if n.Kind() != jsonv.KindObject || depth >= maxSchemaDepth {
		return append(dst, stringSchema...)
	}
	v := &view{}
	c.absorb(v, n, 0)
	keep := c.unions(v, 0)
	typ := v.typeName(len(keep) > 0)
	enum := v.enum()
	if enum != nil && hasNonString(enum) {
		typ = "string"
	}
	dst = append(dst, '{')
	dst, first := v.head(dst, typ, enum)
	switch typ {
	case "object":
		dst = c.objectProps(dst, v, first, depth)
		first = false
	case "array":
		dst = appendKey(dst, first, "items")
		dst = c.items(dst, v, depth)
		first = false
	}
	if len(keep) > 0 {
		dst = appendKey(dst, first, "anyOf")
		dst = append(dst, '[')
		for i, u := range keep {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = c.schema(dst, u, depth+1)
		}
		dst = append(dst, ']')
	}
	return append(dst, '}')
}

// enum 返回要写的 enum（不空的数组）：有 enum 用它，没有时用 const 当单值 enum；都没有返回 nil。
func (v *view) enum() *jsonv.Node {
	e := v.get("enum")
	if e == nil {
		if cv := v.get("const"); cv != nil {
			e = jsonv.NewArray([]*jsonv.Node{cv})
		}
	}
	if e == nil || e.Kind() != jsonv.KindArray || e.Len() == 0 {
		return nil
	}
	return e
}

// head 写 type、nullable、description、enum。返回 first：还一个键都没写。
func (v *view) head(dst []byte, typ string, enum *jsonv.Node) ([]byte, bool) {
	first := true
	if typ != "" {
		dst = appendKey(dst, true, "type")
		dst = jsonw.AppendQuoted(dst, strings.ToUpper(typ))
		first = false
	}
	if v.nullable {
		dst = appendKey(dst, first, "nullable")
		dst = append(dst, "true"...)
		first = false
	}
	if d := v.description(); d != nil {
		dst = appendKey(dst, first, "description")
		dst = append(dst, d...)
		first = false
	}
	if enum != nil {
		dst = appendKey(dst, first, "enum")
		dst = appendEnum(dst, enum)
		first = false
	}
	return dst, first
}

// typeName 定 type：小写；数组写法取第一个不是 null 的（有 null 记 nullable）；没写时推断。
// unions 为真（保留了几支 anyOf）而又没有属性时不推断，不写 type。
func (v *view) typeName(unions bool) string {
	if t := v.get("type"); t != nil && (t.Kind() == jsonv.KindString || t.Kind() == jsonv.KindArray) {
		s, null := explicitType(t)
		v.nullable = v.nullable || null
		return s
	}
	switch {
	case v.hasProps:
		return "object"
	case unions:
		return ""
	case v.get("items") != nil || v.get("prefixItems") != nil:
		return "array"
	case v.get("enum") != nil || v.get("const") != nil:
		return "string"
	}
	return "object"
}

// explicitType 读写了的 type（字符串或数组）：返回小写的类型名和有没有 null。只有 null 时算 string。
func explicitType(t *jsonv.Node) (string, bool) {
	if t.Kind() == jsonv.KindString {
		s := strings.ToLower(t.Str())
		if s == "null" {
			return "string", true
		}
		return s, false
	}
	s, null := "", false
	for i := range t.Len() {
		x := t.Index(i)
		if x.Kind() != jsonv.KindString {
			continue
		}
		if l := strings.ToLower(x.Str()); l == "null" {
			null = true
		} else if s == "" {
			s = l
		}
	}
	if s == "" {
		s = "string"
	}
	return s, null
}

// description 写说明：原来的说明加约束的提示，提示放在括号里，用逗号隔开。都没有返回 nil。
// 例子：{"description":"文件路径","minLength":1} → "文件路径 (minLength: 1)"。
func (v *view) description() []byte {
	d := v.get("description")
	for i, k := range v.keys {
		if hintKeys[k] {
			v.hints = append(v.hints, k+": "+hintValue(v.vals[i]))
		}
	}
	if len(v.hints) == 0 {
		if d == nil || d.Kind() != jsonv.KindString {
			return nil
		}
		return ir.StrOf(d).AppendJSON(nil)
	}
	var s string
	if d != nil && d.Kind() == jsonv.KindString && d.Str() != "" {
		s = d.Str() + " "
	}
	return jsonw.AppendQuoted(nil, s+"("+strings.Join(v.hints, ", ")+")")
}

// hintValue 写约束的值：字符串写文字本身，别的写紧凑的 JSON。
func hintValue(n *jsonv.Node) string {
	if n.Kind() == jsonv.KindString {
		return n.Str()
	}
	return string(n.AppendCompact(nil))
}

func hasNonString(enum *jsonv.Node) bool {
	for i := range enum.Len() {
		if enum.Index(i).Kind() != jsonv.KindString {
			return true
		}
	}
	return false
}

// appendEnum 写 enum，值都写成字符串：数字照原文，布尔写 true、false，null 写 "null"，对象数组写紧凑 JSON。
func appendEnum(dst []byte, enum *jsonv.Node) []byte {
	dst = append(dst, '[')
	for i := range enum.Len() {
		if i > 0 {
			dst = append(dst, ',')
		}
		x := enum.Index(i)
		switch x.Kind() {
		case jsonv.KindString:
			dst = ir.StrOf(x).AppendJSON(dst)
		case jsonv.KindNumber:
			dst = jsonw.AppendQuoted(dst, x.Num())
		case jsonv.KindBool:
			if x.Bool() {
				dst = append(dst, `"true"`...)
			} else {
				dst = append(dst, `"false"`...)
			}
		case jsonv.KindNull:
			dst = append(dst, `"null"`...)
		default:
			dst = jsonw.AppendQuoted(dst, string(x.AppendCompact(nil)))
		}
	}
	return append(dst, ']')
}

// objectProps 写 properties（按名字排好，10）、required；没有属性时都不写（7）。
func (c *cleaner) objectProps(dst []byte, v *view, first bool, depth int) []byte {
	if len(v.props) == 0 {
		return dst
	}
	props := slices.Clone(v.props)
	slices.SortStableFunc(props, func(a, b prop) int { return strings.Compare(a.name, b.name) })
	dst = appendKey(dst, first, "properties")
	dst = append(dst, '{')
	for i, p := range props {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(jsonw.AppendQuoted(dst, p.name), ':')
		dst = c.schema(dst, p.val, depth+1)
	}
	dst = append(dst, '}')
	n := 0
	for _, r := range v.req {
		if !v.hasProp(r) {
			continue
		}
		if n == 0 {
			dst = append(dst, `,"required":[`...)
		} else {
			dst = append(dst, ',')
		}
		n++
		dst = jsonw.AppendQuoted(dst, r)
	}
	if n > 0 {
		dst = append(dst, ']')
	}
	return dst
}

// items 写数组的 items：对象照常清洗；元组写法（数组）、prefixItems 取第一个；缺的、空对象、别的写 {"type":"string"}。
func (c *cleaner) items(dst []byte, v *view, depth int) []byte {
	it := v.get("items")
	if it == nil {
		it = v.get("prefixItems")
	}
	if it != nil && it.Kind() == jsonv.KindArray {
		if it.Len() == 0 {
			it = nil
		} else {
			it = it.Index(0)
		}
	}
	if it == nil || it.Kind() != jsonv.KindObject || it.Len() == 0 {
		return append(dst, stringSchema...)
	}
	return c.schema(dst, it, depth+1)
}

// strField 读对象 n 的字符串字段；没有或不是字符串返回 ""。
func strField(n *jsonv.Node, k string) string {
	if c := n.Get(k); c != nil && c.Kind() == jsonv.KindString {
		return c.Str()
	}
	return ""
}

// appendKey 写 `,"k":`；first 为真时不写逗号。k 是本包写死的键名，不用转义。
func appendKey(dst []byte, first bool, k string) []byte {
	if !first {
		dst = append(dst, ',')
	}
	dst = append(dst, '"')
	dst = append(dst, k...)
	return append(dst, '"', ':')
}
