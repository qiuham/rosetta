package codex

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
)

// Codex 交互式形状（11-24 用户定：形状跟着客户端的实际模式走）。
//
// 客户端是哪种模式：
//   - Claude 入口：系统提示里 Claude Code 的 billing 块写 cc_entrypoint=cli 是交互式；sdk-cli（claude -p）和别的客户端照 codex exec。
//   - Responses 入口：客户端的 originator 头是交互式 Codex 的（选项 tui_originator，默认 codex-tui）才算交互式；
//     读不出（别的客户端、codex_exec）照 codex exec。
//
// 交互式和 codex exec 的差别（样本 tui-unset、tui-openai 对 exec-unset；capture-real-report 第三节）：
//   - originator 头和 User-Agent 的开头是 codex-tui；x-codex-turn-metadata 的 turn_trigger 是 user（exec 是 exec）。
//   - 同一会话一条 WebSocket 一直开着：第一个请求握手、预热、发完整历史（和 exec 一样）；之后的请求在同一条连接上
//     只发新的项，previous_response_id 写上一个回复的编号。
//
// 什么时候只发增量，照官方源码（codex-rs 0.172.0 core/src/client.rs：get_incremental_items、
// responses_request_properties_mismatch、websocket_connection、prepare_websocket_request）：
//   - 上一个请求的 input 加上它的回复（输出项）是这个请求 input 的前缀、input 以外的参数（模型、工具选择、思考、
//     prompt_cache_key、text 等）都没变，而且连接还在：只发后面的项，带 previous_response_id（只比内容，各项的
//     internal_chat_message_metadata_passthrough 不比，照 response_items_equal_ignoring_internal_metadata）。
//   - 连接还在、但对不上（客户端压缩了历史、改了前面的消息、换了参数）：在这条连接上发完整历史，不带 previous_response_id，
//     不预热（官方 prepare_websocket_request 失败时走 full）。
//   - 连接没了（空闲到点、上游关了、同一会话另一个请求正借着）但会话记得：新连接、不预热、发完整历史、不带
//     previous_response_id；握手的 x-codex-turn-metadata 是这一轮的（官方 websocket_connection 的 needs_new：只有会话启动时预热）。
//   - 会话什么都不记得（第一个请求、换号、网关重启、上一次失败）：新连接、预热、发完整历史（官方会话启动时的预热）。
//
// 网关这边：会话状态（plugin.Session，按调用方、粘性键、节点存）记 wsState，连接由核心留着（plugin.Session.Held、
// OutRequest.Reuse/Keep）。回复读完才记（核心的规矩：尝试成功才记，失败忘掉、连接关掉）。
// 只有主请求（请求类别 main 或空）接着发；起标题、额度探测、下一句建议、子代理（Claude Code 自己的附带请求）都是
// 独立的请求：交互式的头，每次新连接、预热、发完整历史，不读也不改会话状态（官方起标题也是另一个会话、另一条连接）。
//
// 输出项怎么认：客户端带回的回复和服务端给的输出项写法不同（编号、元数据、思考块的取舍），所以不逐字节比，比“回答的摘要”：
// 文字（去掉空白）、工具调用的 call_id 和名字，推理项不算（照 Anthropic 那边 replyDigest 的做法）。

// 两种模式的 turn_trigger。
const (
	triggerExec = "exec"
	triggerUser = "user"
)

// interactive 报告客户端是交互式（见文件开头；规则在 ir.Interactive，Antigravity 也用）。r 是客户端请求的中间值（还没删 billing 块）。
func interactive(r *ir.Request, raw *plugin.Req, entry string, o *Options) bool {
	orig := ""
	if raw != nil {
		orig = raw.Header.Get("originator")
	}
	return ir.Interactive(r, llm.Format(entry), orig, o.TUIOriginator)
}

// mainClass 报告这个请求是对话的主请求（只有它接着发，见文件开头）。
func mainClass(class string) bool { return class == "" || class == llm.ClassMain }

// wsState 是记在会话状态里的东西。
type wsState struct {
	Resp  string `json:"r"` // 上一个回复的编号（response.completed 的 response.id）
	N     int    `json:"n"` // 上一个请求的完整 input 有几项
	Hist  string `json:"h"` // 这几项的摘要（histOf）
	Reply string `json:"a"` // 回答的摘要（replyTracker）
	Props string `json:"p"` // input 以外的参数的摘要（propsOf）
}

// wsPlan 是交互式这一个请求怎么发。
type wsPlan struct {
	reuse   bool   // 用核心留着的连接
	prewarm bool   // 新连接先预热（会话启动）
	prev    string // previous_response_id（只发增量时）
	from    int    // 只发增量时：input 从第几项起发
	digests [][16]byte
	props   string
}

// planWS 定交互式主请求怎么发（规则见文件开头）。
func planWS(s *plugin.Session, body *officialBody) wsPlan {
	p := wsPlan{digests: body.itemDigests(), props: body.propsOf()}
	var st wsState
	known := s != nil && s.Data != nil && json.Unmarshal(s.Data, &st) == nil && st.Resp != ""
	switch {
	case s != nil && s.Held:
		p.reuse = true
		if known {
			if k, ok := body.continues(&st, p.digests, p.props); ok {
				p.prev, p.from = st.Resp, k
			}
		}
	case !known:
		p.prewarm = true
	}
	return p
}

// itemDigests 是 input 每一项的摘要：这一项的原文去掉 internal_chat_message_metadata_passthrough（里面的 create_time
// 每个请求不同）。
func (o *officialBody) itemDigests() [][16]byte {
	out := make([][16]byte, len(o.spans))
	h := sha256.New()
	var sum [32]byte
	for i, sp := range o.spans {
		h.Reset()
		if sp.meta < 0 {
			h.Write(o.body[sp.start:sp.end])
		} else {
			h.Write(o.body[sp.start:sp.meta])
			h.Write(o.body[sp.metaEnd:sp.end])
		}
		h.Sum(sum[:0])
		copy(out[i][:], sum[:16])
	}
	return out
}

// histOf 是前 n 项的摘要。
func histOf(ds [][16]byte, n int) string {
	h := sha256.New()
	for _, d := range ds[:n] {
		h.Write(d[:])
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// propsOf 是 input 以外的参数的摘要：开头（type、model、stream、service_tier）和 input 后面到 client_metadata 前面
// （tool_choice、parallel_tool_calls、reasoning、store、include、prompt_cache_key、text）。client_metadata、access_programs
// 不算（官方比的时候也不算）。
func (o *officialBody) propsOf() string {
	h := sha256.New()
	h.Write(o.body[:o.head])
	h.Write([]byte{0})
	h.Write(o.body[o.mid:o.tail])
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// continues 看这个请求是不是接着上一个：参数没变、前 N 项和记下的一样、紧跟的输出项的摘要和记下的回答一样。
// 是的话返回增量从第几项起。
func (o *officialBody) continues(st *wsState, ds [][16]byte, props string) (int, bool) {
	if props != st.Props || st.N > len(ds) || histOf(ds, st.N) != st.Hist {
		return 0, false
	}
	t := newReplyTracker()
	k := st.N
	for ; k < len(o.spans); k++ {
		it, err := jsonv.Parse(o.body[o.spans[k].start:o.spans[k].end])
		if err != nil || !t.item(it) {
			break
		}
	}
	if t.sum() != st.Reply {
		return 0, false
	}
	return k, true
}

// full 是不带 previous_response_id 的正式请求帧（完整历史）。
func (o *officialBody) full() []byte {
	b := make([]byte, 0, len(o.body))
	b = append(b, o.body[:o.head]...)
	return append(b, o.body[o.cut:]...)
}

// delta 是只发增量的正式请求帧：input 从第 from 项起，previous_response_id 写 prev。
func (o *officialBody) delta(prev string, from int) []byte {
	b := make([]byte, 0, len(o.body)/4+256)
	b = append(b, o.body[:o.cut]...)
	b = jsonw.AppendQuoted(b, prev)
	b = append(b, `,"input":[`...)
	if from < len(o.spans) {
		b = append(b, o.body[o.spans[from].start:o.spans[len(o.spans)-1].end]...)
	}
	b = append(b, ']')
	return append(b, o.body[o.mid:]...)
}

// replyTracker 算回答的摘要：助手消息的文字（去掉空白）、工具调用的 call_id 和名字；推理项不算。
// 读服务端的输出项（response.output_item.done 的 item）和读客户端带回的 input 项用同一个 item。
type replyTracker struct {
	h interface {
		Write(p []byte) (int, error)
		Sum(b []byte) []byte
	}
}

func newReplyTracker() *replyTracker { return &replyTracker{h: sha256.New()} }

// item 看一个输出项；不是输出项（用户消息、工具结果等）时返回 false。
func (t *replyTracker) item(it *jsonv.Node) bool {
	switch responses.StrField(it, "type") {
	case "message":
		if responses.StrField(it, "role") != "assistant" {
			return false
		}
		c := it.Get("content")
		if c == nil || c.Kind() != jsonv.KindArray {
			return true
		}
		for i := range c.Len() {
			if p := c.Index(i); responses.StrField(p, "type") == "output_text" {
				_, _ = t.h.Write([]byte("T" + noSpace(responses.StrField(p, "text"))))
			}
		}
	case "function_call", "custom_tool_call":
		_, _ = t.h.Write([]byte("U" + responses.StrField(it, "call_id") + "\x00" + responses.StrField(it, "name")))
	case "reasoning":
	default:
		return false
	}
	return true
}

func (t *replyTracker) sum() string { return hex.EncodeToString(t.h.Sum(nil)[:16]) }

// noSpace 去掉全部空白（客户端带回时可能去掉首尾空白、换行）。
func noSpace(s string) string {
	if !strings.ContainsAny(s, " \t\r\n") {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r != ' ' && r != '\t' && r != '\r' && r != '\n' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// stateOf 是回复读完后要记的会话状态。
func stateOf(p *wsPlan, resp string, reply string) []byte {
	b, _ := json.Marshal(wsState{Resp: resp, N: len(p.digests), Hist: histOf(p.digests, len(p.digests)), Reply: reply, Props: p.props})
	return b
}
