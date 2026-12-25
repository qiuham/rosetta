// Package compare1a 是第 1 步 1A 的旧行为对照（设计稿 plan-core-sdk.md 9.3 第二关）：同一批输入，
// 新转换器（conv/codex、sdk/format/claude、sdk/format/responses）算出的结果和旧的手写链路（codec/responses、codec/claude）
// 存下的期望值（golden_test.go）逐字节比。期望值由 record_test.go 用旧代码算出；1B 切换时只删 record_test.go。
// 输入照 step1-4.md 第八节：请求 161 个（合成加形状 101、真实抓包 60），回复流 40 条，错误 105 + 288 个；
// 另有 Claude 请求体到 Codex 请求体的端到端，照常和 strip_thinking 各一次。
package compare1a

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit/perfcap"
)

// 固定值和以前的对照一致。
const (
	perfModel = "gpt-5.5"
	node      = "cx01"
	caller    = "k1"
	sticky    = "0123456789abcdef0123456789abcdef"
)

// reqCase 是一个请求样例。ir 是旧中间格式写出的 JSON；body 是 Claude 请求体原文（形状、抓包），两个只有一个。
type reqCase struct {
	name    string
	ir      []byte
	body    []byte
	sad     bool
	strip   bool // 只给端到端对照用：带 strip_thinking 重试标记
	private bool
}

func synthCases(tb testing.TB) []reqCase {
	f, err := os.Open("testdata/requests.jsonl")
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []reqCase
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for i := 0; sc.Scan(); i++ {
		var line struct {
			SAD bool            `json:"sad"`
			IR  json.RawMessage `json:"ir"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			tb.Fatal(err)
		}
		out = append(out, reqCase{name: "synth" + itoa(i), ir: line.IR, sad: line.SAD})
	}
	return out
}

// edgeFile 是边角请求的中间值（旧中间格式写出的 JSON，键是样例名）；由记录器从 edgeRequests 写出，以后只读。
const edgeFile = "testdata/edge_requests.json"

func edgeCases(tb testing.TB) []reqCase {
	b, err := os.ReadFile(edgeFile)
	if err != nil {
		tb.Fatal(err)
	}
	var m map[string][]byte
	if err := json.Unmarshal(b, &m); err != nil {
		tb.Fatal(err)
	}
	var out []reqCase
	for _, name := range sortedKeys(m) {
		out = append(out, reqCase{name: "edge-" + name, ir: m[name]}, reqCase{name: "edge-sad-" + name, ir: m[name], sad: true})
	}
	return out
}

func sortedKeys[T any](m map[string]T) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func shapeCases() []reqCase {
	var out []reqCase
	for _, s := range perfcap.Shapes() {
		out = append(out, reqCase{name: "shape-" + s.Name, body: s.Body})
	}
	return out
}

// captureCases 是 testdata/private/cap 的真实抓包。没有时返回空。
func captureCases(tb testing.TB) []reqCase {
	if _, err := os.Stat(perfcap.PrivateDir("cap")); err != nil {
		return nil
	}
	var out []reqCase
	for _, c := range perfcap.Load(tb) {
		out = append(out, reqCase{name: c.Name, body: c.Body, private: true})
	}
	return out
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

// newBuild 是新链路：新中间格式（Claude 请求体用 sdk/format/claude 解码）→ conv/codex 的 Build。marks 是重试标记。
func newBuild(c reqCase, marks ...string) (*core.OutRequest, error) {
	o := options()
	_ = c.sad // 以前的 system_as_developer 选项（第 2 步删了）：照官方组装，两种样例结果相同
	var r *ir.Request
	var err error
	if c.body != nil {
		r, err = claude.Client{}.Decode(&core.Req{Body: c.body})
		o.ModelMap = map[string]string{"*": perfModel}
	} else {
		r, err = ir.Unmarshal(c.ir)
	}
	if err != nil {
		return nil, err
	}
	a := attempt(&o)
	a.Marks = marks
	out, rd, err := codex.Converter{}.Build(core.MidInput[ir.Request](nil, r), a)
	if err != nil || out.Transport != core.TransportWebSocket {
		return out, err
	}
	return wsRequest(out, rd), nil
}

// wsRequest 取 WebSocket 时的正式请求帧（订阅号的官方形状）：给读者喂一个预热回复的结束事件，它交出正式请求帧。
// 期望值记的就是这一帧（预热帧不带对话内容）。
func wsRequest(out *core.OutRequest, rd core.UpstreamReader[ir.Event]) *core.OutRequest {
	var s core.Step[ir.Event]
	rd.Feed(core.RawEvent{Frame: []byte(`{"type":"response.completed","response":{"id":"resp_prewarm"}}`)}, &s)
	c := *out
	if len(s.Send) == 1 {
		c.Body = s.Send[0]
	}
	return &c
}

// options 是对照用的选项：默认值去掉删计费头（旧的一边是纯编码，不删），错误表留着（Classify 要用）。
func options() codex.Options {
	o := codex.Defaults()
	o.SystemPrompt = llm.SystemPrompt{}
	if err := o.Validate(); err != nil {
		panic(err)
	}
	return o
}

func attempt(o *codex.Options) *core.Attempt {
	t := time.Unix(1763600000, 0)
	return &core.Attempt{Node: node, Opts: o, ClientFormat: string(llm.FormatClaude), Caller: caller, StickyKey: sticky, N: 1,
		RequestID: "req0123456789abc", Start: t, Now: t, BaseURL: "https://chatgpt.com/backend-api/codex"}
}

func requestCases(tb testing.TB) (all []reqCase, nPriv int) {
	all = append(synthCases(tb), shapeCases()...)
	all = append(all, edgeCases(tb)...)
	caps := captureCases(tb)
	return append(all, caps...), len(caps)
}

func TestRequestCompare(t *testing.T) {
	all, nPriv := requestCases(t)
	g := loadPair[goldReq](t, "requests.json")
	same, errs, n := compareRequests(t, g, all, nil)
	t.Logf("请求对照：%d 个（合成加形状 %d，真实抓包 %d），字节相同 %d，两边都报错 %d", n, len(all)-nPriv, nPriv, same, errs)
	if same+errs != n {
		t.Fail()
	}
	finishRecord(t, g, "requests.json")
	g.done(t, nPriv)
}

// compareRequests 用新链路跑每个样例，和期望值比。私有期望值不在时跳过真实抓包。返回相同数、两边都报错数、比了几个。
// 重新生成（recording）时不比，把新值记进 g.fresh，差异记进 g.stats。
func compareRequests(t *testing.T, g *golden[goldReq], cases []reqCase, marks []string) (same, errs, n int) {
	if recording() {
		recordRequests(g, cases, marks)
		return 0, 0, 0
	}
	for _, c := range cases {
		if c.private && !g.hasPriv {
			continue
		}
		n++
		want, ok := g.get(t, c.name)
		if !ok {
			continue
		}
		got, gerr := newBuild(c, marks...)
		switch {
		case want.Err != "" && gerr != nil:
			if !strings.HasSuffix(gerr.Error(), want.Err) {
				t.Errorf("%s：错误文字不同：旧 %q 新 %q", c.name, want.Err, gerr)
				continue
			}
			errs++
			continue
		case want.Err != "" || gerr != nil:
			t.Errorf("%s：旧错误 %q，新错误 %v", c.name, want.Err, gerr)
			continue
		}
		if !bytes.Equal(want.Body, got.Body) {
			t.Errorf("%s：%s", c.name, firstDiff(want.Body, got.Body, c.private))
			continue
		}
		same++
	}
	return same, errs, n
}

// firstDiff 报第一个不同的字节位置。真实抓包只报位置，不打印内容。
func firstDiff(a, b []byte, private bool) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	if private {
		return "第 " + itoa(i) + " 字节起不同（真实抓包，不打印）"
	}
	lo := max(0, i-80)
	return "第 " + itoa(i) + " 字节起不同\n旧: " + string(a[lo:min(len(a), i+120)]) + "\n新: " + string(b[lo:min(len(b), i+120)])
}
