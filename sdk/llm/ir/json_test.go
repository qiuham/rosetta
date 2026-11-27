package ir

import (
	"bytes"
	"encoding/json"
	"testing"

	"rosetta/sdk/jsonv"
)

// AppendJSON 和 encoding/json 按 json 标签写的结果逐字节相同（键名、省略规则、map 排序、数字写法）。
func TestAppendJSONSameAsEncodingJSON(t *testing.T) {
	small := 1e-7
	cases := []*Request{sample(), {Model: "m"}, {Model: "m", Sampling: Sampling{Stop: []string{}, TopP: &small}}}
	for i, r := range cases {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(r); err != nil {
			t.Fatal(err)
		}
		want := bytes.TrimRight(buf.Bytes(), "\n")
		if got := AppendJSON(nil, r); !bytes.Equal(got, want) {
			t.Errorf("第 %d 个：\n得到 %s\n应该 %s", i, got, want)
		}
	}
}

// NewView 搭出的树写出的字节和 AppendJSON 相同；把整棵树（含 Lazy 包的原文）读一遍再读回，内容不变。
func TestViewSameAsAppendJSON(t *testing.T) {
	small := 1e-7
	big := 1e300
	cases := []*Request{sample(), {Model: "m"}, {Model: "m", Sampling: Sampling{Stop: []string{}, TopP: &small, Temperature: &big}},
		{Model: "m", Messages: []Message{}, Tools: []Tool{{Name: "x", Schema: json.RawMessage(" {\"a\": [1, {\"b\":null}]} ")}}}}
	for i, r := range cases {
		v, err := NewView(r)
		if err != nil {
			t.Fatal(err)
		}
		want := AppendJSON(nil, r)
		if got := v.Root.Encode(nil); !bytes.Equal(got, want) {
			t.Errorf("第 %d 个：\n视图 %s\n应该 %s", i, got, want)
		}
		all := jsonv.MustParse(string(want))
		if !v.Root.Equal(all) {
			t.Errorf("第 %d 个：视图和解析出的树不相等", i)
		}
		// 改一个顶层键，逼 Read 重读全部 Lazy 节点。
		back, err := (&View{}).Read(v.Root.SetKey("model", jsonv.NewString("m2")))
		if err != nil {
			t.Fatal(err)
		}
		back.Model = r.Model
		if got := AppendJSON(nil, back); !bytes.Equal(got, want) {
			t.Errorf("第 %d 个读回不同：\n%s\n%s", i, got, want)
		}
	}
}

// Read：没改直接返回原请求；改了的元素重读，没改的元素复制原值，不共享可变部分。
func TestViewRead(t *testing.T) {
	r := sample()
	v, err := NewView(r)
	if err != nil {
		t.Fatal(err)
	}
	if back, _ := v.Read(v.Root); back != r {
		t.Fatal("没改时应该直接返回原请求")
	}
	msgs := v.Root.Get("messages")
	m0 := msgs.Index(0).SetKey("blocks", jsonv.MustParse(`[{"kind":"text","text":"改过"}]`))
	root := v.Root.SetKey("messages", msgs.InsertAt(0, jsonv.MustParse(`{"role":"user","blocks":[]}`)).SetIndex(1, m0))
	back, err := v.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Messages) != 3 || back.Messages[1].Blocks[0].Text.String() != "改过" {
		t.Fatalf("改过的消息没读对：%+v", back.Messages)
	}
	u := back.Messages[2].Blocks[0].ToolUse
	if u == nil || u.Name != "Bash" || u == r.Messages[1].Blocks[0].ToolUse {
		t.Fatalf("没改的消息应该复制原值、不共享指针：%+v", u)
	}
	if back.Tools[0].Name != "Bash" || *back.ParallelTools != true || back.Sampling.Stop[0] != "END" {
		t.Fatalf("其余字段不对：%+v", back)
	}
	back.Messages[2].Blocks[0].ToolUse.Name = "x"
	if r.Messages[1].Blocks[0].ToolUse.Name != "Bash" {
		t.Fatal("改读回的请求不该影响原请求")
	}
	if _, err := v.Read(v.Root.SetKey("thinking", jsonv.MustParse(`{"mod":"x"}`))); err == nil {
		t.Fatal("拼错的键应该报错")
	}
	if _, err := v.Read(v.Root.SetKey("max_tokens", jsonv.MustParse(`"多"`))); err == nil {
		t.Fatal("类型不对应该报错")
	}
}
