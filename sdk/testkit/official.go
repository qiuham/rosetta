package testkit

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
)

// 第四关“对照官方报文”（设计稿 7.4）：同样的对话内容，让转换器生成请求，经核心真正的传输写到本机套接字，
// 拿线上的字节和官方抓包比。比线上字节，不比转换器交出的结构。
//
// 比的东西：请求行；长度方式（Content-Length 还是分块）；请求头的名字、顺序、大小写，重复头逐条比；请求头的值；
// 请求体（按 Content-Encoding 解码后）的字段有没有、缺省和 null 分开、值的类型、对象键的顺序、数组的长度和顺序、值。
// WebSocket 时“请求头”是握手的头，“请求体”是客户端发的每条消息（Frames，一条一条比，路径照请求体写 body.…）。
// HTTP/2 时头名一律小写、顺序由 x/net/http2 定（11-24 用户定不做 HTTP/2 指纹），按 Rules.UnorderedHeaders 只比名字和值。
// 允许清单（Allow）里的叶子值不比值，只比形状（Shape）；允许清单里的字符串值还要“同报文内一致”：
// 官方报文里相等的几个值，我们的也要相等，官方不等的，我们的也不等。

// Wire 是线上的一个请求。
type Wire struct {
	Line    string         // 请求行，例："POST /backend-api/codex/responses HTTP/1.1"
	Header  convert.Header // 照线上的顺序和大小写，重复头逐条
	Chunked bool           // 用分块传输
	Body    []byte         // 解码后的请求体（去掉分块、按 Content-Encoding 解码）
	Frames  [][]byte       // WebSocket：握手以后客户端发的消息，按顺序（解压后）
	Conn    *Conn          // 连接层（Official 发的才有）：ClientHello、谈成的 ALPN、HTTP/2 的前几帧
}

// ParseHeaderFile 解析样本里的头文件：第一行是请求行，之后一行一个头（照原始顺序和大小写）；冒号开头的行
// （抓包工具记的 HTTP/2 伪头，例 ":authority/host: chatgpt.com"）跳过。
func ParseHeaderFile(raw []byte) (*Wire, error) {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n"), "\n")
	w := &Wire{Line: strings.TrimSpace(lines[0])}
	for _, l := range lines[1:] {
		if l == "" || strings.HasPrefix(l, ":") {
			continue
		}
		name, value, ok := strings.Cut(l, ":")
		if !ok {
			return nil, fmt.Errorf("头文件一行没有冒号：%d 字节", len(l))
		}
		w.Header = append(w.Header, convert.Field{Name: name, Value: strings.TrimLeft(value, " \t")})
	}
	return w, nil
}

// Decoder 按 Content-Encoding 的值解码请求体。
type Decoder func(encoding string, b []byte) ([]byte, error)

// ParseWire 解析一个 HTTP/1.1 请求的原始字节。
func ParseWire(raw []byte, dec Decoder) (*Wire, error) {
	head, body, ok := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !ok {
		return nil, errors.New("没有空行：不是完整的 HTTP/1.1 请求")
	}
	lines := strings.Split(string(head), "\r\n")
	w := &Wire{Line: lines[0]}
	for _, l := range lines[1:] {
		name, value, ok := strings.Cut(l, ":")
		if !ok {
			return nil, fmt.Errorf("请求头一行没有冒号：第 %d 行", len(w.Header)+2)
		}
		w.Header = append(w.Header, convert.Field{Name: name, Value: strings.TrimLeft(value, " \t")})
	}
	if strings.EqualFold(w.Header.Get("Transfer-Encoding"), "chunked") {
		w.Chunked = true
		b, err := unchunk(body)
		if err != nil {
			return nil, err
		}
		body = b
	}
	if enc := w.Header.Get("Content-Encoding"); enc != "" && len(body) > 0 {
		if dec == nil {
			return nil, fmt.Errorf("请求体是 %s 编码，没给解码器", enc)
		}
		b, err := dec(enc, body)
		if err != nil {
			return nil, fmt.Errorf("解码请求体（%s）：%w", enc, err)
		}
		body = b
	}
	w.Body = body
	return w, nil
}

func unchunk(b []byte) ([]byte, error) {
	var out []byte
	br := bufio.NewReader(bytes.NewReader(b))
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			return nil, errors.New("分块的请求体不完整")
		}
		n, err := strconv.ParseInt(strings.TrimSpace(strings.SplitN(l, ";", 2)[0]), 16, 64)
		if err != nil {
			return nil, errors.New("分块长度不对")
		}
		if n == 0 {
			return out, nil
		}
		chunk := make([]byte, n+2)
		if _, err := io.ReadFull(br, chunk); err != nil {
			return nil, errors.New("分块的请求体不完整")
		}
		out = append(out, chunk[:n]...)
	}
}

// Allow 是允许清单的一行：路径 + 原因。
//
// 路径的写法：请求头 "header.<名字>"（名字不分大小写）；请求体 "body.<键>.<键>[下标]"，下标可以写 [*]；
// 值是 JSON 文字的字符串（Rules.JSONStrings）往里走用 "#"，例："header.x-codex-turn-metadata#turn_id"。
// 路径必须指到叶子值（字符串、数字、布尔、null），指到对象或数组算允许清单写错。
type Allow struct {
	Path   string `yaml:"path"`
	Reason string `yaml:"reason"`
	// Compare 是这一行怎么比：空（默认）比形状；"type" 只比类型（值本来就会不同、形状也不固定的，例：长度、采集机器的信息）；
	// "json" 是字符串里的 JSON 按内容比（空白、写法可以不同，例：工具参数被客户端重新写过）。
	Compare string `yaml:"compare"`
}

// LoadAllow 读允许清单（YAML 列表，一行一条 {path, reason}）。每行都要有原因；同一路径不许写两次。
func LoadAllow(b []byte) ([]Allow, error) {
	var out []Allow
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(&out); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	seen := map[string]bool{}
	for i, a := range out {
		switch {
		case strings.TrimSpace(a.Path) == "":
			return nil, fmt.Errorf("第 %d 行没写 path", i+1)
		case strings.TrimSpace(a.Reason) == "":
			return nil, fmt.Errorf("%s 没写原因", a.Path)
		case seen[a.Path]:
			return nil, fmt.Errorf("%s 写了两次", a.Path)
		case a.Compare != "" && a.Compare != "type" && a.Compare != "json":
			return nil, fmt.Errorf("%s 的 compare 只能是 type、json 或不写", a.Path)
		case a.Path == "header" || a.Path == "body" || a.Path == "line" || a.Path == "length":
			return nil, fmt.Errorf("%s 是整段，允许清单只许叶子值", a.Path)
		}
		seen[a.Path] = true
	}
	return out, nil
}

// Rules 是一次对照的规矩。
type Rules struct {
	Allow []Allow
	// JSONStrings 是值为 JSON 文字的字符串（路径写法同 Allow）：解开以后按 JSON 比，路径用 "#" 往里走。
	JSONStrings []string
	// Unordered 是官方客户端自己就不定键顺序的对象（例：Rust 的 HashMap 写出的对象，每次顺序不同）：只比键的集合，不比顺序。
	Unordered []string
	// ShapeOnly 为真时叶子值只比类型（不比值、不比形状）：“选项只改值不改结构”的测试用。
	ShapeOnly bool
	// UnorderedHeaders 为真时请求头不比顺序，只比名字（小写）和值（HTTP/2：Go 的实现按映射遍历写头，顺序每次不同）。
	UnorderedHeaders bool
	// SkipHeaders 是官方有、我们有意不发的头（名字不分大小写）：比之前先从官方的头里去掉。每一个都要在测试和报告里写理由。
	SkipHeaders []string
}

// Diff 是一处差异。只报路径和差异的种类，不打印内容（私有样本不外泄）。
type Diff struct {
	Path string
	Kind string // 例："缺少"、"多出"、"类型不同"、"值不同"、"顺序不同"、"形状不同"、"同报文内不一致"
}

func (d Diff) String() string { return d.Path + "：" + d.Kind }

// Compare 拿我们的请求 ours 和官方的 official 比，返回允许清单外的差异；允许清单写错（指到整段、没用上）也报成差异。
func Compare(official, ours *Wire, r Rules) []Diff {
	c := &cmp{r: r, used: map[string]bool{}}
	c.line(official.Line, ours.Line)
	if official.Chunked != ours.Chunked {
		c.add("length", "长度方式不同")
	}
	oh := official.Header
	for _, k := range r.SkipHeaders {
		oh = without(oh, k)
	}
	if r.UnorderedHeaders {
		oh, wh := SortedLower(oh), SortedLower(ours.Header)
		c.headerSet(oh, wh)
		c.headerValues(oh, wh)
	} else {
		c.headers(oh, ours.Header)
	}
	c.body("body", official.Body, ours.Body)
	if len(official.Frames) != len(ours.Frames) {
		c.add("frames", fmt.Sprintf("消息条数不同（官方 %d，我们 %d）", len(official.Frames), len(ours.Frames)))
	}
	for i := range min(len(official.Frames), len(ours.Frames)) {
		c.prefix = fmt.Sprintf("frame%d:", i)
		c.body("body", official.Frames[i], ours.Frames[i])
	}
	c.prefix = ""
	c.consistency()
	if !r.ShapeOnly {
		for _, a := range r.Allow {
			if !c.used[a.Path] && !strings.HasPrefix(a.Path, "conn.") { // conn. 的行归 CompareConn
				c.add(a.Path, "允许清单这一行没用上")
			}
		}
	}
	return c.diffs
}

// body 比一个请求体（或一条消息）：都是 JSON 时逐项比，否则逐字节比。
func (c *cmp) body(path string, o, w []byte) {
	ob, err1 := jsonv.Parse(o)
	wb, err2 := jsonv.Parse(w)
	switch {
	case len(o) == 0 && len(w) == 0:
	case err1 != nil || err2 != nil:
		if !bytes.Equal(o, w) {
			c.add(path, "值不同")
		}
	default:
		c.node(path, ob, wb)
	}
}

func without(h convert.Header, name string) convert.Header {
	var out convert.Header
	for _, f := range h {
		if !strings.EqualFold(f.Name, name) {
			out = append(out, f)
		}
	}
	return out
}

// SortedLower 是头名换成小写、按名字排好（同名的保持原来的先后）的副本。
func SortedLower(h convert.Header) convert.Header {
	out := make(convert.Header, len(h))
	for i, f := range h {
		out[i] = convert.Field{Name: strings.ToLower(f.Name), Value: f.Value}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// headerSet 不比顺序时比头名：官方有我们没有的报缺少，我们多的报多出（按名字，重复头按个数）。
func (c *cmp) headerSet(off, ours convert.Header) {
	cnt := map[string]int{}
	for _, f := range off {
		cnt[f.Name]++
	}
	for _, f := range ours {
		cnt[f.Name]--
	}
	names := make([]string, 0, len(cnt))
	for k := range cnt {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		switch n := cnt[k]; {
		case n > 0:
			c.add("header."+k, "缺少")
		case n < 0:
			c.add("header."+k, "多出")
		}
	}
}

type leaf struct {
	path      string
	off, ours string
}

type cmp struct {
	r      Rules
	diffs  []Diff
	used   map[string]bool
	leaves []leaf // 允许清单里的字符串叶子：查同报文内一致
	prefix string // 报差异时路径前面加的（WebSocket 的第几条消息，例 "frame1:"）
}

func (c *cmp) add(path, kind string) {
	c.diffs = append(c.diffs, Diff{Path: c.prefix + path, Kind: kind})
}

func (c *cmp) line(off, ours string) {
	if off == "" && ours == "" { // 两边都是留着的连接上的消息（没握手）：没有请求行
		return
	}
	of, wf := strings.Fields(off), strings.Fields(ours)
	if len(of) != 3 || len(wf) != 3 {
		c.add("line", "请求行写法不对")
		return
	}
	for i, n := range []string{"method", "target", "proto"} {
		if of[i] != wf[i] {
			c.add("line."+n, "值不同")
		}
	}
}

// allowed 找 path 命中的允许清单行；没有时返回空串。
func (c *cmp) allowed(path string) string {
	if a := c.allow(path); a != nil {
		return a.Path
	}
	return ""
}

func (c *cmp) allow(path string) *Allow {
	for i, a := range c.r.Allow {
		if matchPath(a.Path, path) {
			return &c.r.Allow[i]
		}
	}
	return nil
}

func (c *cmp) in(list []string, path string) bool {
	for _, p := range list {
		if matchPath(p, path) {
			return true
		}
	}
	return false
}

// matchPath：模式里的 [*] 匹配任何下标，请求头名字不分大小写。
func matchPath(pattern, path string) bool {
	if pattern == path {
		return true
	}
	if strings.HasPrefix(pattern, "header.") && strings.HasPrefix(path, "header.") && strings.EqualFold(pattern, path) {
		return true
	}
	for {
		i := strings.Index(pattern, "[*]")
		if i < 0 {
			return pattern == path || (strings.HasPrefix(pattern, "header.") && strings.EqualFold(pattern, path))
		}
		if len(path) < i || path[:i] != pattern[:i] || i >= len(path) || path[i] != '[' {
			return false
		}
		j := strings.IndexByte(path[i:], ']')
		if j < 0 {
			return false
		}
		pattern, path = pattern[i+3:], path[i+j+1:]
	}
}

// headers 比请求头：名字的顺序和大小写逐个比，重复头逐条比，再逐条比值。
func (c *cmp) headers(off, ours convert.Header) {
	c.headerOrder(off, ours)
	c.headerValues(off, ours)
}

// headerOrder 逐个比头名的顺序和大小写。
func (c *cmp) headerOrder(off, ours convert.Header) {
	n := max(len(off), len(ours))
	for i := range n {
		switch {
		case i >= len(off):
			c.add(fmt.Sprintf("header[%d]", i), "多出")
		case i >= len(ours):
			c.add(fmt.Sprintf("header[%d]", i), "缺少")
		case off[i].Name != ours[i].Name:
			if strings.EqualFold(off[i].Name, ours[i].Name) {
				c.add(fmt.Sprintf("header[%d]", i), "名字大小写不同")
			} else {
				c.add(fmt.Sprintf("header[%d]", i), "名字或顺序不同")
			}
		}
	}
}

// headerValues 逐条比头的值（按名字对上，重复头按第几个对上）。
func (c *cmp) headerValues(off, ours convert.Header) {
	seen := map[string]int{}
	for _, f := range off {
		k := strings.ToLower(f.Name)
		idx := seen[k]
		seen[k]++
		path := "header." + k
		if countHeader(off, k) > 1 {
			path = fmt.Sprintf("header.%s[%d]", k, idx)
		}
		w, ok := nthHeader(ours, k, idx)
		if !ok {
			continue // 名字已经报过
		}
		if c.in(c.r.JSONStrings, path) {
			on, e1 := jsonv.Parse([]byte(f.Value))
			wn, e2 := jsonv.Parse([]byte(w))
			if e1 == nil && e2 == nil {
				c.node(path+"#", on, wn)
				continue
			}
		}
		c.scalar(path, jsonv.NewString(f.Value), jsonv.NewString(w))
	}
}

func countHeader(h convert.Header, lower string) int {
	n := 0
	for _, f := range h {
		if strings.ToLower(f.Name) == lower {
			n++
		}
	}
	return n
}

// nthHeader 是第 idx 个同名（不分大小写）头的值。
func nthHeader(h convert.Header, lower string, idx int) (string, bool) {
	for _, f := range h {
		if strings.ToLower(f.Name) == lower {
			if idx == 0 {
				return f.Value, true
			}
			idx--
		}
	}
	return "", false
}

// node 递归比两个 JSON 值。
func (c *cmp) node(path string, o, w *jsonv.Node) {
	if o.Kind() != w.Kind() {
		c.add(path, "类型不同")
		return
	}
	switch o.Kind() {
	case jsonv.KindObject:
		if a := c.allowed(path); a != "" {
			c.add(path, "允许清单指到了整段（只许叶子值）")
			c.used[a] = true
		}
		c.object(path, o, w)
	case jsonv.KindArray:
		if a := c.allowed(path); a != "" {
			c.add(path, "允许清单指到了整段（只许叶子值）")
			c.used[a] = true
		}
		if o.Len() != w.Len() {
			c.add(path, fmt.Sprintf("数组长度不同（官方 %d，我们 %d）", o.Len(), w.Len()))
		}
		for i := range min(o.Len(), w.Len()) {
			c.node(fmt.Sprintf("%s[%d]", path, i), o.Index(i), w.Index(i))
		}
	default:
		if o.Kind() == jsonv.KindString && c.in(c.r.JSONStrings, path) {
			on, e1 := jsonv.Parse([]byte(o.Str()))
			wn, e2 := jsonv.Parse([]byte(w.Str()))
			if e1 == nil && e2 == nil {
				c.node(path+"#", on, wn)
				return
			}
		}
		c.scalar(path, o, w)
	}
}

// child 是对象 path 下键 k 的路径（JSON 文字里的第一层用 "#k"）。
func child(path, k string) string {
	if strings.HasSuffix(path, "#") {
		return path + k
	}
	return path + "." + k
}

func (c *cmp) object(path string, o, w *jsonv.Node) {
	okeys, wkeys := keysOf(o), keysOf(w)
	for _, k := range okeys {
		if w.Lookup(k) < 0 {
			c.add(child(path, k), "缺少")
		}
	}
	for _, k := range wkeys {
		if o.Lookup(k) < 0 {
			c.add(child(path, k), "多出")
		}
	}
	if !c.in(c.r.Unordered, path) {
		var oc, wc []string // 两边都有的键，各自的顺序
		for _, k := range okeys {
			if w.Lookup(k) >= 0 {
				oc = append(oc, k)
			}
		}
		for _, k := range wkeys {
			if o.Lookup(k) >= 0 {
				wc = append(wc, k)
			}
		}
		if strings.Join(oc, "\x00") != strings.Join(wc, "\x00") {
			c.add(path, "键的顺序不同")
		}
	}
	for _, k := range okeys {
		if wv := w.Get(k); wv != nil {
			c.node(child(path, k), o.Get(k), wv)
		}
	}
}

func keysOf(n *jsonv.Node) []string {
	out := make([]string, n.Len())
	for i := range out {
		out[i] = n.Key(i)
	}
	return out
}

// scalar 比叶子值：在允许清单里只比形状（字符串还记下来查同报文内一致），否则比值。
func (c *cmp) scalar(path string, o, w *jsonv.Node) {
	if o.Kind() != w.Kind() {
		c.add(path, "类型不同")
		return
	}
	a := c.allow(path)
	if a != nil {
		c.used[a.Path] = true
	}
	if a == nil && !c.r.ShapeOnly {
		if !o.Equal(w) {
			c.add(path, "值不同")
		}
		return
	}
	if a != nil && a.Compare == "json" {
		if !sameJSONText(o, w) {
			c.add(path, "JSON 内容不同")
		}
		return
	}
	c.shape(path, o, w, a)
}

// shape 是允许清单里的叶子（或 ShapeOnly）：比形状（compare: type 只比类型）；字符串记下来查同报文内一致。
func (c *cmp) shape(path string, o, w *jsonv.Node, a *Allow) {
	typeOnly := a != nil && a.Compare == "type"
	if !c.r.ShapeOnly && !typeOnly && Shape(o) != Shape(w) {
		c.add(path, "形状不同")
	}
	if o.Kind() == jsonv.KindString && a != nil && !typeOnly {
		c.leaves = append(c.leaves, leaf{path: c.prefix + path, off: o.Str(), ours: w.Str()})
	}
}

// sameJSONText 报告两个字符串里的 JSON 内容相同（空白、写法可以不同）。
func sameJSONText(o, w *jsonv.Node) bool {
	on, e1 := jsonv.Parse([]byte(o.Str()))
	wn, e2 := jsonv.Parse([]byte(w.Str()))
	return e1 == nil && e2 == nil && on.Equal(wn)
}

// consistency 查同报文内一致：允许清单里的字符串值，官方相等的我们也相等，官方不等的我们也不等。
func (c *cmp) consistency() {
	for i := range c.leaves {
		for j := i + 1; j < len(c.leaves); j++ {
			a, b := c.leaves[i], c.leaves[j]
			if (a.off == b.off) != (a.ours == b.ours) {
				c.add(a.path+" 和 "+b.path, "同报文内不一致")
			}
		}
	}
}

// Shape 是一个叶子值的形状：字符串里每个十六进制字符换成 h，别的字符照留（例：uuid → "hhhhhhhh-hhhh-…"）；
// 数字只看是整数还是小数；布尔、null 只看类型。
func Shape(n *jsonv.Node) string {
	switch n.Kind() {
	case jsonv.KindString:
		s := []byte(n.Str())
		for i, ch := range s {
			if ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F' {
				s[i] = 'h'
			}
		}
		return "string:" + string(s)
	case jsonv.KindNumber:
		if strings.ContainsAny(n.Num(), ".eE") {
			return "number:float"
		}
		return "number:int"
	}
	return n.Kind().String()
}

// SortDiffs 按路径排好（报告稳定）。
func SortDiffs(d []Diff) []Diff {
	sort.Slice(d, func(i, j int) bool { return d[i].Path < d[j].Path })
	return d
}
