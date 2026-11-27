package jsonv

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"rosetta/sdk/jsonw"
)

func TestRoundTrip(t *testing.T) {
	cases := []string{
		`null`, `true`, `false`, `0`, `-0`, `1.0e3`, `-12.50E-03`, `""`, `"a"`,
		`  {"a" : 1 ,"b":[1, 2 ,{ }] }  `,
		"\n{\n  \"a\": \"x\\ny\\u00e9\\ud83d\\ude00\",\n  \"a\": 2\n}\n",
		`[[[[]]],{},"\"\\\/\b\f\n\r\t"]`,
		`{"数字":123456789012345678901234567890,"小数":0.1000}`,
		"\"bad utf8 \xff\xfe kept\"",
	}
	for _, c := range cases {
		n, err := Parse([]byte(c))
		if err != nil {
			t.Fatalf("%q: %v", c, err)
		}
		if got := string(n.Encode(nil)); got != c {
			t.Errorf("往返不同：\n原文 %q\n得到 %q", c, got)
		}
		walk(n)
		if got := string(n.Encode(nil)); got != c {
			t.Errorf("全部展开后往返不同：%q", got)
		}
	}
}

// walk 展开全部子节点，确认懒解析不影响序列化。
func walk(n *Node) int {
	c := 1
	for i := 0; i < n.Len(); i++ {
		_ = n.Key(i)
		c += walk(n.Index(i))
	}
	return c
}

func TestSyntaxErrors(t *testing.T) {
	cases := map[string]int{
		``:             0,
		`   `:          3,
		`{`:            1,
		`{"a"}`:        4,
		`{"a":1,}`:     7,
		`[1,]`:         3,
		`[1 2]`:        3,
		`01`:           1,
		`1.`:           2,
		`1e`:           2,
		`-`:            1,
		`tru`:          0,
		`"a`:           2,
		"\"a\x01\"":    2,
		`"\x"`:         1,
		`"\u12g4"`:     1,
		`{"a":1} x`:    8,
		`{1:2}`:        1,
		`[1]]`:         3,
		`{"a" 1}`:      5,
		`nul`:          0,
		`[true false]`: 6,
	}
	for in, off := range cases {
		_, err := Parse([]byte(in))
		se, ok := err.(*SyntaxError)
		if !ok {
			t.Errorf("%q: 应该出错，得到 %v", in, err)
			continue
		}
		if se.Offset != off {
			t.Errorf("%q: 出错位置 %d，应为 %d（%v）", in, se.Offset, off, se)
		}
	}
	deep := strings.Repeat("[", maxDepth+2) + strings.Repeat("]", maxDepth+2)
	if _, err := Parse([]byte(deep)); err == nil {
		t.Error("嵌套太深应该出错")
	}
}

func accessorSample(t *testing.T) *Node {
	t.Helper()
	n := MustParse(` {"s":"a\"b\u00e9\ud83d\ude00\ud800x","n":1.50,"t":true,"f":false,"z":null,` +
		`"arr":[1,"x"],"dup":1,"dup":2,"k\"q":3} `)
	if n.Kind() != KindObject || n.Len() != 9 {
		t.Fatalf("kind=%v len=%d", n.Kind(), n.Len())
	}
	return n
}

func TestAccessorsScalars(t *testing.T) {
	n := accessorSample(t)
	if got := n.Get("s").Str(); got != "a\"bé😀\uFFFDx" {
		t.Errorf("Str=%q", got)
	}
	if first, again := n.Get("s").Str(), n.Get("s").Str(); first != again {
		t.Error("缓存后结果不同")
	}
	if n.Get("n").Num() != "1.50" || n.Get("n").Str() != "" {
		t.Error("Num")
	}
	if !n.Get("t").Bool() || n.Get("f").Bool() || n.Get("z").Kind() != KindNull {
		t.Error("Bool/Null")
	}
}

func TestAccessorsKeys(t *testing.T) {
	n := accessorSample(t)
	if n.Get("dup").Num() != "2" || n.Lookup("dup") != 7 || fmt.Sprint(n.KeyIndexes("dup")) != "[6 7]" {
		t.Error("重复键应取最后一个（和常见解析器一样）")
	}
	if n.Get(`k"q`) == nil || n.Key(8) != `k"q` {
		t.Error("带转义的键")
	}
	if n.Get("arr").Index(1).Str() != "x" || n.Get("arr").Len() != 2 {
		t.Error("数组")
	}
}

func TestAccessorsEdges(t *testing.T) {
	n := accessorSample(t)
	if n.Get("nope") != nil || n.Index(99) != nil || n.Key(-1) != "" || n.Get("arr").Key(0) != "" {
		t.Error("越界应返回空")
	}
	var nilNode *Node
	if nilNode.Len() != 0 || nilNode.Get("a") != nil || nilNode.Str() != "" || nilNode.Interface() != nil {
		t.Error("nil 节点")
	}
	if KindObject.String() != "object" {
		t.Error("Kind.String")
	}
}

// 解码结果要和 encoding/json 一样。
func TestStrMatchesStdlib(t *testing.T) {
	cases := []string{`"plain"`, `"\n\t\\\"\/"`, `"\u0041\u00e9\u4e2d"`, `"\ud83d\ude00"`,
		`"\ud83d"`, `"\ude00\ud83d"`, `"\ud83dx"`, `"\ud83d\u0041"`}
	for _, c := range cases {
		var want string
		if err := json.Unmarshal([]byte(c), &want); err != nil {
			t.Fatal(err)
		}
		if got := MustParse(c).Str(); got != want {
			t.Errorf("%s: 得到 %q，应为 %q", c, got, want)
		}
	}
}

func TestMutationsShareAndPreserve(t *testing.T) {
	src := `{ "a" : { "x" : 1 } , "b" : [ 1 , 2 ] , "c" : "keep  me" }`
	n := MustParse(src)
	a := n.Get("a")

	m := n.SetKey("b", NewNumber("3"))
	if got := m.String(); got != `{"a":{ "x" : 1 },"b":3,"c":"keep  me"}` {
		t.Errorf("SetKey: %s", got)
	}
	if n.String() != src {
		t.Error("原节点被改了")
	}
	if m.Get("a") != a {
		t.Error("没改的子节点应共享同一个指针")
	}
	if m.Raw() != nil || n.Raw() == nil {
		t.Error("Raw 标记")
	}

	steps := []struct {
		name string
		f    func(*Node) *Node
		want string
	}{
		{"SetKey 追加", func(n *Node) *Node { return n.SetKey("d", NewString("新\n")) }, `{"a":{ "x" : 1 },"b":[ 1 , 2 ],"c":"keep  me","d":"新\n"}`},
		{"DelKey", func(n *Node) *Node { return n.DelKey("a") }, `{"b":[ 1 , 2 ],"c":"keep  me"}`},
		{"RenameKey", func(n *Node) *Node { return n.RenameKey("c", "C") }, `{"a":{ "x" : 1 },"b":[ 1 , 2 ],"C":"keep  me"}`},
		{"SetIndex", func(n *Node) *Node { return n.SetIndex(0, Null()) }, `{"a":null,"b":[ 1 , 2 ],"c":"keep  me"}`},
		{"RemoveAt", func(n *Node) *Node { return n.RemoveAt(1) }, `{"a":{ "x" : 1 },"c":"keep  me"}`},
		{"数组 InsertAt", func(n *Node) *Node { return n.SetKey("b", n.Get("b").InsertAt(1, NewBool(true), NewBool(false))) }, `{"a":{ "x" : 1 },"b":[1,true,false,2],"c":"keep  me"}`},
		{"数组追加", func(n *Node) *Node { return n.SetKey("b", n.Get("b").InsertAt(2, Null())) }, `{"a":{ "x" : 1 },"b":[1,2,null],"c":"keep  me"}`},
		{"RemoveIndexes", func(n *Node) *Node { return n.RemoveIndexes([]int{2, 0, 2}) }, `{"b":[ 1 , 2 ]}`},
		{"SetIndexes", func(n *Node) *Node { return n.SetIndexes(map[int]*Node{0: NewNumber("0"), 2: NewNumber("2")}) }, `{"a":0,"b":[ 1 , 2 ],"c":2}`},
	}
	for _, s := range steps {
		if got := s.f(n).String(); got != s.want {
			t.Errorf("%s:\n得到 %s\n应为 %s", s.name, got, s.want)
		}
		if n.String() != src {
			t.Fatalf("%s 改了原节点", s.name)
		}
	}
	if n.DelKey("nope") != n || n.RenameKey("nope", "x") != n || n.SetIndexes(nil) != n {
		t.Error("没改动时应返回原节点")
	}
	dup := MustParse(`{"k":1,"x":0,"k":2}`)
	if got := dup.DelKey("k").String(); got != `{"x":0}` {
		t.Errorf("DelKey 应删全部同名键：%s", got)
	}
	if got := dup.SetKey("k", NewNumber("9")).String(); got != `{"x":0,"k":9}` {
		t.Errorf("SetKey 应换最后一个、删掉前面的：%s", got)
	}
	if got := dup.RenameKey("k", "j").String(); got != `{"x":0,"j":2}` {
		t.Errorf("RenameKey 应改最后一个、删掉前面的：%s", got)
	}
}

func TestNewAndFromValue(t *testing.T) {
	if got := NewObject(nil, nil).String(); got != `{}` {
		t.Error(got)
	}
	if got := NewArray(nil).String(); got != `[]` {
		t.Error(got)
	}
	if got := NewObject([]string{"a"}, []*Node{nil}).String(); got != `{"a":null}` {
		t.Error(got)
	}
	if got := NewString("\"\\\n\r\t\b\f/").String(); got != `"\"\\\n\r\t\b\f/"` {
		t.Errorf("转义：%s", got)
	}
	if got := NewString("<&>\x01\u2028").String(); got != `"<&>\u0001`+"\u2028"+`"` {
		t.Errorf("不转义 HTML：%s", got)
	}
	v := map[string]any{
		"b": []any{1, int64(-2), uint(3), 1.5, float32(0.25), 1e21, 1e-7, Number("1.0e3"), json.Number("7")},
		"a": []KV{{"z", true}, {"y", nil}},
		"c": map[any]any{"k": "v", 1: []string{"x"}},
		"d": int8(4),
		"e": MustParse(`{"raw" : 1}`),
	}
	n, err := FromValue(v)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":{"z":true,"y":null},"b":[1,-2,3,1.5,0.25,1e+21,1e-07,1.0e3,7],"c":{"1":["x"],"k":"v"},"d":4,"e":{"raw" : 1}}`
	if got := n.String(); got != want {
		t.Errorf("FromValue:\n得到 %s\n应为 %s", got, want)
	}
	if _, err := FromValue(map[string]any{"x": func() {}}); err == nil {
		t.Error("函数应该出错")
	}
	if _, err := FromValue(0.0 / zero()); err == nil {
		t.Error("NaN 应该出错")
	}
	var back any
	if err := json.Unmarshal(n.Encode(nil), &back); err != nil {
		t.Error("FromValue 的结果不是合法 JSON", err)
	}
}

func zero() float64 { return 0 }

func TestInterfaceAndEqual(t *testing.T) {
	n := MustParse(`{"b":[1,"x",null,true],"a":{"k":2.0}}`)
	want := []KV{{"b", []any{Number("1"), "x", nil, true}}, {"a", []KV{{"k", Number("2.0")}}}}
	if fmt.Sprint(n.Interface()) != fmt.Sprint(want) {
		t.Errorf("Interface: %v", n.Interface())
	}
	back, _ := FromValue(n.Interface())
	if !back.Equal(n) || !n.Equal(back) {
		t.Error("Interface 再转回来应相等")
	}
	eq := [][2]string{{`1`, `1.0`}, {`1e2`, `100`}, {`12345678901234567890`, `1.2345678901234567890e19`}, {`1e400`, `10e399`}, {`"a"`, `"\u0061"`}, {`[1,{"a":null}]`, `[1.0,{"a":null}]`}}
	for _, c := range eq {
		if !MustParse(c[0]).Equal(MustParse(c[1])) {
			t.Errorf("%s 应等于 %s", c[0], c[1])
		}
	}
	ne := [][2]string{{`12345678901234567891`, `12345678901234567890`}, {`1`, `"1"`}, {`{"a":1,"b":2}`, `{"b":2,"a":1}`}, {`[1]`, `[1,2]`}, {`true`, `false`}}
	for _, c := range ne {
		if MustParse(c[0]).Equal(MustParse(c[1])) {
			t.Errorf("%s 不应等于 %s", c[0], c[1])
		}
	}
}

// 多个 goroutine 同时第一次访问同一棵树：要拿到同一批子节点指针，-race 下不报。
func TestConcurrentLazyAccess(t *testing.T) {
	n := MustParse(`{"a":[{"b":"x"},{"b":"y"}],"c":"\n"}`)
	var wg sync.WaitGroup
	got := make([]*Node, 16)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i] = n.Get("a").Index(1).Get("b")
			_ = n.Get("c").Str()
			walk(n)
		}(i)
	}
	wg.Wait()
	for _, g := range got {
		if g != got[0] || g.Str() != "y" {
			t.Fatal("并发访问拿到了不同的子节点")
		}
	}
}

func TestBody(t *testing.T) {
	b := ParseBody([]byte(`{"a":1}`))
	if !b.IsJSON() || string(b.Bytes()) != `{"a":1}` {
		t.Error("JSON 体")
	}
	r := ParseBody([]byte("not json"))
	if r.IsJSON() || string(r.Bytes()) != "not json" {
		t.Error("非 JSON 体")
	}
	if !ParseBody(nil).IsEmpty() || ParseBody(nil).Bytes() != nil {
		t.Error("空体")
	}
}

// ---- 真实抓包 ----

func captures(t testing.TB) []string {
	files, _ := filepath.Glob("../../testdata/private/cap/req*.json")
	if len(files) == 0 {
		t.Skip("没有私有抓包 testdata/private/cap/，跳过")
	}
	return files
}

// 60 个抓包：不改任何东西，解析再序列化字节完全相同；全部展开后也相同；
// 每个字符串的解码和 encoding/json 一样。
func TestCapturesRoundTrip(t *testing.T) {
	for _, file := range captures(t) {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		orig := append([]byte(nil), src...)
		n, err := Parse(src)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if !bytes.Equal(n.Encode(nil), orig) {
			t.Fatalf("%s: 往返字节不同", file)
		}
		walk(n)
		checkStrings(t, file, n)
		if !bytes.Equal(n.Encode(nil), orig) {
			t.Fatalf("%s: 展开后往返字节不同", file)
		}
		// 改一个叶子：结果仍是合法 JSON，且只差这一处。
		m := n.SetKey("model", NewString("changed"))
		var a, b map[string]any
		if err := json.Unmarshal(m.Encode(nil), &a); err != nil {
			t.Fatalf("%s: 改后不是合法 JSON: %v", file, err)
		}
		_ = json.Unmarshal(orig, &b)
		b["model"] = "changed"
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		if !bytes.Equal(ja, jb) {
			t.Fatalf("%s: 改一处后内容不对", file)
		}
	}
}

func checkStrings(t *testing.T, file string, n *Node) {
	switch n.Kind() {
	case KindString:
		var want string
		if err := json.Unmarshal(n.Raw(), &want); err != nil {
			t.Fatal(err)
		}
		if n.Str() != want {
			t.Fatalf("%s: 字符串解码和标准库不同", file)
		}
	case KindArray, KindObject:
		for i := 0; i < n.Len(); i++ {
			checkStrings(t, file, n.Index(i))
		}
	}
}

// ---- 基准测试 ----

// bigRequest 合成一个约 size 字节的请求体，结构像大模型的对话请求：
// system 数组、几百条消息、每条带长文字（含换行、引号、中文转义）、工具列表。
func bigRequest(size int) []byte {
	var b bytes.Buffer
	para := strings.Repeat(`The quick brown fox \"jumps\" over the lazy dog.\n中文段落，带转义 \u4e2d\u6587。\n`, 20)
	b.WriteString(`{"model":"m-1","max_tokens":32000,"stream":true,"metadata":{"user_id":"u_123"},`)
	b.WriteString(`"system":[{"type":"text","text":"You are an agent.\n# Section\n` + para + `","cache_control":{"type":"ephemeral"}}],`)
	b.WriteString(`"tools":[`)
	for i := 0; i < 30; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"tool_%d","description":"%s","input_schema":{"type":"object","properties":{"a":{"type":"string"},"n":{"type":"number","minimum":0.5}},"required":["a"]}}`, i, para[:300])
	}
	b.WriteString(`],"messages":[`)
	for i := 0; b.Len() < size-200; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		fmt.Fprintf(&b, `{"role":"%s","content":[{"type":"text","text":"%s"},{"type":"tool_result","tool_use_id":"t%d","content":[{"type":"text","text":"ok %d"}]}]}`, role, para, i, i)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func Test1MBSampleValid(t *testing.T) {
	src := bigRequest(1 << 20)
	if !json.Valid(src) || len(src) < 1<<20-1000 {
		t.Fatalf("合成样本不对：%d 字节", len(src))
	}
}

func BenchmarkParse1MB(b *testing.B) {
	src := bigRequest(1 << 20)
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		if _, err := Parse(src); err != nil {
			b.Fatal(err)
		}
	}
}

// 标准库对照：encoding/json 只校验。
func BenchmarkStdlibValid1MB(b *testing.B) {
	src := bigRequest(1 << 20)
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		json.Valid(src)
	}
}

// 解析 + 展开全部节点 + 读每个字符串：最坏情况（每个节点都被访问）。
func BenchmarkParseWalkAll1MB(b *testing.B) {
	src := bigRequest(1 << 20)
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		n, _ := Parse(src)
		walkStr(n)
	}
}

func walkStr(n *Node) {
	if n.Kind() == KindString {
		_ = n.Str()
	}
	for i := 0; i < n.Len(); i++ {
		walkStr(n.Index(i))
	}
}

// 典型改写：解析，改最后一条消息里的文字，删 metadata，序列化。
func BenchmarkParseEditEncode1MB(b *testing.B) {
	src := bigRequest(1 << 20)
	b.SetBytes(int64(len(src)))
	var dst []byte
	for b.Loop() {
		n, _ := Parse(src)
		msgs := n.Get("messages")
		last := msgs.Index(msgs.Len() - 1)
		c := last.Get("content")
		t0 := c.Index(0).SetKey("text", NewString("short"))
		last = last.SetKey("content", c.SetIndex(0, t0))
		n = n.SetKey("messages", msgs.SetIndex(msgs.Len()-1, last)).DelKey("metadata")
		dst = n.Encode(dst[:0])
	}
}

// 没改动的序列化：直接复制原始字节。
func BenchmarkEncodeUnchanged1MB(b *testing.B) {
	src := bigRequest(1 << 20)
	n, _ := Parse(src)
	walk(n)
	b.SetBytes(int64(len(src)))
	var dst []byte
	for b.Loop() {
		dst = n.Encode(dst[:0])
	}
}

func BenchmarkCapturesParseEncode(b *testing.B) {
	var srcs [][]byte
	total := 0
	for _, f := range captures(b) {
		s, _ := os.ReadFile(f)
		srcs = append(srcs, s)
		total += len(s)
	}
	b.SetBytes(int64(total))
	var dst []byte
	for b.Loop() {
		for _, s := range srcs {
			n, _ := Parse(s)
			dst = n.Encode(dst[:0])
		}
	}
}

// StrHead 只解码开头；和 Str 的前缀一致。
func TestStrHead(t *testing.T) {
	for _, c := range []struct {
		src   string
		max   int
		head  string
		whole bool
	}{
		{`"abcdef"`, 3, "abc", false},
		{`"abc"`, 3, "abc", true},
		{`"abc"`, 10, "abc", true},
		{`"\n\n<x>rest"`, 5, "\n\n<x>", false},
		{`"aéb\"c"`, 2, "aé", false}, // 解出至少 2 字节就停
		{`"a\"b"`, 10, `a"b`, true},
		{`"😀z"`, 1, "😀", false},
	} {
		n := MustParse(c.src)
		h, w := n.StrHead(c.max)
		if h != c.head || w != c.whole {
			t.Errorf("%s max=%d：得 %q %v，要 %q %v", c.src, c.max, h, w, c.head, c.whole)
		}
		if !strings.HasPrefix(n.Str(), h) {
			t.Errorf("%s：不是 Str 的前缀", c.src)
		}
		// 解码过一次（有缓存）后结果一样。
		if h2, w2 := n.StrHead(c.max); h2[:min(len(h2), len(h))] != h[:min(len(h2), len(h))] || (w2 != w && len(n.Str()) > c.max) {
			t.Errorf("%s：缓存后不同 %q %v", c.src, h2, w2)
		}
	}
}

// 走转义那条路时，也不切断一个字。
func TestStrHeadEscaped(t *testing.T) {
	n := MustParse(`"\"aééb"`)
	for size := 0; size <= 8; size++ {
		h, _ := n.StrHead(size)
		if !utf8.ValidString(h) || !strings.HasPrefix(n.Str(), h) || len(h) < min(size, len(n.Str())) {
			t.Errorf("size=%d：%q", size, h)
		}
	}
}

// AppendEscaped 不加引号；原文字符串去掉引号的部分和它拼起来，还是合法的 JSON 字符串。
func TestAppendEscaped(t *testing.T) {
	if got := string(jsonw.AppendEscaped(nil, "a\"b\\c\n\x01<&>")); got != `a\"b\\c\n\u0001<&>` {
		t.Fatalf("AppendEscaped = %s", got)
	}
	n := MustParse(`"x\ty"`)
	inner := n.Raw()[1 : len(n.Raw())-1]
	b := append([]byte{'"'}, jsonw.AppendEscaped(nil, "前缀\n")...)
	b = append(append(b, inner...), '"')
	if got := MustParse(string(b)).Str(); got != "前缀\nx\ty" {
		t.Fatalf("拼出来 = %q", got)
	}
	if got := string(jsonw.AppendQuoted(nil, "a\"b")); got != `"a\"b"` {
		t.Fatalf("AppendQuoted = %s", got)
	}
}

// TestParseTrusted：合法输入上和 Parse 结果相同；结构对不上时退回 Parse 报错。
func TestParseTrusted(t *testing.T) {
	inputs := []string{
		`null`, `true`, `0`, `-12.50E-03`, `""`, `"a\"b\\"`, `"\\\\"`,
		`  {"a" : 1 ,"b":[1, 2 ,{ }] }  `,
		"\n{\n  \"a\": \"x\\ny\\u00e9\",\n  \"a\": 2\n}\n",
		`[[[[]]],{},"\"\\\/\b\f\n\r\t"]`,
		`{"k\"q":{"x":[true,false,null,{"y":"}]"}]}}`,
		string(bigRequest(64 << 10)),
	}
	for _, file := range captures(t) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		inputs = append(inputs, string(b))
	}
	for _, in := range inputs {
		a := MustParse(in)
		b, err := ParseTrusted([]byte(in))
		if err != nil {
			t.Fatalf("%.40q: %v", in, err)
		}
		if !sameTree(a, b) {
			t.Fatalf("%.40q: ParseTrusted 和 Parse 的树不同", in)
		}
		if !bytes.Equal(b.Encode(nil), []byte(in)) {
			t.Fatalf("%.40q: 往返字节不同", in)
		}
	}
	for _, in := range []string{``, `{`, `{"a"}`, `{"a":1,}`, `[1 2]`, `"a`, `{"a":1} x`, `{1:2}`, `[1]]`, `]`, `{"a":`, `[,1]`} {
		_, errT := ParseTrusted([]byte(in))
		_, err := Parse([]byte(in))
		if errT == nil || err == nil || errT.Error() != err.Error() {
			t.Errorf("%q: ParseTrusted 报 %v，Parse 报 %v，应该相同", in, errT, err)
		}
	}
}

// sameTree 逐层比两棵树：种类、键、原始字节都相同。
func sameTree(a, b *Node) bool {
	if a.Kind() != b.Kind() || !bytes.Equal(a.Raw(), b.Raw()) || a.Len() != b.Len() {
		return false
	}
	for i := 0; i < a.Len(); i++ {
		if a.Kind() == KindObject && a.Key(i) != b.Key(i) {
			return false
		}
		if !sameTree(a.Index(i), b.Index(i)) {
			return false
		}
	}
	return true
}

func BenchmarkParseTrusted1MB(b *testing.B) {
	src := bigRequest(1 << 20)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := ParseTrusted(src); err != nil {
			b.Fatal(err)
		}
	}
}

// TestLazy：Lazy 包的原文和 Parse 读出的一样；不读子节点时不解析；空字节得 null。
func TestLazy(t *testing.T) {
	for _, in := range []string{` {"a":[1,"x\"y",{"b":true}],"c":null} `, `[ ]`, `"s\n"`, `-1.5e3`, `false`, `null`} {
		n := Lazy([]byte(in))
		if n.kidsP.Load() != nil {
			t.Fatalf("%q：还没读就解析了", in)
		}
		if !n.Equal(MustParse(in)) || string(n.Encode(nil)) != in || string(n.Raw()) != in {
			t.Errorf("%q：Lazy 读出的不同", in)
		}
		walk(n)
	}
	if Lazy(nil).Kind() != KindNull {
		t.Error("空字节应该得 null")
	}
	n := Lazy([]byte(`{"a":1}`)).SetKey("b", NewBool(true))
	if n.String() != `{"a":1,"b":true}` {
		t.Errorf("改 Lazy 节点：%s", n)
	}
	defer func() {
		if recover() == nil {
			t.Error("原文不合法时读子节点应该 panic")
		}
	}()
	Lazy([]byte(`{"a":`)).Len()
}

// TestLazyInvalidContent：结构对得上、内容不合法的原文，读子节点时也一定报出来（panic），不会得到没有定义的结果。
func TestLazyInvalidContent(t *testing.T) {
	for _, in := range []string{`{"a":tru}`, `{"a":01}`, `["\x"]`, "[\"\x01\"]"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%q：应该 panic", in)
				}
			}()
			Lazy([]byte(in)).Len()
		}()
	}
}

// TestCleanRaw：干净的原文照给；坏的 UTF-8、落单的代理对转义返回 nil；成对的代理、普通转义算干净。
// Parse、ParseTrusted、Lazy 得到的节点都一样，按节点自己的字节查。
func TestCleanRaw(t *testing.T) {
	cases := []struct {
		in    string
		clean bool
	}{
		{`"abc"`, true},
		{`"中文 😀"`, true},
		{`"😀 é \n \\ud800"`, true}, // 最后一个是反斜杠加文字，不是转义
		{`"😀"`, true},
		{`"\ud800"`, false},
		{`"\udc00x"`, false},
		{`"\ud83dA"`, false},
		{`"\ud83d"`, false},
		{"\"a \xff b\"", false},
		{"\"cut \xe2\x82\"", false},
	}
	for _, c := range cases {
		for name, n := range map[string]*Node{"Parse": MustParse(c.in), "Lazy": Lazy([]byte(c.in))} {
			if got := n.CleanRaw() != nil; got != c.clean {
				t.Errorf("%s %q：CleanRaw 干净=%v，想要 %v", name, c.in, got, c.clean)
			}
		}
		tr, err := ParseTrusted([]byte(c.in))
		if err != nil {
			t.Fatal(err)
		}
		if got := tr.CleanRaw() != nil; got != c.clean {
			t.Errorf("ParseTrusted %q：干净=%v", c.in, got)
		}
		// 放进数组：同一份文档里，干净的和不干净的各算各的。
		arr := MustParse(`["ok",` + c.in + `]`)
		if arr.Index(0).CleanRaw() == nil {
			t.Errorf("%q：同一份文档里干净的字符串也该照给", c.in)
		}
		if got := arr.Index(1).CleanRaw() != nil; got != c.clean {
			t.Errorf("数组里的 %q：干净=%v", c.in, got)
		}
	}
	if NewString("x").CleanRaw() != nil {
		t.Error("新建的节点没有原文")
	}
}

// TestAppendEscapedInvalidUTF8：坏的 UTF-8 换成 �，好的多字节字照写，和 encoding/json 写出的语义相同。
func TestAppendEscapedInvalidUTF8(t *testing.T) {
	for _, s := range []string{"a\xffb", "cut \xe2\x82", "\xf0\x9f\x98", "中文 😀", "\xed\xa0\x80", "ok\"\\\n"} {
		got := jsonw.AppendQuoted(nil, s)
		if !utf8.Valid(got) {
			t.Errorf("%q：写出的不是合法 UTF-8：%q", s, got)
		}
		var a, b string
		want, _ := json.Marshal(s)
		if json.Unmarshal(got, &a) != nil || json.Unmarshal(want, &b) != nil || a != b {
			t.Errorf("%q：写出 %s，encoding/json 写出 %s", s, got, want)
		}
	}
}

// TestAppendCompact：去空白、重复键留最后一个、不干净的字符串重写；规范的原文照搬不建子节点。
func TestAppendCompact(t *testing.T) {
	cases := map[string]string{
		`{"a":1,"b":[true,null,"x"]}`:                     `{"a":1,"b":[true,null,"x"]}`,
		" { \"a\" : 1 ,\n \"b\" : [ 1.0e3 , \"\\/\" ] } ": `{"a":1,"b":[1.0e3,"\/"]}`,
		`{"x":{"t":"s"},"y":2,"x":{"t":"n"}}`:             `{"y":2,"x":{"t":"n"}}`,
		`{"o":{"a":1,"a":2}}`:                             `{"o":{"a":2}}`,
		`["\ud800",{"k":"\udc00 x"}]`:                     `["` + "�" + `",{"k":"` + "�" + ` x"}]`,
		"[\"a\xffb\"]":                                    "[\"a\\ufffdb\"]",
		`{"a":1,"a":2}`:                                   `{"a":2}`,
		`"s"`:                                             `"s"`,
	}
	for in, want := range cases {
		n := MustParse(in)
		if got := string(n.AppendCompact(nil)); got != want {
			t.Errorf("%q → %s，想要 %s", in, got, want)
		}
	}
	// 规范的原文：IsCompact 为真，照搬，不建子节点。
	n := MustParse(`{"a":{"b":[1,2]},"c":"d"}`)
	if !n.IsCompact() || string(n.AppendCompact(nil)) != n.String() || n.kidsP.Load() != nil {
		t.Error("规范的原文应该照搬，不建子节点")
	}
	for _, in := range []string{`{"a":1,"a":2}`, `{"a": 1}`, `{"a":"\ud800"}`} {
		if MustParse(in).IsCompact() {
			t.Errorf("%q 不该算规范", in)
		}
	}
	// 改过的节点：没改的子树照搬，改过的重写。
	m := MustParse(`{"a":{"x":1},"b":{"y":2,"y":3}}`).SetKey("c", NewString("e\xff"))
	if got := string(m.AppendCompact(nil)); got != `{"a":{"x":1},"b":{"y":3},"c":"e\ufffd"}` {
		t.Errorf("改过的节点：%s", got)
	}
}

// TestHasDupKeys：每层分开算，嵌套的同名键不算重复；超过 16 个键时走 map。
func TestHasDupKeys(t *testing.T) {
	many := func(dup bool) string {
		var b strings.Builder
		b.WriteString("{")
		for i := range 40 {
			fmt.Fprintf(&b, `"k%d":{"k%d":[{"k%d":1}]},`, i, i, i)
		}
		if dup {
			b.WriteString(`"k7":0}`)
		} else {
			b.WriteString(`"z":0}`)
		}
		return b.String()
	}
	cases := map[string]bool{
		`{"a":{"a":{"a":1}},"b":["a","a"]}`: false,
		`{"a":1,"b":{"c":1,"c":2}}`:         true,
		`[{"a":1},{"a":2}]`:                 false,
		`{"a":{"x":1},"a":2}`:               true,
		`{"a\"b":1}`:                        true, // 键带转义，按“可能有”算
		many(false):                         false,
		many(true):                          true,
	}
	for in, want := range cases {
		if got := hasDupKeys([]byte(in)); got != want {
			t.Errorf("%.60s：%v，想要 %v", in, got, want)
		}
	}
}

// TestNeedsCleanSameAsUTF8Valid：needsClean 对 UTF-8 的判断和 utf8.Valid 一致（就地判断的两字节、三字节也对）。
func TestNeedsCleanSameAsUTF8Valid(t *testing.T) {
	var cases []string
	for c := 0x80; c < 0x100; c++ {
		for _, c2 := range []byte{0x00, 0x41, 0x80, 0x9f, 0xa0, 0xbf, 0xc0} {
			for _, c3 := range []byte{0x41, 0x80, 0xbf, 0xc0} {
				cases = append(cases, string([]byte{byte(c), c2, c3, 0x80, 'x'}), string([]byte{'a', byte(c)}), string([]byte{byte(c), c2}))
			}
		}
	}
	cases = append(cases, "中文 😀 é", "\xed\xa0\x80", "\xef\xbf\xbd", "\xe0\x80\x80", "\xf4\x90\x80\x80")
	for _, s := range cases {
		if got, want := needsClean([]byte(s)), !utf8.ValidString(s); got != want {
			t.Errorf("% x：needsClean=%v，utf8.Valid 说 %v", s, got, !want)
		}
	}
}
