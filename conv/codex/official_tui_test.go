package codex_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rosetta/conv/codex"
	"rosetta/core/coretest"
	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
	"rosetta/sdk/testkit/perfcap"
)

// 第四关的交互式部分（11-24 用户定：形状跟着客户端的实际模式走）。样本 tui-unset、tui-openai（交互式 codex，私有，不提交）：
// 一个会话一条 WebSocket：握手 → 预热帧 → 第一轮完整历史（previous_response_id 写预热回复的编号）→ 第二轮只发新的项
// （previous_response_id 写第一轮回复的编号）。起标题是官方另开的一条连接（另一个会话），网关不发（报告第五节），不比。
//
// 比法：同一个核心发两个客户端请求（第二个带上第一轮的回答和新的用户消息），假上游照样本逐条回服务端的消息
// （回复编号、输出项都是样本的）。第一个请求比握手的头和前两条消息，第二个请求比它在同一条连接上发的那一条（没握手）。
// 客户端请求照样本反推（同 official_test.go）：Claude 入口带 Claude Code 交互式的 billing 块（cc_entrypoint=cli），
// Responses 入口带交互式 Codex 的 originator 头。

// tuiConv 是交互式样本里对话的那条连接。
type tuiConv struct {
	name   string
	off    *testkit.Wire // 握手：请求行和头
	client [][]byte      // 客户端的消息，原样
	server [][][]byte    // server[i]：客户端第 i 条消息之后、下一条之前服务端回的消息
	conn   *testkit.Conn
}

// tuiSample 读一段交互式样本：对话那条连接是客户端消息有 3 条以上的那条（起标题那条只有预热和一条正式请求）。
func tuiSample(t *testing.T, parts ...string) tuiConv {
	t.Helper()
	dir := sampleDir(parts...)
	hs, _ := filepath.Glob(filepath.Join(dir, "*-codex_responses.req.headers"))
	if len(hs) == 0 {
		t.Skipf("没有官方样本 %s：第四关没验证", strings.Join(parts, "/"))
	}
	for _, h := range hs {
		raw, err := os.ReadFile(h)
		if err != nil {
			t.Fatal(err)
		}
		w, err := testkit.ParseHeaderFile(raw)
		if err != nil {
			t.Fatal(err)
		}
		c := tuiConv{name: strings.Join(parts, "/"), off: w}
		f, err := os.Open(strings.TrimSuffix(h, ".req.headers") + ".ws.jsonl")
		if err != nil {
			t.Fatal(err)
		}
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
				c.client = append(c.client, []byte(m.Content))
				c.server = append(c.server, nil)
			} else if len(c.server) > 0 {
				c.server[len(c.server)-1] = append(c.server[len(c.server)-1], []byte(m.Content))
			}
		}
		_ = f.Close()
		if len(c.client) < 3 {
			continue
		}
		cs, err := testkit.LoadConns(filepath.Join(dir, "conn.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range cs {
			if len(x.Hello.ALPN) == 0 {
				c.conn = x
				break
			}
		}
		return c
	}
	t.Fatalf("%s：没有客户端消息 3 条以上的连接", strings.Join(parts, "/"))
	return tuiConv{}
}

// replyItems 是服务端回的输出项（response.output_item.done 的 item），按反推客户端请求用的写法。
func replyItems(t *testing.T, msgs [][]byte) []offItem {
	t.Helper()
	var out []offItem
	for _, m := range msgs {
		var ev struct {
			Type string          `json:"type"`
			Item json.RawMessage `json:"item"`
		}
		if err := json.Unmarshal(m, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type != "response.output_item.done" {
			continue
		}
		var it offItem
		if err := json.Unmarshal(ev.Item, &it); err != nil {
			t.Fatal(err)
		}
		out = append(out, it)
	}
	return out
}

// billing 是交互式 Claude Code 的 billing 块（cc_entrypoint=cli；指向本机时客户端发的写法，样本 tui-local）。
const billing = "x-anthropic-billing-header: cc_version=2.1.358.e3f; cc_entrypoint=cli;"

// withBilling 在 Claude 请求的 system 前面加 billing 块。
func withBilling(t *testing.T, body []byte, text string) []byte {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	var sys []json.RawMessage
	_ = json.Unmarshal(m["system"], &sys)
	sys = append([]json.RawMessage{mustJSON(map[string]string{"type": "text", "text": text})}, sys...)
	m["system"] = mustJSON(sys)
	return mustJSON(m)
}

// tuiRunner 是同一个核心发几个请求的发送器（会话状态和留着的连接都在），假上游照 server 逐条回。
func tuiRunner(off *testkit.Wire, server [][][]byte) *coretest.Official[ir.Request, ir.Event] {
	r := runner(off, true, nil)
	r.Keep = true
	r.WSReply = replayer(server)
	return r
}

// replayer 回服务端的消息：预热帧回 server[0]，正式请求帧依次回 server[1:]（用完了重复最后一份）。
func replayer(server [][][]byte) func([]byte) [][]byte {
	n := 0
	return func(msg []byte) [][]byte {
		if strings.Contains(string(msg), `"generate":false`) {
			return server[0]
		}
		n++
		return server[min(n, len(server)-1)]
	}
}

// tuiSend 发交互式的两个请求（entry 是 claude 或 responses），返回两次上游收到的东西。tui 为假时客户端是一次性的
// （没有 billing 块、没有 originator），反例用。
func tuiSend(t *testing.T, c tuiConv, entry string, tui bool) (*testkit.Wire, *testkit.Wire) {
	t.Helper()
	f1, f2 := project(t, c.client[1]), project(t, c.client[2])
	conv1 := conversationOf(t, f1)
	conv2 := conv1
	conv2.items = append(append(append([]offItem(nil), conv1.items...), replyItems(t, c.server[1])...), conversationOf(t, f2).items...)
	r := tuiRunner(c.off, c.server)
	defer r.Close()
	var w1, w2 *testkit.Wire
	var st1, st2 int
	switch entry {
	case "claude":
		h := http.Header{"X-Claude-Code-Session-Id": {"client-session-1"}}
		b1, b2 := toClaude(t, conv1), toClaude(t, conv2)
		if tui {
			b1, b2 = withBilling(t, b1, billing), withBilling(t, b2, billing)
		}
		w1, st1, _ = r.Send(t, "POST /v1/messages", h, b1)
		w2, st2, _ = r.Send(t, "POST /v1/messages", h, b2)
	case "responses":
		var h http.Header
		if tui {
			h = http.Header{"Originator": {"codex-tui"}}
		}
		w1, st1, _ = r.Send(t, "POST /v1/responses", h, toResponses(t, conv1))
		w2, st2, _ = r.Send(t, "POST /v1/responses", h, toResponses(t, conv2))
	}
	if st1 != 200 || st2 != 200 {
		t.Fatalf("%s/%s：客户端收到 %d、%d", c.name, entry, st1, st2)
	}
	return w1, w2
}

// tuiOfficial 是官方这两次的样子：第一次握手和前两条消息，第二次只有一条消息（同一条连接）。
func tuiOfficial(t *testing.T, c tuiConv) (*testkit.Wire, *testkit.Wire) {
	t.Helper()
	o1 := *c.off
	o1.Frames = [][]byte{c.client[0], project(t, c.client[1])}
	return &o1, &testkit.Wire{Frames: [][]byte{project(t, c.client[2])}}
}

func tuiSets() []string { return []string{"tui-unset", "tui-openai"} }

// TestOfficialTUI：交互式两轮，Claude 入口和 Responses 入口，允许清单外 0 差异：握手的头、预热帧、第一轮完整历史、
// 第二轮增量（字段、顺序、previous_response_id）、连接层 TLS。
func TestOfficialTUI(t *testing.T) {
	for _, set := range tuiSets() {
		c := tuiSample(t, set, "two-turn")
		o1, o2 := tuiOfficial(t, c)
		r := rules(t, true)
		for _, entry := range []string{"claude", "responses"} {
			w1, w2 := tuiSend(t, c, entry, true)
			d := append(testkit.Compare(o1, w1, r), testkit.Compare(o2, w2, r)...)
			d = append(d, testkit.CompareConn(c.conn, w1.Conn, r, shuffled(t, true))...)
			var keep []testkit.Diff
			for _, x := range d {
				if x.Kind != "允许清单这一行没用上" {
					keep = append(keep, x)
				}
			}
			report(t, c.name+"/"+entry, keep)
			if w2.Line != "" || len(w2.Header) != 0 {
				t.Errorf("%s/%s：第二轮新开了连接（要在同一条连接上只发增量）", c.name, entry)
			}
		}
	}
}

// TestOfficialTUICatches：反例，第四关必须报差异：增量帧多发了历史、少带 previous_response_id、originator 写成 exec 的；
// 客户端是一次性的（第二轮新开连接、发完整历史）。
func TestOfficialTUICatches(t *testing.T) {
	c := tuiSample(t, "tui-unset", "two-turn")
	o1, o2 := tuiOfficial(t, c)
	r := rules(t, true)
	w1, w2 := tuiSend(t, c, "claude", true)
	if d := append(testkit.Compare(o1, w1, r), testkit.Compare(o2, w2, r)...); len(onlyReal(d)) != 0 {
		t.Fatalf("没改时就有差异：%v", onlyReal(d))
	}
	mutate := func(name string, f func(w1, w2 *testkit.Wire)) {
		a1, a2 := *w1, *w2
		a1.Header, a1.Frames = append(convert.Header(nil), w1.Header...), append([][]byte(nil), w1.Frames...)
		a2.Frames = append([][]byte(nil), w2.Frames...)
		f(&a1, &a2)
		if d := append(testkit.Compare(o1, &a1, r), testkit.Compare(o2, &a2, r)...); len(onlyReal(d)) == 0 {
			t.Errorf("反例 %s 没报差异", name)
		}
	}
	mutate("增量帧多发历史", func(_, a2 *testkit.Wire) {
		n, _ := jsonv.Parse(a2.Frames[0])
		full, _ := jsonv.Parse(w1.Frames[1])
		in := n.Get("input")
		fi := full.Get("input")
		a2.Frames[0] = n.SetKey("input", fi.InsertAt(fi.Len(), in.Index(0))).Encode(nil)
	})
	mutate("少带 previous_response_id", func(_, a2 *testkit.Wire) {
		n, _ := jsonv.Parse(a2.Frames[0])
		a2.Frames[0] = n.DelKey("previous_response_id").Encode(nil)
	})
	mutate("originator 写成 exec 的", func(a1, _ *testkit.Wire) {
		for i, f := range a1.Header {
			if strings.EqualFold(f.Name, "originator") {
				a1.Header[i].Value = "codex_exec"
			}
		}
	})
	// 一次性的客户端：第二轮新开连接、预热、发完整历史，和交互式的官方样本对不上。
	e1, e2 := tuiSend(t, c, "claude", false)
	if d := append(testkit.Compare(o1, e1, r), testkit.Compare(o2, e2, r)...); len(onlyReal(d)) == 0 {
		t.Error("一次性客户端的形状没报差异")
	}
}

func onlyReal(d []testkit.Diff) []testkit.Diff {
	var keep []testkit.Diff
	for _, x := range d {
		if x.Kind != "允许清单这一行没用上" {
			keep = append(keep, x)
		}
	}
	return keep
}

// TestOfficialTUISameAsOpenAI：tui-openai（设了 openai_base_url，同一个官方地址）和 tui-unset 的握手头名、顺序和
// 三条消息的结构相同。两边的第四关都在 TestOfficialTUI 里跑。
func TestOfficialTUISameAsOpenAI(t *testing.T) {
	a, b := tuiSample(t, "tui-unset", "two-turn"), tuiSample(t, "tui-openai", "two-turn")
	oa, ob := *a.off, *b.off
	oa.Frames = [][]byte{a.client[0], project(t, a.client[1]), project(t, a.client[2])}
	ob.Frames = [][]byte{b.client[0], project(t, b.client[1]), project(t, b.client[2])}
	r := testkit.Rules{ShapeOnly: true, JSONStrings: rules(t, true).JSONStrings, Unordered: rules(t, true).Unordered}
	var keep []testkit.Diff
	for _, x := range testkit.Compare(&oa, &ob, r) {
		if !strings.Contains(x.Path, "body.input") {
			keep = append(keep, x)
		}
	}
	report(t, "tui-openai", keep)
}

// ---- 真实的交互式 Claude Code 指向本机的请求（样本 claude-code/2.1.358/tui-local）----
//
// L003 是第 1 轮主请求，L004 是第 2 轮（完整历史 + 新的用户消息），L005 是第 2 轮的工具结果续写。官方 Codex 没有同样内容
// 的对话，所以只比结构：握手的头名和顺序、各帧顶层的键和顺序、有没有 previous_response_id、client_metadata 的键、
// 轮次元数据里不随内容变的值（request_kind、turn_trigger、thread_source）、增量帧发了几项什么种类
// （L004 对 two-turn 第三帧：一条用户消息；L005 对 tool 第三帧：一条工具结果，官方是代码模式的 custom_tool_call_output，
// 网关是 function_call_output）。

func ccLocal(t *testing.T, name string) []byte {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(perfcap.PrivateDir("official"), "claude-code", "2.1.358", "tui-local", "*", name+"-local_v1_messages.req.body"))
	if len(files) != 1 {
		t.Skipf("没有样本 tui-local/%s：没验证", name)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// lastAssistant 是请求里最后一条助手消息，写成服务端的输出项消息（output_item.done、completed）。
func ccReply(t *testing.T, body []byte, id string) [][]byte {
	t.Helper()
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	for i := len(req.Messages) - 1; i >= 0; i-- {
		m := req.Messages[i]
		if m.Role != "assistant" {
			continue
		}
		var blocks []json.RawMessage
		if json.Unmarshal(m.Content, &blocks) != nil {
			var text string
			_ = json.Unmarshal(m.Content, &text)
			blocks = []json.RawMessage{mustJSON(map[string]string{"type": "text", "text": text})}
		}
		for _, c := range blocks {
			var b struct {
				Type  string          `json:"type"`
				Text  string          `json:"text"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			}
			_ = json.Unmarshal(c, &b)
			switch b.Type {
			case "text":
				items = append(items, map[string]any{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed",
					"content": []map[string]any{{"type": "output_text", "text": b.Text, "annotations": []any{}}}})
			case "tool_use":
				items = append(items, map[string]any{"type": "function_call", "id": "fc_1", "status": "completed", "name": b.Name,
					"call_id": b.ID, "arguments": string(b.Input)})
			}
		}
		break
	}
	out := [][]byte{mustJSON(map[string]any{"type": "response.created", "response": map[string]any{"id": id}})}
	for _, it := range items {
		out = append(out, mustJSON(map[string]any{"type": "response.output_item.added", "item": it}),
			mustJSON(map[string]any{"type": "response.output_item.done", "item": it}))
	}
	return append(out, mustJSON(map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "status": "completed", "output": items}}))
}

// TestOfficialTUILocal：真实交互式 Claude Code（指向本机）的三个主请求经网关发出：L003 新开连接、预热、完整历史；
// L004、L005 在同一条连接上只发增量。结构和官方交互式样本相同（见上）。
func TestOfficialTUILocal(t *testing.T) {
	l3, l4, l5 := ccLocal(t, "L003"), ccLocal(t, "L004"), ccLocal(t, "L005")
	tt := tuiSample(t, "tui-unset", "two-turn")
	tool := tuiSample(t, "tui-unset", "tool")
	server := [][][]byte{wsReply([]byte(`"generate":false`)), ccReply(t, l4, "resp_l003"), ccReply(t, l5, "resp_l004"),
		ccReply(t, l5, "resp_l005")}
	o := codex.Defaults()
	o.ModelMap = map[string]string{"claude-*": "gpt-6.2-sol"}
	r := runner(tt.off, true, &o)
	r.Keep = true
	r.WSReply = replayer(server)
	defer r.Close()
	h := http.Header{"X-Claude-Code-Session-Id": {"tui-local-session-1"}}
	var ws []*testkit.Wire
	for _, b := range [][]byte{l3, l4, l5} {
		w, st, body := r.Send(t, "POST /v1/messages", h, b)
		if st != 200 {
			t.Fatalf("客户端收到 %d %.200s", st, body)
		}
		ws = append(ws, w)
	}
	// 握手：头名和顺序（值另在 TestOfficialTUI 比）。
	if got, want := headerNames(ws[0].Header), headerNames(without(tt.off.Header, "cookie")); got != want {
		t.Errorf("握手的头：\n我们 %s\n官方 %s", got, want)
	}
	if ws[0].Header.Get("originator") != "codex-tui" {
		t.Errorf("originator %q", ws[0].Header.Get("originator"))
	}
	if len(ws[0].Frames) != 2 || len(ws[1].Frames) != 1 || len(ws[2].Frames) != 1 || ws[1].Header != nil || ws[2].Header != nil {
		t.Fatalf("帧数 %d %d %d；第二、三个请求要在同一条连接上（没握手）", len(ws[0].Frames), len(ws[1].Frames), len(ws[2].Frames))
	}
	checkFrame(t, "L003 预热", ws[0].Frames[0], tt.client[0], nil)
	checkFrame(t, "L003 完整历史", ws[0].Frames[1], tt.client[1], nil)
	checkFrame(t, "L004 增量", ws[1].Frames[0], tt.client[2], []string{"message/user"})
	checkFrame(t, "L005 增量", ws[2].Frames[0], tool.client[2], []string{"function_call_output"})
	if p := prevOf(ws[1].Frames[0]); p != "resp_l003" {
		t.Errorf("L004 的 previous_response_id %q", p)
	}
	if p := prevOf(ws[2].Frames[0]); p != "resp_l004" {
		t.Errorf("L005 的 previous_response_id %q", p)
	}
}

func headerNames(h convert.Header) string {
	var s []string
	for _, f := range h {
		s = append(s, f.Name)
	}
	return strings.Join(s, ",")
}

func without(h convert.Header, name string) convert.Header {
	var out convert.Header
	for _, f := range h {
		if !strings.EqualFold(f.Name, name) {
			out = append(out, f)
		}
	}
	return out
}

func prevOf(frame []byte) string {
	n, _ := jsonv.Parse(frame)
	return str(n.Get("previous_response_id"))
}

// checkFrame 比一帧的结构：顶层键和顺序、client_metadata 的键（官方是 HashMap，不比顺序）、轮次元数据的键和不随内容变的值；
// items 不为空时比 input 每一项的种类（type 或 type/role）。
func checkFrame(t *testing.T, name string, ours, off []byte, items []string) {
	t.Helper()
	o, err := jsonv.Parse(ours)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := jsonv.Parse(off)
	if a, b := strings.Join(keysOf(o), ","), strings.Join(keysOf(f), ","); a != b {
		t.Errorf("%s 顶层的键：\n我们 %s\n官方 %s", name, a, b)
	}
	if a, b := sortedKeys(o.Get("client_metadata")), sortedKeys(f.Get("client_metadata")); a != b {
		t.Errorf("%s client_metadata 的键：\n我们 %s\n官方 %s", name, a, b)
	}
	om, _ := jsonv.Parse([]byte(str(o.Get("client_metadata").Get("x-codex-turn-metadata"))))
	fm, _ := jsonv.Parse([]byte(str(f.Get("client_metadata").Get("x-codex-turn-metadata"))))
	if a, b := strings.Join(keysOf(om), ","), strings.Join(keysOf(fm), ","); a != b {
		t.Errorf("%s 轮次元数据的键：\n我们 %s\n官方 %s", name, a, b)
	}
	for _, k := range []string{"request_kind", "turn_trigger", "thread_source", "history_initialization", "sandbox_mode"} {
		if a, b := str(om.Get(k)), str(fm.Get(k)); a != b {
			t.Errorf("%s 轮次元数据 %s：我们 %q，官方 %q", name, k, a, b)
		}
	}
	if items == nil {
		return
	}
	in := o.Get("input")
	var got []string
	for i := range in.Len() {
		it := in.Index(i)
		k := str(it.Get("type"))
		if r := str(it.Get("role")); r != "" {
			k += "/" + r
		}
		got = append(got, k)
	}
	if strings.Join(got, ",") != strings.Join(items, ",") {
		t.Errorf("%s 增量的项：%v，要 %v", name, got, items)
	}
}

func keysOf(n *jsonv.Node) []string {
	var out []string
	if n == nil || n.Kind() != jsonv.KindObject {
		return out
	}
	for i := range n.Len() {
		out = append(out, n.Key(i))
	}
	return out
}

func sortedKeys(n *jsonv.Node) string {
	k := keysOf(n)
	for i := range k {
		for j := i + 1; j < len(k); j++ {
			if k[j] < k[i] {
				k[i], k[j] = k[j], k[i]
			}
		}
	}
	return strings.Join(k, ",")
}
