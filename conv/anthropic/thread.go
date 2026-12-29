package anthropic

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/sse"
)

// 服务端会话（thread）和“上一条”的编号（11-24 用户定：形状跟客户端，交互式要 thread: continue 只发增量，网关记会话状态）。
//
// Claude Code 2.1.358 直连官方时（源码的 tether：go()、Do()、planFor()、settle()）：
//   - 第一个请求 thread: {type: create}，发完整历史；
//   - 回复完整读完后记下回复的编号、请求编号、已发出的历史的摘要和回答的摘要；
//   - 下一个请求：历史以记下的为前缀、紧跟的回答对得上、thread 没过期（官方 300 秒，网关按 290 秒算）、系统提示没变时，
//     thread: {type: continue, previous_message_id}，只发回答后面的新消息，system 只留 billing 块，工具没变就不发；
//     对不上（换号、重启、压缩了历史、改了回答）就新开（create，发完整历史）；
//   - diagnostics.previous_message_id、billing 的 cc_prev_req 写上一个回复的编号（新开时只要前缀对得上也写）。
// claude -p 和交互式一样（样本 p-unset/tool 第 2 个请求也是 continue；p-unset/two-turn/run-2 是新进程，create 但带上一条的编号）。
//
// 网关这边：Claude Code 指向本机时总发完整历史、不带 thread。网关用核心的会话状态（convert.Session，按会话和节点存）
// 记 threadState，下一个请求照上面的规则决定 continue 还是 create。状态只在内存里：换进程后第一个请求 create（设计稿 5.8）。
// 只有主请求记、用 continue；下一句建议（followup-generation）只带上一条的编号（样本 tui-unset/two-turn/027）；摘要类、
// 子代理不读也不记（推断）。

// put 把几段文字写进 h（sha256 的 Write 不会出错）。
func put(h hasher, parts ...string) {
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
	}
}

// hasher 是 sha256.New() 的那几个方法（转换器的标准库白名单里没有 hash 包）。
type hasher interface {
	Write(p []byte) (int, error)
	Sum(b []byte) []byte
}

// threadState 是记在会话状态里的东西。
type threadState struct {
	Msg   string `json:"m"` // 上一个回复的编号（message_start 的 message.id，例 msg_011…）
	Req   string `json:"r"` // 上一个回复的请求编号（回复头 request-id，例 req_011…）
	N     int    `json:"n"` // 已发出的历史有几条消息（客户端的完整历史，不含回答）
	Hist  string `json:"h"` // 这几条消息的摘要（digestMessages）
	Reply string `json:"a"` // 回答的摘要（replyDigest）
	Sys   string `json:"s"` // 系统提示的摘要（不含 billing 块）
	Tools string `json:"t"` // 工具的摘要（网关加工以前的）
	Model string `json:"o"`
	Entry string `json:"e,omitempty"` // cc_entrypoint：cli 和 sdk-cli 的 continue 形状不同，入口不同不能续
	Safe  string `json:"g,omitempty"` // 上一次主请求的 safeguards 原文（指向本机时客户端只有第一轮带；下一轮新用户消息补回）
}

// threadPlan 是这个请求的决定。
type threadPlan struct {
	cont       bool   // thread: continue
	from       int    // continue 时只发 messages[from:]
	omitTools  bool   // continue 且工具没变：不发 tools
	prevMsg    string // diagnostics.previous_message_id、thread.previous_message_id
	prevReq    string // billing 的 cc_prev_req
	record     bool   // 回复成功后记会话状态
	toolTime   string // x-claude-code-prev-tool-durations（见 toolTime）
	next       threadState
	safeguards *jsonv.Node // 本请求缺 safeguards 时从上一轮补回的原文
}

// plan 定这个请求怎么接（规则见文件开头）。
func plan(st *convert.Session, body *jsonv.Node, class reqClass, model, entrypoint string, now time.Time, ttl time.Duration) threadPlan {
	msgs := body.Get("messages")
	p := threadPlan{record: class == classMain}
	if class != classMain && class != classFollowup {
		return p
	}
	n := msgs.Len()
	if n > 0 && str(msgs.Index(n-1).Get("role")) == "assistant" {
		n-- // 预填的助手消息不算已发出的历史（推断）
	}
	ds := messageDigests(msgs)
	old, ans := matchPrev(st, msgs, ds, model, entrypoint)
	safe := ""
	if s := body.Get("safeguards"); s != nil {
		safe = nodeText(s)
	} else if ans != nil && class == classMain {
		safe = old.Safe
	}
	p.next = threadState{N: n, Hist: histOf(ds, n), Sys: digestSystem(body.Get("system")), Tools: digestOf(body.Get("tools")), Model: model, Entry: entrypoint, Safe: safe}
	if ans == nil {
		return p
	}
	p.prevMsg, p.prevReq = old.Msg, old.Req
	if class == classMain {
		p.toolTime = toolTime(ans, lastNonSystem(msgs), now.Sub(st.At))
		if body.Get("safeguards") == nil && old.Safe != "" && isNewPrompt(lastNonSystem(msgs)) {
			if sg, err := jsonv.Parse([]byte(old.Safe)); err == nil {
				p.safeguards = sg
			}
		}
	}
	if class == classMain && now.Sub(st.At) < ttl && old.N+1 < msgs.Len() && p.next.Sys == old.Sys {
		p.cont, p.from, p.omitTools = true, old.N+1, p.next.Tools == old.Tools
	}
	return p
}

// nodeText 是节点原文（解析来的直接用原字节）。
func nodeText(n *jsonv.Node) string {
	if r := n.Raw(); r != nil {
		return string(r)
	}
	return string(n.Encode(nil))
}

// isNewPrompt 报告消息是用户新发的话（不是工具结果）：官方直连时交互式的新一轮请求带 safeguards，工具结果的续请求不带。
func isNewPrompt(m *jsonv.Node) bool {
	return str(m.Get("role")) == "user" && !onlyToolResults(m.Get("content"))
}

// matchPrev 对记下的状态：模型相同、客户端的历史以记下的为前缀、紧跟的是记下的那个回答时返回状态和那条回答；对不上时 ans 是 nil。
func matchPrev(st *convert.Session, msgs *jsonv.Node, ds []uint64, model, entrypoint string) (old threadState, ans *jsonv.Node) {
	if st == nil || json.Unmarshal(st.Data, &old) != nil || old.N <= 0 || old.N >= msgs.Len() || old.Model != model || old.Entry != entrypoint {
		return old, nil
	}
	ans = msgs.Index(old.N)
	if str(ans.Get("role")) != "assistant" || replyDigest(ans) != old.Reply || histOf(ds, old.N) != old.Hist {
		return old, nil
	}
	return old, ans
}

// toolTime 是 x-claude-code-prev-tool-durations：上一个回答里每个工具调用跑了多久，"名字=毫秒"，分号隔开（源码 lTl()，
// 最多 32 项、4096 字节；名字里的 %、;、=、逗号、空格和非 ASCII 字符按 encodeURIComponent 转义）。官方在客户端量工具的耗时；
// 网关量不到，用“上一个回复记下到这个请求到达”的间隔代替（推断：含客户端自己的开销，偏大）。只在这个请求最后一条是
// 工具结果时写。
func toolTime(ans, last *jsonv.Node, gap time.Duration) string {
	if !onlyToolResults(last.Get("content")) || str(last.Get("role")) != "user" {
		return ""
	}
	ms := max(gap.Milliseconds(), 0)
	c := ans.Get("content")
	var out []string
	size := 0
	for i := range c.Len() {
		b := c.Index(i)
		if str(b.Get("type")) != "tool_use" || len(out) == 32 {
			continue
		}
		e := escapeToolName(str(b.Get("name"))) + "=" + strconv.FormatInt(ms, 10)
		if size+len(e)+min(len(out), 1) > 4096 {
			break
		}
		size += len(e) + min(len(out), 1)
		out = append(out, e)
	}
	return strings.Join(out, ";")
}

// lastNonSystem 是最后一条不是 role: system 的消息（Claude Code 会在工具结果后面跟一条 system 消息，例：新加的工具）。
func lastNonSystem(msgs *jsonv.Node) *jsonv.Node {
	for i := msgs.Len() - 1; i >= 0; i-- {
		if m := msgs.Index(i); str(m.Get("role")) != "system" {
			return m
		}
	}
	return jsonv.Null()
}

// escapeToolName 照源码 Wy()：% ; = , 空格和不是可打印 ASCII 的字符按 encodeURIComponent 转义。
func escapeToolName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '%' || r == ';' || r == '=' || r == ',' || r == ' ' || r < 0x20 || r > 0x7e {
			for _, c := range []byte(string(r)) {
				b.WriteString("%" + strings.ToUpper(strconv.FormatUint(uint64(c), 16)))
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// 摘要只看请求体的原文字节（不解开字符串，免得每个请求都把整段历史解一遍）：同一个客户端前后两个请求写同一条消息的字节相同。
// 去掉的只有块上的 cache_control（客户端每次把缓存标记挪到最新的一块）；内容是字符串时和 [{type:text,text:…}] 算成一样。

// messageDigests 是每条消息的摘要（histOf 用它算前缀的摘要，同一个请求里只算一遍）。摘要用 xxHash64（快；只用来认
// “是不是同一段历史”，对不上就新开，碰撞的后果只是接错一次，概率 2^-64）。
func messageDigests(msgs *jsonv.Node) []uint64 {
	out := make([]uint64, msgs.Len())
	for i := range out {
		h := &xxw{x: newXX64(0)}
		m := msgs.Index(i)
		for k := range m.Len() {
			if m.Key(k) == "content" {
				continue
			}
			put(h, m.Key(k), ":")
			writeRaw(h, m.Index(k))
		}
		c := m.Get("content")
		if c != nil && c.Kind() == jsonv.KindArray {
			for j := range c.Len() {
				writeBlock(h, c.Index(j))
			}
		} else if c != nil {
			put(h, "T")
			writeRaw(h, c)
		}
		out[i] = h.x.sum()
	}
	return out
}

// xxw 让 xx64 当 hasher 用（Sum 不用）。
type xxw struct{ x *xx64 }

func (w *xxw) Write(p []byte) (int, error) { w.x.write(p); return len(p), nil }
func (w *xxw) Sum(b []byte) []byte {
	v := w.x.sum()
	for i := range 8 {
		b = append(b, byte(v>>(56-8*i)))
	}
	return b
}

// digestHex 是 xx64 的十六进制。
func digestHex(w *xxw) string { return hex.EncodeToString(w.Sum(nil)) }

// writeBlock 写一块：只有 type=text、text（和 cache_control）的写 "T" + 文字的原文；别的写去掉 cache_control 的原文。
func writeBlock(h hasher, b *jsonv.Node) {
	if b.Kind() != jsonv.KindObject {
		writeRaw(h, b)
		return
	}
	cache := b.Lookup("cache_control") >= 0
	if n := b.Len(); str(b.Get("type")) == "text" && (n == 2 || n == 3 && cache) {
		put(h, "T")
		writeRaw(h, b.Get("text"))
		return
	}
	put(h, "B")
	if cache {
		b = b.DelKey("cache_control")
	}
	writeRaw(h, b)
}

// writeRaw 写节点的原文（解析来的节点直接用原文；改过的节点写成 JSON）。
func writeRaw(h hasher, n *jsonv.Node) {
	if n == nil {
		put(h, "~")
		return
	}
	if r := n.Raw(); r != nil {
		_, _ = h.Write(r)
		return
	}
	_, _ = h.Write(n.Encode(nil))
}

// histOf 是前 n 条消息的摘要。
func histOf(ds []uint64, n int) string {
	h := &xxw{x: newXX64(1)}
	var b [8]byte
	for _, d := range ds[:n] {
		for i := range b {
			b[i] = byte(d >> (8 * i))
		}
		h.x.write(b[:])
	}
	return digestHex(h)
}

// digestSystem 是系统提示（不含 billing 块）的摘要：各块去掉 cache_control 的原文。
func digestSystem(sys *jsonv.Node) string {
	h := &xxw{x: newXX64(2)}
	if sys != nil && sys.Kind() == jsonv.KindArray {
		for i := 1; i < sys.Len(); i++ {
			writeBlock(h, sys.Index(i))
		}
	} else {
		writeRaw(h, sys)
	}
	return digestHex(h)
}

// digestOf 是原文的摘要（工具）。
func digestOf(n *jsonv.Node) string {
	h := &xxw{x: newXX64(3)}
	writeRaw(h, n)
	return digestHex(h)
}

// replyDigest 是客户端历史里一条助手消息的摘要，和读回复时算的（replyTracker）对得上：文字去掉空白、工具调用的编号和名字
// （源码 hro() 也是按文字去空白和工具调用比的）。思考块不算：Claude Code 发下一句建议时历史里的回答去掉了思考块
// （样本 tui-unset/two-turn/027、tool/025）。
func replyDigest(m *jsonv.Node) string {
	h := sha256.New()
	c := m.Get("content")
	if c.Kind() == jsonv.KindString {
		put(h, "T"+noSpace(c.Str()))
		return hex.EncodeToString(h.Sum(nil)[:16])
	}
	for i := range c.Len() {
		b := c.Index(i)
		switch str(b.Get("type")) {
		case "text":
			put(h, "T"+noSpace(str(b.Get("text"))))
		case "tool_use":
			put(h, "U"+str(b.Get("id"))+"\x00"+str(b.Get("name")))
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// replyTracker 读回复流，记回复编号和回答的摘要（和 replyDigest 同一种算法）。
type replyTracker struct {
	h    hasher
	msg  string
	req  string
	done bool
}

func newReplyTracker() *replyTracker { return &replyTracker{h: sha256.New()} }

// head 记回复头里的请求编号。
func (t *replyTracker) head(h convert.Header) { t.req = h.Get("Request-Id") }

// feed 看一个 SSE 事件。
func (t *replyTracker) feed(ev *sse.Event) {
	n := ev.Data.JSON
	if n == nil || n.Kind() != jsonv.KindObject {
		return
	}
	switch str(n.Get("type")) {
	case "message_start":
		t.msg = str(n.Get("message").Get("id"))
	case "content_block_start":
		b := n.Get("content_block")
		switch str(b.Get("type")) {
		case "text":
			put(t.h, "T"+noSpace(str(b.Get("text"))))
		case "tool_use":
			put(t.h, "U"+str(b.Get("id"))+"\x00"+str(b.Get("name")))
		}
	case "content_block_delta":
		if d := n.Get("delta"); str(d.Get("type")) == "text_delta" {
			put(t.h, noSpace(str(d.Get("text"))))
		}
	case "message_stop":
		t.done = true
	}
}

// state 是回复完整读完后要记的会话状态；不该记时 nil。
func (t *replyTracker) state(p *threadPlan) []byte {
	if t == nil || !p.record || !t.done || t.msg == "" {
		return nil
	}
	s := p.next
	s.Msg, s.Req, s.Reply = t.msg, t.req, hex.EncodeToString(t.h.Sum(nil)[:16])
	b, _ := json.Marshal(s)
	return b
}
