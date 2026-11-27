package jsonv

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

// 本文件是 JSON 的扫描：
//   - validator：Parse 时整体校验一遍，不建节点。
//   - scanLevel：容器第一次被访问时，只扫这一层，建子节点。
//     这时字节已经校验过：子容器按 tape 直接跳到结尾，标量用不校验的快速跳过。
//   - needsClean、hasDupKeys：CleanRaw、IsCompact 用的两个只读扫描，不建节点。

// ---- 校验 ----

type validator struct {
	b      []byte
	i      int
	cons   []span // 第 k 个容器（按出现顺序）的结束位置和下一个兄弟容器
	spaced bool   // 值里面（不算首尾）有空白
}

// span 是容器表的一项。
type span struct {
	end  int32 // 容器结束之后的位置
	next int32 // 这个容器之后、下一个兄弟容器的序号
}

// tape 是 Parse 时记下的容器表，整棵树共用，只读。
type tape struct {
	cons   []span
	spaced bool // 值里面有空白；ParseTrusted 不知道，记为真
}

// open 记下一个容器开始，返回它的序号。
func (v *validator) open() int {
	k := len(v.cons)
	v.cons = append(v.cons, span{})
	return k
}

func (v *validator) close(k int) {
	v.cons[k] = span{int32(v.i), int32(len(v.cons))}
}

func (v *validator) ws() {
	start := v.i
	for v.i < len(v.b) && isWS(v.b[v.i]) {
		v.i++
	}
	if v.i != start {
		v.spaced = true
	}
}

func (v *validator) fail(msg string) error { return &SyntaxError{v.i, msg} }

func (v *validator) value(depth int) error {
	if depth > maxDepth {
		return v.fail("嵌套太深")
	}
	if v.i >= len(v.b) {
		return v.fail("意外结束")
	}
	switch c := v.b[v.i]; c {
	case '{':
		return v.object(depth)
	case '[':
		return v.array(depth)
	case '"':
		return v.str()
	case 't':
		return v.lit("true")
	case 'f':
		return v.lit("false")
	case 'n':
		return v.lit("null")
	default:
		if c == '-' || isDigit(c) {
			return v.num()
		}
		return v.fail("这里不能是这个字符")
	}
}

// object 校验一个对象，v.i 指在 { 上。
func (v *validator) object(depth int) error {
	k := v.open()
	v.i++
	v.ws()
	if v.i < len(v.b) && v.b[v.i] == '}' {
		v.i++
		v.close(k)
		return nil
	}
	for {
		if v.i >= len(v.b) || v.b[v.i] != '"' {
			return v.fail("这里要一个键（带引号的字符串）")
		}
		if err := v.str(); err != nil {
			return err
		}
		v.ws()
		if v.i >= len(v.b) || v.b[v.i] != ':' {
			return v.fail("键后面要冒号")
		}
		v.i++
		v.ws()
		if err := v.value(depth + 1); err != nil {
			return err
		}
		done, err := v.next(k, '}', "对象没有结束", "这里要逗号或 }")
		if done || err != nil {
			return err
		}
	}
}

// array 校验一个数组，v.i 指在 [ 上。
func (v *validator) array(depth int) error {
	k := v.open()
	v.i++
	v.ws()
	if v.i < len(v.b) && v.b[v.i] == ']' {
		v.i++
		v.close(k)
		return nil
	}
	for {
		if err := v.value(depth + 1); err != nil {
			return err
		}
		done, err := v.next(k, ']', "数组没有结束", "这里要逗号或 ]")
		if done || err != nil {
			return err
		}
	}
}

// next 处理容器里一个值后面的部分：逗号就接着读（返回 false），end 就收尾（返回 true）。
func (v *validator) next(k int, end byte, eof, bad string) (bool, error) {
	v.ws()
	if v.i >= len(v.b) {
		return false, v.fail(eof)
	}
	switch v.b[v.i] {
	case ',':
		v.i++
		v.ws()
		return false, nil
	case end:
		v.i++
		v.close(k)
		return true, nil
	}
	return false, v.fail(bad)
}

func (v *validator) lit(s string) error {
	if len(v.b)-v.i < len(s) || string(v.b[v.i:v.i+len(s)]) != s {
		return v.fail("写错的字面量，应为 " + s)
	}
	v.i += len(s)
	return nil
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (v *validator) num() error {
	b := v.b
	if b[v.i] == '-' {
		v.i++
	}
	if v.i >= len(b) || !isDigit(b[v.i]) {
		return v.fail("数字缺少整数部分")
	}
	if b[v.i] == '0' {
		v.i++
	} else {
		v.digits()
	}
	if v.i < len(b) && b[v.i] == '.' {
		v.i++
		if err := v.needDigits("小数点后面要数字"); err != nil {
			return err
		}
	}
	if v.i < len(b) && (b[v.i] == 'e' || b[v.i] == 'E') {
		v.i++
		if v.i < len(b) && (b[v.i] == '+' || b[v.i] == '-') {
			v.i++
		}
		return v.needDigits("指数部分要数字")
	}
	return nil
}

// needDigits 要求这里至少有一个数字，并跳过这串数字。
func (v *validator) needDigits(msg string) error {
	if v.i >= len(v.b) || !isDigit(v.b[v.i]) {
		return v.fail(msg)
	}
	v.digits()
	return nil
}

// digits 跳过一串数字。
func (v *validator) digits() {
	for v.i < len(v.b) && isDigit(v.b[v.i]) {
		v.i++
	}
}

const (
	lo8 = 0x0101010101010101
	hi8 = 0x8080808080808080
)

// special8 查 8 个字节里有没有引号、反斜杠、控制字符（< 0x20）。
// 做法是经典的“一次查 8 字节有没有某个值”的位运算。
// 返回值的最低置位精确指出第一个特殊字节（更高的位可能误报，不用）。
func special8(x uint64) uint64 {
	q := x ^ (lo8 * '"')
	s := x ^ (lo8 * '\\')
	m := ((q - lo8) &^ q) | ((s - lo8) &^ s) | ((x - lo8*0x20) &^ x)
	return m & hi8
}

// escape 校验 b[i] 开始的一个转义，返回它占几个字节。出错时 v.i 指在反斜杠上。
func (v *validator) escape(i int) (int, error) {
	b := v.b
	if i+1 >= len(b) {
		v.i = i
		return 0, v.fail("字符串没有结束")
	}
	switch b[i+1] {
	case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		return 2, nil
	case 'u':
		if hexAt(b, i+2) < 0 {
			v.i = i
			return 0, v.fail(`\u 后面要 4 个十六进制数字`)
		}
		return 6, nil
	}
	v.i = i
	return 0, v.fail("不认识的转义")
}

// str 校验一个字符串，v.i 指在开头的引号上。不校验 UTF-8：坏的 UTF-8 原样保留（要发给别人时用 CleanRaw 查）。
func (v *validator) str() error {
	b := v.b
	i := v.i + 1
	for {
		for i+8 <= len(b) {
			if m := special8(binary.LittleEndian.Uint64(b[i:])); m != 0 {
				i += bits.TrailingZeros64(m) >> 3
				break
			}
			i += 8
		}
		if i >= len(b) {
			v.i = i
			return v.fail("字符串没有结束")
		}
		c := b[i]
		switch {
		case c == '"':
			v.i = i + 1
			return nil
		case c == '\\':
			n, err := v.escape(i)
			if err != nil {
				return err
			}
			i += n
		case c < 0x20:
			v.i = i
			return v.fail("字符串里有没转义的控制字符")
		default:
			i++
		}
	}
}

// hexAt 读 b[i:i+4] 的 4 个十六进制数字；越界或不是十六进制返回 -1。
func hexAt(b []byte, i int) int {
	if i+4 > len(b) {
		return -1
	}
	r := 0
	for _, c := range b[i : i+4] {
		var d byte
		switch {
		case c >= '0' && c <= '9':
			d = c - '0'
		case c >= 'a' && c <= 'f':
			d = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			d = c - 'A' + 10
		default:
			return -1
		}
		r = r<<4 | int(d)
	}
	return r
}

// needsClean 报告一段 JSON 原文里有没有坏的 UTF-8、落单的代理对转义。
// 转义写错（不是 4 个十六进制数字）也算有：只用在已校验或自己写的字节上，算多了只是多走慢路。
// 一次扫 8 个字节，只在反斜杠和非 ASCII 字节上停下（同 special8 的位运算）。
func needsClean(b []byte) bool {
	i := 0
	for {
		for i+8 <= len(b) {
			x := binary.LittleEndian.Uint64(b[i:])
			s := x ^ (lo8 * '\\')
			if m := ((s-lo8)&^s | x) & hi8; m != 0 {
				i += bits.TrailingZeros64(m) >> 3
				break
			}
			i += 8
		}
		if i >= len(b) {
			return false
		}
		switch c := b[i]; {
		case c == '\\':
			n, bad := escapeLen(b, i)
			if bad {
				return true
			}
			i += n
		case c >= utf8.RuneSelf:
			size := runeLen(b, i)
			if size == 0 {
				return true
			}
			i += size
		default:
			i++
		}
	}
}

// runeLen 返回 b[i] 开始的一个合法 UTF-8 字占几个字节，不合法返回 0。
// 两字节、三字节的字（拉丁、中文、符号）就地判断，不调 utf8.DecodeRune：它们最常见。
func runeLen(b []byte, i int) int {
	c := b[i]
	switch {
	case c >= 0xc2 && c <= 0xdf:
		if i+1 < len(b) && b[i+1]&0xc0 == 0x80 {
			return 2
		}
		return 0
	case c >= 0xe1 && c <= 0xef && c != 0xed:
		if i+2 < len(b) && b[i+1]&0xc0 == 0x80 && b[i+2]&0xc0 == 0x80 {
			return 3
		}
		return 0
	}
	r, size := utf8.DecodeRune(b[i:])
	if r == utf8.RuneError && size == 1 {
		return 0
	}
	return size
}

// escapeLen 返回 b[i] 开始的转义（b[i] 是反斜杠）占几个字节；bad 报告它是落单的代理、或写错了。
func escapeLen(b []byte, i int) (n int, bad bool) {
	if i+1 >= len(b) {
		return 1, false
	}
	if b[i+1] != 'u' {
		return 2, false
	}
	r := hexAt(b, i+2)
	if r < 0 {
		return 0, true
	}
	if !utf16.IsSurrogate(rune(r)) {
		return 6, false
	}
	if r < 0xdc00 && i+12 <= len(b) && b[i+6] == '\\' && b[i+7] == 'u' {
		if lo := hexAt(b, i+8); lo >= 0xdc00 && lo <= 0xdfff {
			return 12, false
		}
	}
	return 0, true
}

// hasDupKeys 报告已校验的 JSON 原文里有没有哪个对象带重复键。键带转义时直接当作有（算多了只是多走慢路）。
// 不建节点；一层的键不多时两两比，多了用 map。
func hasDupKeys(b []byte) bool {
	type frame struct {
		obj   bool
		start int            // 本层第一个键在 keys 里的下标
		seen  map[string]int // 本层键多时才建
	}
	var fs [16]frame
	var ks [64]string
	stack, keys := fs[:0], ks[:0]
	expectKey := false
	for i := 0; i < len(b); {
		switch b[i] {
		case '{':
			stack = append(stack, frame{obj: true, start: len(keys)})
			expectKey = true
		case '[':
			stack = append(stack, frame{start: len(keys)})
			expectKey = false
		case '}', ']':
			keys = keys[:stack[len(stack)-1].start]
			stack = stack[:len(stack)-1]
			expectKey = false
		case ',':
			expectKey = len(stack) > 0 && stack[len(stack)-1].obj
		case ':':
			expectKey = false
		case '"':
			end := skipString(b, i)
			if expectKey {
				inner := b[i+1 : end-1]
				if bytes.IndexByte(inner, '\\') >= 0 {
					return true
				}
				k := unsafe.String(unsafe.SliceData(inner), len(inner))
				f := &stack[len(stack)-1]
				if dupKey(f.start, &f.seen, keys, k) {
					return true
				}
				keys = append(keys, k)
				expectKey = false
			}
			i = end
			continue
		}
		i++
	}
	return false
}

// dupKey 报告 k 是否已在本层的键 keys[start:] 里。本层超过 16 个键时改用 map。
func dupKey(start int, seen *map[string]int, keys []string, k string) bool {
	level := keys[start:]
	if *seen == nil && len(level) < 16 {
		for _, x := range level {
			if x == k {
				return true
			}
		}
		return false
	}
	if *seen == nil {
		*seen = make(map[string]int, 2*len(level))
		for j, x := range level {
			(*seen)[x] = j
		}
	}
	if _, ok := (*seen)[k]; ok {
		return true
	}
	(*seen)[k] = len(level)
	return false
}

// fast 是 ParseTrusted 的扫描：只建容器表，不校验字符串内容和标量写法。
// 结构对不上或越界时返回 false，调用方退回完整校验。
func (v *validator) fast(depth int) bool {
	if depth > maxDepth || v.i >= len(v.b) {
		return false
	}
	switch v.b[v.i] {
	case '{':
		return v.fastContainer(depth, '}')
	case '[':
		return v.fastContainer(depth, ']')
	case '"':
		return v.fastString()
	case '}', ']', ',', ':':
		return false
	}
	for v.i < len(v.b) {
		switch v.b[v.i] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return true
		}
		v.i++
	}
	return true
}

// fastContainer 跳过一个对象或数组，v.i 指在开括号上；closer 是对应的闭括号。
func (v *validator) fastContainer(depth int, closer byte) bool {
	b := v.b
	k := v.open()
	v.i++
	v.ws()
	if v.i < len(b) && b[v.i] == closer {
		v.i++
		v.close(k)
		return true
	}
	for {
		if closer == '}' && !v.fastKey() {
			return false
		}
		if !v.fast(depth + 1) {
			return false
		}
		v.ws()
		if v.i >= len(b) {
			return false
		}
		switch b[v.i] {
		case ',':
			v.i++
			v.ws()
		case closer:
			v.i++
			v.close(k)
			return true
		default:
			return false
		}
	}
}

// fastKey 跳过对象的一个键和冒号。
func (v *validator) fastKey() bool {
	if v.i >= len(v.b) || v.b[v.i] != '"' || !v.fastString() {
		return false
	}
	v.ws()
	if v.i >= len(v.b) || v.b[v.i] != ':' {
		return false
	}
	v.i++
	v.ws()
	return true
}

// fastString 跳过一个字符串，v.i 指在开头的引号上。没有结束引号时返回 false。
func (v *validator) fastString() bool {
	b := v.b
	j := v.i + 1
	for {
		q := bytes.IndexByte(b[j:], '"')
		if q < 0 {
			return false
		}
		q += j
		n := 0
		for p := q - 1; p > v.i && b[p] == '\\'; p-- {
			n++
		}
		if n%2 == 0 {
			v.i = q + 1
			return true
		}
		j = q + 1
	}
}

// ---- 已校验字节上的快速跳过 ----

// skipString 返回字符串结束引号之后的位置；i 指在开头的引号上。
func skipString(b []byte, i int) int {
	j := i + 1
	for {
		q := j + bytes.IndexByte(b[j:], '"')
		n := 0
		for p := q - 1; p > i && b[p] == '\\'; p-- {
			n++
		}
		if n%2 == 0 {
			return q + 1
		}
		j = q + 1
	}
}

// skipScalar 返回字符串、数字、字面量结束之后的位置；i 指在值的第一个字节上。
// 容器不走这里：容器的结尾在 tape 里。
func skipScalar(b []byte, i int) int {
	if b[i] == '"' {
		return skipString(b, i)
	}
	for i < len(b) {
		switch b[i] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return i
		}
		i++
	}
	return i
}

func skipWS(b []byte, i int) int {
	for i < len(b) && isWS(b[i]) {
		i++
	}
	return i
}

// scanLevel 扫容器的一层。子容器靠 tape 直接跳到结尾；新建的容器不会走到这里。
func (n *Node) scanLevel() *container {
	v := n.val()
	isObj := n.kind == KindObject
	t := n.tape
	ci := n.ti + 1 // 下一个子容器的序号
	// 先把这一层的子节点位置记在栈上，数清个数后分配（newLevel：8 个以内连同容器一次分配）。
	type item struct {
		key        string
		kind       Kind
		start, end int32
		ti         int32
	}
	var stack [32]item
	items := stack[:0]
	i := skipWS(v, 1)
	if v[i] != '}' && v[i] != ']' {
		for {
			var it item
			if isObj {
				end := skipString(v, i)
				it.key = decodeKey(v[i+1 : end-1])
				i = skipWS(v, end)
				i = skipWS(v, i+1) // 冒号
			}
			it.kind = kindOf(v[i])
			var end int
			if it.kind == KindArray || it.kind == KindObject {
				end = int(t.cons[ci].end - n.off)
				it.ti = ci
				ci = t.cons[ci].next
			} else {
				end = skipScalar(v, i)
			}
			it.start, it.end = int32(i), int32(end)
			items = append(items, it)
			i = skipWS(v, end)
			if v[i] != ',' {
				break
			}
			i = skipWS(v, i+1)
		}
	}
	c, nodes := newLevel(len(items), isObj)
	for j := range items {
		it := &items[j]
		child := &nodes[j]
		child.kind, child.off = it.kind, n.off+it.start
		child.raw = v[it.start:it.end:it.end]
		child.tape = t // 标量也带上：IsCompact 要看整份文档有没有空白
		if it.kind == KindArray || it.kind == KindObject {
			child.ti = it.ti
		}
		c.vals[j] = child
		if isObj {
			c.keys[j] = it.key
		}
	}
	return c
}

// 子节点不多的一层（请求、流事件里绝大多数是这种）把容器、子节点、两个切片放进一次分配。
// 切片的容量等于长度，以后谁往上追加都会另外分配，不会写到别的字段里。
type (
	level1 struct {
		c     container
		nodes [1]Node
		vals  [1]*Node
		keys  [1]string
	}
	level2 struct {
		c     container
		nodes [2]Node
		vals  [2]*Node
		keys  [2]string
	}
	level4 struct {
		c     container
		nodes [4]Node
		vals  [4]*Node
		keys  [4]string
	}
	level8 struct {
		c     container
		nodes [8]Node
		vals  [8]*Node
		keys  [8]string
	}
)

// newLevel 分配一层：k 个子节点的容器（对象时带 keys）和子节点本身。8 个以内一次分配，多的分开分配。
func newLevel(k int, isObj bool) (*container, []Node) {
	var (
		c     *container
		nodes []Node
		vals  []*Node
		keys  []string
	)
	switch {
	case k == 0:
		return &container{}, nil
	case k == 1:
		l := new(level1)
		c, nodes, vals, keys = &l.c, l.nodes[:], l.vals[:], l.keys[:]
	case k == 2:
		l := new(level2)
		c, nodes, vals, keys = &l.c, l.nodes[:], l.vals[:], l.keys[:]
	case k <= 4:
		l := new(level4)
		c, nodes, vals, keys = &l.c, l.nodes[:k:k], l.vals[:k:k], l.keys[:k:k]
	case k <= 8:
		l := new(level8)
		c, nodes, vals, keys = &l.c, l.nodes[:k:k], l.vals[:k:k], l.keys[:k:k]
	default:
		c, nodes, vals = &container{}, make([]Node, k), make([]*Node, k)
		if isObj {
			keys = make([]string, k)
		}
	}
	c.vals = vals
	if isObj {
		c.keys = keys
	}
	return c, nodes
}

func decodeKey(inner []byte) string {
	if bytes.IndexByte(inner, '\\') < 0 {
		return unsafe.String(unsafe.SliceData(inner), len(inner))
	}
	return unescape(inner)
}

// unescape 解码字符串内部的转义。坏的代理对换成 U+FFFD，和 encoding/json 一样。
func unescape(s []byte) string {
	out, _ := unescapeTo(make([]byte, 0, len(s)), s, -1)
	return string(out)
}

// unescapeHead 解码开头，解出至少 n 字节就停；不切断一个字（可能多出几个字节）。
// 整段都解完了 whole 为真。
func unescapeHead(s []byte, n int) (head string, whole bool) {
	for n < len(s) && !utf8.RuneStart(s[n]) {
		n++
	}
	if bytes.IndexByte(s[:min(len(s), n)], '\\') < 0 {
		if len(s) <= n {
			return unsafe.String(unsafe.SliceData(s), len(s)), true
		}
		return unsafe.String(unsafe.SliceData(s), n), false
	}
	out, whole := unescapeTo(make([]byte, 0, n+4), s, n)
	return string(out), whole
}

// unescapeTo 把 s 解码追加到 out。limit ≥ 0 时，out 新增够 limit 字节、又在一个字的开头时就停；
// whole 报告是否解完。
func unescapeTo(out, s []byte, limit int) (_ []byte, whole bool) {
	base := len(out)
	for i := 0; i < len(s); {
		c := s[i]
		if limit >= 0 && len(out)-base >= limit && utf8.RuneStart(c) {
			return out, false
		}
		if c != '\\' {
			out = append(out, c)
			i++
			continue
		}
		out, i = appendEscape(out, s, i)
	}
	return out, true
}

// appendEscape 解码 s[i] 开始的一个转义（s[i] 是反斜杠），追加到 out，返回下一个位置。
func appendEscape(out, s []byte, i int) ([]byte, int) {
	switch s[i+1] {
	case '"', '\\', '/':
		return append(out, s[i+1]), i + 2
	case 'b':
		return append(out, '\b'), i + 2
	case 'f':
		return append(out, '\f'), i + 2
	case 'n':
		return append(out, '\n'), i + 2
	case 'r':
		return append(out, '\r'), i + 2
	case 't':
		return append(out, '\t'), i + 2
	}
	// \uXXXX，可能是代理对
	r := hex4(s[i+2 : i+6])
	i += 6
	if utf16.IsSurrogate(r) {
		if i+6 <= len(s) && s[i] == '\\' && s[i+1] == 'u' {
			if dec := utf16.DecodeRune(r, hex4(s[i+2:i+6])); dec != utf8.RuneError {
				return utf8.AppendRune(out, dec), i + 6
			}
		}
		r = utf8.RuneError
	}
	return utf8.AppendRune(out, r), i
}

func hex4(b []byte) rune {
	var r rune
	for _, c := range b {
		r <<= 4
		switch {
		case c >= '0' && c <= '9':
			r |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			r |= rune(c - 'a' + 10)
		default:
			r |= rune(c - 'A' + 10)
		}
	}
	return r
}
