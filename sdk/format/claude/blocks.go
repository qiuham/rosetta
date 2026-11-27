package claude

import (
	"encoding/json"
	"errors"
	"fmt"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// sigInfo 说明一个块是“只有签名的思考块”：dir、kind 指向目标块（设计稿 9.3）。
type sigInfo struct {
	sigOnly bool
	dir     string
	kind    string
	sig     json.RawMessage // 原签名（JSON 字符串原文），挂不上目标块时退回 Ext[claude]
}

// decoded 是解析出的一个块。
type decoded struct {
	ir.Block
	sigInfo
}

// decodeBlock 解析一个内容块。不认识的种类、中间格式表示不了的来源，变成 opaque 块。
func decodeBlock(v *jsonv.Node, where *at) (decoded, error) {
	f, err := asObj(v, where)
	if err != nil {
		return decoded{}, err
	}
	typ, _, err := f.str("type", where)
	if err != nil {
		return decoded{}, err
	}
	e := &extb{}
	var d decoded
	switch typ {
	case "text":
		d.Kind = ir.KindText
		d.Text, err = f.text("text", where)
		e.rest(&f, textKnown, "")
	case "thinking":
		d, err = decodeThinkingBlock(&f, where, e)
	case "redacted_thinking":
		d.Kind = ir.KindThinking
		e.shape("type", typ)
		e.restKnown(&f, "")
	case "image", "document":
		var ok bool
		if d.Block, ok = decodeMedia(typ, &f, e); !ok {
			return opaque(v), nil
		}
	case "tool_use":
		d.Kind = ir.KindToolUse
		d.ToolUse, err = decodeToolUse(&f, where)
		e.rest(&f, toolUseKnown, "")
	case "tool_result":
		d.Kind = ir.KindToolResult
		d.ToolResult, err = decodeToolResult(&f, where, e)
		e.rest(&f, resultKnown, "")
	default:
		return opaque(v), nil
	}
	if err != nil {
		return decoded{}, err
	}
	d.Ext = mergeExt(d.Ext, e.ext())
	return d, nil
}

// opaque 把整个块原样放进 Ext[claude].Known，种类记 opaque。
func opaque(v *jsonv.Node) decoded {
	e := &extb{}
	e.restKnown(&fields{n: v}, "")
	return decoded{Block: ir.Block{Kind: ir.KindOpaque, Ext: e.ext()}}
}

// decodeThinkingBlock 读 thinking 块和它的签名（docs/host.md 第八节）。
//   - rs1. 开头：拆包，放进 Ext[包里的格式]。包里有 dir 的是只有签名的块，由 attachSigOnly 挂到目标块上。
//   - 别的签名（真 Claude 签名、空串）：留在 Ext[claude].Known["signature"]。
//   - rs1. 开头但拆不开：回 400。
func decodeThinkingBlock(f *fields, where *at, e *extb) (decoded, error) {
	d := decoded{Block: ir.Block{Kind: ir.KindThinking}}
	var err error
	if d.Text, err = f.text("thinking", where); err != nil {
		return d, err
	}
	if sv := f.take("signature"); sv != nil {
		if sv.Kind() != jsonv.KindString {
			return d, fmt.Errorf("%s.signature 应该是字符串", where.String())
		}
		fm, p, err := ir.UnpackSig(sv.Str())
		switch {
		case errors.Is(err, ir.ErrNotPacked) || fm == llm.FormatClaude:
			e.known("signature", rawOf(sv))
		case err != nil:
			return d, fmt.Errorf("%s：思考块签名坏了（%v）", where.String(), err)
		default:
			d.Ext = ir.Ext{fm: {Known: p.Ext, Model: p.Model}}
			if p.Dir != "" {
				d.sigInfo = sigInfo{sigOnly: true, dir: p.Dir, kind: p.Kind, sig: rawOf(sv)}
			}
		}
	}
	e.restKnown(f, "")
	return d, nil
}

// attachSigOnly 把只有签名的思考块挂到它指的相邻块上，这个块本身不进中间格式。
// 方向或种类对不上的，签名退回 Ext[claude].Known["signature"]，当普通思考块留着：
// 发给别家上游时按“签名来自别家格式”丢掉并记进丢弃清单。
// sigs 和 bs 一样长，sigs[i].sigOnly 为真的是只有签名的块。
func attachSigOnly(bs []ir.Block, sigs []sigInfo) []ir.Block {
	used := make([]bool, len(bs))
	for i := range bs {
		s := &sigs[i]
		if !s.sigOnly {
			continue
		}
		t := i - 1
		if s.dir == "next" {
			t = i + 1
		}
		if (s.dir != "prev" && s.dir != "next") || t < 0 || t >= len(bs) ||
			sigs[t].sigOnly || string(bs[t].Kind) != s.kind {
			bs[i].Ext = ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"signature": s.sig}}}
			s.sigOnly = false
			continue
		}
		bs[t].Ext = mergeExt(bs[t].Ext, bs[i].Ext)
		used[i] = true
	}
	out := bs[:0]
	for i := range bs {
		if !used[i] {
			out = append(out, bs[i])
		}
	}
	return out
}

// decodeMedia 读 image、document 块。来源只认 base64、url、file 三种；别的（例如 text、content）返回 ok=false。
func decodeMedia(typ string, f *fields, e *extb) (ir.Block, bool) {
	sv := f.n.Get("source")
	if sv == nil || sv.Kind() != jsonv.KindObject {
		return ir.Block{}, false
	}
	src := fields{n: sv}
	m := &ir.Media{}
	var data *jsonv.Node
	switch src.n.Get("type").Str() {
	case "base64":
		data = src.take("data")
		if data != nil && data.Kind() != jsonv.KindString {
			return ir.Block{}, false
		}
	case "url":
		if !src.strInto("url", &m.URL) {
			return ir.Block{}, false
		}
	case "file":
		if !src.strInto("file_id", &m.FileID) {
			return ir.Block{}, false
		}
	default:
		return ir.Block{}, false
	}
	src.mark("type")
	if !src.strInto("media_type", &m.MediaType) {
		return ir.Block{}, false
	}
	m.Data = ir.StrOf(data)
	f.mark("source")
	e.rest(&src, nil, "source.")
	e.rest(f, mediaKnown, "")
	kind := ir.KindImage
	if typ == "document" {
		kind = ir.KindDocument
	}
	return ir.Block{Kind: kind, Media: m}, true
}

// strInto 取走一个字符串字段写进 p。不是字符串时返回 false；没有或 null 时 p 不变。
func (f *fields) strInto(k string, p *string) bool {
	s, _, err := f.str(k, nil)
	if err != nil {
		return false
	}
	*p = s
	return true
}

func decodeToolUse(f *fields, where *at) (*ir.ToolUse, error) {
	u := &ir.ToolUse{}
	var err error
	if u.ID, _, err = f.str("id", where); err != nil {
		return nil, err
	}
	if u.Name, _, err = f.str("name", where); err != nil {
		return nil, err
	}
	if in := f.take("input"); in != nil {
		u.Input = rawOf(in)
	}
	return u, nil
}

// decodeToolResult 读 tool_result。content 是字符串时变成一个 text 块，写法记进 Shape["content"]。
func decodeToolResult(f *fields, where *at, e *extb) (*ir.ToolResult, error) {
	t := &ir.ToolResult{}
	var err error
	if t.ToolUseID, _, err = f.str("tool_use_id", where); err != nil {
		return nil, err
	}
	isErr, ok, err := f.boolField("is_error", where)
	if err != nil {
		return nil, err
	}
	t.IsError = isErr
	if ok && !isErr {
		e.shape("is_error", "false")
	}
	if cv := f.take("content"); cv != nil {
		cw := at{up: where, name: "content"}
		if t.Content, err = decodeContent(cv, &cw, e, "content"); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// mergeExt 把 b 并进 a（同一格式按字段合并，b 优先），返回结果。a 可以是 nil。
func mergeExt(a, b ir.Ext) ir.Ext {
	if len(b) == 0 {
		return a
	}
	if a == nil {
		return b
	}
	for fm, d := range b {
		cur := a[fm]
		cur.Known = mergeMap(cur.Known, d.Known)
		cur.Unknown = mergeMap(cur.Unknown, d.Unknown)
		cur.Shape = mergeMap(cur.Shape, d.Shape)
		if d.Model != "" {
			cur.Model = d.Model
		}
		a[fm] = cur
	}
	return a
}

func mergeMap[V any](a, b map[string]V) map[string]V {
	if len(b) == 0 {
		return a
	}
	if a == nil {
		return b
	}
	for k, v := range b {
		a[k] = v
	}
	return a
}
