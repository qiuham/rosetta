package anthropic_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"rosetta/conv/anthropic"
	"rosetta/core/coretest"
	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
	"rosetta/sdk/testkit/perfcap"
)

// 第四关（设计稿 7.4）：官方 Claude Code 2.1.358 直连官方时录的请求，和 anthropic-sub 经核心的传输发到本机假上游的请求比。
//
// 样本（私有，不提交；2.1.358 私有样本待补，本轮用临时抓包核对）在 testdata/private/official/claude-code/2.1.358/（说明见 rosetta-experiments/（不在仓库里）capture-real-report.md）：
//   - p-unset、p-official：claude -p（plain、tool、two-turn）；
//   - tui-unset：交互式（tool、two-turn；含 Haiku 额度探测和起标题、下一句建议、/context 触发的数 token）——交互式的输入用
//     真本机样本 tui-local，按结构比（official_tui_test.go）；
//   - p-local/plain：claude -p 指向本机时发出的样子（rosetta 真正收到的形状）；
//   - p-local-key（plain、tool、two-turn）、tui-local-key：用 key 登录的 Claude Code 指向本机（本机假上游录的），第四关的输入
//     另加这一种客户端（official_key_test.go）。
//
// 输入和答案分开：rosetta 收到的请求（本机形状）由本文件 localize 从官方请求反推，不用被测转换器的代码。反推规则就是
// 样本 p-local/plain 对 p-unset/plain 的差别（capture-real-report 第二节）；TestLocalizeMatchesLocal 拿真的本机样本核对这套规则。
// 只录了 claude -p 纯文字的本机样本：工具、两轮、交互式的本机形状是按同一套规则推的（推断，报告里建议补录）。
// thread: continue 的请求只带增量：反推时接上前面的完整历史（前面请求的消息 + 上一个回复 + 增量），这就是 Claude Code
// 指向本机时发的完整历史（推断：本机形状不用服务端会话，见源码 tether）。
//
// 一段对话的几个请求用同一个核心（coretest.Official.Keep），假上游照样本回上一个回复（含回复头 request-id）：网关记的会话状态
// 和官方客户端记的一样，下一个请求的 thread、diagnostics、cc_prev_req 才能和样本比。

const ccVersion = "2.1.358"

func ccDir(parts ...string) string {
	return filepath.Join(append([]string{perfcap.PrivateDir("official"), "claude-code", ccVersion}, parts...)...)
}

// offReq 是样本里的一个请求和它的回复。
type offReq struct {
	name  string
	path  string // 例：/v1/messages
	wire  *testkit.Wire
	reply []byte // 假上游照这个回（原始的 HTTP/1.1 回复字节：样本的状态、Content-Type、request-id 和回复体）
}

// loadReq 读样本里文件名前缀是 prefix 的请求（例 "027-v1_messages"）。没有样本时跳过。
func loadReq(t *testing.T, prefix string, parts ...string) offReq {
	t.Helper()
	dir := ccDir(parts...)
	h, err := os.ReadFile(filepath.Join(dir, prefix+".req.headers"))
	if err != nil {
		t.Skipf("没有官方样本 %s/%s：第四关没验证", strings.Join(parts, "/"), prefix)
	}
	w, err := testkit.ParseHeaderFile(h)
	if err != nil {
		t.Fatal(err)
	}
	if w.Body, err = os.ReadFile(filepath.Join(dir, prefix+".req.body")); err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(w.Line)
	path, _, _ := strings.Cut(f[1], "?")
	rh, _ := os.ReadFile(filepath.Join(dir, prefix+".resp.headers"))
	rb, _ := os.ReadFile(filepath.Join(dir, prefix+".resp.body"))
	var rep bytes.Buffer
	rep.WriteString("HTTP/1.1 200 OK\r\nConnection: close\r\n")
	for _, l := range strings.Split(string(rh), "\n") {
		k, v, ok := strings.Cut(l, ":")
		if ok && (strings.EqualFold(k, "Content-Type") || strings.EqualFold(k, "request-id")) {
			rep.WriteString(k + ":" + v + "\r\n")
		}
	}
	rep.WriteString("\r\n")
	rep.Write(rb)
	return offReq{name: strings.Join(parts, "/") + "/" + prefix, path: path, wire: w, reply: rep.Bytes()}
}

// ---- 反推本机形状（只用样本和下面写明的规则） ----

// 指向本机时 Claude Code 去掉的头、beta（capture-real-report 第二节；p-local/plain 对 p-unset/plain）。
var (
	firstPartyHeaders = []string{"anthropic-dispatch-id", "x-claude-1p-request-class", "x-claude-code-prompt-id",
		"x-claude-code-request-class", "x-claude-code-sandy-plover", "x-client-request-id",
		"x-claude-code-prev-tool-durations"} // 第 7 个：工具结果后才有，本机纯文字样本看不出；源码 Gfo() 同样只在第一方时写
	firstPartyBetas = []string{"prompt-caching-scope-2026-01-05", "mid-conversation-system-clear-at-2026-08-21",
		"thinking-binding-controls-2026-08-01", "cache-diagnosis-2026-04-07", "message-threads-2026-08-12",
		"tool-provenance-2026-10-26"}
	// 传输和凭据：本机收到时由客户端的连接定，网关不转。
	transportHeaders = []string{"host", "connection", "content-length", "accept-encoding", "authorization"}
)

// localHeaders 是 rosetta 收到的请求头：去掉第一方才有的头和 beta、传输的头；名字照 Go 收到时的规范写法。
func localHeaders(off convert.Header) http.Header {
	h := http.Header{}
	for _, f := range off {
		l := strings.ToLower(f.Name)
		switch {
		case contains(firstPartyHeaders, l) || contains(transportHeaders, l):
		case l == "anthropic-beta":
			var keep []string
			for _, b := range strings.Split(f.Value, ",") {
				if !contains(firstPartyBetas, b) {
					keep = append(keep, b)
				}
			}
			h.Add(f.Name, strings.Join(keep, ","))
		default:
			h.Add(f.Name, f.Value)
		}
	}
	return h
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// conv 是一段对话反推到哪了：上一个请求的本机形状（完整历史）和上一个回复。
type conv struct {
	msgs   []*jsonv.Node // 上一个请求的完整历史（本机形状）
	reply  *jsonv.Node   // 上一个回复拼成的助手消息
	system *jsonv.Node   // 上一个请求的 system（本机形状，billing 块不算）
	tools  *jsonv.Node
}

// localBody 是 rosetta 收到的请求体（本机形状）：
//  1. 去掉 thread、diagnostics；
//  2. billing 块只留 cc_version、cc_entrypoint（和 cc_workload、cc_is_subagent）；
//  3. system：带 scope: global 的块和下一块用空行接成一块（缓存标记去掉 scope），身份句带上同样的缓存标记；
//  4. 工具：去掉 advisor 工具和 eager_input_streaming；
//  5. thread: continue 的请求：消息接上前面的完整历史和上一个回复，system 和（没发时的）工具照上一个请求；
//  6. metadata.user_id：2.1.358 指向本机时多一个 cc_entrypoint（和 billing 块的一致），官方直连不写。
func localBody(t *testing.T, body []byte, c *conv) []byte {
	t.Helper()
	n, err := jsonv.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	cont := str(n.Get("thread").Get("type")) == "continue"
	n = n.DelKey("thread").DelKey("diagnostics")
	entry := ""
	if sys := n.Get("system"); sys != nil && sys.Len() > 0 {
		for _, part := range strings.Split(strings.TrimPrefix(str(sys.Index(0).Get("text")), "x-anthropic-billing-header:"), ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok && k == "cc_entrypoint" {
				entry = v
			}
		}
		n = n.SetKey("system", localSystem(sys, cont, c))
	}
	if md := n.Get("metadata"); entry != "" && md != nil && md.Kind() == jsonv.KindObject {
		if uid := md.Get("user_id"); uid != nil && uid.Kind() == jsonv.KindString {
			if j, err := jsonv.Parse([]byte(uid.Str())); err == nil && j.Kind() == jsonv.KindObject && j.Lookup("cc_entrypoint") < 0 {
				j = j.SetKey("cc_entrypoint", jsonv.NewString(entry))
				n = n.SetKey("metadata", md.SetKey("user_id", jsonv.NewString(string(j.AppendCompact(nil)))))
			}
		}
	}
	if tl := n.Get("tools"); tl != nil {
		var vals []*jsonv.Node
		for i := range tl.Len() {
			x := tl.Index(i)
			if str(x.Get("name")) == "advisor" && x.Get("type") != nil {
				continue
			}
			vals = append(vals, x.DelKey("eager_input_streaming"))
		}
		n = n.SetKey("tools", jsonv.NewArray(vals))
	} else if cont && c.tools != nil {
		n = insertBefore(n, "tools", c.tools, "metadata")
	}
	if cont {
		var all []*jsonv.Node
		for _, m := range c.msgs {
			all = append(all, stripCache(m))
		}
		all = append(all, c.reply)
		ms := n.Get("messages")
		for i := range ms.Len() {
			all = append(all, ms.Index(i))
		}
		n = n.SetKey("messages", jsonv.NewArray(all))
	}
	return n.Encode(nil)
}

// localSystem：billing 块只留客户端自己写的项；新开时把拆开的系统提示接回去，continue 时照上一个请求的（见 localBody）。
func localSystem(sys *jsonv.Node, cont bool, c *conv) *jsonv.Node {
	bill := str(sys.Index(0).Get("text"))
	var keep []string
	for _, p := range strings.Split(strings.TrimPrefix(bill, "x-anthropic-billing-header:"), ";") {
		k, _, _ := strings.Cut(strings.TrimSpace(p), "=")
		if k == "cc_version" || k == "cc_entrypoint" || k == "cc_workload" || k == "cc_is_subagent" {
			keep = append(keep, " "+strings.TrimSpace(p)+";")
		}
	}
	b0 := sys.Index(0).SetKey("text", jsonv.NewString("x-anthropic-billing-header:"+strings.Join(keep, "")))
	if cont {
		return c.system.SetIndex(0, b0)
	}
	return mergeSystem(sys.SetIndex(0, b0))
}

// insertBefore 在键 before 前面插 k（before 没有时加在最后）。
func insertBefore(n *jsonv.Node, k string, v *jsonv.Node, before string) *jsonv.Node {
	var keys []string
	var vals []*jsonv.Node
	done := false
	for i := range n.Len() {
		if n.Key(i) == before && !done {
			keys, vals, done = append(keys, k), append(vals, v), true
		}
		keys, vals = append(keys, n.Key(i)), append(vals, n.Index(i))
	}
	if !done {
		keys, vals = append(keys, k), append(vals, v)
	}
	return jsonv.NewObject(keys, vals)
}

// mergeSystem：带 scope: global 的块和下一块接成一块（源码 VWi() 不分段时的样子）；之前的身份句带上去掉 scope 的缓存标记。
func mergeSystem(sys *jsonv.Node) *jsonv.Node {
	g := -1
	for i := range sys.Len() {
		if str(sys.Index(i).Get("cache_control").Get("scope")) == "global" {
			g = i
		}
	}
	if g < 0 || g+1 >= sys.Len() {
		return sys
	}
	cc := sys.Index(g).Get("cache_control").DelKey("scope")
	var vals []*jsonv.Node
	vals = append(vals, sys.Index(0))
	for i := 1; i < g; i++ {
		vals = append(vals, sys.Index(i).SetKey("cache_control", cc))
	}
	next := sys.Index(g + 1)
	merged := next.SetKey("text", jsonv.NewString(str(sys.Index(g).Get("text"))+"\n\n"+str(next.Get("text"))))
	vals = append(vals, merged)
	for i := g + 2; i < sys.Len(); i++ {
		vals = append(vals, sys.Index(i))
	}
	return jsonv.NewArray(vals)
}

// stripCache 去掉消息里各块的 cache_control（Claude Code 把缓存标记挪到最新的消息上）。
func stripCache(m *jsonv.Node) *jsonv.Node {
	c := m.Get("content")
	if c == nil || c.Kind() != jsonv.KindArray {
		return m
	}
	vals := make([]*jsonv.Node, c.Len())
	for i := range c.Len() {
		vals[i] = c.Index(i).DelKey("cache_control")
	}
	return m.SetKey("content", jsonv.NewArray(vals))
}

func str(n *jsonv.Node) string {
	if n == nil || n.Kind() != jsonv.KindString {
		return ""
	}
	return n.Str()
}

// replyMessage 把回复流拼成 Claude Code 存的助手消息：思考块 {type, thinking, signature}、文字块 {type, text}、
// 工具调用 {type, id, name, input}（只用来接历史；网关比的是文字、签名、工具编号和名字）。
func replyMessage(t *testing.T, reply []byte) *jsonv.Node {
	t.Helper()
	_, body, _ := bytes.Cut(reply, []byte("\r\n\r\n"))
	var r replyBuild
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		l := sc.Text()
		if !strings.HasPrefix(l, "data:") {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(l[5:])), &ev) == nil {
			r.event(ev)
		}
	}
	return r.message()
}

// replyBuild 是拼助手消息的状态。
type replyBuild struct {
	blocks []map[string]any
	kinds  []string
	args   []string
}

func (r *replyBuild) event(ev map[string]any) {
	switch ev["type"] {
	case "content_block_start":
		cb := ev["content_block"].(map[string]any)
		var b map[string]any
		switch cb["type"] {
		case "thinking":
			b = map[string]any{"type": "thinking", "thinking": "", "signature": ""}
		case "text":
			b = map[string]any{"type": "text", "text": cb["text"]}
		case "tool_use":
			b = map[string]any{"type": "tool_use", "id": cb["id"], "name": cb["name"], "input": map[string]any{}, "caller": cb["caller"]}
		default:
			b = cb
		}
		r.blocks, r.kinds, r.args = append(r.blocks, b), append(r.kinds, cb["type"].(string)), append(r.args, "")
	case "content_block_delta":
		d := ev["delta"].(map[string]any)
		k := len(r.blocks) - 1
		b := r.blocks[k]
		switch d["type"] {
		case "text_delta":
			b["text"] = b["text"].(string) + d["text"].(string)
		case "thinking_delta":
			b["thinking"] = b["thinking"].(string) + d["thinking"].(string)
		case "signature_delta":
			b["signature"] = d["signature"]
		case "input_json_delta":
			r.args[k] += d["partial_json"].(string)
		}
	}
}

// message 写成助手消息，键照 Claude Code 存的先后（样本 tui-unset/two-turn/027、tool/025 的历史）。
func (r *replyBuild) message() *jsonv.Node {
	order := map[string][]string{"thinking": {"type", "thinking", "signature"}, "text": {"type", "text"},
		"tool_use": {"type", "id", "name", "input", "caller"}}
	var content []*jsonv.Node
	for i, b := range r.blocks {
		if a := r.args[i]; a != "" {
			var v any
			if json.Unmarshal([]byte(a), &v) == nil {
				b["input"] = v
			}
		}
		ks := order[r.kinds[i]]
		if ks == nil {
			for k := range b {
				ks = append(ks, k)
			}
			sort.Strings(ks)
		}
		var keys []string
		var vals []*jsonv.Node
		for _, k := range ks {
			if v, ok := b[k]; ok && v != nil {
				vb, _ := json.Marshal(v)
				vn, _ := jsonv.Parse(vb)
				keys, vals = append(keys, k), append(vals, vn)
			}
		}
		content = append(content, jsonv.NewObject(keys, vals))
	}
	return jsonv.NewObject([]string{"role", "content"}, []*jsonv.Node{jsonv.NewString("assistant"), jsonv.NewArray(content)})
}

// ---- 跑转换器，比 ----

// bodyRules 是比请求体的规矩：billing 块的文字按“k=v”拆开比（splitBilling 先写成 JSON 字符串），metadata.user_id 是 JSON 文字。
func rules(t *testing.T) testkit.Rules {
	t.Helper()
	b, err := os.ReadFile("official-allow.yaml")
	if err != nil {
		t.Fatal(err)
	}
	allow, err := testkit.LoadAllow(b)
	if err != nil {
		t.Fatal(err)
	}
	return testkit.Rules{Allow: allow, JSONStrings: []string{"body.system[0].text", "body.metadata.user_id"}}
}

// splitBilling 把请求体里 billing 块的文字写成 JSON 对象（照项的先后），第四关按项比：
// "x-anthropic-billing-header: cc_version=a; cch=b;" → {"cc_version":"a","cch":"b"}。
func splitBilling(t *testing.T, w *testkit.Wire) *testkit.Wire {
	t.Helper()
	n, err := jsonv.Parse(w.Body)
	if err != nil || n.Kind() != jsonv.KindObject {
		return w
	}
	sys := n.Get("system")
	if sys == nil || sys.Kind() != jsonv.KindArray || sys.Len() == 0 {
		return w
	}
	text := str(sys.Index(0).Get("text"))
	if !strings.HasPrefix(text, "x-anthropic-billing-header:") {
		return w
	}
	var keys []string
	var vals []*jsonv.Node
	for _, p := range strings.Split(strings.TrimPrefix(text, "x-anthropic-billing-header:"), ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok {
			keys, vals = append(keys, k), append(vals, jsonv.NewString(v))
		}
	}
	j := jsonv.NewObject(keys, vals).Encode(nil)
	c := *w
	c.Body = n.SetKey("system", sys.SetIndex(0, sys.Index(0).SetKey("text", jsonv.NewString(string(j))))).Encode(nil)
	return &c
}

// runner 建发送器：一个 anthropic-sub 节点，地址 https://api.anthropic.com（拨号连到本机假上游），第 1 层默认值，
// 一段对话共用一个核心。
func runner(now *time.Time, opts *anthropic.SubOptions) *coretest.Official[ir.Request, ir.Event] {
	if opts == nil {
		o := anthropic.SubDefaults()
		opts = &o
	}
	n := 0
	return &coretest.Official[ir.Request, ir.Event]{
		Entries: map[string]convert.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{},
			"POST /v1/messages/count_tokens": claude.Client{}, "POST /v1/responses": responses.Client{}},
		Upstream: anthropic.Sub{}, Opts: opts, Host: "api.anthropic.com", Keep: true,
		Attrs: convert.Attrs{anthropic.AttrDeviceID: ownDevice, anthropic.AttrAccountUUID: ownAccount, anthropic.AttrEmail: sampleEmail},
		Cred:  convert.Header{{Name: "Authorization", Value: "Bearer test"}},
		Now:   func() time.Time { return *now },
		NewID: func() string {
			n++
			return "req" + string(rune('a'+n%26)) + "0123456789ab"
		}}
}

// 节点（上游号）自己的身份（假值）：业务包放进凭据的 Attrs，转换器换掉客户端 metadata.user_id 里的这两项。
const (
	ownDevice  = "5c1b0f6e3a9d4b7c8e2f1a0d9c8b7a6f5e4d3c2b1a0f9e8d7c6b5a4f3e2d1c0b"
	ownAccount = "00000000-0000-4000-8000-0000000000a1"
)

func report(t *testing.T, name string, d []testkit.Diff) {
	t.Helper()
	for _, x := range testkit.SortDiffs(d) {
		t.Errorf("%s：%s", name, x)
	}
}

// chain 是一段对话里按顺序发的对话请求（样本文件名前缀）。gap 是这个请求离上一个多久（样本里的间隔；超过 thread 寿命时
// 官方新开 thread）。
type chain struct {
	parts []string
	reqs  []string
	gaps  []time.Duration
	key   bool // 客户端用 key 登录：输入照 keyHeaders、keyBody 反推，答案先去掉 key 登录的客户端不发的内容（official_key_test.go）
}

// chains 是第四关比的全部对话（Claude 入口）。
func chains() []chain {
	var out []chain
	for _, set := range []string{"p-unset", "p-official"} {
		out = append(out,
			chain{parts: []string{set, "plain"}},
			chain{parts: []string{set, "tool"}},
		)
	}
	out = append(out,
		chain{parts: []string{"p-unset", "two-turn"}, reqs: []string{"run-1/011-v1_messages", "run-2/015-v1_messages"},
			gaps: []time.Duration{0, 10 * time.Minute}},
		chain{parts: []string{"p-official", "two-turn"}, reqs: []string{"run-1/013-v1_messages", "run-2/016-v1_messages"},
			gaps: []time.Duration{0, 10 * time.Minute}},
	)
	return out
}

// reqsOf 是一段样本里的对话请求（*-v1_messages，按文件名排序）。
func reqsOf(c chain) []string {
	if c.reqs != nil {
		return c.reqs
	}
	fs, _ := filepath.Glob(filepath.Join(ccDir(c.parts...), "*-v1_messages.req.headers"))
	sort.Strings(fs)
	var out []string
	for _, f := range fs {
		out = append(out, strings.TrimSuffix(filepath.Base(f), ".req.headers"))
	}
	return out
}

// sendChain 按顺序把一段对话的请求反推成本机形状，经转换器发出；返回每个请求的（官方，我们）。
func sendChain(t *testing.T, c chain, opts *anthropic.SubOptions) (offs, ours []*testkit.Wire, names []string) {
	t.Helper()
	now := time.Date(2026, 11, 24, 4, 47, 50, 0, time.UTC)
	r := runner(&now, opts)
	defer r.Close()
	var st conv
	for i, name := range reqsOf(c) {
		parts := c.parts
		file := name
		if d, f, ok := strings.Cut(name, "/"); ok {
			parts, file = append(append([]string(nil), c.parts...), d), f
		}
		o := loadReq(t, file, parts...)
		switch {
		case i < len(c.gaps) && c.gaps[i] > 0:
			now = now.Add(c.gaps[i])
		case toolMS(o.wire) > 0:
			now = now.Add(time.Duration(toolMS(o.wire)) * time.Millisecond) // 官方量的工具耗时：网关用两次请求的间隔代替
		default:
			now = now.Add(2 * time.Second)
		}
		r.Cred = convert.Header{{Name: "Authorization", Value: o.wire.Header.Get("Authorization")}}
		h := localHeaders(o.wire.Header)
		body := localBody(t, o.wire.Body, &st)
		if c.key {
			o.wire = keyClient(t, o.wire)
			in := keyInput(t, o.wire)
			h, body = keyHeaders(in.Header), keyBody(t, in.Body, &st)
		}
		r.Reply = o.reply
		w, status, rep := r.Send(t, "POST "+o.path, h, body)
		if status != 200 {
			t.Fatalf("%s：客户端收到 %d %.300s", o.name, status, rep)
		}
		offs, ours, names = append(offs, splitBilling(t, o.wire)), append(ours, splitBilling(t, w)), append(names, o.name)
		if os.Getenv("CC_DUMP") != "" {
			_ = os.WriteFile(filepath.Join(os.Getenv("CC_DUMP"), strings.ReplaceAll(o.name, "/", "_")+".ours"), w.Body, 0o600)
			var hb strings.Builder
			for _, f := range w.Header {
				hb.WriteString(f.Name + ": " + f.Value + "\n")
			}
			_ = os.WriteFile(filepath.Join(os.Getenv("CC_DUMP"), strings.ReplaceAll(o.name, "/", "_")+".hdr"), []byte(hb.String()), 0o600)
		}
		// 记下这个请求的本机形状，下一个 continue 请求接着它
		n, _ := jsonv.Parse(body)
		if classOf(o.wire) == "main" {
			st = conv{msgs: nodes(n.Get("messages")), reply: replyMessage(t, o.reply), system: n.Get("system"), tools: n.Get("tools")}
		}
	}
	return offs, ours, names
}

// toolMS 是样本里 x-claude-code-prev-tool-durations 的毫秒数（只有一个工具时）；没有时 0。
func toolMS(w *testkit.Wire) int {
	_, v, ok := strings.Cut(w.Header.Get("x-claude-code-prev-tool-durations"), "=")
	if !ok {
		return 0
	}
	n, _ := strconv.Atoi(v)
	return n
}

func classOf(w *testkit.Wire) string { return w.Header.Get("x-claude-code-request-class") }

func nodes(a *jsonv.Node) []*jsonv.Node {
	var out []*jsonv.Node
	for i := range a.Len() {
		out = append(out, a.Index(i))
	}
	return out
}

// TestOfficial：claude -p 的全部对话经 Claude 入口、再经 Responses 入口
// （official_resp_test.go），允许清单外 0 差异；
// 允许清单每一行至少用上一次。
func TestOfficial(t *testing.T) {
	r := rules(t)
	used := map[string]bool{}
	type run struct {
		offs, ours []*testkit.Wire
		names      []string
	}
	var runs []run
	for _, c := range chains() {
		offs, ours, names := sendChain(t, c, nil)
		runs = append(runs, run{offs, ours, names})
	}
	for _, c := range respChains() {
		offs, ours, names := sendRespChain(t, c)
		runs = append(runs, run{offs, ours, names})
	}
	for _, x := range runs {
		offs, ours, names := x.offs, x.ours, x.names
		for i := range offs {
			d := testkit.Compare(offs[i], ours[i], r)
			var keep []testkit.Diff
			for _, x := range d {
				if x.Kind == "允许清单这一行没用上" {
					continue
				}
				keep = append(keep, x)
			}
			report(t, names[i], keep)
			for _, a := range r.Allow {
				if !hasDiff(d, a.Path, "允许清单这一行没用上") {
					used[a.Path] = true
				}
			}
		}
	}
	for _, a := range r.Allow {
		if !used[a.Path] && !strings.HasPrefix(a.Path, "conn.") {
			t.Errorf("允许清单 %s 在哪一段都没用上", a.Path)
		}
	}
}

func hasDiff(d []testkit.Diff, path, kind string) bool {
	for _, x := range d {
		if x.Path == path && x.Kind == kind {
			return true
		}
	}
	return false
}

// TestLocalizeMatchesLocal：反推规则（localHeaders、localBody）用在 p-unset/plain 上，和真的本机样本 p-local/plain
// 只差对话内容和编号（两次运行的技能清单、会话号不同）：头名、顺序、beta、请求体的结构都相同。
func TestLocalizeMatchesLocal(t *testing.T) {
	off := loadReq(t, "027-v1_messages", "p-unset", "plain")
	raw, err := os.ReadFile(ccDir("p-local", "plain", "000-local_v1_messages.req.wire"))
	if err != nil {
		t.Skip("没有本机样本 p-local/plain")
	}
	local, err := testkit.ParseWire(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if local.Body, err = os.ReadFile(ccDir("p-local", "plain", "000-local_v1_messages.req.body")); err != nil {
		t.Fatal(err)
	}
	var got convert.Header
	for _, f := range off.wire.Header {
		l := strings.ToLower(f.Name)
		if contains(firstPartyHeaders, l) {
			continue
		}
		v := f.Value
		if l == "anthropic-beta" {
			v = localHeaders(convert.Header{f}).Get(f.Name)
		}
		got = append(got, convert.Field{Name: f.Name, Value: v})
	}
	r := testkit.Rules{ShapeOnly: true, JSONStrings: []string{"body.metadata.user_id"}}
	lw := &testkit.Wire{Line: local.Line, Header: local.Header, Body: local.Body}
	gw := &testkit.Wire{Line: local.Line, Header: got, Body: localBody(t, off.wire.Body, &conv{})}
	for _, d := range testkit.Compare(lw, gw, r) {
		if d.Path == "header.host" || d.Path == "header.content-length" {
			continue // 本机地址、长度
		}
		t.Errorf("反推的本机形状和真的不一样：%s", d)
	}
	if b := localHeaders(off.wire.Header).Get("Anthropic-Beta"); b != local.Header.Get("anthropic-beta") {
		t.Errorf("anthropic-beta 反推得不对")
	}
}
