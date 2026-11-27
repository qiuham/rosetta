package responses

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/schema"
)

// tools 写 tools、tool_choice、parallel_tool_calls。没有函数工具时只写 parallel_tool_calls。
// 一个工具写成 {"type":"function","name","description"（空的不写）,"strict":false,"parameters"}；strict 照 CPA。
func (e *Encoder) tools() {
	n := 0
	for i, t := range e.Req.Tools {
		path := At("tools", i)
		if t.Kind == ir.ToolOpaque && OwnOpaque(t.Ext) {
			n = e.toolSep(n)
			e.B = AppendOpaque(e.B, t.Ext[e.Format()].Known)
			continue
		}
		if t.Kind != ir.ToolFunction {
			e.Drop(path.String(), "delete", "tool."+string(t.Kind), "responses 格式不认识这种工具")
			continue
		}
		e.DropExt(path, t.Ext)
		n = e.toolSep(n)
		e.B = append(e.B, `{"type":"function"`...)
		e.B = AppendStr(e.B, "name", e.ToolName(t.Name))
		if !t.Description.IsEmpty() {
			e.B = AppendKey(e.B, false, "description")
			e.B = t.Description.AppendJSON(e.B)
		}
		e.B = append(e.B, `,"strict":false,"parameters":`...)
		e.B = append(e.B, NormalizeSchema(t.Schema)...)
		e.B = append(e.B, '}')
	}
	if n > 0 {
		e.B = append(e.B, ']')
		e.B = AppendKey(e.B, false, "tool_choice")
		e.B = e.ToolChoice(e.B)
	}
	parallel := true
	if e.Req.ParallelTools != nil {
		parallel = *e.Req.ParallelTools
	}
	e.B = AppendKey(e.B, false, "parallel_tool_calls")
	e.B = AppendBool(e.B, parallel)
}

// toolSep 写第 n 个工具前的分隔（第一个写 ,"tools":[），返回 n+1。
func (e *Encoder) toolSep(n int) int {
	if n == 0 {
		e.B = append(e.B, `,"tools":[`...)
	} else {
		e.B = append(e.B, ',')
	}
	return n + 1
}

// toolChoice 照 CPA convertClaudeToolChoiceToCodex：auto → "auto"，any → "required"，none → "none"，
// 指定工具 → {"name":短名,"type":"function"}（键按名字排，和改写前一样）。
func (e *Encoder) ToolChoice(dst []byte) []byte {
	tc := e.Req.ToolChoice
	switch tc.Mode {
	case "any":
		return append(dst, `"required"`...)
	case "none":
		return append(dst, `"none"`...)
	case "tool":
		if tc.Name != "" {
			dst = append(dst, `{"name":`...)
			dst = jsonw.AppendQuoted(dst, e.ToolName(tc.Name))
			return append(dst, `,"type":"function"}`...)
		}
	}
	return append(dst, `"auto"`...)
}

// schemas 是工具 schema 整理结果的缓存。
var schemas = schema.NewCache()

// emptySchema 是没有参数的工具用的 schema。
var emptySchema = json.RawMessage(`{"type":"object","properties":{}}`)

// normalizeSchema 照 CPA normalizeToolParameters 整理工具参数的 schema：
//  1. 空的、不是 JSON 对象的，换成 emptySchema。
//  2. 各层的 $schema、$id 删掉（推断 Codex 后端不收）；再照 CPA stripIncompatiblePatterns（tool_schema.go 596-664，
//     #7690、#6579）删 Codex 后端不收的三样：uniqueItems；超出 int64 的 minimum、maximum、exclusiveMinimum、
//     exclusiveMaximum（后端回 500）；含 \p{…}、\P{…}、\0 的 pattern，和 patternProperties 里这样写的键。
//  3. 顶层没有 type 时补 object；type 是 object 时补空的 properties。
//  4. 写成规范的紧凑 JSON（jsonv.Node.AppendCompact）：去掉空白；重复键只留最后一个；
//     坏的 UTF-8、落单的代理对换成 U+FFFD。改前用 encoding/json 写，结果也是这样（docs/host.md 17.8）。
//
// 结果按原文缓存（llm/schema.Cache）：同一个客户端每次请求带的工具定义一样，命中时只花一次哈希、一次比较。
// 原文本来就规范、又不用改的，返回 raw 本身（不复制）；要改的保留客户端的键顺序，补的键加在最后。返回值不可变。
func NormalizeSchema(raw json.RawMessage) json.RawMessage {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '{' {
		return emptySchema
	}
	return schemas.Do(t, normalizeSlow)
}

// topOK 报告顶层不用补：有 type（不是 null、空串）；type 含 object 时有 properties（不是 null）。
func topOK(root *jsonv.Node) bool {
	t := root.Get("type")
	if t == nil || t.Kind() == jsonv.KindNull || (t.Kind() == jsonv.KindString && t.Str() == "") {
		return false
	}
	if !isObjectType(t) {
		return true
	}
	p := root.Get("properties")
	return p != nil && p.Kind() != jsonv.KindNull
}

// normalizeSlow 真的整理一遍。same 为真表示结果和 raw 逐字节相同，原样用 raw。
func normalizeSlow(raw []byte) (out []byte, same bool) {
	root, err := jsonv.Parse(raw)
	if err != nil || root.Kind() != jsonv.KindObject {
		return emptySchema, false
	}
	if topOK(root) && !mayNeedClean(raw) && root.IsCompact() {
		return nil, true
	}
	if !topOK(root) || mayNeedClean(raw) {
		root = fixSchema(root)
	}
	out = root.AppendCompact(make([]byte, 0, len(raw)+32))
	if bytes.Equal(out, raw) {
		return nil, true
	}
	return out, false
}

// fixSchema 按 cleanSchema 删各层不收的键，顶层补 type、properties。没改的子树返回原节点。
func fixSchema(root *jsonv.Node) *jsonv.Node {
	root = cleanSchema(root)
	if t := root.Get("type"); t == nil || t.Kind() == jsonv.KindNull || (t.Kind() == jsonv.KindString && t.Str() == "") {
		root = root.SetKey("type", jsonv.NewString("object"))
	}
	if isObjectType(root.Get("type")) {
		if p := root.Get("properties"); p == nil || p.Kind() == jsonv.KindNull {
			root = root.SetKey("properties", jsonv.NewObject(nil, nil))
		}
	}
	return root
}

// mayNeedClean 报告原文里可能有 cleanSchema 要删的东西：$schema、$id 键（键名可能带转义，例如 \u0024id，
// 所以带转义的 "$ 开头的键、\u0024 也算可能），uniqueItems，数值边界（照 CPA 的预检看 inimum、aximum），
// pattern 里的 \p{、\P{、\0（原文里是 \\p{ 等），带 \u 转义的键名。算多了只是多走一遍 cleanSchema，结果不变。
func mayNeedClean(raw []byte) bool {
	return bytes.Contains(raw, []byte(`"$schema"`)) || bytes.Contains(raw, []byte(`"$id"`)) || bytes.Contains(raw, []byte(`\u`)) ||
		bytes.Contains(raw, []byte(`uniqueItems`)) || bytes.Contains(raw, []byte(`inimum`)) || bytes.Contains(raw, []byte(`aximum`)) ||
		bytes.Contains(raw, []byte(`\\p{`)) || bytes.Contains(raw, []byte(`\\P{`)) || bytes.Contains(raw, []byte(`\\0`))
}

func isObjectType(t *jsonv.Node) bool {
	switch t.Kind() {
	case jsonv.KindString:
		return t.Str() == "object"
	case jsonv.KindArray:
		for i := range t.Len() {
			if x := t.Index(i); x.Kind() == jsonv.KindString && x.Str() == "object" {
				return true
			}
		}
	}
	return false
}

// nameMaps 是 schema 里“键是名字、值是子 schema”的关键字，里面的键不当关键字删。
var nameMaps = map[string]bool{
	"properties": true, "patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true,
}

// numericBounds 是 Codex 后端遇到超出 int64 的整数就回 500 的关键字（CPA codexNumericBoundKeywords，tool_schema.go 28-33）。
var numericBounds = [...]string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum"}

// cleanSchema 递归删 $schema、$id、uniqueItems、超出 int64 的数值边界、Codex 不认的 pattern（见 normalizeSchema 第 2 条）。
// 没改的子树返回原节点（写出时直接复制原文）。
func cleanSchema(n *jsonv.Node) *jsonv.Node {
	switch n.Kind() {
	case jsonv.KindObject:
		n = dropKeys(n)
		var changed map[int]*jsonv.Node
		for i := range n.Len() {
			sub := n.Index(i)
			var out *jsonv.Node
			if nameMaps[n.Key(i)] {
				if sub.Kind() == jsonv.KindObject {
					out = stripEach(sub)
				} else {
					out = sub // 改写前只认对象，别的原样
				}
			} else {
				out = cleanSchema(sub)
			}
			if out != sub {
				if changed == nil {
					changed = map[int]*jsonv.Node{}
				}
				changed[i] = out
			}
		}
		return n.SetIndexes(changed)
	case jsonv.KindArray:
		return stripEach(n)
	}
	return n
}

// dropKeys 删一个 schema 对象这一层不收的键（不往下走）：$schema、$id、uniqueItems、Codex 不认的 pattern、
// 超出 int64 的数值边界、patternProperties 里 Codex 不认的键。
func dropKeys(n *jsonv.Node) *jsonv.Node {
	n = n.DelKey("$schema").DelKey("$id").DelKey("uniqueItems")
	if p := n.Get("pattern"); p != nil && p.Kind() == jsonv.KindString && badPattern(p.Str()) {
		n = n.DelKey("pattern")
	}
	for _, k := range numericBounds {
		if b := n.Get(k); b != nil && b.Kind() == jsonv.KindNumber && outOfInt64(b.Num()) {
			n = n.DelKey(k)
		}
	}
	if pp := n.Get("patternProperties"); pp != nil && pp.Kind() == jsonv.KindObject {
		keep := pp
		for i := range pp.Len() {
			if k := pp.Key(i); badPattern(k) {
				keep = keep.DelKey(k)
			}
		}
		if keep != pp {
			n = n.SetKey("patternProperties", keep)
		}
	}
	return n
}

// badPattern 报告正则里有 Codex 不认的写法：\p{…}、\P{…}（Unicode 属性）、\0。转义的反斜杠（\\）跳过。
// 照 CPA util.HasUnsupportedUnicodePropertyEscape（internal/util/claude_schema.go 142-160）。
func badPattern(p string) bool {
	for i := 0; i < len(p); i++ {
		if p[i] != '\\' {
			continue
		}
		if i+1 >= len(p) {
			break
		}
		next := p[i+1]
		if (next == 'p' || next == 'P') && i+2 < len(p) && p[i+2] == '{' || next == '0' {
			return true
		}
		i++
	}
	return false
}

// outOfInt64 报告数值文字是整数、而且超出 int64。小数（有非零的小数部分）不算。照 CPA isNumericBoundOutOfInt64
// （tool_schema.go 510-594）：按有效数字和指数算，不转成浮点数。
func outOfInt64(raw string) bool {
	if !strings.ContainsAny(raw, ".eE") {
		_, err := strconv.ParseInt(raw, 10, 64)
		return errors.Is(err, strconv.ErrRange)
	}
	s, neg := raw, false
	if strings.HasPrefix(s, "-") {
		s, neg = s[1:], true
	}
	mant, exp := s, int64(0)
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mant = s[:i]
		e, err := strconv.ParseInt(strings.TrimPrefix(s[i+1:], "+"), 10, 64)
		if err != nil {
			return errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(s[i+1:], "-") && strings.Trim(mant, "0.") != ""
		}
		exp = e
	}
	intPart, frac, _ := strings.Cut(mant, ".")
	sig := strings.TrimLeft(intPart+frac, "0")
	switch {
	case sig == "" || exp < -int64(len(raw)):
		return false
	case exp > int64(len(raw))+20:
		return true
	}
	trimmed := strings.TrimRight(sig, "0")
	eff := exp - int64(len(frac)) + int64(len(sig)-len(trimmed))
	switch {
	case eff < 0:
		return false
	case eff > 19 || int64(len(trimmed))+eff > 19:
		return true
	}
	v := trimmed + strings.Repeat("0", int(eff))
	if neg {
		v = "-" + v
	}
	_, err := strconv.ParseInt(v, 10, 64)
	return errors.Is(err, strconv.ErrRange)
}

// stripEach 对数组的每个元素、或“名字 → 子 schema”对象的每个值做 cleanSchema。
// 对象是 nameMaps 的值时，它自己的键是名字，不删。
func stripEach(n *jsonv.Node) *jsonv.Node {
	if n.Kind() != jsonv.KindObject && n.Kind() != jsonv.KindArray {
		return n
	}
	var changed map[int]*jsonv.Node
	for i := range n.Len() {
		sub := n.Index(i)
		if out := cleanSchema(sub); out != sub {
			if changed == nil {
				changed = map[int]*jsonv.Node{}
			}
			changed[i] = out
		}
	}
	return n.SetIndexes(changed)
}
