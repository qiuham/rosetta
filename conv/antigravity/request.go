package antigravity

import (
	"bytes"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/toolname"
)

// agyCtx 是照官方 agy 组装一个请求要的东西（Build 给）。
type agyCtx struct {
	agy     *Agy
	p       *prompt
	ids     agyIDs
	tui     bool      // 交互式形状（见 agy.go）
	prev    agyState  // 会话状态里记的每个回合的时刻
	start   time.Time // 收到这个请求的时刻：新回合的时刻
	now     time.Time // 这次尝试开始的时刻：requestId 里的毫秒数
	attempt int       // 第几次尝试，从 1 起

	state agyState // 这次组装出的新状态（读者在回复读完时交给核心）
}

// encodeRequest 生成对话请求（requestType agent）的请求体。r 是这次尝试的副本，只改 r.ToolNames。
//
// 键的顺序照 agy（1.5.16、1.5.18 相同；样本 p-unset、tui-unset）：外层 project、requestId、request、model、userAgent、requestType；
// request 里 contents、systemInstruction、tools、labels、generationConfig、sessionId。没有 toolConfig。
// 写法照 agy.json_style（Agy.join）：1.5.18 紧凑；1.5.16 逗号后面一个空格（protoSpace）。冒号后面都没有。
// 丢弃清单的顺序：对话、系统提示、工具、没发的参数、顶层附加信息。
func encodeRequest(r *ir.Request, project string, x *agyCtx) ([]byte, ir.Dropped, error) {
	e := &encoder{req: r, claude: isClaudeModel(r.Model), acct: ir.AcctTag(r.Account), x: x}
	for _, t := range r.Tools {
		switch t.Kind {
		case ir.ToolWebSearch:
			return nil, nil, ErrWebSearch
		case ir.ToolFunction:
			e.hasTools = true
		}
	}
	e.names, r.ToolNames = toolname.ShortToolNames(r, x.agy.MaxToolName)
	m := x.agy.model(r.Model)
	e.b = make([]byte, 0, sizeHint(r)+x.p.system.size+4096)
	e.b = append(e.b, `,"request":{`...)
	e.contents()
	e.systemInstruction()
	e.tools()
	e.labels(m)
	e.generationConfig(m)
	e.b = jsonw.AppendStr(e.b, "sessionId", x.ids.session)
	e.dropUnsent()
	e.b = append(e.b, '}')
	e.b = jsonw.AppendStr(e.b, "model", r.Model)
	e.b = jsonw.AppendStr(e.b, "userAgent", x.agy.BodyUserAgent)
	e.b = append(e.b, `,"requestType":"agent"}`...)
	e.dropExt(loc{}, r.Ext)

	head := make([]byte, 0, 160+len(project))
	head = append(head, `{"project":`...)
	head = jsonw.AppendQuoted(head, project)
	head = append(head, `,"requestId":"`...)
	head = jsonw.AppendEscaped(head, x.agy.RequestPrefix)
	head = append(head, x.ids.cascade...)
	head = append(head, '/')
	head = strconv.AppendInt(head, x.now.UnixMilli(), 10)
	head = append(head, '/')
	head = append(head, x.ids.traj...)
	head = append(head, '/')
	head = strconv.AppendInt(head, int64(e.step()), 10)
	head = append(head, '"')
	return x.agy.join(head, e.b), e.drops, nil
}

// step 是 requestId 里的步号：contents 的项数加这是第几次尝试减 1（见 agy.go）。
func (e *encoder) step() int { return e.nContents + max(e.x.attempt, 1) - 1 }

// encodeCheckpoint 生成起标题请求（requestType checkpoint）的请求体：照 agy 交互式第一轮的起标题请求（tui-unset/two-turn/028）。
// 外层同对话请求；request 里只有 contents（一条用户消息：用户这一轮的原话）、systemInstruction（资源 title）、
// generationConfig（只有 thinkingConfig，档位照模型目录）、sessionId。requestId 是 checkpoint/ 加一个 UUID。
// text 是用户的原话（titleText 取出），media 是这条消息里的图片、文件。
func encodeCheckpoint(project, model string, x *agyCtx, text string, media []*ir.Media, requestID string) []byte {
	m := x.agy.model(model)
	b := make([]byte, 0, 1024+len(text)+len(x.p.title))
	b = append(b, `,"request":{"contents":[{"role":"user","parts":[{"text":`...)
	b = jsonw.AppendQuoted(b, text)
	b = append(b, '}')
	for _, md := range media {
		b = append(b, ',')
		b = appendInline(b, md)
	}
	b = append(b, `]}],"systemInstruction":{"role":"user","parts":[{"text":"`...)
	b = append(b, x.p.title...)
	b = append(b, `"}]}`...)
	if m.ThinkingLevel != "" {
		b = append(b, `,"generationConfig":{"thinkingConfig":{"includeThoughts":true,"thinkingLevel":`...)
		b = jsonw.AppendQuoted(b, m.ThinkingLevel)
		b = append(b, '}', '}')
	}
	b = jsonw.AppendStr(b, "sessionId", x.ids.session)
	b = append(b, '}')
	b = jsonw.AppendStr(b, "model", model)
	b = jsonw.AppendStr(b, "userAgent", x.agy.BodyUserAgent)
	b = append(b, `,"requestType":"checkpoint"}`...)
	head := make([]byte, 0, 96+len(project))
	head = append(head, `{"project":`...)
	head = jsonw.AppendQuoted(head, project)
	head = append(head, `,"requestId":"`...)
	head = jsonw.AppendEscaped(head, x.agy.TitleRequestPrefix)
	head = append(head, uuidOf(x.ids.seed, "checkpoint\x00"+requestID)...)
	head = append(head, '"')
	return x.agy.join(head, b)
}

// titlePrefix、titleSuffix 包着 Claude Code 起标题请求里用户的原话（Claude Code 2.1.331 样本 tui-local/turn1/L002）。
const (
	titlePrefix = "<session>\n"
	titleSuffix = "\n</session>"
)

// titleText 取起标题请求里用户的原话和图片：最后一条用户消息的文字（多段用空行连起来）；Claude Code 把原话包在
// <session> 里、后面接它自己的说明，这时只取 <session> 里面的（agy 的起标题请求只发原话）。
func titleText(r *ir.Request) (string, []*ir.Media) {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		m := r.Messages[i]
		if m.Role != ir.RoleUser {
			continue
		}
		var parts []string
		var media []*ir.Media
		for _, b := range m.Blocks {
			switch {
			case b.Kind == ir.KindText && !isBlank(b.Text):
				parts = append(parts, b.Text.String())
			case (b.Kind == ir.KindImage || b.Kind == ir.KindDocument) && b.Media != nil && !b.Media.Data.IsEmpty():
				media = append(media, b.Media)
			}
		}
		t := strings.Join(parts, "\n\n")
		if strings.HasPrefix(t, titlePrefix) {
			if j := strings.Index(t, titleSuffix); j >= 0 {
				t = t[len(titlePrefix):j]
			}
		}
		return t, media
	}
	return "", nil
}

// protoSpace 把 head 和 body 接起来，逗号后面加一个空格（字符串里的不算）：agy 用 Go 的 protojson 写请求体，1.5.16 的写法
// 是每个逗号后面一个空格（样本里全部请求体都这样；protojson 故意随构建变空白）。agy.json_style 为 spaced 时用。
func protoSpace(head, body []byte) []byte {
	out := make([]byte, 0, (len(head)+len(body))*21/20+64)
	out = spaceInto(out, head)
	return spaceInto(out, body)
}

// spaceInto 照 protoSpace 的规矩写 src。src 是合法 JSON 的一段，开头不在字符串里（head 和 body 都在字符串外断开）。
func spaceInto(dst, src []byte) []byte {
	start := 0 // src[start:i] 还没写
	for i := 0; i < len(src); i++ {
		switch src[i] {
		case ',':
			dst = append(dst, src[start:i+1]...)
			dst = append(dst, ' ')
			start = i + 1
		case '"':
			i = stringEnd(src, i+1)
		}
	}
	return append(dst, src[start:]...)
}

// stringEnd 返回从 i 起的字符串的结束引号的位置（前面的反斜杠是偶数个的引号）；没有时返回 len(b)-1。
// 字符串里按引号跳（bytes.IndexByte 快），再数前面的反斜杠。
func stringEnd(b []byte, i int) int {
	for {
		k := bytes.IndexByte(b[i:], '"')
		if k < 0 {
			return len(b) - 1
		}
		j := i + k
		n := 0
		for x := j - 1; x >= i && b[x] == '\\'; x-- {
			n++
		}
		if n%2 == 0 {
			return j
		}
		i = j + 1
	}
}

// encoder 是一次 encodeRequest 的状态。
type encoder struct {
	req      *ir.Request
	claude   bool              // 模型是 Claude（经 Antigravity）
	acct     string            // 这次账号的标记（ir.AcctTag）；没有账号名时为空
	names    map[string]string // 原名 → 短名；没有超长的名字时为 nil
	hasTools bool              // 有函数工具
	x        *agyCtx
	b        []byte
	drops    ir.Dropped

	nContents  int               // contents 里已经写的项数（= 步数）
	modelTurns int               // 写了的模型回合数（labels.request_id）
	humanTurns int               // 写了的用户回合数
	callNames  map[string]string // 工具调用编号 → 发出去的工具名，functionResponse 的 name 用
	stripped   bool              // Claude 模型丢过思考块：本请求不开思考
	nLabels    int               // labels 里已经写的键数
	lastLabel  string            // labels 里上一个写的键
}

func (e *encoder) drop(path, action, what, reason string) {
	e.drops = append(e.drops, ir.Drop{Path: path, Action: action, What: what, Reason: reason})
}

// dropRoutine 记一条按设计每个请求都会有的丢弃（ir.Drop.Routine），日志只记 Debug。
func (e *encoder) dropRoutine(path, action, what, reason string) {
	e.drops = append(e.drops, ir.Drop{Path: path, Action: action, What: what, Reason: reason, Routine: true})
}

// toolName 返回发给上游的工具名。
func (e *encoder) toolName(n string) string {
	if s, ok := e.names[n]; ok {
		return s
	}
	return n
}

// sizeHint 估请求体的大小，一次分配够：大块内容的原文长度，加每块、每个工具 64 字节，加 1 KB。
// 工具 schema 清洗后一般比原文短，按原文估。
func sizeHint(r *ir.Request) int {
	n := 1024
	for _, b := range r.System {
		n += 64 + strLen(b.Text)
	}
	for _, t := range r.Tools {
		n += 128 + len(t.Name) + strLen(t.Description) + len(t.Schema)
	}
	for _, m := range r.Messages {
		for _, b := range m.Blocks {
			n += blockLen(b)
		}
	}
	return n
}

func blockLen(b ir.Block) int {
	n := 64 + strLen(b.Text)
	if b.Media != nil {
		n += 64 + len(b.Media.MediaType) + strLen(b.Media.Data)
	}
	if b.ToolUse != nil {
		n += 64 + len(b.ToolUse.ID) + len(b.ToolUse.Name) + len(b.ToolUse.Input)
	}
	if b.ToolResult != nil {
		n += 64 + len(b.ToolResult.ToolUseID)
		for _, c := range b.ToolResult.Content {
			n += blockLen(c)
		}
	}
	for _, x := range b.Ext {
		for _, v := range x.Known {
			n += len(v)
		}
	}
	return n
}

// strLen 是 Str 写成 JSON 大约的长度。不解码。
func strLen(s ir.Str) int {
	if s.IsEmpty() {
		return 2
	}
	n := s.Node()
	if raw := n.Raw(); raw != nil {
		return len(raw)
	}
	return len(n.Str()) + 2
}

// systemInstruction 写 {"role":"user","parts":[{"text":官方原文}]}：资源 system，随会话变的值填进去（agy.go）。
// 客户端的系统提示不在这里：挪进第一条用户消息（parts.go 的 clientPrompt）。
func (e *encoder) systemInstruction() {
	e.b = append(e.b, `,"systemInstruction":{"role":"user","parts":[{"text":"`...)
	ws, home := e.workspace()
	e.b = e.x.p.system.append(e.b, map[string]string{holeWorkspace: ws, holeHome: home, holeConv: e.x.ids.cascade})
	e.b = append(e.b, `"}]}`...)
}

// workspace 定系统提示里的工作目录和 HOME：工作目录取客户端给的（Claude Code 的“Primary working directory: …”，
// Codex 的 <cwd>…</cwd>），没有时用资源里的值；HOME 取工作目录所在的家目录（/home/<名字>、/root、/Users/<名字>），
// 取不出时用资源里的值（推断：agy 的 App Data 目录是 HOME 下的 .gemini/antigravity-cli）。
func (e *encoder) workspace() (string, string) {
	line := e.x.agy.WorkspaceLine
	ws := findWorkspace(e.req.System, line)
	firstUser := true
	for _, m := range e.req.Messages {
		if ws != "" {
			break
		}
		switch {
		case m.Role == ir.RoleSystem:
		case m.Role == ir.RoleUser && firstUser: // 只看对话里的系统消息和第一条用户消息
			firstUser = false
		default:
			continue
		}
		ws = findWorkspace(m.Blocks, line)
	}
	if ws == "" || !strings.HasPrefix(ws, "/") {
		return e.x.p.workspace, e.x.p.home
	}
	return ws, homeOf(ws, e.x.p.home)
}

// findWorkspace 在几块文字里找客户端给的工作目录（见 workspace）：workspaceLine 开头的那一行（选项 agy.workspace_line，
// 默认是 Claude Code 2.1.331 环境说明里的“Primary working directory: ”），或 Codex 的 <cwd>…</cwd>；没有返回空串。
func findWorkspace(blocks []ir.Block, workspaceLine string) string {
	for _, b := range blocks {
		if b.Kind != ir.KindText {
			continue
		}
		t := b.Text.String()
		if i := strings.Index(t, workspaceLine); workspaceLine != "" && i >= 0 {
			line, _, _ := strings.Cut(t[i+len(workspaceLine):], "\n")
			return strings.TrimSpace(line)
		}
		if i := strings.Index(t, "<cwd>"); i >= 0 {
			if v, _, ok := strings.Cut(t[i+5:], "</cwd>"); ok {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// homeOf 是 ws 所在的家目录；不在家目录下时返回 def。
func homeOf(ws, def string) string {
	parts := strings.SplitN(ws, "/", 4) // "", home, 名字, 其余
	switch {
	case len(parts) >= 2 && parts[1] == "root":
		return "/root"
	case len(parts) >= 3 && (parts[1] == "home" || parts[1] == "Users") && parts[2] != "":
		return "/" + parts[1] + "/" + parts[2]
	}
	return def
}

// labels 写 labels：算出来的键加 agy.labels，按键名排好（agy 的 protojson 按键名排 map），值都是字符串；见 agy.go。
func (e *encoder) labels(m Model) {
	x := e.x
	e.b = append(e.b, `,"labels":{`...)
	e.nLabels, e.lastLabel = 0, ""
	e.label("cascade_id", x.ids.cascade)
	if e.humanTurns >= 2 {
		e.label("last_execution_id", uuidOf(x.ids.seed, "execution\x00"+strconv.Itoa(e.humanTurns-2)))
	}
	e.label("last_step_index", strconv.Itoa(e.step()-1))
	e.label("model_enum", m.Enum)
	e.label("request_id", x.ids.traj+"-"+strconv.Itoa(e.modelTurns))
	e.label("root_cascade_id", x.ids.cascade)
	e.label("trajectory_id", x.ids.traj)
	claude := strconv.FormatBool(isClaudeModel(e.req.Model))
	e.label("used_claude", claude)
	e.label("used_claude_conservative", claude)
	e.label("used_non_gemini_model", strconv.FormatBool(!strings.HasPrefix(e.req.Model, "gemini-")))
	e.extraLabels("")
	e.b = append(e.b, '}')
}

// label 写一个算出来的键：先写 agy.labels 里排在它前面、还没写的键。键要按名字从小到大调。
func (e *encoder) label(k, v string) {
	e.extraLabels(k)
	e.putLabel(k, v)
}

// extraLabels 按键名从小到大写 agy.labels 里排在上一个键之后、before 之前的键（before 为空时写到最后）；值为空的不写。
// 每次挑剩下最小的一个：键只有几个，不排序、不分配。
func (e *encoder) extraLabels(before string) {
	extra := e.x.agy.Labels
	for {
		next, ok := "", false
		for k, v := range extra {
			if v != "" && k > e.lastLabel && (before == "" || k < before) && (!ok || k < next) {
				next, ok = k, true
			}
		}
		if !ok {
			return
		}
		e.putLabel(next, extra[next])
	}
}

func (e *encoder) putLabel(k, v string) {
	if e.nLabels > 0 {
		e.b = append(e.b, ',')
	}
	e.b = jsonw.AppendQuoted(e.b, k)
	e.b = append(e.b, ':')
	e.b = jsonw.AppendQuoted(e.b, v)
	e.nLabels++
	e.lastLabel = k
}

// generationConfig 写 maxOutputTokens、thinkingConfig：照 agy，值来自模型目录（agy.models），不看客户端的参数。
// Claude 模型丢过思考块（stripped）时不写 thinkingConfig（照 sub2api request_transformer.go 第 127 到 136 行）。
func (e *encoder) generationConfig(m Model) {
	n := 0
	key := func(k string) {
		if n == 0 {
			e.b = append(e.b, `,"generationConfig":{`...)
		}
		e.b = jsonw.AppendKey(e.b, n == 0, k)
		n++
	}
	if m.MaxOutputTokens > 0 {
		key("maxOutputTokens")
		e.b = strconv.AppendInt(e.b, int64(m.MaxOutputTokens), 10)
	}
	switch {
	case m.ThinkingLevel == "":
	case e.claude && e.stripped:
		e.drop("thinking", "delete", "thinking", "历史里有思考块的签名用不了，Claude 模型这次不开思考，免得上游回签名错误")
	default:
		key("thinkingConfig")
		e.b = append(e.b, `{"includeThoughts":true,"thinkingLevel":`...)
		e.b = jsonw.AppendQuoted(e.b, m.ThinkingLevel)
		e.b = append(e.b, '}')
	}
	if n > 0 {
		e.b = append(e.b, '}')
	}
}

// dropUnsent 记下中间格式里有、但照 agy 组装时不写的参数（agy 只发模型目录里的生成参数）。
func (e *encoder) dropUnsent() {
	r := e.req
	const why = "照官方 agy：生成参数取模型目录的值，不发客户端的"
	if r.MaxTokens > 0 {
		e.dropRoutine("max_tokens", "delete", "max_tokens", why)
	}
	if r.Thinking.Mode != "" {
		e.dropRoutine("thinking", "delete", "thinking", why)
	}
	if r.Sampling.Temperature != nil {
		e.dropRoutine("sampling.temperature", "delete", "temperature", why)
	}
	if r.Sampling.TopP != nil {
		e.dropRoutine("sampling.top_p", "delete", "top_p", why)
	}
	if len(r.Sampling.Stop) > 0 {
		e.dropRoutine("sampling.stop", "delete", "stop", why)
	}
	if r.ToolChoice.Mode != "" {
		e.dropRoutine("tool_choice", "delete", "tool_choice", "照官方 agy：不写 toolConfig")
	}
	if r.ParallelTools != nil {
		e.dropRoutine("parallel_tools", "delete", "parallel_tools", "antigravity 格式没有这个参数")
	}
	if len(r.OutputFormat) > 0 {
		e.drop("output_format", "delete", "output_format", "rosetta 还不把结构化输出转给 Antigravity")
	}
}

// format 是本包的格式名。
func (e *encoder) format() llm.Format { return llm.FormatAntigravity }
