package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// 入口方向：客户端的 chat 请求 → 中间格式。

// requestInfo 是 peek 读出的东西。
type requestInfo struct {
	Model        string
	Stream       bool
	IncludeUsage bool   // stream_options.include_usage
	Effort       string // reasoning_effort
	SessionCands map[string]string
}

// peek 只读 model、stream、stream_options.include_usage 和会话标识候选。
func (Codec) peek(body jsonv.Body, h convert.Header) (requestInfo, error) {
	n, err := topObject(body)
	if err != nil {
		return requestInfo{}, err
	}
	m := n.Get("model")
	if m == nil || m.Kind() != jsonv.KindString || m.Str() == "" {
		return requestInfo{}, errors.New("请求缺少 model")
	}
	stream, err := optBool(n.Get("stream"), "stream")
	if err != nil {
		return requestInfo{}, err
	}
	usage, err := optBool(n.Get("stream_options").Get("include_usage"), "stream_options.include_usage")
	if err != nil {
		return requestInfo{}, err
	}
	return requestInfo{Model: m.Str(), Stream: stream, IncludeUsage: usage,
		Effort: jsonv.StrField(n, "reasoning_effort"), SessionCands: sessionCands(n, h)}, nil
}

// topObject 取请求体的 JSON 对象。不是 JSON 对象时回错，错误文字给客户端看。
func topObject(body jsonv.Body) (*jsonv.Node, error) {
	if body.JSON == nil {
		t := bytes.TrimLeft(body.Raw, " \t\r\n")
		if len(t) == 0 || t[0] != '{' {
			return nil, errors.New("请求体应该是 JSON 对象")
		}
		_, err := jsonv.Parse(body.Raw)
		return nil, fmt.Errorf("请求体不是合法的 JSON：%v", err)
	}
	if body.JSON.Kind() != jsonv.KindObject {
		return nil, errors.New("请求体应该是 JSON 对象")
	}
	return body.JSON, nil
}

// optBool 读一个可以不写的布尔值；写了但不是布尔回错。
func optBool(v *jsonv.Node, k string) (bool, error) {
	switch {
	case v == nil || v.Kind() == jsonv.KindNull:
		return false, nil
	case v.Kind() != jsonv.KindBool:
		return false, fmt.Errorf("请求.%s 应该是布尔值", k)
	}
	return v.Bool(), nil
}

// SessionOrder 是会话标识候选名的顺序，取第一个有值的。请求头同 responses 入口（照 sub2api openai_gateway_scheduling.go），
// 再加 body.prompt_cache_key（chat 也有这个字段）。
func (Codec) SessionOrder() []string {
	return []string{"header.session_id", "header.conversation_id", "header.x-session-affinity", "body.prompt_cache_key"}
}

// sessionHeaders 是会话标识候选名和它认的请求头，按先后取第一个有值的（同 responses 入口）。
var sessionHeaders = []struct {
	name    string
	headers []string
}{
	{"header.session_id", []string{"Session_id", "Session-Id"}},
	{"header.conversation_id", []string{"Conversation_id"}},
	{"header.x-session-affinity", []string{"X-Session-Affinity", "X-Session-Id", "X-Opencode-Session"}},
}

// sessionCands 读会话标识候选：几个请求头和 body.prompt_cache_key。
func sessionCands(n *jsonv.Node, h convert.Header) map[string]string {
	var c map[string]string
	put := func(k, v string) {
		if c == nil {
			c = map[string]string{}
		}
		c[k] = v
	}
	for _, s := range sessionHeaders {
		for _, hn := range s.headers {
			if v := h.Get(hn); v != "" {
				put(s.name, v)
				break
			}
		}
	}
	if v := jsonv.StrField(n, "prompt_cache_key"); v != "" {
		put("body.prompt_cache_key", v)
	}
	return c
}

// DecodeRequest：客户端的 chat 请求 → 中间格式。
//
//	开头的 system、developer 消息          → System（中途的 → system 角色的消息）
//	user 消息的 text、image_url、file      → 文字、图片、文件块；别的内容部分（input_audio 等）→ opaque 块
//	assistant 消息的 reasoning_content     → 思考块（DeepSeek、Kimi 的写法；也认 reasoning）
//	assistant 消息的 content、refusal      → 文字块；tool_calls → tool_use 块
//	tool 消息                              → user 消息里的 tool_result 块（相邻的并成一条，同 responses 入口）
//	tools 的 function、别的                → ToolFunction、ToolOpaque
//	tool_choice、parallel_tool_calls       → ToolChoice、ParallelTools
//	response_format（json_schema）          → OutputFormat（写成 {type: json_schema, name, schema, strict}）
//	reasoning_effort                       → Thinking（none 是 off，别的是 adaptive 加档位）
//	max_completion_tokens、max_tokens      → MaxTokens（两个都写时用前一个）
//	temperature、top_p、stop               → Sampling
//	别的顶层字段                            → Ext[chat]（认得的进 Known，不认得的进 Unknown）
//
// 返回的错误是客户端的错（回 400）。
func (Codec) DecodeRequest(body jsonv.Body, h convert.Header) (*ir.Request, error) {
	n, err := topObject(body)
	if err != nil {
		return nil, err
	}
	r := &ir.Request{}
	d := &reqDecoder{n: n, r: r}
	for i := range n.Len() {
		if err := d.top(n.Key(i), n.Index(i)); err != nil {
			return nil, err
		}
	}
	if r.Model == "" {
		return nil, errors.New("请求缺少 model")
	}
	if !d.hasMessages {
		return nil, errors.New("请求缺少 messages")
	}
	if d.maxCompletion > 0 {
		r.MaxTokens = d.maxCompletion
	}
	r.SessionCands = sessionCands(n, h)
	r.Ext = d.topExt.ext()
	return r, nil
}

// topKnown 是顶层里 chat 格式懂、中间格式没有的字段，进 Ext[chat].Known。其余不认识的进 Unknown。
var topKnown = map[string]bool{
	"stream_options": true, "n": true, "user": true, "seed": true, "presence_penalty": true, "frequency_penalty": true,
	"logit_bias": true, "logprobs": true, "top_logprobs": true, "metadata": true, "store": true, "service_tier": true,
	"prompt_cache_key": true, "safety_identifier": true, "modalities": true, "audio": true, "prediction": true,
	"web_search_options": true, "verbosity": true, "response_format": true, "tool_choice": true,
}

// reqDecoder 是一次 DecodeRequest 的状态。
type reqDecoder struct {
	n             *jsonv.Node
	r             *ir.Request
	topExt        extb
	hasMessages   bool
	started       bool // 出现过不是 system/developer 的消息
	maxCompletion int
}

func (d *reqDecoder) top(k string, v *jsonv.Node) error {
	var err error
	switch k {
	case "model":
		if v.Kind() != jsonv.KindString {
			return errors.New("请求.model 应该是字符串")
		}
		d.r.Model = v.Str()
	case "stream":
		d.r.Stream, err = optBool(v, "stream")
	case "messages":
		d.hasMessages = true
		err = d.messages(v)
	case "tools":
		err = d.tools(v)
	case "tool_choice":
		d.toolChoice(v)
	case "parallel_tool_calls":
		if v.Kind() == jsonv.KindBool {
			b := v.Bool()
			d.r.ParallelTools = &b
		}
	case "response_format":
		d.responseFormat(v)
	default:
		err = d.param(k, v)
	}
	return err
}

// param 读思考、长度、采样参数；别的字段进 Ext[chat]。
func (d *reqDecoder) param(k string, v *jsonv.Node) error {
	var err error
	switch k {
	case "reasoning_effort":
		switch {
		case v.Kind() == jsonv.KindString && v.Str() == "none":
			d.r.Thinking = ir.Thinking{Mode: ir.ThinkOff}
		case v.Kind() == jsonv.KindString && v.Str() != "":
			d.r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: ir.Effort(v.Str())}
		}
	case "max_tokens":
		d.r.MaxTokens, err = intOf(v, k)
	case "max_completion_tokens":
		d.maxCompletion, err = intOf(v, k)
	case "temperature":
		d.r.Sampling.Temperature, err = floatOf(v, k)
	case "top_p":
		d.r.Sampling.TopP, err = floatOf(v, k)
	case "stop":
		d.r.Sampling.Stop, err = stopOf(v)
	default:
		d.topExt.put(topKnown[k], k, v)
	}
	return err
}

// ---- messages ----

func (d *reqDecoder) messages(v *jsonv.Node) error {
	if v.Kind() != jsonv.KindArray {
		return errors.New("请求.messages 应该是数组")
	}
	for i := range v.Len() {
		m := v.Index(i)
		if m.Kind() != jsonv.KindObject {
			return fmt.Errorf("messages[%d] 应该是 JSON 对象", i)
		}
		if err := d.message(m, i); err != nil {
			return err
		}
	}
	return nil
}

// add 把块放进对话：和最后一条消息同一角色就并进去，否则开一条新消息。
func (d *reqDecoder) add(role ir.Role, bs ...ir.Block) {
	if len(bs) == 0 {
		return
	}
	if n := len(d.r.Messages); n > 0 && d.r.Messages[n-1].Role == role {
		d.r.Messages[n-1].Blocks = append(d.r.Messages[n-1].Blocks, bs...)
		return
	}
	d.r.Messages = append(d.r.Messages, ir.Message{Role: role, Blocks: bs})
}

func (d *reqDecoder) message(n *jsonv.Node, i int) error {
	role := jsonv.StrField(n, "role")
	switch role {
	case "system", "developer":
		bs, err := contentBlocks(n.Get("content"), i)
		if err != nil {
			return err
		}
		if len(bs) > 0 {
			bs[0].Ext = leftover(n, bs[0].Ext, "role", "content")
		}
		if !d.started {
			d.r.System = append(d.r.System, bs...)
			return nil
		}
		d.add(ir.RoleSystem, bs...)
	case "user":
		d.started = true
		bs, err := contentBlocks(n.Get("content"), i)
		if err != nil {
			return err
		}
		if len(bs) > 0 {
			bs[0].Ext = leftover(n, bs[0].Ext, "role", "content")
		}
		d.add(ir.RoleUser, bs...)
	case "assistant":
		d.started = true
		return d.assistant(n, i)
	case "tool":
		d.started = true
		tr := &ir.ToolResult{ToolUseID: jsonv.StrField(n, "tool_call_id")}
		var err error
		if tr.Content, err = contentBlocks(n.Get("content"), i); err != nil {
			return err
		}
		d.add(ir.RoleUser, ir.Block{Kind: ir.KindToolResult, ToolResult: tr, Ext: leftover(n, nil, "role", "tool_call_id", "content")})
	default:
		return fmt.Errorf("messages[%d].role 不认识：%q（function 已废弃，请用 tool）", i, role)
	}
	return nil
}

// assistant 读 assistant 消息：思考（reasoning_content）→ 文字（content、refusal）→ 工具调用（tool_calls）。
func (d *reqDecoder) assistant(n *jsonv.Node, i int) error {
	var bs []ir.Block
	for _, k := range []string{"reasoning_content", "reasoning"} {
		if t := n.Get(k); t != nil && t.Kind() == jsonv.KindString && !ir.StrOf(t).IsEmpty() {
			bs = append(bs, ir.Block{Kind: ir.KindThinking, Text: ir.StrOf(t)})
			break
		}
	}
	text, err := contentBlocks(n.Get("content"), i)
	if err != nil {
		return err
	}
	bs = append(bs, text...)
	if t := n.Get("refusal"); t != nil && t.Kind() == jsonv.KindString && !ir.StrOf(t).IsEmpty() {
		bs = append(bs, ir.Block{Kind: ir.KindText, Text: ir.StrOf(t)})
	}
	if tc := n.Get("tool_calls"); tc != nil && tc.Kind() == jsonv.KindArray {
		for j := range tc.Len() {
			c := tc.Index(j)
			if c.Kind() != jsonv.KindObject {
				return fmt.Errorf("messages[%d].tool_calls[%d] 应该是 JSON 对象", i, j)
			}
			f := c.Get("function")
			bs = append(bs, ir.Block{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{
				ID: jsonv.StrField(c, "id"), Name: jsonv.StrField(f, "name"), Input: argsJSON(f.Get("arguments")),
			}})
		}
	}
	if len(bs) > 0 {
		bs[0].Ext = leftover(n, bs[0].Ext, "role", "content", "reasoning_content", "reasoning", "refusal", "tool_calls")
	}
	d.add(ir.RoleAssistant, bs...)
	return nil
}

// leftover 把消息里没读的字段（例：name）放进 Ext[chat].Unknown，并进块原有的附加信息。
func leftover(n *jsonv.Node, x ir.Ext, read ...string) ir.Ext {
	var e extb
	for j := range n.Len() {
		if k := n.Key(j); !contains(read, k) {
			e.put(false, k, n.Index(j))
		}
	}
	add := e.ext()
	if add == nil {
		return x
	}
	if x == nil {
		return add
	}
	d := x[llm.FormatChat]
	for k, v := range add[llm.FormatChat].Unknown {
		if d.Unknown == nil {
			d.Unknown = map[string]json.RawMessage{}
		}
		d.Unknown[k] = v
	}
	x[llm.FormatChat] = d
	return x
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// contentBlocks 读消息的 content：字符串，或内容部分的数组；null 和没写是没有内容。
func contentBlocks(v *jsonv.Node, i int) ([]ir.Block, error) {
	if v == nil || v.Kind() == jsonv.KindNull {
		return nil, nil
	}
	if v.Kind() == jsonv.KindString {
		if ir.StrOf(v).IsEmpty() {
			return nil, nil
		}
		return []ir.Block{{Kind: ir.KindText, Text: ir.StrOf(v)}}, nil
	}
	if v.Kind() != jsonv.KindArray {
		return nil, fmt.Errorf("messages[%d].content 应该是字符串或数组", i)
	}
	out := make([]ir.Block, 0, v.Len())
	for j := range v.Len() {
		p := v.Index(j)
		if p.Kind() != jsonv.KindObject {
			return nil, fmt.Errorf("messages[%d].content[%d] 应该是 JSON 对象", i, j)
		}
		out = append(out, partBlock(p))
	}
	return out, nil
}

// partBlock 读一个内容部分。不认识的种类、缺来源的图片和文件变成 opaque 块（整个部分放进 Ext[chat].Known）。
func partBlock(p *jsonv.Node) ir.Block {
	var b ir.Block
	var e extb
	switch jsonv.StrField(p, "type") {
	case "text":
		b = ir.Block{Kind: ir.KindText, Text: ir.StrOf(p.Get("text"))}
	case "refusal":
		b = ir.Block{Kind: ir.KindText, Text: ir.StrOf(p.Get("refusal"))}
	case "":
		// 有的客户端（agy 1.6.4 网关）写 {"text":…} 不写 type：也当文字，否则整段被当成不认识的块丢掉。
		if t := p.Get("text"); t != nil && t.Kind() == jsonv.KindString {
			b = ir.Block{Kind: ir.KindText, Text: ir.StrOf(t)}
			break
		}
		return opaqueOf(p)
	case "image_url":
		img := p.Get("image_url")
		m, ok := mediaOf(firstNonEmpty(jsonv.StrField(img, "url"), jsonv.StrField(p, "image_url")), "")
		if !ok {
			return opaqueOf(p)
		}
		if det := img.Get("detail"); det != nil && img.Kind() == jsonv.KindObject {
			e.put(true, "detail", det)
		}
		b = ir.Block{Kind: ir.KindImage, Media: m}
	case "file":
		f := p.Get("file")
		m, ok := mediaOf(jsonv.StrField(f, "file_data"), jsonv.StrField(f, "file_id"))
		if !ok {
			return opaqueOf(p)
		}
		if fn := f.Get("filename"); fn != nil {
			e.put(true, "filename", fn)
		}
		b = ir.Block{Kind: ir.KindDocument, Media: m}
	default:
		return opaqueOf(p)
	}
	b.Ext = e.ext()
	return b
}

// opaqueOf 把整个对象原样放进 Ext[chat].Known，Shape["opaque"] 记它是内容部分。
func opaqueOf(n *jsonv.Node) ir.Block {
	var e extb
	for j := range n.Len() {
		e.put(true, n.Key(j), n.Index(j))
	}
	e.d.Shape = map[string]string{"opaque": "part"}
	return ir.Block{Kind: ir.KindOpaque, Ext: e.ext()}
}

// mediaOf 读图片、文件的来源：data URL（data:<类型>;base64,<数据>）、网址、file_id。都没有时 ok=false。
// file_data 不带 data: 前缀时当作 PDF 的 base64（OpenAI 文档的例子是 data:application/pdf;base64,…；推断）。
func mediaOf(url, fileID string) (*ir.Media, bool) {
	switch {
	case strings.HasPrefix(url, "data:"):
		mt, data, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ";base64,")
		if !ok {
			return nil, false
		}
		return &ir.Media{MediaType: mt, Data: ir.S(data)}, true
	case strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://"):
		return &ir.Media{URL: url}, true
	case url != "":
		return &ir.Media{MediaType: "application/pdf", Data: ir.S(url)}, true
	case fileID != "":
		return &ir.Media{FileID: fileID}, true
	}
	return nil, false
}

// argsJSON 把 function.arguments（参数 JSON 写成的字符串）变成参数 JSON。空的、不是合法 JSON 的写 {}（同 responses 入口）。
func argsJSON(v *jsonv.Node) json.RawMessage {
	if v == nil {
		return json.RawMessage("{}")
	}
	if v.Kind() == jsonv.KindObject {
		return rawOf(v)
	}
	s := strings.TrimSpace(v.Str())
	if s == "" || !json.Valid([]byte(s)) {
		return json.RawMessage("{}")
	}
	return json.RawMessage(s)
}

// ---- tools、tool_choice、response_format ----

func (d *reqDecoder) tools(v *jsonv.Node) error {
	if v.Kind() == jsonv.KindNull {
		return nil
	}
	if v.Kind() != jsonv.KindArray {
		return errors.New("请求.tools 应该是数组")
	}
	for i := range v.Len() {
		t := v.Index(i)
		if t.Kind() != jsonv.KindObject {
			return fmt.Errorf("tools[%d] 应该是 JSON 对象", i)
		}
		d.r.Tools = append(d.r.Tools, toolOf(t))
	}
	return nil
}

// toolOf 读一个工具：function 进中间格式（strict 进 Ext[chat].Known）；别的整个放进 Ext[chat].Known。
func toolOf(t *jsonv.Node) ir.Tool {
	var e extb
	f := t.Get("function")
	if jsonv.StrField(t, "type") != "function" || f == nil || f.Kind() != jsonv.KindObject {
		for j := range t.Len() {
			e.put(true, t.Key(j), t.Index(j))
		}
		return ir.Tool{Kind: ir.ToolOpaque, Name: firstNonEmpty(jsonv.StrField(f, "name"), jsonv.StrField(t, "type")), Ext: e.ext()}
	}
	out := ir.Tool{Kind: ir.ToolFunction, Name: jsonv.StrField(f, "name")}
	if s := f.Get("description"); s != nil && s.Kind() == jsonv.KindString {
		out.Description = ir.StrOf(s)
	}
	if p := f.Get("parameters"); p != nil && p.Kind() == jsonv.KindObject {
		out.Schema = rawOf(p)
	}
	for j := range f.Len() {
		if k := f.Key(j); k != "name" && k != "description" && k != "parameters" {
			e.put(k == "strict", k, f.Index(j))
		}
	}
	out.Ext = e.ext()
	return out
}

// toolChoice："auto"、"none"、"required"、{"type":"function","function":{"name":X}}；别的写法原样进 Ext[chat].Known。
func (d *reqDecoder) toolChoice(v *jsonv.Node) {
	switch {
	case v.Kind() == jsonv.KindString && (v.Str() == "auto" || v.Str() == "none"):
		d.r.ToolChoice.Mode = v.Str()
	case v.Kind() == jsonv.KindString && v.Str() == "required":
		d.r.ToolChoice.Mode = "any"
	case v.Kind() == jsonv.KindObject && jsonv.StrField(v, "type") == "function" && jsonv.StrField(v.Get("function"), "name") != "":
		d.r.ToolChoice = ir.ToolChoice{Mode: "tool", Name: jsonv.StrField(v.Get("function"), "name")}
	case v.Kind() != jsonv.KindNull:
		d.topExt.put(true, "tool_choice", v)
	}
}

// responseFormat：json_schema 写成中间格式的 {type: json_schema, name, schema, strict, …}（json_schema 对象的字段搬到外层，
// 上游转换器认这种写法）；text、json_object 等原样进 Ext[chat].Known。
func (d *reqDecoder) responseFormat(v *jsonv.Node) {
	js := v.Get("json_schema")
	if jsonv.StrField(v, "type") != "json_schema" || js == nil || js.Kind() != jsonv.KindObject || js.Len() == 0 {
		if v.Kind() != jsonv.KindNull {
			d.topExt.put(true, "response_format", v)
		}
		return
	}
	inner := bytes.TrimSpace(rawOf(js))
	b := make([]byte, 0, len(inner)+24)
	b = append(b, `{"type":"json_schema",`...)
	b = append(b, inner[1:]...)
	d.r.OutputFormat = b
}

func intOf(v *jsonv.Node, k string) (int, error) {
	if v.Kind() == jsonv.KindNull {
		return 0, nil
	}
	var n int
	if v.Kind() != jsonv.KindNumber || json.Unmarshal([]byte(v.Num()), &n) != nil {
		return 0, fmt.Errorf("请求.%s 应该是整数", k)
	}
	return n, nil
}

func floatOf(v *jsonv.Node, k string) (*float64, error) {
	if v.Kind() == jsonv.KindNull {
		return nil, nil
	}
	var f float64
	if v.Kind() != jsonv.KindNumber || json.Unmarshal([]byte(v.Num()), &f) != nil {
		return nil, fmt.Errorf("请求.%s 应该是数字", k)
	}
	return &f, nil
}

// stopOf 读 stop：字符串，或字符串数组。
func stopOf(v *jsonv.Node) ([]string, error) {
	switch v.Kind() {
	case jsonv.KindNull:
		return nil, nil
	case jsonv.KindString:
		return []string{v.Str()}, nil
	case jsonv.KindArray:
		out := make([]string, 0, v.Len())
		for i := range v.Len() {
			if v.Index(i).Kind() != jsonv.KindString {
				return nil, errors.New("请求.stop 应该是字符串或字符串数组")
			}
			out = append(out, v.Index(i).Str())
		}
		return out, nil
	}
	return nil, errors.New("请求.stop 应该是字符串或字符串数组")
}

// ---- Ext[chat] ----

// extb 攒一个对象的 Ext[chat]。
type extb struct{ d ir.ExtData }

// put 放一个字段：known 为真进 Known，否则进 Unknown。值切原文字节。
func (e *extb) put(known bool, k string, v *jsonv.Node) {
	m := &e.d.Unknown
	if known {
		m = &e.d.Known
	}
	if *m == nil {
		*m = map[string]json.RawMessage{}
	}
	(*m)[k] = rawOf(v)
}

// ext 返回攒好的附加信息；什么都没有时返回 nil。
func (e *extb) ext() ir.Ext {
	if e.d.Known == nil && e.d.Unknown == nil && e.d.Shape == nil {
		return nil
	}
	return ir.Ext{llm.FormatChat: e.d}
}
