package jsonv

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"sort"
	"strconv"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"

	"rosetta/sdk/jsonw"
)

// Kind 是 JSON 值的种类。
type Kind uint8

const (
	KindNull Kind = iota
	KindBool
	KindNumber
	KindString
	KindArray
	KindObject
)

var kindNames = [...]string{"null", "bool", "number", "string", "array", "object"}

func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return "kind(" + strconv.Itoa(int(k)) + ")"
}

// Node 是 JSON 树上的一个值。Node 不可变：所有修改都返回新的 Node，
// 只复制从根到改动处的那一条路径（结构共享）。所以复制整棵树是 O(1)，
// 多个 goroutine 可以同时读同一棵树。
//
// 字节保真的三条约定：
//  1. 对象保留键的原顺序，允许重复键（原样保留）。
//  2. 数字保存原文（例如 "1.0e3"），不转 float。
//  3. raw 非 nil 表示这个值没被改过，序列化时直接写 raw。
//     从 Parse 得到的根节点，raw 含首尾空白，所以没改过的文档往返字节完全相同。
//
// 子节点按需解析：容器第一次被访问时才扫一层，结果用 atomic 缓存（并发安全）。
//
// 注意：Parse 之后，传进去的字节归这棵树所有，调用方不能再改。
// 树里的字符串直接指向这些字节，不复制。
type Node struct {
	kind Kind
	b    bool
	raw  []byte // 原始字节；nil 表示是新建或改过的节点

	// 新建节点的值：字符串是文字，数字是原文。解析出的节点不用这个字段。
	str string

	// 解析出的容器：tape 是 Parse 时记下的容器结束位置表，ti 是本容器在表里的序号，
	// off 是 val() 在整份原始字节里的起点。有了它，扫一层时跳过子容器是 O(1)。
	tape *tape
	ti   int32
	off  int32

	// 容器的子节点；懒解析，见 kids()。
	kidsP atomic.Pointer[container]
	// 带转义的字符串解码一次后缓存在这里。
	dec atomic.Pointer[string]
}

// container 是对象或数组的一层子节点。数组时 keys 为 nil。
type container struct {
	keys []string
	vals []*Node
}

// SyntaxError 是 JSON 语法错误，Offset 是出错的字节位置（从 0 数）。
type SyntaxError struct {
	Offset int
	Msg    string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("JSON 语法错误，第 %d 字节：%s", e.Offset, e.Msg)
}

// maxDepth 是嵌套层数上限，防止恶意输入把栈打爆。
const maxDepth = 10000

// Parse 解析 JSON。只扫一遍校验整体合法，子节点用到时才建。
// 解析后 b 归树所有，调用方不能再改。
func Parse(b []byte) (*Node, error) {
	return parse(b, false)
}

// ParseTrusted 解析调用方自己刚写出、已知合法的 JSON（例如格式包生成的报文体）。
// 只认括号、引号、逗号，不查转义、控制字符、数字和字面量的写法，比 Parse 快几倍。
// 括号或引号对不上、越界时退回 Parse，返回它的结果。字节不合法但结构对得上时结果没有定义，所以只用在自己写的字节上。
func ParseTrusted(b []byte) (*Node, error) {
	return parse(b, true)
}

func parse(b []byte, trusted bool) (*Node, error) {
	if len(b) > math.MaxInt32 {
		return nil, &SyntaxError{0, "超过 2 GB"}
	}
	// 根节点、容器表放在一次分配里。小的 JSON（例如一个流事件）容器表用内嵌的 8 项，不再单独分配；
	// 大的按“平均 128 字节一个容器”预留，少扩容几次。
	r := &struct {
		n   Node
		t   tape
		buf [8]span
	}{}
	v := validator{b: b, cons: r.buf[:0]}
	if est := len(b)/128 + 1; est > len(r.buf) {
		v.cons = make([]span, 0, est)
	}
	v.ws()
	if v.i >= len(b) {
		return nil, &SyntaxError{v.i, "没有值"}
	}
	start := v.i
	v.spaced = false // 首尾的空白不算
	if trusted {
		if !v.fast(0) {
			return parse(b, false)
		}
	} else if err := v.value(0); err != nil {
		return nil, err
	}
	spaced := v.spaced
	v.ws()
	if v.i != len(b) {
		if trusted {
			return parse(b, false)
		}
		return nil, &SyntaxError{v.i, "值后面还有多余的字符"}
	}
	r.t.cons, r.t.spaced = v.cons, spaced || trusted
	r.n.kind, r.n.raw, r.n.tape, r.n.off = kindOf(b[start]), b, &r.t, int32(start)
	return &r.n, nil
}

// MustParse 用在测试和内嵌样例里。
func MustParse(s string) *Node {
	n, err := Parse([]byte(s))
	if err != nil {
		panic(err)
	}
	return n
}

func kindOf(c byte) Kind {
	switch c {
	case '{':
		return KindObject
	case '[':
		return KindArray
	case '"':
		return KindString
	case 't', 'f':
		return KindBool
	case 'n':
		return KindNull
	default:
		return KindNumber
	}
}

// val 返回去掉首尾空白的原始字节。只有根节点带空白。
func (n *Node) val() []byte {
	r := n.raw
	for len(r) > 0 && isWS(r[0]) {
		r = r[1:]
	}
	for len(r) > 0 && isWS(r[len(r)-1]) {
		r = r[:len(r)-1]
	}
	return r
}

func isWS(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// Encode 把节点追加写到 dst。没改过的子树直接复制 raw。
// 改过的容器用紧凑写法（无空白）。
func (n *Node) Encode(dst []byte) []byte {
	if n == nil {
		return append(dst, "null"...)
	}
	if n.raw != nil {
		return append(dst, n.raw...)
	}
	switch n.kind {
	case KindNull:
		return append(dst, "null"...)
	case KindBool:
		if n.b {
			return append(dst, "true"...)
		}
		return append(dst, "false"...)
	case KindNumber:
		return append(dst, n.str...)
	case KindString:
		return jsonw.AppendQuoted(dst, n.str)
	case KindArray:
		c := n.kids()
		dst = append(dst, '[')
		for i, v := range c.vals {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = v.Encode(dst)
		}
		return append(dst, ']')
	case KindObject:
		c := n.kids()
		dst = append(dst, '{')
		for i, v := range c.vals {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = jsonw.AppendQuoted(dst, c.keys[i])
			dst = append(dst, ':')
			dst = v.Encode(dst)
		}
		return append(dst, '}')
	}
	return dst
}

// sizeHint 估计 Encode 写出的字节数，给 Body.Bytes 预先分配，免得 1 MB 的体反复扩容。
// 没改过的子树按原始字节算（准确）；改过的只走改过的那条路径，所以很便宜。
// 字符串按不转义估计，可能偏小一点。
func (n *Node) sizeHint() int {
	if n == nil {
		return 4
	}
	if n.raw != nil {
		return len(n.raw)
	}
	switch n.kind {
	case KindString:
		return len(n.str) + 2
	case KindNumber:
		return len(n.str)
	case KindArray, KindObject:
		c := n.kids()
		total := 2 + len(c.vals)
		for i, v := range c.vals {
			total += v.sizeHint()
			if c.keys != nil {
				total += len(c.keys[i]) + 3
			}
		}
		return total
	}
	return 5
}

// String 返回序列化结果，方便调试和测试。
func (n *Node) String() string { return string(n.Encode(nil)) }

// Kind 返回值的种类。
func (n *Node) Kind() Kind { return n.kind }

// Raw 返回原始字节；改过或新建的节点返回 nil。根节点的原始字节含首尾空白。
func (n *Node) Raw() []byte { return n.raw }

// CleanRaw 返回去掉首尾空白的原始字节，条件是它“干净”：UTF-8 合法、没有落单的代理对转义（例如 "\ud800"）。
// 不干净、或节点新建过改过时返回 nil，调用方改用 Str() 再 AppendQuoted（会换成 U+FFFD）。
// 每次调用都查一遍这个节点的字节（utf8.Valid 加找反斜杠），不缓存：Parse 不校验 UTF-8，
// 只有真要把原文发给别人的字符串才花这份时间。
func (n *Node) CleanRaw() []byte {
	if n == nil || n.raw == nil {
		return nil
	}
	v := n.val()
	if needsClean(v) {
		return nil
	}
	return v
}

// AppendCompact 把节点写成紧凑、规范的 JSON，追加到 dst：
//   - 去掉全部空白；
//   - 对象的重复键只留最后一个，放在它最后出现的位置（值和 Get 读到的、encoding/json 解到 map 的相同）；
//   - 字符串干净的照搬原始写法，不干净的解码后重写（坏的 UTF-8、落单的代理对换成 U+FFFD）；
//   - 数字照原文。
//
// 原文本来就规范（IsCompact）时直接复制，不建子节点。
// 和 Encode 的区别：Encode 保真，没改过的原样写回；AppendCompact 给“要发给别人、要规范”的地方用。
func (n *Node) AppendCompact(dst []byte) []byte {
	if n == nil {
		return append(dst, "null"...)
	}
	if n.raw != nil && n.IsCompact() {
		return append(dst, n.val()...)
	}
	return n.appendCompact(dst)
}

// IsCompact 报告原始字节本来就是 AppendCompact 的结果（没有空白、干净、没有重复键），可以照搬。
// 只对 Parse 解析出、没改过的节点可能为真（Parse 记下了整份文档有没有空白）；
// 查干净、查重复键各扫一遍原文，不建子节点。
func (n *Node) IsCompact() bool {
	if n == nil || n.raw == nil || n.tape == nil || n.tape.spaced {
		return false
	}
	v := n.val()
	if needsClean(v) {
		return false
	}
	return n.kind != KindObject && n.kind != KindArray || !hasDupKeys(v)
}

// appendCompact 一个一个写子节点。改过的节点，子节点里没改过的先试 IsCompact 照搬；
// 没改过的节点（已经知道不能照搬）一路写到底，不再逐层试：每段原文最多扫一遍，总耗时和大小成正比。
func (n *Node) appendCompact(dst []byte) []byte {
	switch n.kind {
	case KindNull:
		return append(dst, "null"...)
	case KindBool:
		if n.Bool() {
			return append(dst, "true"...)
		}
		return append(dst, "false"...)
	case KindNumber:
		return append(dst, n.Num()...)
	case KindString:
		if r := n.CleanRaw(); r != nil {
			return append(dst, r...)
		}
		return jsonw.AppendQuoted(dst, n.Str())
	case KindArray:
		c := n.kids()
		dst = append(dst, '[')
		for i, v := range c.vals {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = n.compactKid(dst, v)
		}
		return append(dst, ']')
	}
	c := n.kids()
	last := lastKeys(c.keys)
	dst = append(dst, '{')
	first := true
	for i, v := range c.vals {
		if last != nil && last[c.keys[i]] != i {
			continue
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst = jsonw.AppendQuoted(dst, c.keys[i])
		dst = append(dst, ':')
		dst = n.compactKid(dst, v)
	}
	return append(dst, '}')
}

// compactKid 写 n 的一个子节点 v，见 appendCompact。
func (n *Node) compactKid(dst []byte, v *Node) []byte {
	if n.raw == nil {
		return v.AppendCompact(dst)
	}
	return v.appendCompact(dst)
}

// lastKeys 在有重复键时返回“键 → 最后出现的下标”；没有重复键返回 nil。
func lastKeys(keys []string) map[string]int {
	if len(keys) < 16 {
		dup := false
		for i := 1; i < len(keys) && !dup; i++ {
			for j := range i {
				if keys[j] == keys[i] {
					dup = true
					break
				}
			}
		}
		if !dup {
			return nil
		}
	}
	m := make(map[string]int, len(keys))
	for i, k := range keys {
		m[k] = i
	}
	if len(m) == len(keys) {
		return nil
	}
	return m
}

// Str 返回字符串的文字（已解码转义）。不是字符串时返回 ""。
// 没有转义的字符串直接指向原始字节，不复制。
func (n *Node) Str() string {
	if n == nil || n.kind != KindString {
		return ""
	}
	if n.raw == nil {
		return n.str
	}
	if p := n.dec.Load(); p != nil {
		return *p
	}
	v := n.val()
	inner := v[1 : len(v)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return unsafe.String(unsafe.SliceData(inner), len(inner))
	}
	s := unescape(inner)
	n.dec.Store(&s)
	return s
}

// StrHead 返回字符串开头至少 size 字节的文字（已解码，不切断一个字）；字符串更短时返回全部，whole 为真。
// 只解码开头这一段，不缓存。给“只看开头像不像”的判断用，例如分类规则的 ^字面量。
func (n *Node) StrHead(size int) (head string, whole bool) {
	if n == nil || n.kind != KindString {
		return "", true
	}
	if n.raw == nil || n.dec.Load() != nil {
		s := n.Str()
		for size < len(s) && !utf8.RuneStart(s[size]) {
			size++
		}
		if len(s) <= size {
			return s, true
		}
		return s[:size], false
	}
	v := n.val()
	return unescapeHead(v[1:len(v)-1], size)
}

// Num 返回数字的原文。不是数字时返回 ""。
func (n *Node) Num() string {
	if n == nil || n.kind != KindNumber {
		return ""
	}
	if n.raw == nil {
		return n.str
	}
	v := n.val()
	return unsafe.String(unsafe.SliceData(v), len(v))
}

// Bool 返回布尔值。
func (n *Node) Bool() bool {
	if n == nil || n.kind != KindBool {
		return false
	}
	if n.raw != nil {
		return n.val()[0] == 't'
	}
	return n.b
}

// kids 返回容器的一层子节点，第一次调用时才扫描。
func (n *Node) kids() *container {
	if c := n.kidsP.Load(); c != nil {
		return c
	}
	var c *container
	if n.tape == nil {
		c = n.lazyKids()
	} else {
		c = n.scanLevel()
	}
	// 两个 goroutine 同时扫，结果相同；谁先存都行，但要返回存进去的那份，
	// 保证同一个位置永远拿到同一个子节点指针。
	if n.kidsP.CompareAndSwap(nil, c) {
		return c
	}
	return n.kidsP.Load()
}

func (n *Node) isContainer() bool {
	return n != nil && (n.kind == KindArray || n.kind == KindObject)
}

// Len 返回对象的键数或数组的长度；标量返回 0。
func (n *Node) Len() int {
	if !n.isContainer() {
		return 0
	}
	return len(n.kids().vals)
}

// Key 返回对象第 i 个键。数组或越界返回 ""。
func (n *Node) Key(i int) string {
	if n == nil || n.kind != KindObject {
		return ""
	}
	c := n.kids()
	if i < 0 || i >= len(c.keys) {
		return ""
	}
	return c.keys[i]
}

// Index 返回对象或数组的第 i 个值。越界返回 nil。
func (n *Node) Index(i int) *Node {
	if !n.isContainer() {
		return nil
	}
	c := n.kids()
	if i < 0 || i >= len(c.vals) {
		return nil
	}
	return c.vals[i]
}

// Get 返回对象里名叫 key 的值，没有返回 nil。有重复键时取最后一个（见 Lookup）。
func (n *Node) Get(key string) *Node {
	i := n.Lookup(key)
	if i < 0 {
		return nil
	}
	return n.kids().vals[i]
}

// Lookup 返回对象里名叫 key 的下标，没有返回 -1。
// 有重复键时返回最后一个：Go encoding/json、JS JSON.parse、Python 都取最后一个，
// 上游看到的就是它。规则按它读、按它改，才不会被重复键绕过。
func (n *Node) Lookup(key string) int {
	if n == nil || n.kind != KindObject {
		return -1
	}
	keys := n.kids().keys
	for i := len(keys) - 1; i >= 0; i-- {
		if keys[i] == key {
			return i
		}
	}
	return -1
}

// KeyIndexes 返回对象里全部名叫 key 的下标，从小到大。
func (n *Node) KeyIndexes(key string) []int {
	if n == nil || n.kind != KindObject {
		return nil
	}
	var out []int
	for i, k := range n.kids().keys {
		if k == key {
			out = append(out, i)
		}
	}
	return out
}

// dropEarlier 删掉 key 的重复键里除最后一个以外的全部，返回新节点和最后一个的新下标。
// 没有重复时返回 n 本身。
func (n *Node) dropEarlier(key string) (*Node, int) {
	idx := n.KeyIndexes(key)
	if len(idx) <= 1 {
		if len(idx) == 0 {
			return n, -1
		}
		return n, idx[0]
	}
	last := idx[len(idx)-1] - (len(idx) - 1)
	return n.RemoveIndexes(idx[:len(idx)-1]), last
}

// Interface 转成 Go 值：对象 → []KV（保序），数组 → []any，数字 → Number，其余照常。
// 给 expr 和 JS 插件用。
func (n *Node) Interface() any {
	if n == nil {
		return nil
	}
	switch n.kind {
	case KindBool:
		return n.Bool()
	case KindNumber:
		return Number(n.Num())
	case KindString:
		return n.Str()
	case KindArray:
		c := n.kids()
		out := make([]any, len(c.vals))
		for i, v := range c.vals {
			out[i] = v.Interface()
		}
		return out
	case KindObject:
		c := n.kids()
		out := make([]KV, len(c.vals))
		for i, v := range c.vals {
			out[i] = KV{c.keys[i], v.Interface()}
		}
		return out
	}
	return nil
}

// Equal 按值比较：字符串比文字，数字比数值（"1" 等于 "1.0"），容器逐项比（对象比键顺序）。
func (n *Node) Equal(m *Node) bool {
	if n == nil || m == nil {
		return n == m
	}
	if n.kind != m.kind {
		return false
	}
	switch n.kind {
	case KindNull:
		return true
	case KindBool:
		return n.Bool() == m.Bool()
	case KindString:
		return n.Str() == m.Str()
	case KindNumber:
		return numEqual(n.Num(), m.Num())
	}
	return n.kidsEqual(m)
}

// numEqual 按数值比两个数字原文。先比 float64；相等而原文较长时
// （可能超出 float64 的精度，例如大于 2^53 的整数）再用 big.Rat 精确比。
func numEqual(a, b string) bool {
	if a == b {
		return true
	}
	fa, e1 := strconv.ParseFloat(a, 64)
	fb, e2 := strconv.ParseFloat(b, 64)
	if e1 == nil && e2 == nil {
		if fa != fb {
			return false
		}
		if len(a) <= 15 && len(b) <= 15 {
			return true // 15 个字符以内的十进制数，float64 能精确区分
		}
	}
	ra, ok1 := new(big.Rat).SetString(a)
	rb, ok2 := new(big.Rat).SetString(b)
	return ok1 && ok2 && ra.Cmp(rb) == 0
}

// kidsEqual 逐项比两个同种容器；对象还比键和键的顺序。
func (n *Node) kidsEqual(m *Node) bool {
	if n.Len() != m.Len() {
		return false
	}
	for i := 0; i < n.Len(); i++ {
		if n.kind == KindObject && n.Key(i) != m.Key(i) {
			return false
		}
		if !n.Index(i).Equal(m.Index(i)) {
			return false
		}
	}
	return true
}

// ---- 新建节点 ----

// Number 是数字原文，例如 "42"、"1.5e3"。
type Number string

// KV 是对象的一个键值对，用来保序。
type KV struct {
	Key   string
	Value any
}

func Null() *Node                { return &Node{kind: KindNull} }
func NewBool(v bool) *Node       { return &Node{kind: KindBool, b: v} }
func NewString(s string) *Node   { return &Node{kind: KindString, str: s} }
func NewNumber(lit string) *Node { return &Node{kind: KindNumber, str: lit} }

// Lazy 用一段已知合法的 JSON 原文建节点，不扫描、不复制（例如另一棵树上切出的 Raw()）。
// 原文归节点所有，调用方不能再改。容器第一次读子节点时才用 ParseTrusted 解析这一段。
// 空的 b 得 null。
func Lazy(b []byte) *Node {
	i := 0
	for i < len(b) && isWS(b[i]) {
		i++
	}
	if i == len(b) {
		return Null()
	}
	return &Node{kind: kindOf(b[i]), raw: b}
}

// lazyKids 解析 Lazy 建的容器的一层。用完整校验的 Parse：原文不合法时一定报出来，不会得到没有定义的结果。
// 原文不合法是调用方违反了 Lazy 的约定，panic。
func (n *Node) lazyKids() *container {
	p, err := Parse(n.raw)
	if err != nil || p.kind != n.kind {
		panic("doc.Lazy: 原文不是合法的 JSON")
	}
	return p.kids()
}

// NewObject 新建对象，keys 和 vals 等长。nil 值当 null。
func NewObject(keys []string, vals []*Node) *Node {
	if len(keys) != len(vals) {
		panic("doc.NewObject: keys 和 vals 不等长")
	}
	if keys == nil {
		keys = []string{}
	}
	n := &Node{kind: KindObject}
	n.kidsP.Store(&container{keys: keys, vals: fillNull(vals)})
	return n
}

// NewArray 新建数组。nil 值当 null。
func NewArray(vals []*Node) *Node {
	n := &Node{kind: KindArray}
	n.kidsP.Store(&container{vals: fillNull(vals)})
	return n
}

func fillNull(vals []*Node) []*Node {
	if vals == nil {
		return []*Node{}
	}
	for i, v := range vals {
		if v == nil {
			vals[i] = Null()
		}
	}
	return vals
}

// FromValue 把 Go 值（YAML、JS 转出来的 map、slice、数字、字符串）转成节点。
// map 按键排序；要保序请传 []KV。*Node 原样返回。
func FromValue(v any) (*Node, error) {
	if n, ok, err := scalarValue(v); ok {
		return n, err
	}
	switch x := v.(type) {
	case []any:
		return arrayValue(len(x), func(i int) any { return x[i] })
	case []KV:
		keys := make([]string, len(x))
		for i, kv := range x {
			keys[i] = kv.Key
		}
		return objectValue(keys, func(i int) any { return x[i].Value })
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return objectValue(keys, func(i int) any { return x[keys[i]] })
	}
	return fromReflect(reflect.ValueOf(v))
}

// scalarValue 转常见的标量类型。ok 为假表示不是这些类型。
func scalarValue(v any) (n *Node, ok bool, err error) {
	switch x := v.(type) {
	case nil:
		return Null(), true, nil
	case *Node:
		if x == nil {
			return Null(), true, nil
		}
		return x, true, nil
	case bool:
		return NewBool(x), true, nil
	case string:
		return NewString(x), true, nil
	case Number:
		return NewNumber(string(x)), true, nil
	case json.Number:
		return NewNumber(string(x)), true, nil
	case int:
		return NewNumber(strconv.Itoa(x)), true, nil
	case int64:
		return NewNumber(strconv.FormatInt(x, 10)), true, nil
	case float64:
		n, err := floatNode(x, 64)
		return n, true, err
	}
	return nil, false, nil
}

// arrayValue 把 n 个元素（elem(i) 取第 i 个）转成数组节点。
func arrayValue(n int, elem func(int) any) (*Node, error) {
	vals := make([]*Node, n)
	for i := range vals {
		v, err := FromValue(elem(i))
		if err != nil {
			return nil, err
		}
		vals[i] = v
	}
	return NewArray(vals), nil
}

// objectValue 按 keys 的顺序建对象节点，val(i) 取第 i 个键的值。
func objectValue(keys []string, val func(int) any) (*Node, error) {
	vals := make([]*Node, len(keys))
	for i := range keys {
		v, err := FromValue(val(i))
		if err != nil {
			return nil, err
		}
		vals[i] = v
	}
	return NewObject(keys, vals), nil
}

func floatNode(f float64, bits int) (*Node, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("数字 %v 不能写成 JSON", f)
	}
	// 和 encoding/json 一样：常见范围用普通写法，太大太小用指数写法。
	abs := math.Abs(f)
	format := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	return NewNumber(strconv.FormatFloat(f, format, -1, bits)), nil
}

// fromReflect 处理其余的类型：别的整数、float32、切片、map（例如 YAML 解出的 map[any]any）。
func fromReflect(rv reflect.Value) (*Node, error) {
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return NewNumber(strconv.FormatInt(rv.Int(), 10)), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return NewNumber(strconv.FormatUint(rv.Uint(), 10)), nil
	case reflect.Float32:
		return floatNode(rv.Float(), 32)
	case reflect.Float64:
		return floatNode(rv.Float(), 64)
	case reflect.String:
		return NewString(rv.String()), nil
	case reflect.Bool:
		return NewBool(rv.Bool()), nil
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return Null(), nil
		}
		return FromValue(rv.Elem().Interface())
	case reflect.Slice, reflect.Array:
		return arrayValue(rv.Len(), func(i int) any { return rv.Index(i).Interface() })
	case reflect.Map:
		return reflectMap(rv)
	}
	if !rv.IsValid() {
		return Null(), nil
	}
	return nil, fmt.Errorf("不能把 %s 转成 JSON", rv.Type())
}

// reflectMap 转任意键类型的 map：键用 fmt.Sprint 转成字符串，按键排序。
func reflectMap(rv reflect.Value) (*Node, error) {
	type kv struct {
		k string
		v reflect.Value
	}
	var items []kv
	it := rv.MapRange()
	for it.Next() {
		items = append(items, kv{fmt.Sprint(it.Key().Interface()), it.Value()})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].k < items[j].k })
	keys := make([]string, len(items))
	for i, e := range items {
		keys[i] = e.k
	}
	return objectValue(keys, func(i int) any { return items[i].v.Interface() })
}

// ---- 修改：都返回新节点，原节点不变 ----

var errNotObject = errors.New("不是对象")

// copyKids 复制一层子节点的切片（不复制子节点本身）。
func (n *Node) copyKids(extra int) ([]string, []*Node) {
	c := n.kids()
	var keys []string
	if c.keys != nil {
		keys = make([]string, len(c.keys), len(c.keys)+extra)
		copy(keys, c.keys)
	}
	vals := make([]*Node, len(c.vals), len(c.vals)+extra)
	copy(vals, c.vals)
	return keys, vals
}

func (n *Node) rebuild(keys []string, vals []*Node) *Node {
	if n.kind == KindObject {
		return NewObject(keys, vals)
	}
	return NewArray(vals)
}

// SetKey 设对象的键；已有就替换最后一个同名键（位置不变），并删掉前面的同名键；
// 没有就追加到末尾。n 不是对象时 panic；调用方先查 Kind。
func (n *Node) SetKey(key string, v *Node) *Node {
	if n == nil || n.kind != KindObject {
		panic("doc.SetKey: " + errNotObject.Error())
	}
	n, i := n.dropEarlier(key)
	keys, vals := n.copyKids(1)
	if i >= 0 {
		vals[i] = v
	} else {
		keys = append(keys, key)
		vals = append(vals, v)
	}
	return NewObject(keys, vals)
}

// DelKey 删对象里全部名叫 key 的键。没有这个键时返回 n 本身。
func (n *Node) DelKey(key string) *Node {
	if n.Lookup(key) < 0 {
		return n
	}
	c := n.kids()
	keys := make([]string, 0, len(c.keys))
	vals := make([]*Node, 0, len(c.vals))
	for i, k := range c.keys {
		if k != key {
			keys = append(keys, k)
			vals = append(vals, c.vals[i])
		}
	}
	return NewObject(keys, vals)
}

// RenameKey 把名叫 old 的键改名为 name，位置不变。有重复键时改最后一个，删掉前面的。
// 没有这个键时返回 n 本身。
func (n *Node) RenameKey(old, name string) *Node {
	n, i := n.dropEarlier(old)
	if i < 0 {
		return n
	}
	keys, vals := n.copyKids(0)
	keys[i] = name
	return NewObject(keys, vals)
}

// SetIndex 替换对象或数组的第 i 个值。越界时 panic。
func (n *Node) SetIndex(i int, v *Node) *Node {
	keys, vals := n.copyKids(0)
	vals[i] = v
	return n.rebuild(keys, vals)
}

// SetIndexes 一次替换多个位置（键是下标），只复制一层。给批量改写用，避免 O(n²)。
func (n *Node) SetIndexes(m map[int]*Node) *Node {
	if len(m) == 0 {
		return n
	}
	keys, vals := n.copyKids(0)
	for i, v := range m {
		vals[i] = v
	}
	return n.rebuild(keys, vals)
}

// InsertAt 在数组第 i 个位置前插入；i == Len() 表示追加。不是数组或越界时 panic。
func (n *Node) InsertAt(i int, v ...*Node) *Node {
	if n == nil || n.kind != KindArray {
		panic("doc.InsertAt: 不是数组")
	}
	_, vals := n.copyKids(len(v))
	vals = append(vals[:i], append(append([]*Node(nil), v...), vals[i:]...)...)
	return NewArray(vals)
}

// RemoveAt 删数组或对象的第 i 个元素。越界时 panic。
func (n *Node) RemoveAt(i int) *Node {
	return n.RemoveIndexes([]int{i})
}

// RemoveIndexes 一次删多个位置，只复制一层。下标可以乱序、可以重复。
func (n *Node) RemoveIndexes(idx []int) *Node {
	if len(idx) == 0 {
		return n
	}
	c := n.kids()
	drop := make(map[int]bool, len(idx))
	for _, i := range idx {
		if i < 0 || i >= len(c.vals) {
			panic("doc.RemoveIndexes: 下标越界")
		}
		drop[i] = true
	}
	var keys []string
	if c.keys != nil {
		keys = make([]string, 0, len(c.keys)-len(drop))
	}
	vals := make([]*Node, 0, len(c.vals)-len(drop))
	for i, v := range c.vals {
		if drop[i] {
			continue
		}
		if c.keys != nil {
			keys = append(keys, c.keys[i])
		}
		vals = append(vals, v)
	}
	return n.rebuild(keys, vals)
}

// StrField 是对象 n 的字符串字段 k 的值；n 为 nil、不是对象、没有这个字段、不是字符串时是空串。
// 以前 responses、chat、schema、antigravity 各有一份（v0.1.9 合成一处）。
func StrField(n *Node, k string) string {
	if c := n.Get(k); c != nil && c.Kind() == KindString {
		return c.Str()
	}
	return ""
}
