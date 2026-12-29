package antigravity_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"rosetta/conv/antigravity"
	"rosetta/core/coretest"
	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/testsupport/fakeag"
)

// 一次尝试的合同（设计稿 5.2、8.4 coretest.Attempt）对 Antigravity 转换器全跑一遍：
// 四种流式组合里用得到的（上游都是流式）、签名分片、工具名还原、换节点重建、401 刷新、没有说明的 429、非 2xx 回复头只交一次。

// withProject 包着转换器，给每次尝试补上项目编号（业务包的凭据给；testkit 的假凭据没有）；节点没给选项时用 agOpts()。
type withProject struct{ antigravity.Converter }

func (w withProject) Build(in convert.Input[ir.Request], a *convert.Attempt) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	a.NodeAttrs = convert.Attrs{antigravity.AttrProject: "proj-" + a.Node}
	if a.Opts == nil {
		a.Opts = defaultOpts
	}
	return w.Converter.Build(in, a)
}

// agOpts 是第 1 层默认值叠上 layers，加合成的资源（fakeag.Prompt；真的原文是官方提示，不进仓库）。
func agOpts(tb testing.TB, layers ...string) *antigravity.Options {
	tb.Helper()
	var ls [][]byte
	for _, l := range layers {
		ls = append(ls, []byte(l))
	}
	o, err := opt.Load(antigravity.Defaults(), ls...)
	if err == nil {
		err = o.SetResources(map[string][]byte{o.Agy.Prompt: []byte(fakeag.Prompt)})
	}
	if err != nil {
		tb.Fatal(err)
	}
	return o
}

var defaultOpts = func() *antigravity.Options {
	o := antigravity.Defaults()
	if err := o.Validate(); err != nil {
		panic(err)
	}
	if err := o.SetResources(map[string][]byte{o.Agy.Prompt: []byte(fakeag.Prompt)}); err != nil {
		panic(err)
	}
	return &o
}()

// compact 去掉请求体里 protojson 的空格（逗号后面的），方便按字符串找。
func compact(b []byte) string {
	n, err := jsonv.Parse(b)
	if err != nil {
		return string(b)
	}
	return string(n.AppendCompact(nil))
}

func sse(r fakeag.Reply) coretest.Reply {
	if r.Status != http.StatusOK {
		return coretest.Reply{Status: r.Status, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(r.Body)}
	}
	var b bytes.Buffer
	for _, e := range r.Events {
		b.WriteString("data: " + e + "\r\n\r\n")
	}
	return coretest.Reply{Status: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: b.Bytes()}
}

func claudeBody(stream bool, extra string) []byte {
	b, _ := json.Marshal(stream)
	return []byte(`{"model":"gemini-4-neon-high","max_tokens":100,"stream":` + string(b) + extra + `,"messages":[{"role":"user","content":"你好"}]}`)
}

func respBody(stream bool) []byte {
	b, _ := json.Marshal(stream)
	return []byte(`{"model":"gemini-4-neon-high","stream":` + string(b) + `,"input":"你好"}`)
}

var longTool = "mcp__" + strings.Repeat("server", 10) + "__search_documents_by_keyword"

// callShortTool 按上游收到的请求里的工具名（缩短过的）回一个工具调用。
func callShortTool(r coretest.Recorded) coretest.Reply {
	var body struct {
		Request struct {
			Tools []struct {
				FunctionDeclarations []struct{ Name string } `json:"functionDeclarations"`
			} `json:"tools"`
		} `json:"request"`
	}
	_ = json.Unmarshal(r.Body, &body)
	name := ""
	if t := body.Request.Tools; len(t) == 1 && len(t[0].FunctionDeclarations) == 1 {
		name = t[0].FunctionDeclarations[0].Name
	}
	return sse(fakeag.Stream(fakeag.Chunk(`{"functionCall":{"id":"c1","name":"`+name+`","args":{"q":"x"}}}`, "STOP", fakeag.Usage)))
}

func want200(ctype string) func(t *testing.T, r *coretest.AttemptResult) {
	return func(t *testing.T, r *coretest.AttemptResult) {
		if r.Status != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), ctype) {
			t.Fatalf("回 %d %s，要 200 %s：%s", r.Status, r.Header.Get("Content-Type"), ctype, r.Body)
		}
		for _, u := range r.Upstream {
			if !strings.HasSuffix(u.Path, "/v1internal:streamGenerateContent") {
				t.Errorf("上游路径：%s", u.Path)
			}
		}
	}
}

var requestIDRe = regexp.MustCompile(`"project":"(proj-n[0-9])","requestId":"agent/[0-9a-f-]+/[0-9]+/[0-9a-f-]+/([0-9])"`)

// 签名分片：签名不和文字在同一个 part 里。开头只有签名的 part 挂到下一个块（思考）；思考分几段，签名在单独的空 part 里；
// 回答文字后面只有签名的 part 丢掉；工具调用带自己的签名。
var splitSig = fakeag.Stream(
	fakeag.Chunk(`{"text":"","thoughtSignature":"P0"}`, "", ""),
	fakeag.Chunk(`{"text":"先想","thought":true}`, "", ""),
	fakeag.Chunk(`{"text":"再想","thought":true}`, "", ""),
	fakeag.Chunk(`{"thought":true,"thoughtSignature":"S1"}`, "", ""),
	fakeag.Chunk(`{"text":"我去读"}`, "", ""),
	fakeag.Chunk(`{"text":"","thoughtSignature":"TX"}`, "", ""),
	fakeag.Chunk(`{"functionCall":{"id":"c1","name":"Read","args":{"file_path":"/a"}},"thoughtSignature":"F1"}`, "STOP", fakeag.Usage),
)

// sigsOf 拆开回复里的 rs1 签名，按出现顺序返回里面的 thoughtSignature。
func sigsOf(t *testing.T, body []byte) []string {
	t.Helper()
	var out []string
	for _, m := range regexp.MustCompile(`"(?:signature|encrypted_content)":"(rs1\.[^"]+)"`).FindAllSubmatch(body, -1) {
		f, p, err := ir.UnpackSig(string(m[1]))
		if err != nil || f != llm.FormatAntigravity {
			t.Fatalf("签名拆不开：%v %s", err, f)
		}
		var s string
		_ = json.Unmarshal(p.Ext["thoughtSignature"], &s)
		out = append(out, s)
	}
	return out
}

func TestAttemptContract(t *testing.T) {
	entries := map[string]convert.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}, "POST /v1/responses": responses.Client{}}
	o := agOpts(t, `errors: [{status: 401, signal: credential_invalid}, {status: 429, code: RATE_LIMIT_EXCEEDED, signal: retry_other}]`)
	opts := func(string) any { return o }
	ok := sse(fakeag.Text("你好呀"))
	tools := `,"tools":[{"name":"` + longTool + `","input_schema":{"type":"object","properties":{"q":{"type":"string"}}}}]`
	rateLimited := sse(fakeag.GoogleError(429, "RESOURCE_EXHAUSTED", "Rate limited.", `[{"reason":"RATE_LIMIT_EXCEEDED"}]`))
	bare := sse(fakeag.GoogleError(429, "RESOURCE_EXHAUSTED", "Resource has been exhausted (e.g. check quota).", ""))
	webSearch := `,"tools":[{"type":"web_search_20250305","name":"web_search"}]`
	cases := []coretest.AttemptCase{
		{Name: "四种流式组合/Claude 流式-上游流式", EntryPath: "POST /v1/messages", Body: claudeBody(true, ""), Replies: []coretest.Reply{ok}, Check: want200("text/event-stream")},
		{Name: "四种流式组合/Claude 非流式-上游流式", EntryPath: "POST /v1/messages", Body: claudeBody(false, ""), Replies: []coretest.Reply{ok}, Check: want200("application/json")},
		{Name: "四种流式组合/Responses 流式-上游流式（走转换）", EntryPath: "POST /v1/responses", Body: respBody(true), Replies: []coretest.Reply{ok}, Check: want200("text/event-stream")},
		{Name: "四种流式组合/Responses 非流式-上游流式", EntryPath: "POST /v1/responses", Body: respBody(false), Replies: []coretest.Reply{ok}, Check: want200("application/json")},
		{Name: "签名分片/Claude", EntryPath: "POST /v1/messages", Body: claudeBody(false, ""), Replies: []coretest.Reply{sse(splitSig)}, Check: checkSplitClaude},
		{Name: "签名分片/Responses 流式", EntryPath: "POST /v1/responses", Body: respBody(true), Replies: []coretest.Reply{sse(splitSig)}, Check: checkSplitResponses},
		{Name: "工具名还原", EntryPath: "POST /v1/messages", Body: claudeBody(true, tools), Replies: []coretest.Reply{{From: callShortTool}}, Check: checkToolName},
		{Name: "换节点重建状态", EntryPath: "POST /v1/messages", Body: claudeBody(true, tools), Nodes: 2,
			Replies: []coretest.Reply{rateLimited, {From: callShortTool}}, Check: checkSwitch},
		{Name: "401 刷新后同节点再试", EntryPath: "POST /v1/messages", Body: claudeBody(true, ""), Nodes: 2,
			Replies: []coretest.Reply{sse(fakeag.GoogleError(401, "UNAUTHENTICATED", "bad token", "")), ok}, Check: wantAttempts(2, true, 200)},
		{Name: "没有说明的 429 回错不换节点", EntryPath: "POST /v1/messages", Body: claudeBody(true, ""), Nodes: 2,
			Replies: []coretest.Reply{bare, ok}, Check: wantAttempts(1, true, 429)},
		{Name: "回复头只交一次（非 2xx）", EntryPath: "POST /v1/messages", Body: claudeBody(true, ""),
			Replies: []coretest.Reply{sse(fakeag.GoogleError(500, "INTERNAL", "boom", ""))}, Check: wantAttempts(1, true, 500)},
		{Name: "网页搜索工具回 400，不发上游", EntryPath: "POST /v1/messages", Body: claudeBody(true, webSearch), Check: wantAttempts(0, true, 400)},
	}
	coretest.Attempt(t, entries, convert.Upstream[ir.Request, ir.Event](withProject{}), opts, cases)
}

// wantAttempts 查上游请求数、是不是都发给同一个节点、回给客户端的状态码。
func wantAttempts(n int, sameNode bool, status int) func(t *testing.T, r *coretest.AttemptResult) {
	return func(t *testing.T, r *coretest.AttemptResult) {
		same := true
		for _, u := range r.Upstream {
			same = same && u.Node == r.Upstream[0].Node
		}
		if len(r.Upstream) != n || same != sameNode || r.Status != status {
			t.Fatalf("上游 %d 个请求（同一个节点 %v），回 %d；要 %d 个（%v），回 %d", len(r.Upstream), same, r.Status, n, sameNode, status)
		}
	}
}

func checkSplitClaude(t *testing.T, r *coretest.AttemptResult) {
	want200("application/json")(t, r)
	var m struct {
		Content []struct{ Type, Thinking, Text string } `json:"content"`
	}
	_ = json.Unmarshal(r.Body, &m)
	var kinds []string
	for _, c := range m.Content {
		kinds = append(kinds, c.Type+":"+c.Thinking+c.Text)
	}
	if got := strings.Join(kinds, " "); got != "thinking:先想再想 text:我去读 tool_use: thinking:" {
		t.Errorf("块：%s", got)
	}
	// 同一个思考块上 P0、S1 两个签名增量，Claude 入口留最后一个；工具调用的签名放进后面补的思考块。
	if got := strings.Join(sigsOf(t, r.Body), ","); got != "S1,F1" {
		t.Errorf("签名（回答文字后面的 TX 丢掉）：%s", got)
	}
}

func checkSplitResponses(t *testing.T, r *coretest.AttemptResult) {
	want200("text/event-stream")(t, r)
	if len(sigsOf(t, r.Body)) == 0 {
		t.Errorf("回复里没有 rs1 签名")
	}
}

func checkToolName(t *testing.T, r *coretest.AttemptResult) {
	if bytes.Contains(r.Upstream[0].Body, []byte(longTool)) || !strings.Contains(compact(r.Upstream[0].Body), `"mcp__search_documents_by_keyword"`) {
		t.Errorf("发给上游的工具名要缩短")
	}
	if !bytes.Contains(r.Body, []byte(`"name":"`+longTool+`"`)) {
		t.Errorf("回复里的工具名没还原成原名")
	}
}

// checkSwitch：第一个节点 429 换到第二个；第二次尝试从只读输入重新生成（project 是新节点的、requestId 的步号是第 2 次），反向表照样还原。
func checkSwitch(t *testing.T, r *coretest.AttemptResult) {
	wantAttempts(2, false, 200)(t, r)
	for i, u := range r.Upstream {
		m := requestIDRe.FindStringSubmatch(compact(u.Body))
		if m == nil || string(m[1]) != "proj-"+u.Node || string(m[2]) != string(rune('1'+i)) {
			t.Errorf("第 %d 次尝试的 project、requestId 不对", i+1)
		}
	}
	if !bytes.Contains(r.Body, []byte(`"name":"`+longTool+`"`)) {
		t.Errorf("换节点以后回复里的工具名没还原")
	}
}

// 节点没有项目编号时 Build 报错（业务包的凭据没给 Attrs["project"]），不发上游。
func TestNoProject(t *testing.T) {
	cases := []coretest.AttemptCase{{Name: "没有项目编号", EntryPath: "POST /v1/messages", Body: claudeBody(true, ""),
		Check: func(t *testing.T, r *coretest.AttemptResult) {
			if r.Status != 400 || len(r.Upstream) != 0 || !bytes.Contains(r.Body, []byte("没有项目编号")) {
				t.Fatalf("回 %d，上游 %d 个请求：%s", r.Status, len(r.Upstream), r.Body)
			}
		}}}
	coretest.Attempt(t, map[string]convert.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}},
		convert.Upstream[ir.Request, ir.Event](antigravity.Converter{}), func(string) any { return defaultOpts }, cases)
}
