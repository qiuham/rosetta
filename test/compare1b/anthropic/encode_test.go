package anthropic

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"rosetta/conv/anthropic"
	"rosetta/core"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit/perfcap"
)

// 转换路的请求体对照（Responses 入口 → Claude 格式上游）：同一个请求，旧的 codec/claude.EncodeRequest 和新转换器的 Build
// 逐字节比。端到端的对照只有几个请求体，这里多跑：
//   - 中间格式 33 个（test/compare1a/testdata/requests.jsonl）；
//   - Claude 请求体（testdata/claude，从旧 codec/claude/testdata 搬来的样例、perfcap 的形状；真实抓包 60 个）先解码成中间格式；
//   - Responses 请求体（testdata/responses/cpa，从旧 codec 搬来；真实抓包 Codex 命令行 4 个）先解码成中间格式。

// encCase 是一个请求体对照样例：ir、claude、responses 三种输入写一种。
type encCase struct {
	name   string
	ir     []byte
	claude []byte
	resp   []byte
	digest bool // 期望值只存散列（真实抓包、很大的形状）
}

// encResult 是期望值文件的一行：请求体（真实抓包只存散列），或错误文字。
type encResult struct {
	Name string `json:"name"`
	Body string `json:"body,omitempty"`
	Err  string `json:"err,omitempty"`
}

const sticky = "0123456789abcdef0123456789abcdef"

func encSynthCases(t testing.TB) []encCase {
	var out []encCase
	f, err := os.Open("../../compare1a/testdata/requests.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for i := 0; sc.Scan(); i++ {
		var line struct {
			IR json.RawMessage `json:"ir"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		out = append(out, encCase{name: "ir" + itoa(i), ir: line.IR})
	}
	b, err := os.ReadFile("testdata/claude/encode_cases.txt")
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(bytes.TrimSpace(l)) > 0 {
			out = append(out, encCase{name: "claude-case" + itoa(i), claude: l})
		}
	}
	for _, n := range []string{"text", "tools", "media", "rs1"} {
		b, err := os.ReadFile("testdata/claude/" + n + ".json")
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, encCase{name: "claude-" + n, claude: b})
	}
	for _, s := range perfcap.Shapes() {
		out = append(out, encCase{name: "shape-" + s.Name, claude: s.Body, digest: true})
	}
	files, _ := filepath.Glob("testdata/responses/cpa/*.cpa.json")
	sort.Strings(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, encCase{name: "responses-" + strings.TrimSuffix(filepath.Base(f), ".cpa.json"), resp: b})
	}
	return out
}

func encPrivateCases(t testing.TB) []encCase {
	caps, _ := filepath.Glob(privateRoot + "/cap/req*.json")
	if len(caps) == 0 {
		return nil
	}
	sort.Strings(caps)
	var out []encCase
	for _, f := range caps {
		out = append(out, encCase{name: "cap-" + strings.TrimSuffix(filepath.Base(f), ".json"), claude: readPrivate(t, strings.TrimPrefix(f, privateRoot+"/")), digest: true})
	}
	for _, c := range codexCaptures(t) {
		out = append(out, encCase{name: "codex-" + c.name, resp: c.body, digest: true})
	}
	return out
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

// newEncode 是新链路：sdk/format/claude 或 sdk/format/responses 解码 → anthropic-key 的 Build（三个转换器转换路的请求体一样）。
func newEncode(c encCase) encResult {
	var r *ir.Request
	var err error
	switch {
	case c.ir != nil:
		r, err = ir.Unmarshal(c.ir)
	case c.claude != nil:
		r, err = claude.Client{}.Decode(&core.Req{Body: c.claude})
	default:
		r, err = responses.Client{}.Decode(&core.Req{Body: c.resp})
	}
	if err == nil {
		var out *core.OutRequest
		now := time.Unix(1763600000, 0)
		out, _, err = anthropic.Key{}.Build(core.Input[ir.Request]{Mid: r, Raw: &core.Req{}},
			&core.Attempt{Node: acctID, ClientFormat: "responses", Caller: callerKey, StickyKey: sticky, N: 1, RequestID: "req0123456789abc", Start: now, Now: now})
		if err == nil {
			return encResult{Name: c.name, Body: bodyText(out.Body, c.digest)}
		}
	}
	return encResult{Name: c.name, Err: err.Error()}
}

func TestEncodeCompare(t *testing.T) {
	check := func(path string, cases []encCase) {
		f, err := os.ReadFile(path)
		if err != nil {
			t.Skipf("没有期望值文件 %s", path)
		}
		want := map[string]encResult{}
		for _, l := range bytes.Split(bytes.TrimSpace(f), []byte("\n")) {
			var r encResult
			if err := json.Unmarshal(l, &r); err != nil {
				t.Fatal(err)
			}
			want[r.Name] = r
		}
		same, errs := 0, 0
		for _, c := range cases {
			got, w := newEncode(c), want[c.name]
			switch {
			case w.Name == "":
				t.Errorf("%s：没有期望值", c.name)
			case w.Err != "" || got.Err != "":
				if w.Err == "" || got.Err == "" || !strings.HasSuffix(got.Err, w.Err) {
					t.Errorf("%s：旧错误 %q，新错误 %q", c.name, w.Err, got.Err)
					continue
				}
				errs++
			case w.Body != got.Body:
				t.Errorf("%s：请求体从第 %d 个字节起不同", c.name, firstDiff(w.Body, got.Body))
			default:
				same++
			}
		}
		t.Logf("%s：%d 个，字节相同 %d，两边都报错 %d", filepath.Base(path), len(cases), same, errs)
		if len(cases) != len(want) {
			t.Errorf("样例 %d 个，期望值 %d 个", len(cases), len(want))
		}
	}
	t.Run("synth", func(t *testing.T) { check("testdata/golden/encode.jsonl", encSynthCases(t)) })
	t.Run("private", func(t *testing.T) {
		pc := encPrivateCases(t)
		if pc == nil {
			t.Skip("本机没有真实抓包")
		}
		check(privateGolden+"/encode.jsonl", pc)
	})
}
