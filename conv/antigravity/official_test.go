package antigravity_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"rosetta/conv/antigravity"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/testkit"
	"rosetta/sdk/testkit/perfcap"
)

// 第四关（设计稿 7.4）：照官方 agy 1.5.18 组装的请求，经核心真正的传输（TLS 档案、HTTP/1.1 头块）写到本机的假上游，
// 拿线上的字节和官方 agy 的样本比。只离线，不发真实请求。
//
// 输入：Claude Code 2.1.331 指向本机时真的发出的请求（形状对应：claude -p 的 p-local、p-local-key → agy -p 的 p-unset；
// 交互式的 tui-local → agy 交互式的 tui-unset，含起标题）。Responses 入口用同样的对话改写成 Responses 请求（toResponses）。
// 答案：agy 样本 testdata/private/official/agy/1.5.18/ 里同一种请求（对照：1.5.16 的样本配 1.5.16 的选项值，TestOfficialOld）。一段对话共用一个核心（会话状态留着），
// 假上游照 agy 样本回（官方真回的）。
//
// 两边不是同一段对话（问的话、会话号、工作目录、工具都不同），按结构比（agySkeleton）：
//   - 请求行、请求头（名字、顺序、大小写、值）逐个比；Authorization、Content-Length 只比类型（允许清单）。
//   - 请求体：外层和 request 的键、顺序逐个比；project、model、userAgent、requestType、generationConfig、labels 的值逐个比；
//     requestId 拆成几段比（编号比形状，毫秒比类型，步号比值）。
//   - systemInstruction：官方原文逐字比。随会话变的三个值（工作目录、HOME、对话编号）两边各自换成占位再比；工作目录、HOME
//     只比类型（抓包机器的信息），对话编号和 labels.cascade_id 一致。
//   - contents：每项的角色、各 part 的键逐个比。用户回合的文字比包法（USER_REQUEST、ADDITIONAL_METADATA、USER_SETTINGS_CHANGE
//     的写法和顺序、选了哪个模型的那段逐字），用户的原话不比、本地时间只比类型；网关挪进来的客户端系统提示（用户 11-24 定）
//     先拿掉，另查它在不在（TestOfficialClientPrompt）。-p 的重启消息逐字比，时间只比类型。
//   - 模型回合：只比工具调用、工具结果、回答文字这几种 part 的键；思考 part 和回答文字上的签名不比（已知差异：输入的历史
//     来自别的上游，签名不是 agy 的；网关在真实链路里也丢回答文字上的签名，照 CPA）。工具调用的编号、名字、参数是对话内容，不比。
//   - tools：客户端的工具（用户 11-24 定），只比装法：一个 functionDeclarations、每个声明的键、schema 的类型名大写。
//   - 写法：请求体逗号后面加不加空格（agy.json_style）和样本一样（jsonStyle；骨架按结构比，看不出空白）。
// 连接层：每个请求走的连接和样本的 ClientHello 比（TestOfficialConn 那套）。

const (
	agyVersion    = "1.5.18" // 现在照的版本（official.yaml 的 client_version）
	agyOldVersion = "1.5.16" // 对照：选项切回这一版的值，和这一版的样本比（TestOfficialOld）
	ccVersion     = "2.1.331"
	agyHost       = "daily-cloudcode-pa.googleapis.com"
	agyProject    = "aicode-consumers" // 订阅号的项目编号（样本 loadCodeAssist 回的 cloudaicompanionProject）
)

// agyDir 是现在版本的样本目录。
func agyDir(parts ...string) string { return cur.dir(parts...) }

func ccDir(parts ...string) string {
	return filepath.Join(append([]string{perfcap.PrivateDir("official"), "claude-code", ccVersion}, parts...)...)
}

// agyPair 是一对：本机的 Claude Code 请求（输入）和 agy 样本里同一种请求（答案，回复也取它的）。title：起标题的请求。
type agyPair struct {
	in, off string
	title   bool
}

// agyConvo 是一段对话：同一个核心按顺序发。
type agyConvo struct {
	name  string
	tui   bool
	pairs []agyPair
}

const sgc = "-v1internal:streamGenerateContent"

// agySet 是一个 agy 版本的样本和让请求照这一版的选项。
type agySet struct {
	ver    string
	convos []agyConvo
	// plain、run2、title 是反推资源用的样本：第一轮主请求、-p 第二轮主请求、起标题请求；tool 是 p-unset/tool 第一个请求。
	plain, run2, title, tool string
	toolSandbox              bool   // tool 样本的系统提示比 plain 少 terminal_sandbox 一节（1.5.16；TestOfficialToolSampleSystem）
	layer                    string // 叠在第 1 层默认值上的选项：切到这一版的值（现在的版本是空的）
}

func (s agySet) dir(parts ...string) string {
	return filepath.Join(append([]string{perfcap.PrivateDir("official"), "agy", s.ver}, parts...)...)
}

// cur 是现在照的版本 1.5.18（样本 11-27 录，rosetta-experiments/（不在仓库里）capture-agy-1518-report.md）。
var cur = agySet{ver: agyVersion, convos: []agyConvo{
	{"p-unset/plain", false, []agyPair{{"p-local/plain/000-local_v1_messages", "p-unset/plain/023" + sgc, false}}},
	{"p-unset/tool", false, []agyPair{
		{"p-local-key/tool/000-local_v1_messages", "p-unset/tool/021" + sgc, false},
		{"p-local-key/tool/001-local_v1_messages", "p-unset/tool/025" + sgc, false}}},
	{"p-unset/two-turn", false, []agyPair{
		{"p-local-key/two-turn/run-1/000-local_v1_messages", "p-unset/two-turn/run-1/020" + sgc, false},
		{"p-local-key/two-turn/run-2/000-local_v1_messages", "p-unset/two-turn/run-2/020" + sgc, false}}},
	{"tui-unset/two-turn", true, []agyPair{
		{"tui-local/turn1/L002-local_v1_messages", "tui-unset/two-turn/026" + sgc, true}, // 起标题（checkpoint）
		{"tui-local/turn1/L003-local_v1_messages", "tui-unset/two-turn/027" + sgc, false},
		{"tui-local/turn2/L004-local_v1_messages", "tui-unset/two-turn/031" + sgc, false}}},
}, plain: "p-unset/plain/023" + sgc, run2: "p-unset/two-turn/run-2/020" + sgc, title: "tui-unset/two-turn/026" + sgc,
	tool: "p-unset/tool/021" + sgc}

// old 是 1.5.16（样本 11-24 录）：选项换回 1.5.16 的值（版本号、User-Agent 的 cl=、资源名、不写 trajectory_source、逗号后加空格），
// 证明随版本变的都在选项里，切得回去。
var old = agySet{ver: agyOldVersion, convos: []agyConvo{
	{"p-unset/plain", false, []agyPair{{"p-local/plain/000-local_v1_messages", "p-unset/plain/022" + sgc, false}}},
	{"p-unset/tool", false, []agyPair{
		{"p-local-key/tool/000-local_v1_messages", "p-unset/tool/020" + sgc, false},
		{"p-local-key/tool/001-local_v1_messages", "p-unset/tool/024" + sgc, false}}},
	{"p-unset/two-turn", false, []agyPair{
		{"p-local-key/two-turn/run-1/000-local_v1_messages", "p-unset/two-turn/run-1/020" + sgc, false},
		{"p-local-key/two-turn/run-2/000-local_v1_messages", "p-unset/two-turn/run-2/019" + sgc, false}}},
	{"tui-unset/two-turn", true, []agyPair{
		{"tui-local/turn1/L002-local_v1_messages", "tui-unset/two-turn/028" + sgc, true},
		{"tui-local/turn1/L003-local_v1_messages", "tui-unset/two-turn/029" + sgc, false},
		{"tui-local/turn2/L004-local_v1_messages", "tui-unset/two-turn/032" + sgc, false}}},
}, plain: "p-unset/plain/022" + sgc, run2: "p-unset/two-turn/run-2/019" + sgc, title: "tui-unset/two-turn/028" + sgc,
	tool: "p-unset/tool/020" + sgc, toolSandbox: true, layer: `client_version: 1.5.16
agy:
  prompt: agy/1.5.16/prompt.json
  labels: {trajectory_source: ""}
  json_style: spaced
  headers:
    - {name: Host}
    - {name: User-Agent, value: "antigravity/cli/{version} (aidev_client; os_type=linux; arch=amd64; cl=1028571191; auth_method=consumer)"}
    - {name: Content-Length}
    - {name: Authorization}
    - {name: Content-Type, value: application/json}
    - {name: Accept-Encoding, value: gzip}
`}

// ---------- 官方原文的资源：测试从样本里反推（不和被测代码共用组装代码；运维用 scripts/agy-prompt.py 生成同样的东西） ----------

var (
	timeRe = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(Z|[+-][0-9]{2}:[0-9]{2})`)
	wsRe   = regexp.MustCompile(`(?m)^Command Working Directory: (.+)$`)
	homeRe = regexp.MustCompile(`(?m)^App Data Directory: (.+)/\.gemini/antigravity-cli$`)
)

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("没有 agy 样本（%s）：第四关没验证", path)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func dig(m any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m = m.(map[string]any)[k]
		case int:
			a := m.([]any)
			if k < 0 {
				k += len(a)
			}
			m = a[k]
		}
	}
	return m
}

func between(s, tag string) string {
	_, rest, _ := strings.Cut(s, "<"+tag+">\n")
	v, _, _ := strings.Cut(rest, "\n</"+tag+">")
	return v
}

// placeholders 把系统提示里随会话变的值换成占位：工作目录、HOME（看 Command Working Directory、App Data Directory 两行）、
// 对话编号。返回换好的文字和两个值。
func placeholders(sys, conv string) (string, string, string) {
	ws, home := "", ""
	if m := wsRe.FindStringSubmatch(sys); m != nil {
		ws = m[1]
	}
	if m := homeRe.FindStringSubmatch(sys); m != nil {
		home = m[1]
	}
	vals := [][2]string{{ws, "{{workspace}}"}, {home, "{{home}}"}}
	if len(home) > len(ws) {
		vals[0], vals[1] = vals[1], vals[0]
	}
	for _, v := range vals {
		if v[0] != "" {
			sys = strings.ReplaceAll(sys, v[0], v[1])
		}
	}
	if conv != "" { // 起标题的请求没有 labels，系统提示里也没有对话编号
		sys = strings.ReplaceAll(sys, conv, "{{conversation_id}}")
	}
	return sys, ws, home
}

// agyPrompt 从 s 的样本反推资源 agy.prompt。
func agyPrompt(t *testing.T, s agySet) []byte {
	t.Helper()
	main := readJSON(t, s.dir(s.plain+".req.body"))
	run2 := readJSON(t, s.dir(s.run2+".req.body"))
	title := readJSON(t, s.dir(s.title+".req.body"))
	sys, _, _ := placeholders(dig(main, "request", "systemInstruction", "parts", 0, "text").(string), dig(main, "request", "labels", "cascade_id").(string))
	first := dig(main, "request", "contents", 0, "parts", 0, "text").(string)
	settings := between(first, "USER_SETTINGS_CHANGE")
	settings = regexp.MustCompile(`from None to (.+?)\. `).ReplaceAllString(settings, "from None to {{model}}. ")
	restart := dig(run2, "request", "contents", -1, "parts", 0, "text").(string)
	restart = regexp.MustCompile(`timestamp=\S+`).ReplaceAllString(restart, "timestamp={{timestamp}}")
	b, _ := json.Marshal(map[string]string{"system": sys, "metadata": timeRe.ReplaceAllString(between(first, "ADDITIONAL_METADATA"), "{{time}}"),
		"settings_change": settings, "system_message": restart, "title": dig(title, "request", "systemInstruction", "parts", 0, "text").(string),
		"workspace": "/home/user/project", "home": "/home/user"})
	return b
}

// mapToAgy 是样本用的模型名映射：Claude Code 发 claude-*，agy 的样本是它的默认模型 gemini-4-neon-high。
// 11-26 起第 1 层默认值不放映射（照 CPA），对照官方时作为第 2 层写上，同用户在插件设置里写的。
const mapToAgy = `model_map: {"claude-*": gemini-4-neon-high}`

// officialOpts 是第 1 层默认值、第 2 层 mapToAgy 加从样本反推的资源（layers 是再叠的层）。
func officialOpts(t *testing.T, layers ...string) *antigravity.Options {
	t.Helper()
	return setOpts(t, cur, layers...)
}

// setOpts 同 officialOpts，照 s 那一版：先叠 s.layer，资源从 s 的样本反推。
func setOpts(t *testing.T, s agySet, layers ...string) *antigravity.Options {
	t.Helper()
	ls := [][]byte{[]byte(mapToAgy), []byte(s.layer)}
	for _, l := range layers {
		ls = append(ls, []byte(l))
	}
	o, err := opt.Load(antigravity.Defaults(), ls...)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.SetResources(map[string][]byte{o.Agy.Prompt: agyPrompt(t, s)}); err != nil {
		t.Fatal(err)
	}
	return o
}

// ---------- 输入 ----------

// ccInput 读本机 Claude Code 请求：.req.wire 的头（去掉传输和凭据的头）、.req.body 的体。
func ccInput(t *testing.T, name string) (http.Header, []byte) {
	t.Helper()
	raw, err := os.ReadFile(ccDir(name) + ".req.wire")
	if err != nil {
		t.Skipf("没有 Claude Code 本机样本 %s：第四关没验证", name)
	}
	w, err := testkit.ParseWire(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(ccDir(name) + ".req.body")
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	for _, f := range w.Header {
		switch strings.ToLower(f.Name) {
		case "host", "connection", "content-length", "accept-encoding", "authorization", "x-api-key":
		default:
			h.Add(f.Name, f.Value)
		}
	}
	return h, body
}

// offWire 读现在版本的 agy 样本里的一个请求（头文件、体）。
func offWire(t *testing.T, name string) *testkit.Wire {
	t.Helper()
	return offWireAt(t, agyDir(name))
}

// offWireAt 读 agy 样本里的一个请求；path 是样本文件去掉 .req.headers 的路径。
func offWireAt(t *testing.T, path string) *testkit.Wire {
	t.Helper()
	name := filepath.Base(path)
	hb, err := os.ReadFile(path + ".req.headers")
	if err != nil {
		t.Skipf("没有 agy 样本 %s：第四关没验证", name)
	}
	w, err := testkit.ParseHeaderFile(hb)
	if err != nil {
		t.Fatal(err)
	}
	if w.Body, err = os.ReadFile(path + ".req.body"); err != nil {
		t.Fatal(err)
	}
	return w
}

// offReply 是 agy 样本里这个请求的回复（path 同 offWireAt），写成 HTTP/1.1 回复的字节（假上游照它回）。
func offReply(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path + ".resp.body")
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n"), b...)
}

// toResponses 把 Claude Code 的请求改写成一个 Responses 客户端说同样的话：系统提示（不要 billing 块）当 instructions，
// role: system 的消息写成 developer 消息；思考块不带（Responses 带不回别家的签名）；工具调用、工具结果写成 function_call、
// function_call_output。
func toResponses(t *testing.T, ccBody []byte) []byte {
	t.Helper()
	var cc struct {
		Model  string `json:"model"`
		System []struct {
			Text string `json:"text"`
		} `json:"system"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Schema      json.RawMessage `json:"input_schema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(ccBody, &cc); err != nil {
		t.Fatal(err)
	}
	type obj = map[string]any
	var sys []string
	for _, s := range cc.System {
		if !strings.HasPrefix(s.Text, "x-anthropic-billing-header:") {
			sys = append(sys, s.Text)
		}
	}
	var input []obj
	for _, m := range cc.Messages {
		input = append(input, respItems(t, m.Role, m.Content)...)
	}
	var tools []obj
	for _, tl := range cc.Tools {
		if tl.Name != "" && len(tl.Schema) > 0 {
			tools = append(tools, obj{"type": "function", "name": tl.Name, "description": tl.Description, "parameters": tl.Schema})
		}
	}
	b, _ := json.Marshal(obj{"model": cc.Model, "stream": true, "instructions": strings.Join(sys, "\n\n"), "input": input, "tools": tools})
	return b
}

// ccBlock 是 Claude 消息里的一块（toResponses 用）。
type ccBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

// respItems 把一条 Claude 消息写成 Responses 的输入项：文字一条消息，工具调用、工具结果各一项。
func respItems(t *testing.T, role string, content json.RawMessage) []map[string]any {
	type obj = map[string]any
	var blocks []ccBlock
	var s string
	if json.Unmarshal(content, &s) == nil {
		blocks = []ccBlock{{Type: "text", Text: s}}
	} else if err := json.Unmarshal(content, &blocks); err != nil {
		t.Fatal(err)
	}
	kind := "input_text"
	switch role {
	case "system":
		role = "developer"
	case "assistant":
		kind = "output_text"
	}
	var items, texts []obj
	for _, b := range blocks {
		switch b.Type {
		case "text":
			texts = append(texts, obj{"type": kind, "text": b.Text})
		case "tool_use":
			items = append(items, obj{"type": "function_call", "call_id": b.ID, "name": b.Name, "arguments": string(b.Input)})
		case "tool_result":
			out := ""
			if json.Unmarshal(b.Content, &out) != nil {
				var parts []ccBlock
				_ = json.Unmarshal(b.Content, &parts)
				for _, p := range parts {
					out += p.Text
				}
			}
			items = append(items, obj{"type": "function_call_output", "call_id": b.ToolUseID, "output": out})
		}
	}
	if len(texts) > 0 {
		items = append(items, obj{"role": role, "content": texts})
	}
	return items
}

// ---------- 结构骨架 ----------

// agySkeleton 把一个 agy 请求体写成按结构比的样子（见文件开头）。sysOverride 不空时 systemInstruction 的文字用它（tool 样本，
// 见 TestOfficialToolSampleSystem）。
func agySkeleton(t *testing.T, body []byte, sysOverride string) []byte {
	t.Helper()
	var m any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("请求体不是 JSON：%v", err)
	}
	n, err := jsonv.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	var vals []*jsonv.Node
	add := func(k string, v *jsonv.Node) { keys, vals = append(keys, k), append(vals, v) }
	for i := range n.Len() {
		k, v := n.Key(i), n.Index(i)
		switch k {
		case "requestId":
			add(k, requestIDSkeleton(v.Str()))
		case "request":
			add(k, requestSkeleton(v, dig(m, "request").(map[string]any), sysOverride))
		default:
			add(k, v)
		}
	}
	return jsonv.NewObject(keys, vals).Encode(nil)
}

// requestIDSkeleton 拆 requestId：agent/<对话编号>/<毫秒>/<轨迹编号>/<步号>，或 checkpoint/<UUID>。
func requestIDSkeleton(id string) *jsonv.Node {
	s := jsonv.NewString
	parts := strings.Split(id, "/")
	if len(parts) == 5 && parts[0] == "agent" {
		return jsonv.NewObject([]string{"kind", "conversation", "ms", "trajectory", "step"},
			[]*jsonv.Node{s(parts[0]), s(parts[1]), s(parts[2]), s(parts[3]), s(parts[4])})
	}
	if len(parts) == 2 {
		return jsonv.NewObject([]string{"kind", "id"}, []*jsonv.Node{s(parts[0]), s(parts[1])})
	}
	return s(id)
}

func requestSkeleton(n *jsonv.Node, m map[string]any, sysOverride string) *jsonv.Node {
	var keys []string
	var vals []*jsonv.Node
	conv := ""
	if lb, ok := m["labels"].(map[string]any); ok {
		conv, _ = lb["cascade_id"].(string)
	}
	for i := range n.Len() {
		k, v := n.Key(i), n.Index(i)
		keys = append(keys, k)
		switch k {
		case "contents":
			vals = append(vals, contentsSkeleton(v))
		case "systemInstruction":
			text := dig(m, "systemInstruction", "parts", 0, "text").(string)
			sys, ws, home := placeholders(text, conv)
			if sysOverride != "" {
				sys = sysOverride
			}
			part := jsonv.NewObject([]string{"text", "workspace", "home"}, []*jsonv.Node{jsonv.NewString(sys), jsonv.NewString(ws), jsonv.NewString(home)})
			vals = append(vals, jsonv.NewObject([]string{"role", "parts", "nParts"},
				[]*jsonv.Node{v.Get("role"), jsonv.NewArray([]*jsonv.Node{part}), jsonv.NewNumber(itoa(v.Get("parts").Len()))}))
		case "tools":
			vals = append(vals, toolsSkeleton(v))
		case "labels":
			var lk []string
			var lv []*jsonv.Node
			for j := range v.Len() {
				lk = append(lk, v.Key(j))
				x := v.Index(j)
				if v.Key(j) == "request_id" {
					traj, n, _ := cutLast(x.Str(), "-")
					x = jsonv.NewObject([]string{"trajectory", "n"}, []*jsonv.Node{jsonv.NewString(traj), jsonv.NewString(n)})
				}
				lv = append(lv, x)
			}
			vals = append(vals, jsonv.NewObject(lk, lv))
		default:
			vals = append(vals, v)
		}
	}
	return jsonv.NewObject(keys, vals)
}

func cutLast(s, sep string) (string, string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// toolsSkeleton：几项、每项的键；声明的键的写法（去重）；schema 里的类型名是不是都大写。
func toolsSkeleton(v *jsonv.Node) *jsonv.Node {
	var items []*jsonv.Node
	for i := range v.Len() {
		x := v.Index(i)
		var ks []string
		for j := range x.Len() {
			ks = append(ks, x.Key(j))
		}
		var declKeys []string
		upper := true
		if fd := x.Get("functionDeclarations"); fd != nil {
			for j := range fd.Len() {
				d := fd.Index(j)
				var dk []string
				for k := range d.Len() {
					dk = append(dk, d.Key(k))
				}
				if s := strings.Join(dk, ","); !slices.Contains(declKeys, s) {
					declKeys = append(declKeys, s)
				}
				upper = upper && typesUpper(d.Get("parameters"))
			}
		}
		items = append(items, jsonv.NewObject([]string{"keys", "declarationKeys", "typesUpper"},
			[]*jsonv.Node{jsonv.NewString(strings.Join(ks, ",")), jsonv.NewString(strings.Join(declKeys, "|")), jsonv.NewBool(upper)}))
	}
	return jsonv.NewArray(items)
}

func typesUpper(n *jsonv.Node) bool {
	if n == nil {
		return true
	}
	switch n.Kind() {
	case jsonv.KindObject:
		for i := range n.Len() {
			if n.Key(i) == "type" && n.Index(i).Kind() == jsonv.KindString && n.Index(i).Str() != strings.ToUpper(n.Index(i).Str()) {
				return false
			}
			if !typesUpper(n.Index(i)) {
				return false
			}
		}
	case jsonv.KindArray:
		for i := range n.Len() {
			if !typesUpper(n.Index(i)) {
				return false
			}
		}
	}
	return true
}

// contentsSkeleton：每项的角色和 part；见文件开头。
func contentsSkeleton(v *jsonv.Node) *jsonv.Node {
	s := jsonv.NewString
	var items []*jsonv.Node
	for i := range v.Len() {
		c := v.Index(i)
		role := c.Get("role").Str()
		var parts []*jsonv.Node
		ps := c.Get("parts")
		for j := range ps.Len() {
			p := ps.Index(j)
			switch {
			case role == "user" && p.Get("text") != nil:
				parts = append(parts, userTextSkeleton(p.Get("text").Str()))
			case p.Get("thought") != nil:
				// 思考 part 不比（见文件开头）
			case p.Get("text") != nil:
				parts = append(parts, jsonv.NewObject([]string{"text"}, []*jsonv.Node{s("<text>")}))
			case p.Get("functionCall") != nil:
				fc := p.Get("functionCall")
				var ks []string
				var vs []*jsonv.Node
				for k := range fc.Len() {
					ks, vs = append(ks, fc.Key(k)), append(vs, s("<"+fc.Key(k)+">"))
				}
				pk := []string{"functionCall"}
				pv := []*jsonv.Node{jsonv.NewObject(ks, vs)}
				if p.Get("thoughtSignature") != nil {
					pk, pv = append(pk, "thoughtSignature"), append(pv, s("<sig>"))
				}
				parts = append(parts, jsonv.NewObject(pk, pv))
			case p.Get("functionResponse") != nil:
				fr := p.Get("functionResponse")
				var ks []string
				var vs []*jsonv.Node
				for k := range fr.Len() {
					key := fr.Key(k)
					ks = append(ks, key)
					if key == "response" {
						var rk []string
						var rv []*jsonv.Node
						for r := range fr.Index(k).Len() {
							rk, rv = append(rk, fr.Index(k).Key(r)), append(rv, s("<"+fr.Index(k).Key(r)+">"))
						}
						vs = append(vs, jsonv.NewObject(rk, rv))
					} else {
						vs = append(vs, s("<"+key+">"))
					}
				}
				parts = append(parts, jsonv.NewObject([]string{"functionResponse"}, []*jsonv.Node{jsonv.NewObject(ks, vs)}))
			default:
				var ks []string
				for k := range p.Len() {
					ks = append(ks, p.Key(k))
				}
				parts = append(parts, s("part:"+strings.Join(ks, ",")))
			}
		}
		items = append(items, jsonv.NewObject([]string{"role", "parts"}, []*jsonv.Node{s(role), jsonv.NewArray(parts)}))
	}
	return jsonv.NewArray(items)
}

// userTextSkeleton：用户回合的文字只留包法：网关挪进来的客户端系统提示先拿掉，原话换成 <user>，时间拿出来另放（只比类型）。
// 别的用户文字（-p 的重启消息、起标题的原话）：时间拿出来；起标题的原话换成 <user>。
func userTextSkeleton(text string) *jsonv.Node {
	s := jsonv.NewString
	times := timeRe.FindAllString(text, -1)
	text = timeRe.ReplaceAllString(text, "<time>")
	if i := strings.Index(text, "<USER_REQUEST>\n"); i >= 0 {
		text = text[i:]
		_, rest, _ := strings.Cut(text, "<USER_REQUEST>\n")
		_, rest, _ = strings.Cut(rest, "\n</USER_REQUEST>")
		text = "<USER_REQUEST>\n<user>\n</USER_REQUEST>" + rest
	} else if !strings.Contains(text, "<SYSTEM_MESSAGE>") {
		text = "<user>"
	}
	keys := []string{"text"}
	vals := []*jsonv.Node{s(text)}
	for i, tm := range times {
		keys, vals = append(keys, "time"+itoa(i)), append(vals, s(tm))
	}
	return jsonv.NewObject(keys, vals)
}

// ---------- 允许清单 ----------

func loadAllow(t *testing.T) []testkit.Allow {
	t.Helper()
	b, err := os.ReadFile("official-allow.yaml")
	if err != nil {
		t.Fatal(err)
	}
	a, err := testkit.LoadAllow(b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// usedOnly 只留这次比较里用得上的行（允许清单是几种请求共用的：起标题的请求没有 labels 等）。
func usedOnly(all []testkit.Allow, off, ours *testkit.Wire) []testkit.Allow {
	var out []testkit.Allow
	for _, a := range all {
		r := testkit.Rules{Allow: []testkit.Allow{a}}
		diffs := testkit.Compare(off, ours, r)
		unused := false
		for _, d := range diffs {
			unused = unused || (d.Path == a.Path && d.Kind == "允许清单这一行没用上")
		}
		if !unused {
			out = append(out, a)
		}
	}
	return out
}

// ---------- 跑 ----------

// agyResult 是一个请求的对照：官方、我们（线上的，体换成骨架）、我们原样的线上请求、客户端收到的回复，两边请求体的写法。
type agyResult struct {
	name               string
	off, ours          *testkit.Wire
	raw                *testkit.Wire
	reply              []byte
	offStyle, ourStyle string
}

// runConvo 用一个核心发完一段对话。responsesEntry 为真时走 Responses 入口（起标题的请求跳过：Responses 客户端不发）。
// s 是样本的版本。
func runConvo(t *testing.T, s agySet, c agyConvo, o *antigravity.Options, responsesEntry bool) []agyResult {
	t.Helper()
	r := &coretest.Official[ir.Request, ir.Event]{
		Entries:  map[string]plugin.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}, "POST /v1/responses": responses.Client{}},
		Upstream: antigravity.Converter{}, Opts: o, Host: agyHost, Attrs: plugin.Attrs{antigravity.AttrProject: agyProject}, Keep: true}
	defer r.Close()
	tool := plainSystem(t, s)
	var out []agyResult
	for _, p := range c.pairs {
		h, body := ccInput(t, p.in)
		entry := "POST /v1/messages"
		if responsesEntry {
			if p.title {
				continue
			}
			sess := h.Get("X-Claude-Code-Session-Id")
			h = http.Header{"Content-Type": {"application/json"}, "Session_id": {sess}}
			if c.tui {
				h.Set("Originator", "codex-tui")
			}
			body = toResponses(t, body)
			entry = "POST /v1/responses"
		}
		r.Reply = offReply(t, s.dir(p.off))
		got, status, reply := r.Send(t, entry, h, body)
		if status != 200 {
			t.Fatalf("%s：客户端收到 %d", p.in, status)
		}
		off := offWireAt(t, s.dir(p.off))
		sysOverride := ""
		if c.name == "p-unset/tool" && s.toolSandbox {
			sysOverride = tool
		}
		offSk := *off
		offSk.Body = agySkeleton(t, off.Body, sysOverride)
		ours := *got
		ours.Body = agySkeleton(t, got.Body, "")
		out = append(out, agyResult{name: s.ver + " " + c.name + " " + p.off, off: &offSk, ours: &ours, raw: got, reply: reply,
			offStyle: jsonStyle(off.Body), ourStyle: jsonStyle(got.Body)})
	}
	return out
}

// plainSystem 是 tool 样本要比的系统提示：同版本 plain 样本的原文（见 TestOfficialToolSampleSystem）。
func plainSystem(t *testing.T, s agySet) string {
	main := readJSON(t, s.dir(s.plain+".req.body"))
	sys, _, _ := placeholders(dig(main, "request", "systemInstruction", "parts", 0, "text").(string), dig(main, "request", "labels", "cascade_id").(string))
	return sys
}

func checkAll(t *testing.T, results []agyResult, allow []testkit.Allow) int {
	t.Helper()
	n := 0
	for _, r := range results {
		n++
		if r.offStyle != r.ourStyle {
			t.Errorf("%s：请求体写法：样本 %s，我们 %s", r.name, r.offStyle, r.ourStyle)
		}
		for _, d := range testkit.SortDiffs(testkit.Compare(r.off, r.ours, testkit.Rules{Allow: usedOnly(allow, r.off, r.ours)})) {
			t.Errorf("%s：%s", r.name, d)
		}
	}
	return n
}

// jsonStyle 是请求体的写法：字符串外的逗号后面都有空格是 spaced，都没有是 compact，混着是 mixed。
func jsonStyle(b []byte) string {
	sp, no := 0, 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			for i++; i < len(b) && b[i] != '"'; i++ {
				if b[i] == '\\' {
					i++
				}
			}
		case ',':
			if i+1 < len(b) && b[i+1] == ' ' {
				sp++
			} else {
				no++
			}
		}
	}
	switch {
	case sp > 0 && no == 0:
		return "spaced"
	case no > 0 && sp == 0:
		return "compact"
	}
	return "mixed"
}

// TestOfficial：Claude 入口和 Responses 入口，四段对话，允许清单外 0 差异。
func TestOfficial(t *testing.T) { checkSet(t, cur) }

// TestOfficialOld（对照）：选项换回 1.5.16 的值（old.layer），和 1.5.16 的样本比，也是 0 差异：随版本变的都在选项里。
func TestOfficialOld(t *testing.T) { checkSet(t, old) }

func checkSet(t *testing.T, s agySet) {
	o := setOpts(t, s)
	allow := loadAllow(t)
	for _, resp := range []bool{false, true} {
		n := 0
		for _, c := range s.convos {
			n += checkAll(t, runConvo(t, s, c, o, resp), allow)
		}
		t.Logf("%s，Responses 入口 %v：比了 %d 个请求", s.ver, resp, n)
	}
}

// TestOfficialVersionCatches（反例）：现在版本的选项配 1.5.16 的样本、1.5.16 的选项配现在的样本，都要报差异
// （User-Agent、labels.trajectory_source、写法）。
func TestOfficialVersionCatches(t *testing.T) {
	allow := loadAllow(t)
	for _, x := range []struct{ samples, opts agySet }{{old, cur}, {cur, old}} {
		s := x.samples
		o := setOpts(t, x.opts)
		if err := o.SetResources(map[string][]byte{o.Agy.Prompt: agyPrompt(t, s)}); err != nil { // 原文用样本那一版的：只看选项值
			t.Fatal(err)
		}
		r := runConvo(t, s, s.convos[0], o, false)[0]
		var got []string
		for _, d := range testkit.Compare(r.off, r.ours, testkit.Rules{Allow: usedOnly(allow, r.off, r.ours)}) {
			got = append(got, d.Path)
		}
		if r.offStyle != r.ourStyle {
			got = append(got, "写法")
		}
		want := []string{"header.user-agent", "body.request.labels.trajectory_source", "写法"}
		for _, w := range want {
			if !slices.Contains(got, w) {
				t.Errorf("%s 的样本配 %s 的选项：没报 %s（报了 %v）", s.ver, x.opts.ver, w, got)
			}
		}
	}
}

// TestOfficialGateConn：第四关的请求走的连接和样本的 ClientHello 比（连接层）。
func TestOfficialGateConn(t *testing.T) {
	offs := agyConns(t, agyHost, "http/1.1")
	o := officialOpts(t)
	for _, c := range cur.convos[:1] {
		for _, r := range runConvo(t, cur, c, o, false) {
			for _, x := range testkit.CompareConn(offs[0], r.raw.Conn, testkit.Rules{}, false) {
				t.Errorf("%s：%s", r.name, x)
			}
		}
	}
}

// TestOfficialToolSampleSystem：1.5.16 的 tool 样本的系统提示比 plain 样本少一整节 terminal_sandbox（推断：那次沙箱没起来，
// 沙箱说明就不写；和版本无关），别的逐字相同。所以 1.5.16 tool 的对照拿 plain 的原文当答案；这里证明只差这一节。
// 1.5.18 的 tool 样本和 plain 逐字相同（capture-agy-1518-report.md 4.2），直接比。
func TestOfficialToolSampleSystem(t *testing.T) {
	for _, s := range []agySet{cur, old} {
		plain := plainSystem(t, s)
		tm := readJSON(t, s.dir(s.tool+".req.body"))
		tool, _, _ := placeholders(dig(tm, "request", "systemInstruction", "parts", 0, "text").(string), dig(tm, "request", "labels", "cascade_id").(string))
		if !s.toolSandbox {
			if plain != tool {
				t.Errorf("%s：tool 样本的系统提示和 plain 的不同", s.ver)
			}
			continue
		}
		i := strings.Index(plain, "<terminal_sandbox>")
		j := strings.Index(plain, "</terminal_sandbox>\n")
		if i < 0 || j < 0 || plain[:i]+plain[j+len("</terminal_sandbox>\n"):] != tool {
			t.Errorf("%s：tool 样本的系统提示和 plain 的不只差 terminal_sandbox 一节", s.ver)
		}
	}
}

// TestOfficialClientPrompt：客户端的系统提示在第一条用户消息开头（前面一句说明、标签包着），以后各轮这一段不变；
// 起标题的回复写成 {"title":…}。
func TestOfficialClientPrompt(t *testing.T) {
	o := officialOpts(t)
	res := runConvo(t, cur, cur.convos[3], o, false)
	var firsts []string
	for _, r := range res {
		var m map[string]any
		_ = json.Unmarshal(r.raw.Body, &m)
		if m["requestType"] == "checkpoint" {
			var reply struct {
				Content []struct{ Text string } `json:"content"`
			}
			var title struct{ Title string }
			// 非流式时直接是消息；流式时从文字增量拼
			text := ""
			if json.Unmarshal(r.reply, &reply) == nil && len(reply.Content) > 0 {
				text = reply.Content[0].Text
			} else {
				for _, m := range regexp.MustCompile(`"text_delta","text":("(?:[^"\\]|\\.)*")`).FindAllSubmatch(r.reply, -1) {
					var s string
					_ = json.Unmarshal(m[1], &s)
					text += s
				}
			}
			if json.Unmarshal([]byte(text), &title) != nil || title.Title == "" {
				t.Errorf("起标题的回复要写成 {\"title\":…}：%d 字节", len(text))
			}
			continue
		}
		first := dig(m, "request", "contents", 0, "parts", 0, "text").(string)
		head, _, ok := strings.Cut(first, "<USER_REQUEST>\n")
		if !ok || !strings.HasPrefix(head, "Only use the tools declared in this request;") || !strings.Contains(head, "\n<CLIENT_SYSTEM_PROMPT>\n") ||
			!strings.HasSuffix(head, "\n</CLIENT_SYSTEM_PROMPT>\n") {
			t.Errorf("%s：第一条用户消息开头没有客户端的系统提示", r.name)
		}
		firsts = append(firsts, head)
	}
	if len(firsts) != 2 || firsts[0] != firsts[1] {
		t.Errorf("两轮的客户端系统提示要一样（前缀缓存）")
	}
}

// TestOfficialCatches（反例）：改一个头、User-Agent、requestType、生成参数、systemInstruction 一个字、模型名，都要报差异。
func TestOfficialCatches(t *testing.T) {
	o := officialOpts(t)
	allow := loadAllow(t)
	res := runConvo(t, cur, cur.convos[0], o, false)[0]
	mut := func(name string, f func(w *testkit.Wire)) {
		w := *res.raw
		w.Header = slices.Clone(w.Header)
		w.Body = append([]byte(nil), w.Body...)
		f(&w)
		w.Body = agySkeleton(t, w.Body, "")
		if len(testkit.Compare(res.off, &w, testkit.Rules{Allow: usedOnly(allow, res.off, &w)})) == 0 {
			t.Errorf("%s：没报差异", name)
		}
	}
	setHeader := func(name, v string) func(w *testkit.Wire) {
		return func(w *testkit.Wire) {
			for i := range w.Header {
				if strings.EqualFold(w.Header[i].Name, name) {
					w.Header[i].Value = v
				}
			}
		}
	}
	body := func(old, repl string) func(w *testkit.Wire) {
		return func(w *testkit.Wire) {
			if !strings.Contains(string(w.Body), old) {
				t.Fatalf("请求体里没有 %s", old)
			}
			w.Body = []byte(strings.Replace(string(w.Body), old, repl, 1))
		}
	}
	mut("改 Content-Type", setHeader("Content-Type", "application/json; charset=utf-8"))
	mut("改 User-Agent", setHeader("User-Agent", "antigravity/cli/1.5.19 (aidev_client; os_type=linux; arch=amd64; cl=1030252320; auth_method=consumer)"))
	mut("头的大小写", func(w *testkit.Wire) { w.Header[1].Name = "user-agent" })
	mut("头的顺序", func(w *testkit.Wire) { w.Header[4], w.Header[5] = w.Header[5], w.Header[4] })
	mut("requestType", body(`"requestType":"agent"`, `"requestType":"agentx"`))
	mut("生成参数", body(`"thinkingLevel":"HIGH"`, `"thinkingLevel":"LOW"`))
	mut("maxOutputTokens", body(`"maxOutputTokens":262144`, `"maxOutputTokens":65536`))
	mut("模型名", body(`"model":"gemini-4-neon-high"`, `"model":"gemini-4-neon-low"`))
	mut("systemInstruction 一个字", body(`<identity>`, `<identitx>`))
	mut("labels.model_enum", body(`"model_enum":"MODEL_PLACEHOLDER_M532"`, `"model_enum":"MODEL_PLACEHOLDER_M533"`))
	mut("步号", body(`/1","request"`, `/2","request"`))
	mut("多一个 toolConfig", body(`,"labels":`, `,"toolConfig":{"functionCallingConfig":{"mode":"VALIDATED"}},"labels":`))
	mut("少 labels.trajectory_source", body(`,"trajectory_source":"CORTEX_TRAJECTORY_SOURCE_CLI"`, ``))
	mut("USER_SETTINGS_CHANGE 的模型名", body(`to Gemini 4 Neon (High).`, `to Gemini 4 Neon (Low).`))
}

// TestOfficialValuesOnly：选项只改值不改结构（7.4 第 8 条）：换模型、版本号、User-Agent 的值，字段和顺序都不变。
func TestOfficialValuesOnly(t *testing.T) {
	base := runConvo(t, cur, cur.convos[1], officialOpts(t), false)
	alt := runConvo(t, cur, cur.convos[1], officialOpts(t, `client_version: 1.6.0
model_map: {"claude-*": gemini-4-argon-medium}
agy:
  headers:
    - {name: Host}
    - {name: User-Agent, value: "antigravity/cli/{version} (aidev_client; os_type=darwin; arch=arm64; cl=1; auth_method=consumer)"}
    - {name: Content-Length}
    - {name: Authorization}
    - {name: Content-Type, value: application/json}
    - {name: Accept-Encoding, value: gzip}
`), false)
	if ua := alt[0].ours.Header.Get("User-Agent"); ua != "antigravity/cli/1.6.0 (aidev_client; os_type=darwin; arch=arm64; cl=1; auth_method=consumer)" {
		t.Errorf("User-Agent 没跟着选项变：%s", ua)
	}
	for i := range base {
		for _, d := range testkit.Compare(base[i].ours, alt[i].ours, testkit.Rules{ShapeOnly: true}) {
			t.Errorf("%s：%s", base[i].name, d)
		}
	}
}
