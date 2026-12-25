package codex_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
	"rosetta/sdk/testkit/perfcap"
)

// 第四关（设计稿 7.4）：官方 Codex 0.180.0（订阅登录、codex exec）对真实上游录的请求，和 codex 转换器经核心的传输
// 发到本机假上游的请求比。
//
// 样本（私有，不提交）在 testdata/private/official/codex/0.180.0/（说明见 rosetta-experiments/（不在仓库里）capture-real-report.md）：
//   - exec-unset、exec-openai：内置 provider，WebSocket。比握手的头（顺序、大小写、值）和前两条消息（预热帧、正式请求帧）。
//     tool 一段官方在同一条连接上还发了第三条（只带工具结果的增量）：网关每个请求新开连接、发完整历史，这条没法比，没验证。
//   - exec-custom：自定义 provider，HTTP/2 POST。比头的名字和值（HTTP/2 不比顺序，见 testkit.Rules.UnorderedHeaders）和请求体。
//
// 样本是默认配置录的：请求里有 Codex 自己的东西（代码模式的 exec 工具、clock 和 collaboration 两个命名空间、权限和技能等
// developer 说明、环境信息），网关从客户端拿不到，表示不了。比之前先从官方请求里去掉这些（project），去掉的写在下面，
// 不进允许清单（允许清单只许值）：
//  1. additional_tools 里 functions 以外的命名空间，和 functions 里不是 function 的工具（custom 的 exec）；
//  2. 基本指令以外的 developer 消息（技能、权限、协作模式、延迟加载的命名空间、插件推荐、多代理说明）；
//  3. 环境信息那条 user 消息（environments.environment_context）；
//  4. 代码模式的工具调用 custom_tool_call、custom_tool_call_output，和紧挨着它的中间解说（commentary）助手消息。
//
// 输入和答案分开：客户端请求（Claude 格式、Responses 格式）由本文件按去掉以后的官方请求反推（toClaude、toResponses），
// 不用被测转换器的代码。反推只取对话内容，编号、元数据、请求头都由转换器自己生成。

const version = "0.180.0"

func sampleDir(parts ...string) string {
	return filepath.Join(append([]string{perfcap.PrivateDir("official"), "codex", version}, parts...)...)
}

// sample 是一段样本里的一个对话请求：官方线上的样子（Frames 或 Body 已经去掉了表示不了的东西）和它走的那条连接。
type sample struct {
	name string
	ws   bool
	off  *testkit.Wire
	conn *testkit.Conn
	conv []byte // 反推客户端请求用的请求体（WebSocket 是正式请求帧）
}

// sampleConn 找样本目录 conn.json 里这个请求走的连接：WebSocket 是不带 ALPN 的那条（每段只有一条），
// HTTP/2 是第一个 HEADERS 的 :path 是 /backend-api/codex/responses 的那些里的第 i 条（每个请求一条连接，照文件里的顺序）。
func sampleConn(t *testing.T, dir string, ws bool, i int) *testkit.Conn {
	t.Helper()
	cs, err := testkit.LoadConns(filepath.Join(dir, "conn.json"))
	if err != nil {
		t.Fatal(err)
	}
	var found []*testkit.Conn
	for _, c := range cs {
		if ws && len(c.Hello.ALPN) == 0 || !ws && c.Path == "/backend-api/codex/responses" {
			found = append(found, c)
		}
	}
	if ws && len(found) != 1 || i >= len(found) {
		t.Fatalf("%s：对上的连接有 %d 条，找第 %d 条", dir, len(found), i+1)
	}
	return found[i]
}

// wsSample 读一段 WebSocket 样本：握手的头和前两条客户端消息。没有样本时跳过。
func wsSample(t *testing.T, parts ...string) sample {
	t.Helper()
	dir := sampleDir(parts...)
	hs, _ := filepath.Glob(filepath.Join(dir, "*-codex_responses.req.headers"))
	if len(hs) != 1 {
		t.Skipf("没有官方样本 %s：第四关没验证", strings.Join(parts, "/"))
	}
	raw, err := os.ReadFile(hs[0])
	if err != nil {
		t.Fatal(err)
	}
	w, err := testkit.ParseHeaderFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(strings.TrimSuffix(hs[0], ".req.headers") + ".ws.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var m struct {
			FromClient bool   `json:"from_client"`
			Content    string `json:"content"`
		}
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		if m.FromClient {
			w.Frames = append(w.Frames, []byte(m.Content))
		}
	}
	if len(w.Frames) < 2 {
		t.Fatalf("%s：客户端消息不到两条", strings.Join(parts, "/"))
	}
	w.Frames = w.Frames[:2]
	conv := project(t, w.Frames[1])
	w.Frames[1] = conv
	return sample{name: strings.Join(parts, "/"), ws: true, off: w, conn: sampleConn(t, sampleDir(parts...), true, 0), conv: conv}
}

// httpSamples 读一段 HTTP 样本里的全部对话请求（按文件名排序）。没有样本时跳过。
func httpSamples(t *testing.T, parts ...string) []sample {
	t.Helper()
	hs, _ := filepath.Glob(filepath.Join(sampleDir(parts...), "*-codex_responses.req.headers"))
	if len(hs) == 0 {
		t.Skipf("没有官方样本 %s：第四关没验证", strings.Join(parts, "/"))
	}
	sort.Strings(hs)
	var out []sample
	for i, h := range hs {
		raw, err := os.ReadFile(h)
		if err != nil {
			t.Fatal(err)
		}
		w, err := testkit.ParseHeaderFile(raw)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(strings.TrimSuffix(h, ".req.headers") + ".req.body")
		if err != nil {
			t.Fatal(err)
		}
		w.Body = project(t, body)
		out = append(out, sample{name: strings.Join(parts, "/") + "#" + string(rune('1'+i)), off: w,
			conn: sampleConn(t, sampleDir(parts...), false, i), conv: w.Body})
	}
	return out
}

// project 去掉官方请求里网关表示不了的东西（见文件开头 1–4），保留键的顺序。
func project(t *testing.T, body []byte) []byte {
	t.Helper()
	n, err := jsonv.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	in := n.Get("input")
	var drop []int
	devs := 0
	for i := range in.Len() {
		it := in.Index(i)
		if str(it.Get("type")) == "additional_tools" {
			if nt := keepFunctions(it.Get("tools")); nt != nil {
				in = in.SetIndexes(map[int]*jsonv.Node{i: it.SetKey("tools", nt)})
				continue
			}
		}
		if str(it.Get("role")) == "developer" {
			devs++
		}
		if unrepresentable(in, i, devs) {
			drop = append(drop, i)
		}
	}
	sort.Ints(drop)
	return n.SetKey("input", in.RemoveIndexes(drop)).Encode(nil)
}

// unrepresentable 报告第 i 项网关表示不了（见文件开头 1–4）；devs 是到这一项为止的 developer 消息条数。
func unrepresentable(in *jsonv.Node, i, devs int) bool {
	it := in.Index(i)
	typ, role := str(it.Get("type")), str(it.Get("role"))
	switch {
	case typ == "additional_tools": // functions 里一个 function 工具都没有
		return true
	case typ == "message" && role == "developer":
		return devs > 1
	case typ == "message" && role == "user":
		return isEnvContext(it)
	case typ == "custom_tool_call" || typ == "custom_tool_call_output":
		return true
	case typ == "message" && role == "assistant" && str(it.Get("phase")) == "commentary" && i+1 < in.Len():
		return str(in.Index(i+1).Get("type")) == "custom_tool_call"
	}
	return false
}

func str(n *jsonv.Node) string {
	if n == nil || n.Kind() != jsonv.KindString {
		return ""
	}
	return n.Str()
}

// isEnvContext：环境信息那条 user 消息（WebSocket 时看元数据的种类；HTTP 没有元数据，看文字的开头标签）。
func isEnvContext(it *jsonv.Node) bool {
	if k := it.Get("internal_chat_message_metadata_passthrough").Get("content_item_kinds"); k != nil && k.Len() == 1 {
		return str(k.Index(0)) == "environments.environment_context"
	}
	c := it.Get("content")
	return c != nil && c.Len() > 0 && strings.HasPrefix(str(c.Index(0).Get("text")), "<environment_context>")
}

// keepFunctions 只留 functions 命名空间里的 function 工具；一个都不剩时返回 nil。
func keepFunctions(tools *jsonv.Node) *jsonv.Node {
	var keepNS []int
	for i := range tools.Len() {
		if ns := tools.Index(i); str(ns.Get("type")) == "namespace" && str(ns.Get("name")) == "functions" {
			keepNS = append(keepNS, i)
		}
	}
	if len(keepNS) == 0 {
		return nil
	}
	ns := tools.Index(keepNS[0])
	tl := ns.Get("tools")
	var dropT []int
	for j := range tl.Len() {
		if str(tl.Index(j).Get("type")) != "function" {
			dropT = append(dropT, j)
		}
	}
	tl = tl.RemoveIndexes(dropT)
	if tl.Len() == 0 {
		return nil
	}
	var dropNS []int
	for i := range tools.Len() {
		if i != keepNS[0] {
			dropNS = append(dropNS, i)
		}
	}
	return tools.SetIndexes(map[int]*jsonv.Node{keepNS[0]: ns.SetKey("tools", tl)}).RemoveIndexes(dropNS)
}

// ---- 从官方请求体反推客户端请求（只取对话内容） ----

type offPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type offTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Tools       []offTool       `json:"tools"`
}

type offItem struct {
	Type             string          `json:"type"`
	ID               string          `json:"id"`
	Role             string          `json:"role"`
	Content          []offPart       `json:"content"`
	Tools            []offTool       `json:"tools"`
	EncryptedContent string          `json:"encrypted_content"`
	Name             string          `json:"name"`
	Arguments        string          `json:"arguments"`
	CallID           string          `json:"call_id"`
	Output           json.RawMessage `json:"output"`
}

type offBody struct {
	Model     string    `json:"model"`
	Input     []offItem `json:"input"`
	Reasoning struct {
		Effort string `json:"effort"`
	} `json:"reasoning"`
	Text struct {
		Verbosity string `json:"verbosity"`
	} `json:"text"`
}

// conversation 是官方请求体里的对话内容：基本指令、函数工具、对话项。
type conversation struct {
	model, effort, verbosity string
	system                   string
	tools                    []offTool
	items                    []offItem
}

func conversationOf(t *testing.T, body []byte) conversation {
	t.Helper()
	var b offBody
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	c := conversation{model: b.Model, effort: b.Reasoning.Effort, verbosity: b.Text.Verbosity}
	for _, it := range b.Input {
		switch {
		case it.Type == "additional_tools":
			for _, ns := range it.Tools {
				c.tools = append(c.tools, ns.Tools...)
			}
		case it.Type == "message" && it.Role == "developer":
			c.system = it.Content[0].Text
		default:
			c.items = append(c.items, it)
		}
	}
	return c
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func outputText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// toClaude 反推 Claude Code 发的请求：系统提示、工具、消息；推理项写成带 rs1 签名的思考块。
func toClaude(t *testing.T, c conversation) []byte {
	t.Helper()
	type block = map[string]any
	type msg struct {
		Role    string  `json:"role"`
		Content []block `json:"content"`
	}
	var msgs []msg
	add := func(role string, b block) {
		if len(msgs) == 0 || msgs[len(msgs)-1].Role != role {
			msgs = append(msgs, msg{Role: role})
		}
		msgs[len(msgs)-1].Content = append(msgs[len(msgs)-1].Content, b)
	}
	for _, it := range c.items {
		switch it.Type {
		case "message":
			for _, p := range it.Content {
				role := "user"
				if it.Role == "assistant" {
					role = "assistant"
				}
				add(role, block{"type": "text", "text": p.Text})
			}
		case "reasoning":
			sig, err := ir.PackSig(llm.FormatResponses, ir.SigPack{Model: c.model, Ext: map[string]json.RawMessage{
				"encrypted_content": mustJSON(it.EncryptedContent), "id": mustJSON(it.ID)}})
			if err != nil {
				t.Fatal(err)
			}
			add("assistant", block{"type": "thinking", "thinking": "", "signature": sig})
		case "function_call":
			add("assistant", block{"type": "tool_use", "id": it.CallID, "name": it.Name, "input": json.RawMessage(it.Arguments)})
		case "function_call_output":
			add("user", block{"type": "tool_result", "tool_use_id": it.CallID, "content": outputText(it.Output)})
		default:
			t.Fatalf("反推不了的对话项：%s", it.Type)
		}
	}
	var tools []block
	for _, tl := range c.tools {
		tools = append(tools, block{"name": tl.Name, "description": tl.Description, "input_schema": tl.Parameters})
	}
	req := block{"model": c.model, "max_tokens": 32000, "stream": true, "system": []block{{"type": "text", "text": c.system}},
		"messages": msgs, "thinking": block{"type": "adaptive"}, "output_config": block{"effort": c.effort}}
	if len(tools) > 0 {
		req["tools"] = tools
	}
	return mustJSON(req)
}

// toResponses 反推一个 Responses 客户端（标准写法：instructions、tools）发的请求。
func toResponses(t *testing.T, c conversation) []byte {
	t.Helper()
	type obj = map[string]any
	var input []obj
	for _, it := range c.items {
		switch it.Type {
		case "message":
			typ := "input_text"
			if it.Role == "assistant" {
				typ = "output_text"
			}
			var parts []obj
			for _, p := range it.Content {
				parts = append(parts, obj{"type": typ, "text": p.Text})
			}
			input = append(input, obj{"type": "message", "role": it.Role, "content": parts})
		case "reasoning":
			input = append(input, obj{"type": "reasoning", "id": it.ID, "summary": []obj{}, "encrypted_content": it.EncryptedContent})
		case "function_call":
			input = append(input, obj{"type": "function_call", "call_id": it.CallID, "name": it.Name, "arguments": it.Arguments})
		case "function_call_output":
			input = append(input, obj{"type": "function_call_output", "call_id": it.CallID, "output": outputText(it.Output)})
		default:
			t.Fatalf("反推不了的对话项：%s", it.Type)
		}
	}
	var tools []obj
	for _, tl := range c.tools {
		tools = append(tools, obj{"type": "function", "name": tl.Name, "description": tl.Description, "strict": false, "parameters": tl.Parameters})
	}
	req := obj{"model": c.model, "instructions": c.system, "input": input, "tool_choice": "auto", "parallel_tool_calls": false,
		"reasoning": obj{"effort": c.effort}, "store": false, "stream": true, "include": []string{"reasoning.encrypted_content"},
		"prompt_cache_key": "client-session-1", "text": obj{"verbosity": c.verbosity}}
	if len(tools) > 0 {
		req["tools"] = tools
	}
	return mustJSON(req)
}

// ---- 跑转换器，比 ----

const allowFile = "official-allow.yaml"

// skipCookie：官方的 cookie（__oailb、__cf_bm、__cflb、_cfuvid）是附带请求（查账号、拉模型等）里 chatgpt.com 设的；
// 网关不发附带请求，没有这些 cookie，不写这个头。这是结构差异，不进允许清单，报告里列为要用户定的事。
//
// x-codex-turn-state：官方在同一轮的下一个请求带回上一个回复给的值（exec-custom/tool 第 2 个请求）。网关每个客户端请求独立、
// 跨请求不记状态（11-24 用户定），只在同一个客户端请求里同节点再试时带回，所以这里不写。
var skipCookie = []string{"cookie", "x-codex-turn-state"}

func rules(t *testing.T, ws bool) testkit.Rules {
	t.Helper()
	b, err := os.ReadFile(allowFile)
	if err != nil {
		t.Fatal(err)
	}
	allow, err := testkit.LoadAllow(b)
	if err != nil {
		t.Fatal(err)
	}
	return testkit.Rules{Allow: allow,
		JSONStrings: []string{"header.x-codex-turn-metadata", "body.client_metadata.x-codex-turn-metadata"},
		// client_metadata 在官方是 Rust 的 HashMap：每次请求键的顺序都不同（样本里每个请求一种顺序）。
		Unordered: []string{"body.client_metadata"},
		// HTTP/2：x/net/http2 按映射遍历写普通头，顺序每次不同（11-24 用户定不做 HTTP/2 指纹）；官方的顺序只在 HTTP/1.1
		// （WebSocket 握手）时比。
		UnorderedHeaders: !ws,
		SkipHeaders:      skipCookie}
}

// prewarmID、respID 是假上游给的回复编号（形状照真实的：resp_ 加 50 位十六进制）。
const (
	prewarmID = "resp_0a2aabd0186d22bd016b0515a41f8887d19960fcb20e1082d3"
	respID    = "resp_0a2aabd0186d22bd016b0515a68b7487d18e927df6b2138cbc"
)

// wsReply 是假上游的 WebSocket 回复：预热帧回 created、completed；正式请求回 completed。
func wsReply(msg []byte) [][]byte {
	if bytes.Contains(msg, []byte(`"generate":false`)) {
		return [][]byte{[]byte(`{"type":"response.created","response":{"id":"` + prewarmID + `"}}`),
			[]byte(`{"type":"response.completed","response":{"id":"` + prewarmID + `","status":"completed","output":[]}}`)}
	}
	return [][]byte{[]byte(`{"type":"response.completed","response":{"id":"` + respID + `","status":"completed","output":[]}}`)}
}

// runner 建第四关的发送器：一个 codex 节点，地址 https://chatgpt.com/backend-api/codex（拨号连到本机假上游），
// 第 1 层默认值，transport 照样本强制（自定义上游的样本也是对官方地址录的），假凭据用样本里的假值（凭据位置和写法照样本比）。
func runner(off *testkit.Wire, ws bool, opts *codex.Options) *coretest.Official[ir.Request, ir.Event] {
	if opts == nil {
		o := codex.Defaults()
		opts = &o
	}
	o := *opts
	o.Transport = codex.TransportHTTP
	if ws {
		o.Transport = codex.TransportWebSocket
	}
	start := time.Date(2026, 11, 24, 3, 30, 0, 123456789, time.UTC)
	return &coretest.Official[ir.Request, ir.Event]{
		Entries:  map[string]core.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}, "POST /v1/responses": responses.Client{}},
		Upstream: codex.Converter{}, Opts: &o,
		Host: "chatgpt.com", Endpoint: core.Endpoint{BaseURL: "/backend-api/codex"},
		Cred: core.Header{{Name: "Authorization", Value: off.Header.Get("authorization")},
			{Name: "Chatgpt-Account-Id", Value: off.Header.Get("chatgpt-account-id")}},
		Reply: []byte("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n" +
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"" + respID + "\",\"status\":\"in_progress\"}}\n\n" +
			"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n" +
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"ok\"}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"" + respID + "\",\"status\":\"completed\",\"output\":[]}}\n\n"),
		WSReply: wsReply,
		Now:     func() time.Time { return start }, NewID: func() string { return "req0123456789abc" }}
}

// send 把官方请求反推成 entry 格式的客户端请求，经转换器发出，返回线上的请求。
func send(t *testing.T, s sample, entry string, opts *codex.Options) *testkit.Wire {
	t.Helper()
	return sendOn(t, runner(s.off, s.ws, opts), s, entry)
}

// sendOn 在已有的发送器上发一个客户端请求（Keep 时几次请求共用一个核心、留着会话状态）。
func sendOn(t *testing.T, r *coretest.Official[ir.Request, ir.Event], s sample, entry string) *testkit.Wire {
	t.Helper()
	c := conversationOf(t, s.conv)
	var w *testkit.Wire
	switch entry {
	case "claude":
		w, _, _ = r.Send(t, "POST /v1/messages", http.Header{"X-Claude-Code-Session-Id": {"client-session-1"}}, toClaude(t, c))
	case "responses":
		w, _, _ = r.Send(t, "POST /v1/responses", nil, toResponses(t, c))
	}
	return w
}

func report(t *testing.T, name string, d []testkit.Diff) {
	t.Helper()
	for _, x := range testkit.SortDiffs(d) {
		t.Errorf("%s：%s", name, x)
	}
}

// allSamples 是第四关比的全部对话请求。
func allSamples(t *testing.T) []sample {
	var out []sample
	for _, set := range []string{"exec-unset", "exec-openai"} {
		for _, scen := range [][]string{{"plain"}, {"tool"}, {"long"}, {"two-turn", "run-1"}, {"two-turn", "run-2"}} {
			if set == "exec-openai" && scen[0] == "long" {
				continue // exec-openai 没录 long
			}
			out = append(out, wsSample(t, append([]string{set}, scen...)...))
		}
	}
	for _, scen := range []string{"plain", "tool"} {
		out = append(out, httpSamples(t, "exec-custom", scen)...)
	}
	return out
}

// TestOfficial：全部样本 × Claude 入口、Responses 入口，允许清单外 0 差异；允许清单每一行至少用上一次。
func TestOfficial(t *testing.T) {
	used := map[string]bool{}
	var allow []testkit.Allow
	check := func(s sample, entry string, w *testkit.Wire) {
		r := rules(t, s.ws)
		allow = r.Allow
		d := testkit.Compare(s.off, w, r)
		d = append(d, testkit.CompareConn(s.conn, w.Conn, r, shuffled(t, s.ws))...)
		var keep []testkit.Diff
		for _, x := range d {
			if x.Kind == "允许清单这一行没用上" {
				continue // 每段只用到一部分；全部跑完再查
			}
			keep = append(keep, x)
		}
		report(t, s.name+"/"+entry, keep)
		for _, a := range r.Allow {
			if !hasDiff(d, a.Path, "允许清单这一行没用上") {
				used[a.Path] = true
			}
		}
	}
	// 自定义 provider 的 tool 两段是同一个客户端会话里接着的两条请求：第二段要带上一段回复编号
	// （predecessor_response_ids），用同一个核心发。
	for _, s := range allSamples(t) {
		if strings.HasPrefix(s.name, "exec-custom/tool#") {
			continue
		}
		for _, entry := range []string{"claude", "responses"} {
			check(s, entry, send(t, s, entry, nil))
		}
	}
	tool := httpSamples(t, "exec-custom", "tool")
	for _, entry := range []string{"claude", "responses"} {
		r := runner(tool[0].off, false, nil)
		r.Keep = true
		for _, s := range tool {
			check(s, entry, sendOn(t, r, s, entry))
		}
		r.Close()
	}
	for _, a := range allow {
		if !used[a.Path] {
			t.Errorf("允许清单 %s 在哪一段都没用上", a.Path)
		}
	}
}

// shuffled 报告官方样本里这种连接（WebSocket 的不带 ALPN、别的带 h2、http/1.1）的扩展顺序是不是每条连接随机：
// 用 0.180.0 全部样本里同一种的连接一起看（每段 WebSocket 只有一条连接）。
func shuffled(t *testing.T, ws bool) bool {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(sampleDir(), "*", "*", "conn.json"))
	more, _ := filepath.Glob(filepath.Join(sampleDir(), "*", "*", "*", "conn.json"))
	var group []*testkit.Conn
	for _, f := range append(files, more...) {
		cs, err := testkit.LoadConns(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs {
			if (len(c.Hello.ALPN) == 0) == ws {
				group = append(group, c)
			}
		}
	}
	return testkit.Shuffled(group)
}

func hasDiff(d []testkit.Diff, path, kind string) bool {
	for _, x := range d {
		if x.Path == path && x.Kind == kind {
			return true
		}
	}
	return false
}

// TestOfficialSameAsOpenAI：设 openai_base_url（同一个官方地址）和不设，握手的头名、顺序和两条消息的结构都相同
// （capture-real-report 第二节）。这里只核对样本本身，两边的第四关都在 TestOfficial 里跑。
func TestOfficialSameAsOpenAI(t *testing.T) {
	for _, scen := range [][]string{{"plain"}, {"tool"}, {"two-turn", "run-1"}, {"two-turn", "run-2"}} {
		a, b := wsSample(t, append([]string{"exec-unset"}, scen...)...), wsSample(t, append([]string{"exec-openai"}, scen...)...)
		r := testkit.Rules{ShapeOnly: true, JSONStrings: rules(t, true).JSONStrings, Unordered: rules(t, true).Unordered}
		var keep []testkit.Diff
		for _, x := range testkit.Compare(a.off, b.off, r) {
			if !strings.HasPrefix(x.Path, "body.input") && !strings.HasPrefix(x.Path, "frame1:body.input") {
				keep = append(keep, x) // 对话内容（模型的回答）两次不同，不算
			}
		}
		report(t, strings.Join(scen, "/"), keep)
	}
}
