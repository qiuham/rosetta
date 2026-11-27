package ir

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
)

func sample() *Request {
	yes := true
	t := 0.5
	return &Request{
		Model:         "gpt-5",
		System:        []Block{{Kind: KindText, Text: S("你是助手 <b>&")}},
		Messages:      []Message{{Role: RoleUser, Blocks: []Block{{Kind: KindText, Text: S("hi")}}}, {Role: RoleAssistant, Blocks: []Block{{Kind: KindToolUse, ToolUse: &ToolUse{ID: "call_1", Name: "Bash", Input: json.RawMessage(`{"cmd":"ls"}`)}}}}},
		Tools:         []Tool{{Kind: ToolFunction, Name: "Bash", Schema: json.RawMessage(`{"type":"object"}`)}},
		ParallelTools: &yes,
		Thinking:      Thinking{Mode: ThinkAdaptive, Effort: "high"},
		Sampling:      Sampling{Temperature: &t, Stop: []string{"END"}},
		ToolNames:     map[string]string{"a": "b"},
		Ext:           Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"metadata": json.RawMessage(`{"user_id":"u"}`)}}},
	}
}

// JSON 往返：规则阶段写出去、读回来，内容不变。
func TestMarshalRoundTrip(t *testing.T) {
	r := sample()
	b, err := Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	// Str 读回来引用新解析的字节，结构不能直接 DeepEqual；比较再写一遍的 JSON。
	b2, err := Marshal(back)
	if err != nil || string(b2) != string(b) {
		t.Fatalf("往返不等\n%s\n%s", b, b2)
	}
	if _, err := Unmarshal([]byte(`{"mdl":"x"}`)); err == nil {
		t.Fatal("拼错的键应该报错")
	}
}

// Clone 之后改副本，原件不变。
func TestCloneIndependent(t *testing.T) {
	r := sample()
	c := r.Clone()
	if !reflect.DeepEqual(r, c) {
		t.Fatal("副本和原件不等")
	}
	c.Messages[0].Blocks[0].Text = S("x")
	c.Messages[1].Blocks[0].ToolUse.Name = "y"
	*c.Sampling.Temperature = 1
	c.ToolNames["a"] = "z"
	c.Ext[llm.FormatClaude].Known["metadata"] = nil
	*c.ParallelTools = false
	if !reflect.DeepEqual(r, sample()) {
		t.Fatal("改副本影响了原件")
	}
}

func TestSigPack(t *testing.T) {
	p := SigPack{Ext: map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"gAAA"`), "id": json.RawMessage(`"rs_1"`)}, Model: "gpt-5"}
	s, err := PackSig(llm.FormatResponses, p)
	if err != nil {
		t.Fatal(err)
	}
	f, back, err := UnpackSig(s)
	if err != nil || f != llm.FormatResponses || !reflect.DeepEqual(back, p) {
		t.Fatalf("拆包不对：%v %v %+v", err, f, back)
	}
	if _, _, err := UnpackSig("EqRealClaudeSig"); !errors.Is(err, ErrNotPacked) {
		t.Fatalf("真签名应该是 ErrNotPacked，得到 %v", err)
	}
	for _, bad := range []string{"rs1.", "rs1.responses", "rs1.responses.!!", "rs1.responses.bm90IGpzb24"} {
		if _, _, err := UnpackSig(bad); err == nil || errors.Is(err, ErrNotPacked) {
			t.Fatalf("%q 应该报内容坏了，得到 %v", bad, err)
		}
	}
}

// Str：原文的节点直接复制原始字节；新写的按规矩转义；几段能拼成一个 JSON 字符串。
func TestStr(t *testing.T) {
	n := jsonv.MustParse(`{"a":"xA\n<"}`).Get("a")
	src := StrOf(n)
	if src.String() != "xA\n<" || src.IsEmpty() {
		t.Fatalf("String = %q", src.String())
	}
	if got := string(src.AppendJSON(nil)); got != `"xA\n<"` {
		t.Fatalf("原文没照搬：%s", got)
	}
	b := append([]byte{'"'}, S("Error: ").AppendInner(nil)...)
	b = append(src.AppendInner(b), '"')
	if got := jsonv.MustParse(string(b)).Str(); got != "Error: xA\n<" {
		t.Fatalf("拼出来 = %q", got)
	}
}

// Str 的空串、比较、JSON 读回。
func TestStrEmptyEqualJSON(t *testing.T) {
	src := StrOf(jsonv.MustParse(`"xA\n<"`))
	empty := StrOf(jsonv.MustParse(`""`))
	if !empty.IsEmpty() || !(Str{}).IsEmpty() || !S("").IsEmpty() || S("a").IsEmpty() {
		t.Fatal("IsEmpty 不对")
	}
	if !src.Equal(S("xA\n<")) || src.Equal(S("x")) {
		t.Fatal("Equal 不对")
	}
	if StrOf(jsonv.MustParse(`1`)) != (Str{}) || StrOf(nil) != (Str{}) {
		t.Fatal("不是字符串的节点应该得零值")
	}
	var back Str
	if err := json.Unmarshal([]byte(`"q\"<"`), &back); err != nil || back.String() != `q"<` {
		t.Fatalf("UnmarshalJSON：%v %q", err, back.String())
	}
	if err := json.Unmarshal([]byte(`1`), &back); err == nil {
		t.Fatal("数字应该报错")
	}
}

// TestStrDirtyRaw：原文里落单的代理对转义、坏的 UTF-8 不照搬，换成 U+FFFD，和改前 encoding/json 一样（审查意见）。
// 干净的原文照搬原始字节（例如 \/ 不变）。
func TestStrDirtyRaw(t *testing.T) {
	cases := []struct{ in, json, inner string }{
		{`"sys \ud83d end"`, "\"sys � end\"", "sys � end"},
		{`"bad \udc00 x"`, "\"bad � x\"", "bad � x"},
		{"\"a \xff\xfe b\"", `"a \ufffd\ufffd b"`, `a \ufffd\ufffd b`},
		{`"ok \/ 😀 \n"`, `"ok \/ 😀 \n"`, `ok \/ 😀 \n`},
	}
	for _, c := range cases {
		n := jsonv.MustParse(`{"t":` + c.in + `}`).Get("t")
		s := StrOf(n)
		if got := string(s.AppendJSON(nil)); got != c.json {
			t.Errorf("%q：AppendJSON 得 %s，想要 %s", c.in, got, c.json)
		}
		if got := string(s.AppendInner(nil)); got != c.inner {
			t.Errorf("%q：AppendInner 得 %s，想要 %s", c.in, got, c.inner)
		}
	}
}
