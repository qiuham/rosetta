package agcompare

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"rosetta/conv/antigravity"
	"rosetta/core"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/testkit/perfcap"
	"rosetta/testsupport/fakeag"
)

// 中间格式直接生成请求体的对照：test/compare1a 的 33 个合成中间值（图片、工具、思考参数、采样参数、签名等各种写法），
// 各按 Gemini 模型、Claude 模型跑一遍。旧的是 codec/antigravity 的 EncodeRequest 加 executor/google 的外层；
// 新的是 Converter.Build（第 1 层默认值加合成的官方原文）。比请求体，或两边的错误文字。

var irModels = []string{agModel, "claude-opus-4-6-thinking"}

const (
	irCaller = "k1"
	irSticky = "0123456789abcdef0123456789abcdef"
	irNode   = "ag01"
)

// irInputs 读合成中间值（旧中间格式写出的 JSON，新旧两边的读法一样）。
func irInputs(t testing.TB) [][]byte {
	t.Helper()
	f, err := os.Open(filepath.Join(perfcap.Root(), "test", "compare1a", "testdata", "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var line struct {
			IR json.RawMessage `json:"ir"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		out = append(out, line.IR)
	}
	return out
}

// irRun 对每个输入、每个模型调 enc，记下请求体或错误。
func irRun(t testing.TB, enc func(raw []byte, model string) (string, error)) []record {
	var out []record
	for i, raw := range irInputs(t) {
		for _, m := range irModels {
			s, err := enc(raw, m)
			if err != nil {
				s = "错误：" + err.Error()
			}
			g := "ir-gemini"
			if m != agModel {
				g = "ir-claude"
			}
			out = append(out, record{Name: "synth" + strconv.Itoa(i) + "-" + m, Group: g, Upstream: []string{s}})
		}
	}
	return out
}

// newIR 是新的一边：选项同 newSide（第 1 层默认值 + 第 2 层 model_map；11-26 起默认值不带映射）。
func newIR(t testing.TB) []record {
	o, err := opt.Load(antigravity.Defaults(), []byte(upstreamOptions))
	if err != nil {
		t.Fatal(err)
	}
	if err := o.SetResources(map[string][]byte{o.Agy.Prompt: []byte(fakeag.Prompt)}); err != nil {
		t.Fatal(err)
	}
	return irRun(t, func(raw []byte, model string) (string, error) {
		r, err := ir.Unmarshal(raw)
		if err != nil {
			return "", err
		}
		r.Model = model
		a := &core.Attempt{Node: irNode, NodeAttrs: core.Attrs{antigravity.AttrProject: project}, Caller: irCaller, ClientFormat: "claude",
			StickyKey: irSticky, N: 1, RequestID: fixedID, Start: time.Unix(1763600000, 0), Now: time.Unix(1763600000, 0), Opts: o}
		out, _, err := antigravity.Converter{}.Build(core.MidInput[ir.Request](nil, r), a)
		if err != nil {
			return "", err
		}
		return normalizeUp(string(out.Body)), nil
	})
}

func TestIRRequests(t *testing.T) {
	compare(t, "ir-requests", false, newIR(t))
}
