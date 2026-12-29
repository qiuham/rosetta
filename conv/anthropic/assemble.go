package anthropic

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// buildSub 是 anthropic-sub 的 Build（照官方 Claude Code 组装，见 official.go）。
func buildSub(in convert.Input[ir.Request], a *convert.Attempt, o *SubOptions) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	out := &convert.OutRequest{Transport: convert.TransportHTTP, Method: "POST", Path: o.MessagesPath, TLS: o.TLS}
	b := &ccBuild{o: o, a: a}
	if in.Raw != nil {
		b.client = in.Raw.Header
	}
	sig := signal(&o.Common, a)
	switch a.Op {
	case "":
		switch a.Class {
		case llm.ClassQuotaProbe:
			return b.buildQuota(in, out, sig)
		case llm.ClassQuotaQuery:
			return buildUsage(o)
		case llm.ClassPlanQuery:
			return buildProfile(o)
		case llm.ClassCardUse:
			return buildCardUse(a, o)
		}
	case llm.OpCountTokens:
		// 数 token：请求体照客户端（样本 tui-unset/two-turn/029–043 的体就是 {model, messages, tools}），头照官方补。
		if in.Raw == nil {
			return nil, nil, fmt.Errorf("anthropic 数 token 缺少原文")
		}
		out.Path, out.Body = o.CountPath, b.passRaw(in.Raw.Body, nil)
		b.cloaked = !o.isClaudeCode(in.Raw.Header)
		b.session = sessionOf(b.client, a)
		out.Header = b.headers(true)
		return out, &claude.CountReader{HeadHook: replyHead(o.ReplyHeaders)}, nil
	default:
		return nil, nil, fmt.Errorf("claude 格式的上游不认识操作 %q", a.Op)
	}
	var raw []byte
	var dec *claude.Decoder
	if rawInput(in, a) {
		raw = b.passRaw(in.Raw.Body, o.Params)
	} else {
		mid, err := in.Request()
		if err != nil {
			return nil, nil, err
		}
		r := ir.Prepare(mid, &o.Common, a)
		body, _, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: o.MaxTokens})
		if err != nil {
			return nil, nil, err
		}
		raw, dec = body, claude.Codec{}.DecodeStream(r)
	}
	body, tp, err := b.assemble(raw)
	if err != nil {
		return nil, nil, err
	}
	out.Body = body
	out.Header = b.headers(false)
	tr := newReplyTracker()
	if dec == nil {
		out.UpstreamStream = a.ClientStream
		return out, &rawReader{RawReader: claude.RawReader{Sig: sig, HeadHook: replyHead(o.ReplyHeaders)}, track: tr, plan: tp}, nil
	}
	out.UpstreamStream = true
	return out, &reader{Reader: claude.Reader{Dec: dec, ID: a.RequestID, Created: a.Start.Unix(), Sig: sig, HeadHook: replyHead(o.ReplyHeaders)},
		track: tr, plan: tp}, nil
}

// passRaw 对 Claude 原文应用同格式选项：换模型名、system_prompt、params（数 token 的接口不收，传 nil）、重试标记 strip_thinking。
func (b *ccBuild) passRaw(raw []byte, params map[string]float64) []byte {
	body, _, _ := claude.Codec{}.PassRequest(raw, claude.PassOptions{
		Model: llm.PassModel(b.a, &b.o.Common, raw), SystemPrompt: b.o.SystemPrompt, Params: params,
		StripThinking: slices.Contains(b.a.Marks, llm.MarkStripThinking),
	})
	return body
}

// isClaudeCode 报告请求头像 Claude Code 发的（数 token 没有 billing 块，按头认；UA 前缀是选项 claude_code.cli_ua_prefix）。
func (o *SubOptions) isClaudeCode(h convert.Header) bool {
	return h.Has("X-Claude-Code-Session-Id") || bytes.HasPrefix([]byte(h.Get("User-Agent")), []byte(o.ClaudeCode.CLIPrefix))
}

// rawInput 报告这次请求从客户端原文走（正常 Claude 入口请求；业务旁路没有原文体）。
func rawInput(in convert.Input[ir.Request], a *convert.Attempt) bool {
	return in.Raw != nil && len(in.Raw.Body) > 0 && (a.ClientFormat == string(llm.FormatClaude) || a.ClientFormat == "")
}

// assemble 照官方组装请求体（official.go 开头的清单），返回请求体和会话的决定。请求体不是 JSON 对象时原样发（上游回 400）。
func (b *ccBuild) assemble(raw []byte) ([]byte, *threadPlan, error) {
	n, err := jsonv.Parse(raw)
	if err != nil || n.Kind() != jsonv.KindObject {
		return raw, &threadPlan{}, nil
	}
	n, ok := b.prepare(n)
	n = b.addExtras(n)
	n = b.ownIdentity(n)
	if b.class == classFollowup && n.Get("fallbacks") == nil {
		// 下一句建议直连官方时带 fallbacks: "default"，排在 output_config 前面（样本 tui-unset/tool/025）；本机形状没有（L006）
		n = insertBeforeOutputConfig(n, "fallbacks", jsonv.NewString("default"))
	}
	msgs := n.Get("messages")
	if msgs == nil || msgs.Kind() != jsonv.KindArray {
		msgs = jsonv.NewArray(nil)
	}
	turn := countTurns(msgs, b.billing.interactive())
	if (b.class == classMain || b.class == classSubagent) && turn.ok {
		b.promptID = uuidV4("prompt", b.session, fmt.Sprint(turn.turn), fmt.Sprint(b.billing.subagent))
	}
	b.toolsHdr = toolsUsed(msgs)
	model := str(n.Get("model"))
	cc := &b.o.ClaudeCode
	tp := plan(b.a.Session, n, b.class, model, b.billing.entrypoint, b.a.Now, time.Duration(cc.ThreadTTL)*time.Second)
	b.thread = tp
	if tp.safeguards != nil {
		n = insertBeforeOutputConfig(n, "safeguards", tp.safeguards)
	}

	set := b.rewrites(n, msgs, &tp, turn, ok)
	add, addVals := b.threadFields(&tp)
	add = slices.DeleteFunc(add, func(k string) bool {
		if n.Get(k) == nil {
			return false
		}
		set[k] = addVals[k] // 客户端自己带了（本机形状不会带）：换成网关的，位置照客户端
		return true
	})
	out := withKeys(n, set, add, addVals, "stream").Encode(make([]byte, 0, len(raw)+2048)) // 余量：billing 项、thread、diagnostics、缓存标记的 ttl
	out, b.cached = cacheTTL(out)
	if ok {
		out = signCCH(out, cchAt(out, cc.BillingPrefix), cc.cchSeed())
	}
	return out, &tp, nil
}

// rewrites 是请求体里要换的顶层键：system（billing 块、拆段；continue 时只留 billing 块）、messages（continue 时只发新的）、
// tools（加 eager_input_streaming、advisor；continue 且没变时不发）。hasBilling 为假时 system 照原样
// （Claude Code 的辅助请求可以没有系统提示：Haiku 摘要，样本 tui-unset/*/009、013）。
func (b *ccBuild) rewrites(n, msgs *jsonv.Node, tp *threadPlan, turn turnPos, hasBilling bool) map[string]*jsonv.Node {
	cc := &b.o.ClaudeCode
	set := map[string]*jsonv.Node{}
	minimal := tp.cont && b.billing.entrypoint == epCLI // 交互式直连官方 continue 只留 billing 和增量；claude -p 仍发完整 system/tools（样本 p-unset/tool/017、tui-unset/two-turn/026）
	if hasBilling {
		sys := n.Get("system")
		bill := sys.Index(0).SetKey("text", jsonv.NewString(b.billing.text(b, tp.prevReq, turn)))
		if minimal {
			set["system"] = jsonv.NewArray([]*jsonv.Node{bill})
		} else {
			set["system"] = splitSystem(sys.SetIndex(0, bill), cc, b.billing.entrypoint)
		}
	}
	if tp.cont {
		set["messages"] = jsonv.NewArray(sliceNodes(msgs, tp.from))
		if minimal && tp.omitTools {
			set["tools"] = nil
		}
	}
	if t := n.Get("tools"); t != nil && !(minimal && tp.omitTools) {
		am := when(cc.Advisor && (b.class == classMain || b.class == classFollowup), cc.AdvisorType)
		model := cc.AdvisorModel
		if model == "" {
			model = str(n.Get("model"))
		}
		set["tools"] = eager(t, model, am)
	}
	if m := b.auxModel(); m != "" {
		set["model"] = jsonv.NewString(m)
	}
	return set
}

// prepare 读 billing 块、认客户端：不是 Claude Code 时装成 claude -p（cloak）；定请求的种类、流式。返回（可能装过的）请求体和
// 有没有 billing 块。
func (b *ccBuild) prepare(n *jsonv.Node) (*jsonv.Node, bool) {
	sys := n.Get("system")
	var bf billingFields
	ok := false
	if sys != nil && sys.Kind() == jsonv.KindArray && sys.Len() > 0 {
		bf, ok = parseBilling(str(sys.Index(0).Get("text")), b.o.ClaudeCode.BillingPrefix)
	}
	b.session = sessionOf(b.client, b.a)
	b.class = classMain // 装成 claude -p 的请求都是主请求
	if !ok && !b.o.isClaudeCode(b.client) {
		b.cloaked = true
		n, bf = b.cloak(n)
		ok = true
	} else {
		b.class = classOf(b.a.Class)
	}
	b.body, b.billing = n, bf
	st := n.Get("stream")
	b.stream = st != nil && st.Kind() == jsonv.KindBool && st.Bool()
	return n, ok
}

// threadFields 是要插在 stream 前面的 thread（主请求、子代理）、diagnostics（主请求、子代理、下一句建议）。
// 子代理不读也不记会话状态，总是 create、previous_message_id 为 null（推断：没有子代理的样本）。
func (b *ccBuild) threadFields(tp *threadPlan) ([]string, map[string]*jsonv.Node) {
	var add []string
	vals := map[string]*jsonv.Node{}
	if b.class == classMain || b.class == classSubagent {
		add = append(add, "thread")
		if tp.cont {
			vals["thread"] = jsonv.NewObject([]string{"type", "previous_message_id"}, []*jsonv.Node{jsonv.NewString("continue"), jsonv.NewString(tp.prevMsg)})
		} else {
			vals["thread"] = jsonv.NewObject([]string{"type"}, []*jsonv.Node{jsonv.NewString("create")})
		}
	}
	if b.class == classMain || b.class == classSubagent || b.class == classFollowup {
		add = append(add, "diagnostics")
		prev := jsonv.Null()
		if tp.prevMsg != "" {
			prev = jsonv.NewString(tp.prevMsg)
		}
		vals["diagnostics"] = jsonv.NewObject([]string{"previous_message_id"}, []*jsonv.Node{prev})
	}
	return add, vals
}

// insertKey 在键 before 前面插 k（before 没有时加在最后）。
func insertKey(n *jsonv.Node, k string, v *jsonv.Node, before string) *jsonv.Node {
	return withKeys(n, nil, []string{k}, map[string]*jsonv.Node{k: v}, before)
}

// insertBeforeOutputConfig 把 k 插在 output_config 前（没有 output_config 时插在 stream 前，不排到 stream 后面）。
func insertBeforeOutputConfig(n *jsonv.Node, k string, v *jsonv.Node) *jsonv.Node {
	if n.Get("output_config") != nil {
		return insertKey(n, k, v, "output_config")
	}
	if n.Get("stream") != nil {
		return insertKey(n, k, v, "stream")
	}
	return insertKey(n, k, v, "")
}

func sliceNodes(a *jsonv.Node, from int) []*jsonv.Node {
	out := make([]*jsonv.Node, 0, a.Len()-from)
	for i := from; i < a.Len(); i++ {
		out = append(out, a.Index(i))
	}
	return out
}

// ccBodyOrder 是 claude -p 请求体顶层键的顺序（样本 p-local/plain；thread、diagnostics 由 assemble 插在 stream 前面）。
var ccBodyOrder = []string{"model", "messages", "system", "tools", "metadata", "max_tokens", "thinking", "context_management", "output_config"}

// cloak 把不是 Claude Code 发的请求（Responses 入口转来的、别的 Anthropic 客户端）装成 claude -p 指向本机时的样子
// （样本 p-local/plain），之后和 Claude Code 的请求走同一条路：
//   - system 前面加 billing 块（cc_version = 版本号 + 指纹，cc_entrypoint=sdk-cli）和身份句（选项 claude_code.identity，带 1 小时缓存）；
//     客户端的系统提示照原样排在后面（字符串写成一块）；
//   - metadata.user_id 照官方写 {"device_id","account_uuid","session_id"}（源码 ict()）：device_id 按节点算（官方是每次安装一个），
//     account_uuid 取节点属性 account_uuid（没有时空串，源码的兜底也是空串），session_id 是会话号；
//   - 有思考参数而没有 context_management 时加官方的 {"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}；
//   - 顶层键照 ccBodyOrder 排，别的键照原来的先后排在 output_config 后面、stream 前面。
func (b *ccBuild) cloak(n *jsonv.Node) (*jsonv.Node, billingFields) {
	bf := billingFields{version: b.o.ClientVersion + "." + fingerprint(firstUserText(n.Get("messages")), b.o.ClientVersion), entrypoint: "sdk-cli"}
	set := map[string]*jsonv.Node{
		"system":   b.cloakSystem(n.Get("system"), bf),
		"metadata": jsonv.NewObject([]string{"user_id"}, []*jsonv.Node{jsonv.NewString(b.userID())}),
	}
	if th := n.Get("thinking"); th != nil && str(th.Get("type")) != "disabled" {
		if n.Get("context_management") == nil {
			set["context_management"] = jsonv.MustParse(`{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`)
		}
		if th.Get("display") == nil && str(th.Get("type")) == "adaptive" {
			set["thinking"] = th.SetKey("display", jsonv.NewString("omitted")) // claude -p 的写法（样本 p-unset）
		}
	}
	if ms := n.Get("messages"); ms != nil && ms.Kind() == jsonv.KindArray {
		set["messages"] = ccToolResults(ms)
	}
	return ccOrder(n, set), bf
}

// cloakSystem 是装成 claude -p 时的 system：billing 块、身份句、客户端的系统提示（见 cloak）。
func (b *ccBuild) cloakSystem(sys *jsonv.Node, bf billingFields) *jsonv.Node {
	cache := jsonv.MustParse(`{"type":"ephemeral","ttl":"1h"}`)
	blocks := []*jsonv.Node{
		jsonv.NewObject([]string{"type", "text"}, []*jsonv.Node{jsonv.NewString("text"), jsonv.NewString(b.o.ClaudeCode.BillingPrefix + " cc_version=" + bf.version + "; cc_entrypoint=sdk-cli;")}),
		jsonv.NewObject([]string{"type", "text", "cache_control"}, []*jsonv.Node{jsonv.NewString("text"), jsonv.NewString(b.o.ClaudeCode.Identity), cache}),
	}
	switch {
	case sys == nil:
	case sys.Kind() == jsonv.KindString:
		if sys.Str() != "" {
			blocks = append(blocks, jsonv.NewObject([]string{"type", "text", "cache_control"}, []*jsonv.Node{jsonv.NewString("text"), sys, cache}))
		}
	case sys.Kind() == jsonv.KindArray:
		blocks = append(blocks, joinText(sys, cache)...)
	}
	return jsonv.NewArray(blocks)
}

// ownIdentity 把客户端 metadata.user_id 里的 device_id、account_uuid 换成上游号自己的（凭据的 Attrs，见 AttrDeviceID）；
// 号没有的那项照客户端的。2.1.358 指向本机时客户端会多写 cc_entrypoint，直连官方时不写，这里去掉。别的键（session_id 等）
// 和顺序不动，写法照 JSON.stringify（紧凑）。
func (b *ccBuild) ownIdentity(n *jsonv.Node) *jsonv.Node {
	md := n.Get("metadata")
	if md == nil || md.Kind() != jsonv.KindObject {
		return n
	}
	uid := md.Get("user_id")
	if uid == nil || uid.Kind() != jsonv.KindString {
		return n
	}
	j, err := jsonv.Parse([]byte(uid.Str()))
	if err != nil || j.Kind() != jsonv.KindObject {
		return n
	}
	changed := false
	if j.Lookup("cc_entrypoint") >= 0 {
		j = j.DelKey("cc_entrypoint")
		changed = true
	}
	dev, acct := b.a.NodeAttrs[AttrDeviceID], b.a.NodeAttrs[AttrAccountUUID]
	if dev != "" && j.Lookup("device_id") >= 0 {
		j = j.SetKey("device_id", jsonv.NewString(dev))
		changed = true
	}
	if acct != "" && j.Lookup("account_uuid") >= 0 {
		j = j.SetKey("account_uuid", jsonv.NewString(acct))
		changed = true
	}
	if !changed {
		return n
	}
	return n.SetKey("metadata", md.SetKey("user_id", jsonv.NewString(string(j.AppendCompact(nil)))))
}

// userID 是 metadata.user_id（见 cloak）：device_id、account_uuid 用号自己的（凭据的 Attrs）；号没有设备编号时按节点算一个。
func (b *ccBuild) userID() string {
	dev := b.a.NodeAttrs[AttrDeviceID]
	if dev == "" {
		dev = deviceID(b.a.Node)
	}
	uid := jsonw.AppendQuoted([]byte(`{"device_id":`), dev)
	uid = jsonw.AppendQuoted(append(uid, `,"account_uuid":`...), b.a.NodeAttrs[AttrAccountUUID])
	uid = jsonw.AppendQuoted(append(uid, `,"session_id":`...), b.session)
	return string(append(uid, '}'))
}

// ccOrder 按 ccBodyOrder 排顶层键（set 里的换成新值），别的键照原来的先后排在后面，stream 最后。
func ccOrder(n *jsonv.Node, set map[string]*jsonv.Node) *jsonv.Node {
	keys := make([]string, 0, n.Len()+4)
	vals := make([]*jsonv.Node, 0, n.Len()+4)
	for _, k := range ccBodyOrder {
		v, ok := set[k]
		if !ok {
			v = n.Get(k)
		}
		if v != nil {
			keys, vals = append(keys, k), append(vals, v)
		}
	}
	for i := range n.Len() {
		if k := n.Key(i); !slices.Contains(ccBodyOrder, k) && k != "stream" {
			keys, vals = append(keys, k), append(vals, n.Index(i))
		}
	}
	if v := n.Get("stream"); v != nil {
		keys, vals = append(keys, "stream"), append(vals, v)
	}
	return jsonv.NewObject(keys, vals)
}

// joinText 把客户端的系统提示块写成 Claude Code 的样子：全是文字块时用空行接成一块（Claude Code 本机形状的系统提示就是一块），
// 带 1 小时缓存；有别的块时照原样，最后一块加缓存标记（没有时）。
func joinText(sys, cache *jsonv.Node) []*jsonv.Node {
	var parts []string
	for i := range sys.Len() {
		b := sys.Index(i)
		if str(b.Get("type")) != "text" {
			parts = nil
			break
		}
		parts = append(parts, str(b.Get("text")))
	}
	if len(parts) > 0 {
		return []*jsonv.Node{jsonv.NewObject([]string{"type", "text", "cache_control"},
			[]*jsonv.Node{jsonv.NewString("text"), jsonv.NewString(strings.Join(parts, "\n\n")), cache})}
	}
	out := sliceNodes(sys, 0)
	if k := len(out) - 1; k >= 0 && out[k].Kind() == jsonv.KindObject && out[k].Get("cache_control") == nil {
		out[k] = out[k].SetKey("cache_control", cache)
	}
	return out
}

// cacheTTL 给没写 ttl 的缓存标记补 "ttl":"1h"：官方 Claude Code（订阅登录）的标记都写 1h、带 extended-cache-ttl beta；用 key
// 登录的客户端不写（样本 p-local-key、tui-local-key 对 p-local、tui-local）。返回改过的请求体和有没有缓存标记。
// 例：{"type":"ephemeral"} → {"type":"ephemeral","ttl":"1h"}；{"type":"ephemeral","scope":"global"} →
// {"type":"ephemeral","ttl":"1h","scope":"global"}（splitSystem 加的 scope）。
// 在编码好的紧凑 JSON 上原地插：字符串里的引号都转义了，这串字节只会是真的缓存标记；不用改树（改树要逐条解析 messages，
// 慢 10%、多分配 30%）。有缓存标记 = 有 {"type":"ephemeral" 开头的标记（客户端只写这种）。
func cacheTTL(out []byte) ([]byte, bool) {
	found := false
	for i := 0; ; {
		k := bytes.Index(out[i:], cacheAnchor)
		if k < 0 {
			return out, found
		}
		at := i + k + len(cacheAnchor)
		if bytes.HasSuffix(out[:at], cacheEph) {
			found = true
			if !bytes.HasPrefix(out[at:], ttlKey) {
				out = slices.Insert(out, at, ttlField...)
			}
		}
		i = at
	}
}

var (
	// cacheAnchor 从下划线开始找：请求体里引号、字母太多，bytes.Index 从它们开始找慢 10 倍（48 KB 的请求体 28 微秒对 2.8 微秒）
	cacheAnchor = []byte(`_control":{"type":"ephemeral"`)
	cacheEph    = []byte(`"cache_control":{"type":"ephemeral"`)
	ttlField    = []byte(`,"ttl":"1h"`)
	ttlKey      = []byte(`,"ttl":`)
)

// ccToolResults 把工具结果块写成 Claude Code 的样子（样本 p-unset/tool/017）：键 tool_use_id、type、content、is_error；
// 内容只有一段文字时写成字符串；没写 is_error 时写 false。
func ccToolResults(ms *jsonv.Node) *jsonv.Node {
	set := map[int]*jsonv.Node{}
	for i := range ms.Len() {
		m := ms.Index(i)
		c := m.Get("content")
		if str(m.Get("role")) != "user" || c == nil || c.Kind() != jsonv.KindArray {
			continue
		}
		bs := map[int]*jsonv.Node{}
		for j := range c.Len() {
			if b := c.Index(j); str(b.Get("type")) == "tool_result" {
				bs[j] = ccToolResult(b)
			}
		}
		if len(bs) > 0 {
			set[i] = m.SetKey("content", c.SetIndexes(bs))
		}
	}
	return ms.SetIndexes(set)
}

// ccToolResult 是一个工具结果块的 Claude Code 写法（见 ccToolResults）。
func ccToolResult(b *jsonv.Node) *jsonv.Node {
	content := b.Get("content")
	if content != nil && content.Kind() == jsonv.KindArray && content.Len() == 1 && str(content.Index(0).Get("type")) == "text" &&
		content.Index(0).Len() == 2 {
		content = content.Index(0).Get("text")
	}
	isErr := b.Get("is_error")
	if isErr == nil {
		isErr = jsonv.NewBool(false)
	}
	keys := []string{"tool_use_id", "type"}
	vals := []*jsonv.Node{b.Get("tool_use_id"), b.Get("type")}
	if content != nil {
		keys, vals = append(keys, "content"), append(vals, content)
	}
	keys, vals = append(keys, "is_error"), append(vals, isErr)
	for k := range b.Len() {
		if !slices.Contains(keys, b.Key(k)) {
			keys, vals = append(keys, b.Key(k)), append(vals, b.Index(k))
		}
	}
	return jsonv.NewObject(keys, vals)
}

// deviceID 是装成 Claude Code 时的 device_id：64 位十六进制，按节点算（官方每次安装随机一个；推断上游只看形状）。
func deviceID(node string) string {
	s := sha256.Sum256([]byte("rosetta-device\x00" + node))
	return hex.EncodeToString(s[:])
}

// firstUserText 是指纹用的文字：第一条 user 消息里第一段不是 <system-reminder> 的文字（样本全部 28 个请求核对过，
// 和 CPA claudeBillingFingerprintMessageText 一样跳过提醒）。
func firstUserText(msgs *jsonv.Node) string {
	if msgs == nil {
		return ""
	}
	for i := range msgs.Len() {
		m := msgs.Index(i)
		if str(m.Get("role")) != "user" {
			continue
		}
		c := m.Get("content")
		if c.Kind() == jsonv.KindString {
			return c.Str()
		}
		for j := range c.Len() {
			if t := c.Index(j); str(t.Get("type")) == "text" && !bytes.HasPrefix([]byte(str(t.Get("text"))), []byte("<system-reminder>")) {
				return str(t.Get("text"))
			}
		}
		return ""
	}
	return ""
}

// fingerprint 是 cc_version 后面的 3 位：sha256("59cf53e54c78" + 文字的第 4、7、20 个 UTF-16 码元 + 版本号) 的前 3 个十六进制字符，
// 不够长的位置用 "0"（照 CPA computeFingerprint；样本全部 28 个带 billing 的请求核对过）。
func fingerprint(text, version string) string {
	units := utf16.Encode([]rune(text))
	var s [3]uint16
	for i, at := range [...]int{4, 7, 20} {
		s[i] = '0'
		if at < len(units) {
			s[i] = units[at]
		}
	}
	h := sha256.Sum256([]byte("59cf53e54c78" + string(utf16.Decode(s[:])) + version))
	return hex.EncodeToString(h[:])[:3]
}
