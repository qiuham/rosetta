package codex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/toolname"
)

// 照官方 Codex 0.180.0（订阅登录、codex exec、Responses Lite）组装请求体；客户端是交互式时照交互式 codex（tui.go：
// originator、turn_trigger 不同，同一会话一条连接只发增量）。两种形状（shape）：
//   - shapeWS：内置 provider（订阅号的 chatgpt 端点），WebSocket。每个请求一条新连接：先发预热帧（generate:false，
//     input 为空），预热的回复结束后再发完整历史（previous_response_id 写预热回复的编号）。每一项带
//     internal_chat_message_metadata_passthrough；client_metadata 多 guardian_credits_requested、ws_request_header_*、
//     x-codex-ws-stream-request-start-ms；正式请求最后有 access_programs。
//   - shapeHTTP：自定义 provider（base_url 指向别的服务），HTTP POST + SSE，请求体不压缩。各项没有元数据，
//     client_metadata 少上面几样，没有 type、generate、previous_response_id、access_programs。
// 依据：codex-rs 源码（0.180.0）的 ResponseCreateWsRequest、ResponsesApiRequest、ResponseItem、responses_metadata.rs；
// 0.180.0 私有样本待补（testdata/private/official/codex/0.180.0/），0.172.0 历史样本仅作对照。
//
// 请求体的键顺序（shapeWS 正式请求）：type, model, stream, [service_tier], previous_response_id, input, tool_choice,
// parallel_tool_calls, reasoning, store, include, prompt_cache_key, text, client_metadata, access_programs。
// 没有 instructions、tools：
//   - 工具放进 input 第一项 additional_tools：{"type","id","role":"developer","tools":[{"type":"namespace","name":"functions","description":"","tools":[…]}]}；
//   - 系统提示是第二项，一条 developer 消息（官方的“基本指令”，content_item_kinds = model.base_instructions）；
//   - 之后是对话。
//
// 编号的来历（官方用 UUIDv7 和随机数；转换器不读时钟、不取随机数，按会话值算，同一会话每次请求一样，前缀缓存不受影响）：
//   - 会话号（session-id、thread-id、x-client-request-id、prompt_cache_key、client_metadata 的 session_id/thread_id）：
//     官方是同一个 UUIDv7（样本里四处相等）；这里由上游会话值（llm/session）算出 UUID 形状的值。
//   - 轮次号（turn_id、root_turn_id）：一条用户消息开一轮（只有工具结果的不算），按“会话 + 第几轮”算。
//   - 各项的 id：按“会话 + 第几项”算；工具调用、调用结果按 call_id 算；推理项用签名里带回的 rs_ 编号。
//     服务端给的编号（助手消息 msg_、工具调用 fc_、推理 rs_）是 50 位十六进制（0.172.0 历史样本；0.180.0 源码未改编号格式）。
//   - create_time、turn_started_at_unix_ms：用收到请求的时刻（官方保留各项生成时的时刻，进程重开也不变；网关不记状态，
//     做不到，见报告）。x-codex-ws-stream-request-start-ms 用这次尝试开始的时刻。
//   - installation_id：按节点算（官方是每次安装一个 UUIDv4）。

// 照官方组装用到的固定值。
const (
	harnessProvenance = `{"provenance":{"type":"harness","hook":false}}`
	userProvenance    = `{"provenance":{"type":"user"}}`
	finalAnswer       = "final_answer" // 助手消息没带 phase 时（中间解说 commentary 才随签名带回）写的 phase
)

// shape 是请求的形状：内置 provider 的 WebSocket，或自定义 provider 的 HTTP（见文件开头）。
type shape uint8

const (
	shapeWS shape = iota
	shapeHTTP
)

// ids 是一次请求里按会话算出的各种编号。
type ids struct {
	seed         string    // 会话值（llm/session）；没有时用请求编号
	base         [2]uint64 // sha256(seed) 的前 16 字节：按“第几项”算的编号由它混出来（不用每项算一次 sha256）
	thread       string    // 会话号（UUID 形状）
	install      string    // installation_id
	turn         []string
	created      []byte // create_time 的 JSON 数字
	startMS      int64
	nowMS        int64    // 这次尝试开始的时刻（x-codex-ws-stream-request-start-ms）
	sampling     string   // 内部 metadata 的 sampling_request_id；空表示不写（自定义 HTTP provider 或未设置）
	predecessors []string // 同 turn 前序回复编号（official predecessor_response_ids；空也写 []）
}

func newIDs(seed, node string, start, now time.Time) *ids {
	x := &ids{seed: seed, thread: uuidOf(7, "thread", seed), install: uuidOf(4, "installation", node), startMS: start.UnixMilli(),
		nowMS: now.UnixMilli()}
	h := sha256.Sum256([]byte("items\x00" + seed))
	for i := range 8 {
		x.base[0] = x.base[0]<<8 | uint64(h[i])
		x.base[1] = x.base[1]<<8 | uint64(h[8+i])
	}
	x.created = strconv.AppendFloat(nil, float64(start.UnixNano())/1e9, 'f', -1, 64)
	if !bytes.ContainsRune(x.created, '.') {
		x.created = append(x.created, ".0"...) // 官方是小数秒（serde 写 f64 时整数也带 .0）
	}
	return x
}

// turnID 是第 i 轮（从 0 起）的轮次号。
func (x *ids) turnID(i int) string {
	for len(x.turn) <= i {
		x.turn = append(x.turn, uuidOf(7, "turn", x.seed, strconv.Itoa(len(x.turn))))
	}
	return x.turn[i]
}

// replyID 是第 i 个模型回复项的轮次号：官方回复项带服务端给的 turn_id，和客户端这一轮的 turn_id 不同。
func (x *ids) replyID(i int) string {
	return uuidOf(7, "reply", x.seed, strconv.Itoa(i))
}

// uuidOf 按 parts 的 sha256 算一个 UUID 形状的值，版本号写 ver（7 或 4），变体写 RFC 9562 的 10xx。
func uuidOf(ver byte, parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	var sum [32]byte
	h.Sum(sum[:0])
	var b [16]byte
	copy(b[:], sum[:16])
	return string(appendUUID(nil, b, ver))
}

// splitmix 是 SplitMix64 的混合函数：输入差一位，输出差很多。
func splitmix(z uint64) uint64 {
	z += 0x9e3779b97f4a7c15
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return z ^ z>>31
}

// itemBytes 是第 n 项、种类 kind 的 16 字节编号原料：会话的 base 和 (kind, n) 混出来，同一会话同一项每次一样。
func (x *ids) itemBytes(kind byte, n int) [16]byte {
	k := uint64(kind)<<56 ^ uint64(n)
	a, b := splitmix(x.base[0]^k), splitmix(x.base[1]^splitmix(k))
	var out [16]byte
	for i := range 8 {
		out[i], out[8+i] = byte(a>>(56-8*i)), byte(b>>(56-8*i))
	}
	return out
}

// appendUUID 把 16 字节写成 UUID 形状（版本号 ver，变体 10xx）。
func appendUUID(dst []byte, b [16]byte, ver byte) []byte {
	b[6] = b[6]&0x0f | ver<<4
	b[8] = b[8]&0x3f | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return append(dst, out[:]...)
}

// appendServerID 写服务端编号形状的值（例："msg_" 后面的 50 位十六进制）：原料是 16 字节，不够 25 字节的部分再混一遍。
func appendServerID(dst []byte, b [16]byte) []byte {
	var raw [25]byte
	copy(raw[:], b[:])
	z := splitmix(uint64(b[0])<<56 | uint64(b[15]))
	for i := 16; i < 25; i++ {
		raw[i] = byte(z >> (8 * (i - 16)))
	}
	var out [50]byte
	hex.Encode(out[:], raw[:])
	return append(dst, out[:]...)
}

// serverID 是 parts 的 sha256 前 25 字节的十六进制（服务端编号的形状，例："fc_" 后面的 50 位）。
func serverID(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:25])
}

// userTurn 报告这条消息是不是开新一轮：用户（或中途的系统）消息、不带工具结果、有内容。
func userTurn(m ir.Message) bool {
	if m.Role == ir.RoleAssistant || len(m.Blocks) == 0 {
		return false
	}
	for _, b := range m.Blocks {
		if b.Kind == ir.KindToolResult {
			return false
		}
	}
	return true
}

// turns 数对话里有几轮（至少 1）。
func turns(r *ir.Request) int {
	n := 0
	for _, m := range r.Messages {
		if userTurn(m) {
			n++
		}
	}
	return max(n, 1)
}

// encoder 是照官方组装时的编码状态：SDK 的 Responses 编码器（responses.Encoder：请求体、丢弃清单、工具名缩短表和共用的写法）
// 加上照官方组装多出来的状态。
type encoder struct {
	*responses.Encoder
	off *offState
}

// offState 是照官方组装时多出来的状态。
type offState struct {
	o         *Options // 值（official.yaml，选项能改）
	ids       *ids
	turn      int  // 正在写的这一项属于第几轮
	seen      bool // 已经见过第一条用户消息
	keepNames bool // 回复直通：不缩短工具名（客户端照原文收回复，缩短了还原不了）
	nItem     int  // input 里第几项（算编号用）
	shape     shape
	trigger   string     // turn_trigger：codex exec 是 exec，交互式是 user（tui.go）
	orig      string     // 生效 originator（codex_exec / codex-tui），client_metadata 用
	turnState string     // 本轮生效的 x-codex-turn-state（只写进 shapeWS 的 client_metadata）
	spans     []itemSpan // shapeWS：input 每一项在请求体里的位置（交互式只发增量时切，tui.go）
	wroteTS   bool       // clientMetadata 已写过 x-codex-turn-state
	replySeq  int        // 已经用到的回复项轮次号个数
	replyTurn string     // 当前这一段模型回复项的 turn_id；空表示还没进入回复项
}

// itemSpan 是 input 里一项在请求体里的位置：[start, end)；meta、metaEnd 是它的 internal_chat_message_metadata_passthrough
// （含前面的逗号）的位置，没有时 meta = -1。
type itemSpan struct{ start, end, meta, metaEnd int }

// officialBody 是照官方组装的结果。
type officialBody struct {
	// body：shapeHTTP 是整个请求体；shapeWS 是正式请求帧，previous_response_id 的值空着，写在 cut 处（见 frame）。
	body    []byte
	cut     int
	prewarm []byte // shapeWS 的预热帧
	effort  string // 这次发的思考档位（空表示不写）
	// shapeWS 时各段的位置（交互式只发增量、不带 previous_response_id 时用，tui.go）：head 是 ,"previous_response_id": 的开头，
	// mid 是 input 的 ] 后面，tail 是 client_metadata 的开头；spans 是 input 每一项的位置。
	head, mid, tail int
	metaEnd         int  // client_metadata 在 body 里的结束偏移（紧跟在它的 } 后面），预热后补写 turn-state 用
	hasTurnState    bool // body 的 client_metadata 里是否已经写了 x-codex-turn-state
	spans           []itemSpan
}

// frame 是 shapeWS 的正式请求帧：在 cut 处写上预热回复的编号。
func (o *officialBody) frame(prev string) []byte {
	b := make([]byte, 0, len(o.body)+len(prev)+2)
	b = append(b, o.body[:o.cut]...)
	b = jsonw.AppendQuoted(b, prev)
	return append(b, o.body[o.cut:]...)
}

// frameToken 同 frame，另外在 client_metadata 里补写 x-codex-turn-state（构造时没写、预热响应才给 token 时用）。
// 已有 token 时不重复写；metaEnd 是原始 body 里 client_metadata 的结束偏移。
func (o *officialBody) frameToken(prev, token string) []byte {
	b := o.frame(prev)
	if token == "" || o.hasTurnState || o.metaEnd <= 0 {
		return b
	}
	shift := len(b) - len(o.body)
	pos := o.metaEnd + shift - 1 // client_metadata 的 } 位置
	if pos < 1 || pos >= len(b) || b[pos] != '}' {
		return b
	}
	key := []byte(`,"x-codex-turn-state":`)
	val := jsonw.AppendQuoted(nil, token)
	out := make([]byte, 0, len(b)+len(key)+len(val))
	out = append(out, b[:pos]...)
	out = append(out, key...)
	out = append(out, val...)
	return append(out, b[pos:]...)
}

// officialRequest 照官方组装请求体（shapeWS 时连预热帧）。只改 r.ToolNames。
func officialRequest(o *Options, r *ir.Request, x *ids, keepNames bool, sh shape, trigger, orig, turnState string) (*officialBody, ir.Dropped, error) {
	e := &encoder{Encoder: &responses.Encoder{Req: r}, off: &offState{o: o, ids: x, keepNames: keepNames, shape: sh, trigger: trigger, orig: orig, turnState: turnState}}
	for _, t := range r.Tools {
		if t.Kind == ir.ToolWebSearch {
			return nil, nil, responses.ErrWebSearch
		}
	}
	if !keepNames {
		e.Names, r.ToolNames = toolname.ShortToolNames(r, responses.MaxToolName)
	}
	e.B = make([]byte, 0, officialHint(r))
	eff, hasEffort := e.codexEffort()
	out := &officialBody{effort: effortOr(eff, hasEffort)}

	if sh == shapeWS {
		e.B = append(e.B, `{"type":"response.create","model":`...)
	} else {
		e.B = append(e.B, `{"model":`...)
	}
	e.B = jsonw.AppendQuoted(e.B, r.Model)
	e.B = append(e.B, `,"stream":true`...)
	e.serviceTier()
	head := len(e.B)
	if sh == shapeWS {
		e.B = append(e.B, `,"previous_response_id":`...)
		out.cut = len(e.B)
	}
	e.B = append(e.B, `,"input":[`...)
	e.additionalTools()
	e.baseInstructions()
	e.offMessages()
	e.B = append(e.B, ']')
	mid := len(e.B)
	if sp := e.off.spans; len(sp) > 0 {
		for i := range sp[:len(sp)-1] {
			sp[i].end = sp[i+1].start - 1 // 去掉逗号
		}
		sp[len(sp)-1].end = mid - 1
	}
	e.params(eff, hasEffort)
	tail := len(e.B)
	e.clientMetadata(eff, hasEffort, false)
	metaEnd := len(e.B)
	if sh == shapeWS && len(e.off.o.AccessPrograms) > 0 {
		e.B = appendStrMap(append(e.B, `,"access_programs":`...), e.off.o.AccessPrograms)
	}
	e.B = append(e.B, '}')
	if sh == shapeWS {
		out.prewarm = e.prewarm(head, mid, tail, eff, hasEffort)
	}
	out.body = e.B
	out.head, out.mid, out.tail, out.spans = head, mid, tail, e.off.spans
	out.metaEnd, out.hasTurnState = metaEnd, e.off.wroteTS
	e.dropUnsent()
	e.dropOffExt()
	return out, e.Drops, nil
}

// params 写 input 后面、client_metadata 前面的参数：tool_choice、parallel_tool_calls、reasoning、store、include、
// prompt_cache_key、text（预热帧和正式请求相同）。
func (e *encoder) params(eff string, hasEffort bool) {
	e.B = responses.AppendKey(e.B, false, "tool_choice")
	e.B = e.ToolChoice(e.B)
	e.B = append(e.B, `,"parallel_tool_calls":false,"reasoning":{`...)
	if hasEffort {
		e.B = append(e.B, `"effort":`...)
		e.B = jsonw.AppendQuoted(e.B, eff)
		e.B = append(e.B, ',')
	}
	if s := e.extLeaf("reasoning", "summary"); s != nil {
		e.B = append(e.B, `"summary":`...)
		e.B = responses.AppendCompact(e.B, s)
		e.B = append(e.B, ',')
	} else if e.off.trigger == triggerUser && e.off.o.TUIReasoningSummary != "" {
		e.B = append(e.B, `"summary":`...)
		e.B = jsonw.AppendQuoted(e.B, e.off.o.TUIReasoningSummary)
		e.B = append(e.B, ',')
	}
	e.B = append(e.B, `"context":`...)
	e.B = jsonw.AppendQuoted(e.B, e.off.o.ReasoningContext)
	e.B = append(e.B, '}')
	e.B = append(e.B, `,"store":false`...)
	if e.off.trigger == triggerUser && e.off.o.TUIReasoningSummaryDelivery != "" {
		e.B = append(e.B, `,"stream_options":{"reasoning_summary_delivery":`...)
		e.B = jsonw.AppendQuoted(e.B, e.off.o.TUIReasoningSummaryDelivery)
		e.B = append(e.B, '}')
	}
	e.B = append(e.B, `,"include":["reasoning.encrypted_content"]`...)
	e.B = responses.AppendStr(e.B, "prompt_cache_key", e.off.ids.thread)
	e.offText()
}

// prewarm 写预热帧：正式请求帧的开头（到 head）、input 为空、同样的参数（mid 到 tail），多 generate:false，
// 预热的 client_metadata；没有 previous_response_id、access_programs。e.B 是写好的正式请求帧，写完照原样留着。
func (e *encoder) prewarm(head, mid, tail int, eff string, hasEffort bool) []byte {
	body := e.B
	e.B = make([]byte, 0, head+(tail-mid)+1536)
	e.B = append(e.B, body[:head]...)
	e.B = append(e.B, `,"input":[]`...)
	e.B = append(e.B, body[mid:tail]...)
	e.B = append(e.B, `,"generate":false`...)
	e.clientMetadata(eff, hasEffort, true)
	e.B = append(e.B, '}')
	p := e.B
	e.B = body
	return p
}

// officialHint 估请求体的大小，一次分配够：标准写法的估计（sizeHint），加每项的编号和元数据（约 300 字节），
// 加 client_metadata、命名空间这些固定的部分（约 2 KB）。
func officialHint(r *ir.Request) int {
	n := responses.SizeHint(r) + 2048
	for _, m := range r.Messages {
		n += 300 * len(m.Blocks)
	}
	return n + 64*len(r.Tools)
}

func effortOr(eff string, ok bool) string {
	if !ok {
		return ""
	}
	return eff
}

// serviceTier 写客户端（Responses 入口）带的 service_tier：官方收的档位照写（fast 写成 priority），别的不写。
func (e *encoder) serviceTier() {
	v := e.extLeaf("service_tier")
	if v == nil {
		return
	}
	s, ok := e.off.o.ServiceTiers[strings.ToLower(strings.TrimSpace(jsonv.StringOf(v)))]
	if !ok || s == "" {
		e.Drop("ext.service_tier", "delete", "service_tier", "Codex 不收这个档位")
		return
	}
	e.B = append(e.B, `,"service_tier":`...)
	e.B = jsonw.AppendQuoted(e.B, s)
}

// extLeaf 取客户端（同格式入口）带来的顶层附加字段的值：path 是键的路径，例："reasoning","summary"。没有返回 nil。
func (e *encoder) extLeaf(path ...string) json.RawMessage {
	x, ok := e.Req.Ext[e.Format()]
	if !ok {
		return nil
	}
	key := path[0]
	for _, p := range path[1:] {
		key += "." + p
	}
	if v, ok := x.Known[key]; ok {
		return v
	}
	if v, ok := x.Unknown[key]; ok {
		return v
	}
	return nil
}

// dropOffExt 把客户端带来、官方请求里没有的顶层附加字段记进丢弃清单。
func (e *encoder) dropOffExt() {
	x, ok := e.Req.Ext[e.Format()]
	if !ok {
		return
	}
	for _, m := range []map[string]json.RawMessage{x.Known, x.Unknown} {
		for _, k := range responses.SortedKeys(m) {
			switch k {
			case "service_tier", "reasoning.summary", "text.verbosity":
				continue
			}
			e.DropRoutine("ext."+k, "delete", k, "官方 Codex 请求没有这个字段")
		}
	}
}

// additionalTools 写 input 的第一项：函数工具放进 functions 命名空间；客户端原样带来的 custom 工具也放进去，
// 别的内置工具（客户端原样带来的）排在命名空间后面（照 create_tools_json_for_responses_lite）。没有工具时不写这一项。
func (e *encoder) additionalTools() {
	var fn, other []int
	for i, t := range e.Req.Tools {
		switch {
		case t.Kind == ir.ToolFunction:
			fn = append(fn, i)
		case t.Kind == ir.ToolOpaque && responses.OwnOpaque(t.Ext):
			if responses.KnownString(t.Ext[e.Format()].Known, "type") == "custom" {
				fn = append(fn, i)
			} else {
				other = append(other, i)
			}
		default:
			e.Drop(responses.At("tools", i).String(), "delete", "tool."+string(t.Kind), "responses 格式不认识这种工具")
		}
	}
	if len(fn)+len(other) == 0 {
		return
	}
	e.offItem()
	e.B = append(e.B, `{"type":"additional_tools","id":"at_`...)
	e.B = append(e.B, uuidOf(7, "at", e.off.ids.seed)...)
	e.B = append(e.B, `","role":"developer","tools":[`...)
	n := 0
	if len(fn) > 0 {
		e.B = append(e.B, `{"type":"namespace","name":"functions","description":"","tools":[`...)
		for j, i := range fn {
			if j > 0 {
				e.B = append(e.B, ',')
			}
			e.offTool(i)
		}
		e.B = append(e.B, "]}"...)
		n++
	}
	for _, i := range other {
		if n > 0 {
			e.B = append(e.B, ',')
		}
		n++
		e.B = responses.AppendOpaque(e.B, e.Req.Tools[i].Ext[e.Format()].Known)
	}
	e.B = append(e.B, "]}"...)
}

// offTool 写一个函数工具：{"type":"function","name","description","strict":false,"parameters"}（description 空也写）。
func (e *encoder) offTool(i int) {
	t := e.Req.Tools[i]
	if t.Kind == ir.ToolOpaque {
		e.B = responses.AppendOpaque(e.B, t.Ext[e.Format()].Known)
		return
	}
	e.DropExt(responses.At("tools", i), t.Ext)
	e.B = append(e.B, `{"type":"function"`...)
	e.B = responses.AppendStr(e.B, "name", e.offToolName(t.Name))
	e.B = responses.AppendKey(e.B, false, "description")
	if t.Description.IsEmpty() {
		e.B = append(e.B, `""`...)
	} else {
		e.B = t.Description.AppendJSON(e.B)
	}
	e.B = append(e.B, `,"strict":false,"parameters":`...)
	e.B = append(e.B, normalizeSchema(t.Schema)...)
	e.B = append(e.B, '}')
}

func (e *encoder) offToolName(n string) string {
	if e.off.keepNames {
		return n
	}
	return e.ToolName(n)
}

// offItem 开始写 input 的一项（第一项前不写逗号）。
func (e *encoder) offItem() {
	if e.off.nItem > 0 {
		e.B = append(e.B, ',')
	}
	e.off.nItem++
	if e.off.shape == shapeWS {
		e.off.spans = append(e.off.spans, itemSpan{start: len(e.B), meta: -1})
	}
}

// appendItemID 写当前这一项的编号（JSON 字符串）："msg_" + UUID 形状的值，按会话和第几项算。
func (e *encoder) appendItemID() {
	e.B = append(e.B, `"msg_`...)
	e.B = appendUUID(e.B, e.off.ids.itemBytes('m', e.off.nItem), 7)
	e.B = append(e.B, '"')
}

// replyTurn 取当前回复项用的轮次号：同一段连续模型回复项共用一个，新的回复段换一个。
func (e *encoder) replyTurn() string {
	if e.off.replyTurn == "" {
		e.off.replyTurn = e.off.ids.replyID(e.off.replySeq)
		e.off.replySeq++
	}
	return e.off.replyTurn
}

// meta 写客户端产生的项（用户、开发者、工具结果）的 internal_chat_message_metadata_passthrough；
// 模型回复项（助手消息、思考、工具调用）用 metaReply。
func (e *encoder) meta(created bool, kinds []string, prov string) {
	e.off.replyTurn = ""
	e.metaTurn(e.off.ids.turnID(e.off.turn), created, kinds, prov)
}

// metaReply 写模型回复项的 internal_chat_message_metadata_passthrough（turn_id 用回复段的号）。
func (e *encoder) metaReply(created bool, kinds []string, prov string) {
	e.metaTurn(e.replyTurn(), created, kinds, prov)
}

// metaTurn 写 internal_chat_message_metadata_passthrough。kinds 为空表示不写 content_item_kinds；
// prov 是每个内容部分的 provenance（空表示不写 content_item_metadata）；created 表示写 create_time。
// shapeHTTP 不写（自定义 provider 的请求没有元数据）。
func (e *encoder) metaTurn(turn string, created bool, kinds []string, prov string) {
	if e.off.shape == shapeHTTP {
		return
	}
	sp := &e.off.spans[len(e.off.spans)-1]
	sp.meta = len(e.B)
	defer func() { sp.metaEnd = len(e.B) }()
	e.B = append(e.B, `,"internal_chat_message_metadata_passthrough":{"turn_id":`...)
	e.B = jsonw.AppendQuoted(e.B, turn)
	if created {
		e.B = append(e.B, `,"create_time":`...)
		e.B = append(e.B, e.off.ids.created...)
	}
	if len(kinds) > 0 {
		e.B = append(e.B, `,"content_item_kinds":[`...)
		for i, k := range kinds {
			if i > 0 {
				e.B = append(e.B, ',')
			}
			e.B = jsonw.AppendQuoted(e.B, k)
		}
		e.B = append(e.B, ']')
		if prov != "" {
			e.B = append(e.B, `,"content_item_metadata":[`...)
			for i := range kinds {
				if i > 0 {
					e.B = append(e.B, ',')
				}
				e.B = append(e.B, prov...)
			}
			e.B = append(e.B, ']')
		}
	}
	e.B = append(e.B, '}')
}

// baseInstructions 写系统提示：一条 developer 消息，各段用空行连成一段文字（官方的基本指令只有一段）。
func (e *encoder) baseInstructions() {
	start := len(e.B)
	e.offItem()
	e.B = append(e.B, `{"type":"message","id":`...)
	e.appendItemID()
	e.B = append(e.B, `,"role":"developer","content":[{"type":"input_text","text":"`...)
	textStart := len(e.B)
	first := true
	for i, b := range e.Req.System {
		if !e.SystemText(i, b) {
			continue
		}
		if !first {
			e.B = append(e.B, `\n\n`...)
		}
		first = false
		e.B = b.Text.AppendInner(e.B)
	}
	if len(e.B) == textStart { // 没有系统提示：不写这一项
		e.B = e.B[:start]
		e.off.nItem--
		if e.off.shape == shapeWS {
			e.off.spans = e.off.spans[:len(e.off.spans)-1]
		}
		return
	}
	e.B = append(e.B, `"}]`...)
	e.meta(true, []string{"model.base_instructions"}, harnessProvenance)
	e.B = append(e.B, '}')
}

// offMsg 是正在写的一条消息。
type offMsg struct {
	role  string
	phase string
	open  bool
	kinds []string
}

// offMessages 把对话写成 input 项（各项的写法见文件开头）。
func (e *encoder) offMessages() {
	for mi, m := range e.Req.Messages {
		mpath := responses.At("messages", mi)
		if userTurn(m) {
			if e.off.seen {
				e.off.turn++
			}
			e.off.seen = true
		}
		role := string(m.Role)
		if m.Role == ir.RoleSystem {
			role = string(ir.RoleUser)
			e.DropRoutine(mpath.Sub("role"), "rewrite", "message.role.system", "responses 格式对话中途的系统消息改成 user 消息")
		}
		cur := &offMsg{role: role}
		for bi, b := range m.Blocks {
			e.offBlock(cur, mpath.Block(bi), m.Role, b)
		}
		e.offFlush(cur)
		e.DropExt(mpath, m.Ext)
	}
}

func (e *encoder) offBlock(cur *offMsg, path responses.Loc, role ir.Role, b ir.Block) {
	e.DropExt(path, b.Ext)
	switch b.Kind {
	case ir.KindText:
		e.offText1(cur, b)
	case ir.KindImage, ir.KindDocument:
		e.offMedia(cur, path, b)
	case ir.KindThinking:
		e.offFlush(cur)
		e.offThinking(path, role, b)
	case ir.KindToolUse:
		e.offFlush(cur)
		e.offToolUse(path, b)
	case ir.KindToolResult:
		e.offFlush(cur)
		e.offToolResult(path, b)
	case ir.KindOpaque:
		e.offOpaque(cur, path, b)
	default:
		e.Drop(path.String(), "delete", "block."+string(b.Kind), "responses 格式表示不了这种块")
	}
}

// offPart 开始写消息的一个内容部分：消息还没开就先写消息头。
func (e *encoder) offPart(cur *offMsg, kind string) {
	if !cur.open {
		e.offItem()
		if cur.role == string(ir.RoleAssistant) {
			e.B = append(e.B, `{"type":"message","status":"completed","id":"msg_`...)
			e.B = appendServerID(e.B, e.off.ids.itemBytes('a', e.off.nItem))
			e.B = append(e.B, '"')
		} else {
			e.B = append(e.B, `{"type":"message","id":`...)
			e.appendItemID()
		}
		e.B = responses.AppendStr(e.B, "role", cur.role)
		e.B = append(e.B, `,"content":[`...)
		cur.open, cur.kinds = true, cur.kinds[:0]
	} else {
		e.B = append(e.B, ',')
	}
	cur.kinds = append(cur.kinds, kind)
}

// offFlush 结束正在写的消息：assistant 的带 phase（没有时写 final_answer）和 turn_id、create_time、content_item_kinds
// 的元数据；用户的带 create_time 和每个部分的 provenance。
func (e *encoder) offFlush(cur *offMsg) {
	if !cur.open {
		return
	}
	e.B = append(e.B, ']')
	if cur.role == string(ir.RoleAssistant) {
		phase := cur.phase
		if phase == "" {
			phase = finalAnswer
		}
		e.B = responses.AppendStr(e.B, "phase", phase)
		e.metaReply(true, cur.kinds, "")
	} else {
		e.meta(true, cur.kinds, userProvenance)
	}
	e.B = append(e.B, '}')
	cur.open, cur.phase = false, ""
}

func (e *encoder) offText1(cur *offMsg, b ir.Block) {
	if cur.role != string(ir.RoleAssistant) {
		e.offPart(cur, "user.text")
		e.B = responses.AppendTextPart(e.B, "input_text", b.Text)
		return
	}
	phase := b.Phase
	if phase == "" && b.Ext != nil {
		phase = responses.KnownString(b.Ext[e.Format()].Known, "phase")
	}
	if phase != cur.phase {
		e.offFlush(cur)
		cur.phase = phase
	}
	e.offPart(cur, "unknown")
	e.B = append(e.B, `{"type":"output_text","text":`...)
	e.B = b.Text.AppendJSON(e.B)
	e.B = append(e.B, `,"annotations":[],"logprobs":[]}`...)
}

func (e *encoder) offMedia(cur *offMsg, path responses.Loc, b ir.Block) {
	if cur.role == string(ir.RoleAssistant) {
		e.Drop(path.String(), "delete", "block."+string(b.Kind), "responses 格式的 assistant 消息不能带图片和文件")
		return
	}
	p, ok := responses.MediaPlan(b)
	if !ok {
		e.Drop(path.String(), "delete", "block."+string(b.Kind), "responses 格式放不下这种来源的图片或文件")
		return
	}
	kind := "user.image"
	if b.Kind != ir.KindImage {
		kind = "unknown"
	}
	e.offPart(cur, kind)
	e.B = p.Append(e.B, b.Media)
}

// offOpaque 写回本格式自己的 opaque 块（Responses 入口原样带来的项或内容部分），不加元数据。
func (e *encoder) offOpaque(cur *offMsg, path responses.Loc, b ir.Block) {
	x := b.Ext[e.Format()]
	switch {
	case !responses.OwnOpaque(b.Ext):
		e.Drop(path.String(), "delete", "block.opaque", "responses 格式表示不了这种块")
	case x.Shape["opaque"] == "part":
		e.offPart(cur, "unknown")
		e.B = responses.AppendOpaque(e.B, x.Known)
	default:
		e.offFlush(cur)
		e.offItem()
		e.off.replyTurn = "" // opaque 项结束一段回复，后面的回复项不算同一段
		e.B = responses.AppendOpaque(e.B, x.Known)
	}
}

// offThinking 把带 Ext[responses] 的思考块还原成 reasoning 项：
// {"type":"reasoning","id","summary":[…],"encrypted_content","internal_chat_message_metadata_passthrough":{"turn_id","create_time"}}。
// create_time 是推断（0.180.0 服务端给的输出项都带 create_time，官方照样带回；推理项没有样本）。
// id 用签名里带回的 rs_ 编号（官方照写服务端给的编号）；签名里没有时按会话算一个同形状的。
func (e *encoder) offThinking(path responses.Loc, role ir.Role, b ir.Block) {
	if role != ir.RoleAssistant {
		e.Drop(path.String(), "delete", "block.thinking", "思考块只能在 assistant 消息里")
		return
	}
	x, ok := b.Ext[e.Format()]
	enc := responses.NonEmptyString(x.Known["encrypted_content"])
	switch {
	case !ok || enc == nil:
		e.Drop(path.String(), "delete", "thinking.signature", "签名来自别家格式")
		return
	case x.Model != "" && x.Model != e.Req.Model:
		e.Drop(path.String(), "delete", "thinking.signature", "签名来自另一个模型")
		return
	case e.OtherAccount(x.Known):
		e.Drop(path.String(), "delete", "thinking.signature", "签名来自另一个账号")
		return
	}
	e.offItem()
	e.B = append(e.B, `{"type":"reasoning","id":`...)
	if id := responses.KnownString(x.Known, "id"); id != "" {
		e.B = jsonw.AppendQuoted(e.B, id)
	} else {
		e.B = append(e.B, `"rs_`...)
		e.B = appendServerID(e.B, e.off.ids.itemBytes('r', e.off.nItem))
		e.B = append(e.B, '"')
	}
	e.B = append(e.B, `,"summary":[`...)
	if !b.Text.IsEmpty() {
		e.B = responses.AppendTextPart(e.B, "summary_text", b.Text)
	}
	e.B = append(e.B, `],"encrypted_content":`...)
	e.B = append(e.B, enc...)
	e.metaReply(true, nil, "")
	e.B = append(e.B, '}')
}

// offToolUse 写 function_call：{"type","status":"completed","id","name","arguments","call_id",元数据{turn_id,create_time}}。
// id 是服务端给的 fc_ 编号，客户端不带回，按 call_id 算一个同形状的。键顺序照源码 ResponseItem::FunctionCall；
// create_time 是推断（0.180.0 的 custom_tool_call 输出项带 create_time；function_call 没有样本）。
func (e *encoder) offToolUse(path responses.Loc, b ir.Block) {
	if b.ToolUse == nil {
		e.Drop(path.String(), "delete", "block.tool_use", "tool_use 块缺内容")
		return
	}
	cid := responses.CallID(b.ToolUse.ID)
	e.offItem()
	e.B = append(e.B, `{"type":"function_call","status":"completed","id":"fc_`...)
	e.B = append(e.B, serverID("fc", cid)...)
	e.B = append(e.B, '"')
	e.B = responses.AppendStr(e.B, "name", e.offToolName(b.ToolUse.Name))
	e.B = responses.AppendKey(e.B, false, "arguments")
	args := bytes.TrimSpace(b.ToolUse.Input)
	if len(args) == 0 || string(args) == "null" {
		e.B = append(e.B, `"{}"`...)
	} else {
		e.B = jsonw.AppendQuotedBytes(e.B, args)
	}
	e.B = responses.AppendStr(e.B, "call_id", cid)
	e.metaReply(true, nil, "")
	e.B = append(e.B, '}')
}

// offToolResult 写 function_call_output：{"type","id":"fco_…","call_id","output",元数据{turn_id,create_time}}。
// 输出的写法同 toolResult（一段文字写成字符串，别的写成内容部分的数组；is_error 时前面加 errorPrefix）。
func (e *encoder) offToolResult(path responses.Loc, b ir.Block) {
	tr := b.ToolResult
	if tr == nil {
		e.Drop(path.String(), "delete", "block.tool_result", "tool_result 块缺内容")
		return
	}
	content, prefixAt := tr.Content, -1
	if tr.IsError {
		content, prefixAt = responses.MarkError(content)
		e.DropRoutine(path.Sub("tool_result.is_error"), "rewrite", "tool_result.is_error", "responses 格式没有这个字段，改成输出前加 "+responses.ErrorPrefix)
	}
	cid := responses.CallID(tr.ToolUseID)
	e.offItem()
	e.B = append(e.B, `{"type":"function_call_output","id":"fco_`...)
	e.B = append(e.B, uuidOf(7, "fco", e.off.ids.seed, cid)...)
	e.B = append(e.B, '"')
	e.B = responses.AppendStr(e.B, "call_id", cid)
	e.B = responses.AppendKey(e.B, false, "output")
	e.ToolOutput(path, content, prefixAt)
	e.meta(true, nil, "")
	e.B = append(e.B, '}')
}

// offText 写 text：{"verbosity"[, "format":{"type":"json_schema","strict","schema","name"}]}。
// verbosity 用客户端（Responses 入口）带的，没有用官方默认值。结构化输出的名字没给时用官方的 codex_output_schema。
func (e *encoder) offText() {
	e.B = append(e.B, `,"text":{"verbosity":`...)
	if v := e.extLeaf("text", "verbosity"); v != nil {
		e.B = responses.AppendCompact(e.B, v)
	} else {
		e.B = jsonw.AppendQuoted(e.B, e.off.o.Verbosity)
	}
	if of := e.Req.OutputFormat; len(of) > 0 {
		schema, name, strict := responses.OutputSchemaNamed(of, e.off.o.OutputSchemaName)
		e.B = append(e.B, `,"format":{"type":"json_schema","strict":`...)
		e.B = responses.AppendBool(e.B, strict)
		e.B = responses.AppendKey(e.B, false, "schema")
		e.B = responses.AppendCompact(e.B, schema)
		e.B = responses.AppendStr(e.B, "name", name)
		e.B = append(e.B, '}')
	}
	e.B = append(e.B, '}')
}

// clientMetadata 写 client_metadata（官方是 HashMap，键的顺序每次不同；这里固定一个顺序）。
// 0.180 去掉 mcp_attribution、加 originator；shapeHTTP 8 个；shapeWS 多 guardian_credits_requested、
// ws_request_header_x_openai_internal_codex_responses_lite、x-codex-ws-stream-request-start-ms；
// 预热帧的 turn_id 是空串、没有 root_turn_id。sampling_request_id 由 ids.sampling 控制（正式请求且内置 provider 才有，
// 0.180 只在内部 create body 的 canonical turn metadata 里发）；predecessor_response_ids 普通请求写空数组，client session 仍不产生。
func (e *encoder) clientMetadata(eff string, hasEffort, prewarm bool) {
	x := e.off.ids
	turn := x.turnID(e.off.turn)
	tm := turnMetadata(&e.off.o.TurnMetadata, x, turn, e.Req.Model, eff, hasEffort, prewarm, e.off.trigger, x.sampling)
	if prewarm {
		turn = ""
	}
	e.B = append(e.B, `,"client_metadata":{"session_id":`...)
	e.B = jsonw.AppendQuoted(e.B, x.thread)
	e.B = responses.AppendStr(e.B, "thread_id", x.thread)
	e.B = responses.AppendStr(e.B, "turn_id", turn)
	if !prewarm {
		e.B = responses.AppendStr(e.B, "root_turn_id", turn)
	}
	e.B = responses.AppendStr(e.B, "x-codex-window-id", x.thread+":0")
	e.B = responses.AppendStr(e.B, "x-codex-installation-id", x.install)
	e.B = responses.AppendStr(e.B, "x-codex-turn-metadata", tm)
	e.B = responses.AppendStr(e.B, "originator", e.off.orig)
	if e.off.shape == shapeWS {
		if e.off.turnState != "" {
			e.B = responses.AppendStr(e.B, "x-codex-turn-state", e.off.turnState)
			e.off.wroteTS = true
		}
		e.B = responses.AppendStr(e.B, "guardian_credits_requested", e.off.o.GuardianCredits)
		e.B = responses.AppendStr(e.B, "ws_request_header_x_openai_internal_codex_responses_lite", e.off.o.ResponsesLite)
		e.B = responses.AppendStr(e.B, "x-codex-ws-stream-request-start-ms", strconv.FormatInt(x.nowMS, 10))
	}
	e.B = append(e.B, '}')
}

// turnMetadata 是 x-codex-turn-metadata 的值（请求头是兼容形式，总是 sampling 为空；请求体 client_metadata 里正式请求
// 按 ids.sampling 带 sampling_request_id）。键顺序照样本。
// 预热（request_kind=prewarm）的 turn_id 是空串，没有 root_turn_id、turn_trigger、turn_started_at_unix_ms。
// trigger 是 turn_trigger：codex exec 是 exec，交互式是 user（样本 tui-unset）。
// 描述客户端环境的值（agent_name、sandbox 等）在 m（选项 turn_metadata）。
func turnMetadata(m *TurnMeta, x *ids, turn, model, eff string, hasEffort, prewarm bool, trigger, sampling string) string {
	b := make([]byte, 0, 900)
	b = append(b, `{"installation_id":`...)
	b = jsonw.AppendQuoted(b, x.install)
	b = responses.AppendStr(b, "session_id", x.thread)
	b = responses.AppendStr(b, "thread_id", x.thread)
	b = responses.AppendStr(b, "agent_name", m.AgentName)
	if prewarm {
		b = append(b, `,"turn_id":""`...)
	} else {
		b = responses.AppendStr(b, "turn_id", turn)
	}
	b = responses.AppendStr(b, "window_id", x.thread+":0")
	b = append(b, `,"window_number":0`...)
	b = responses.AppendStr(b, "context_window_id", uuidOf(7, "context_window", x.seed))
	if prewarm {
		b = append(b, `,"request_kind":"prewarm","history_initialization":"new","thread_source":"user"`...)
	} else {
		b = append(b, `,"request_kind":"turn","history_initialization":"new"`...)
		b = responses.AppendStr(b, "root_turn_id", turn)
		if sampling != "" {
			b = responses.AppendStr(b, "sampling_request_id", sampling)
			b = append(b, `,"predecessor_response_ids":[`...)
			for i, id := range x.predecessors {
				if i > 0 {
					b = append(b, ',')
				}
				b = jsonw.AppendQuoted(b, id)
			}
			b = append(b, ']')
		}
		b = append(b, `,"thread_source":"user","turn_trigger":`...)
		b = jsonw.AppendQuoted(b, trigger)
	}
	b = responses.AppendStr(b, "sandbox", m.Sandbox)
	b = responses.AppendStr(b, "sandbox_mode", m.SandboxMode)
	b = responses.AppendBool(append(b, `,"auto_review_enabled":`...), m.AutoReviewEnabled)
	b = responses.AppendBool(append(b, `,"node_repl_auto_review_required":`...), m.NodeReplAutoReviewRequired)
	b = responses.AppendBool(append(b, `,"node_repl_disabled":`...), m.NodeReplDisabled)
	if !prewarm {
		b = append(b, `,"turn_started_at_unix_ms":`...)
		b = strconv.AppendInt(b, x.startMS, 10)
	}
	b = responses.AppendBool(append(b, `,"analytics_enabled":`...), m.AnalyticsEnabled)
	b = responses.AppendStr(b, "model", model)
	if hasEffort {
		b = responses.AppendStr(b, "reasoning_effort", eff)
	}
	if !prewarm && trigger == triggerUser && m.WorkspaceKind != "" {
		b = responses.AppendStr(b, "workspace_kind", m.WorkspaceKind)
	}
	return string(append(b, '}'))
}

// appendStrMap 写字符串映射成 JSON 对象，键按名字排序（结果每次相同）。
func appendStrMap(b []byte, m map[string]string) []byte {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b = append(b, '{')
	for i, k := range keys {
		if i > 0 {
			b = append(b, ',')
		}
		b = jsonw.AppendQuoted(b, k)
		b = append(b, ':')
		b = jsonw.AppendQuoted(b, m[k])
	}
	return append(b, '}')
}
