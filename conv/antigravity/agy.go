package antigravity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
)

// 照官方 agy 组装（第 2 步；样本 testdata/private/official/agy/<版本>/，说明见 rosetta-experiments/（不在仓库里）capture-real-report.md、
// capture-agy-tui-report.md、capture-agy-1518-report.md）。结构在 Go（本文件、request.go、parts.go），值在 official.yaml 的 agy，官方原文在资源文件。
//
// 两种形状，跟着客户端的实际模式走（11-24 用户定；认法照 Codex 交互式那一步，ir.Interactive）：
//   - 交互式（Claude Code 交互式、交互式 Codex）→ agy 交互式（样本 tui-unset）：一个进程里接着说，步号连续。
//   - 一次性（claude -p、别的客户端）→ agy -p（样本 p-unset）：第二轮起是新进程 --continue，每个新回合的用户消息后面多一条
//     “服务端重启”的系统消息（SYSTEM_MESSAGE），它也占一步。
//
// 两种都发完整历史（agy 没有增量）。
//
// 每个请求里的编号（样本 p-unset、tui-unset；算法见 agyIDs）：
//
//	requestId   agent/<对话编号>/<这次尝试的毫秒时刻>/<轨迹编号>/<步号>
//	sessionId   有符号 64 位整数的十进制（同一对话不变；起标题的请求也用它）
//	labels      cascade_id、root_cascade_id = 对话编号；trajectory_id = 轨迹编号；request_id = 轨迹编号-第几个模型回合；
//	            last_step_index = 步号 - 1；第二个回合起多 last_execution_id（上一回合的执行编号）；
//	            model_enum = 模型的枚举名（agy.models）；used_claude 等三个按模型名；agy.labels 的固定键值（1.5.18 起
//	            trajectory_source）一起按键名排
//
// 步号 = contents 的项数（每项一步：用户消息、模型回合、工具结果、重启消息）+ 这是第几次尝试 - 1
// （p-prod 样本：agy 自己重试 9 次，步号 1 到 9、last_step_index 0 到 8，request_id 不变）。
//
// 用户消息（官方原文的片段在资源里，标签和换行是结构，写在 Go）：
//
//	<USER_REQUEST>\n文字\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\n本地时间\n</ADDITIONAL_METADATA>
//	第一个回合再接 \n<USER_SETTINGS_CHANGE>\n选了哪个模型\n</USER_SETTINGS_CHANGE>
//
// 每个回合的本地时间是这个回合第一次到网关的时刻：记在会话状态里（agyState），以后各轮照旧写，历史不变、前缀缓存能命中。
//
// 系统提示（用户 11-24 提议、批）：systemInstruction 是 agy 官方原文（资源），里面随会话变的值（工作目录、App Data 目录、
// 对话编号）照官方的算法或客户端给的值填；客户端自己的系统提示挪进第一条用户消息开头，用 CLIENT_SYSTEM_PROMPT 标签包好，
// 前面加一句“只用这次声明的工具”（clientNote）。工具仍是客户端的（客户端执行不了 agy 的工具）。

// Agy 是照官方 agy 组装用的值（official.yaml 的 agy；名字暂定）。
type Agy struct {
	// Prompt 是官方原文的资源名（配置目录 resources/ 下；不进仓库，scripts/agy-prompt.py 从自己录的样本生成）。
	Prompt string `yaml:"prompt" jsonschema:"title=提示原文,description=resources/ 下的资源名,section=prompt,order=50"`
	// PromptText 是官方原文的各段：空着的段用资源里的原文（网页能看原文、在原文上改）。
	PromptText PromptText `yaml:"prompt_text" jsonschema:"title=提示文字,description=留空则使用官方原文"`
	// TitleModel 是起标题请求（requestType checkpoint）用的模型。
	TitleModel string `yaml:"title_model" jsonschema:"title=标题生成模型,description=生成标题时使用,section=model,order=50"`
	// Headers 是请求头的名字、值和先后（样本每个请求都一样）。Host、Content-Length 由传输写，Authorization 是凭据，
	// 这三个只占位置、值不用写；值里的 {version} 换成 client_version。replace_headers 时不写 User-Agent。
	Headers []HeaderValue `yaml:"headers" jsonschema:"title=请求头顺序,description=按此顺序发送，可用 {version},section=header,order=30"`
	// 路径：对话、查额度、查点数。
	ChatPath  string `yaml:"chat_path" jsonschema:"title=对话路径,description=对话请求的路径,section=connection,order=20"`
	QuotaPath string `yaml:"quota_path" jsonschema:"title=额度路径,description=查询额度的路径,section=quota,order=20"`
	// BodyUserAgent 是请求体外层的 userAgent。
	BodyUserAgent string `yaml:"body_user_agent" jsonschema:"title=请求体标识,description=请求体的 userAgent,section=identity,order=30"`
	// RequestPrefix、TitleRequestPrefix 是对话、起标题请求的 requestId 开头。
	RequestPrefix      string `yaml:"request_prefix" jsonschema:"title=请求编号前缀,description=对话请求的 requestId 开头,section=body,order=60"`
	TitleRequestPrefix string `yaml:"title_request_prefix" jsonschema:"title=标题编号前缀,description=生成标题的 requestId 开头,section=body,order=62"`
	// ClientNote、ClientTag：客户端的系统提示挪进第一条用户消息时前面加的一句和包它的标签（parts.go）。
	ClientNote string `yaml:"client_note" jsonschema:"title=客户端提示说明,description=客户端系统提示前的一句,multiline,section=prompt,order=40"`
	ClientTag  string `yaml:"client_tag" jsonschema:"title=客户端提示标签,description=包住客户端系统提示的标签,section=prompt,order=42"`
	// WorkspaceLine 是客户端环境说明里写工作目录那一行的开头（request.go 的 workspace）。
	WorkspaceLine string `yaml:"workspace_line" jsonschema:"title=工作目录行,description=从这行认出工作目录,section=prompt,order=44"`
	// IDEType 是 loadCodeAssist 请求体的 ideType（查套餐、开通项目，plan.go）。
	IDEType string `yaml:"ide_type" jsonschema:"title=IDE 类型,description=查套餐、开通时的 ideType,section=identity,order=20"`
	// MaxToolName 是工具名的最大长度（推断同 Gemini 的函数名上限）；DummySignature 是 Gemini 模型工具调用没有签名时补的值
	// （https://ai.google.dev/gemini-api/docs/thought-signatures；Claude 模型不收，sub2api request_transformer.go 480-521）。
	MaxToolName    int    `yaml:"max_tool_name" jsonschema:"title=工具名上限,description=超过则缩短,minimum=1,section=body,order=50"`
	DummySignature string `yaml:"dummy_signature" jsonschema:"title=替代签名,description=缺签名时补的值,section=body,order=52"`
	// Labels 是 labels 里另加的固定键值（1.5.18 起有 trajectory_source）：和算出来的键一起按键名排好写（agy 的 protojson
	// 按键名排 map）。值为空的键不写（选项分层时映射只能加键，写空值等于去掉）。键不能和算出来的键重名（labelKeys）。
	Labels map[string]string `yaml:"labels" jsonschema:"title=固定标签,description=值留空则不写,keytitle=键,valuetitle=值,section=body,order=64"`
	// JSONStyle 是请求体的写法：compact 紧凑（1.5.18），spaced 每个逗号后面一个空格（1.5.16）。agy 用 Go 的 protojson，
	// 空白随构建变，每个版本都要看一次（rosetta-experiments/（不在仓库里）capture-agy-1518-report.md 4.1）。
	JSONStyle string `yaml:"json_style" jsonschema:"title=JSON 写法,description=请求体的空白写法,enum=compact:紧凑,enum=spaced:逗号后加空格,section=body,order=66"`
	// Models 是 agy 的模型目录里的值（fetchAvailableModels）：模型名 → 枚举名、显示名、maxOutputTokens、thinkingLevel。
	Models map[string]Model `yaml:"models" jsonschema:"title=模型目录,description=模型名对应的 agy 值,section=model,order=40,catalog"`

	orig   *promptRaw // SetResources 读出的资源原文
	prompt *prompt    // 生效的原文（PromptText 盖资源）解析好的
}

// HeaderValue 是请求头的一项：名字和值。
type HeaderValue struct {
	Name  string `yaml:"name" jsonschema:"title=名称"`
	Value string `yaml:"value" jsonschema:"title=值"`
}

// PromptText 是官方原文的各段（格式见 prompt）。空着用资源里的。
type PromptText struct {
	System         string `yaml:"system" jsonschema:"title=系统提示,description=留空则使用官方原文,original,section=prompt,order=60"`
	Metadata       string `yaml:"metadata" jsonschema:"title=时间说明,description=可用 {{time}},original,section=prompt,order=61"`
	SettingsChange string `yaml:"settings_change" jsonschema:"title=模型切换说明,description=可用 {{model}},original,section=prompt,order=62"`
	SystemMessage  string `yaml:"system_message" jsonschema:"title=重启消息,description=可用 {{timestamp}},original,section=prompt,order=63"`
	Title          string `yaml:"title" jsonschema:"title=标题提示,original,section=prompt,order=64"`
	Workspace      string `yaml:"workspace" jsonschema:"title=默认工作目录,original,section=prompt,order=65"`
	Home           string `yaml:"home" jsonschema:"title=默认主目录,original,section=prompt,order=66"`
}

// Model 是一个模型在 agy 模型目录里的值。MaxOutputTokens 为 0 时不写 maxOutputTokens；ThinkingLevel 为空时不写 thinkingLevel。
type Model struct {
	Enum            string `yaml:"enum" jsonschema:"title=枚举名"`
	Name            string `yaml:"name" jsonschema:"title=显示名"`
	MaxOutputTokens int    `yaml:"max_output_tokens" jsonschema:"title=最大输出,description=0 表示不设置,minimum=0"`
	ThinkingLevel   string `yaml:"thinking_level" jsonschema:"title=思考档位,description=留空则不设置,enum=,enum=MINIMAL,enum=LOW,enum=MEDIUM,enum=HIGH,enum=XHIGH"`
}

// JSON 写法（agy.json_style）。
const (
	styleCompact = "compact"
	styleSpaced  = "spaced"
)

// labelKeys 是转换器自己算的 labels 键（request.go 的 labels），agy.labels 不能用。
var labelKeys = []string{"cascade_id", "last_execution_id", "last_step_index", "model_enum", "request_id", "root_cascade_id",
	"trajectory_id", "used_claude", "used_claude_conservative", "used_non_gemini_model"}

// join 照 agy.json_style 把 head 和 body 接成请求体。
func (a *Agy) join(head, body []byte) []byte {
	if a.JSONStyle == styleSpaced {
		return protoSpace(head, body)
	}
	return append(append(make([]byte, 0, len(head)+len(body)), head...), body...)
}

// unknownEnum 是模型目录里没有的模型写的 model_enum（推断：proto 枚举的零值名）。
const unknownEnum = "MODEL_UNSPECIFIED"

// effortModel 处理 agy 企业网关（wireProtocol=openai）把 Gemini 的档位从模型名里拆出来的情况：
// 网关发 base 模型名加 reasoning_effort（例 gemini-4-neon + high），上游请求的模型名要带档位（gemini-4-neon-high）。
// orig 是客户端发的名字，mapped 是 model_map 换过的名字。规则：
//   - 思考关掉（ThinkOff）时不按档位合名，但 mapped 号不接时也从低档往上回落；客户端发了目录里已有的完整模型名时不改；
//   - 没配 model_map（mapped == orig）时，按 orig + "-" + effort 在目录里找，找得到就用；
//   - 配了 model_map：映射到同一族的默认档位（例 gemini-4-neon → gemini-4-neon-high）时，可以按 effort 换成同族其他档位；
//     映射到别的模型（例 claude-opus-5-5 → gemini-4-neon-high）时照映射走，不劫持。
func (a *Agy) effortModel(orig, mapped string, t ir.Thinking, ok func(string) bool) string {
	if _, in := a.Models[orig]; in {
		return mapped
	}
	if mapped != orig && !sameModelFamily(orig, mapped) {
		return mapped
	}
	if t.Mode != ir.ThinkOff && t.Effort != "" {
		if cand := orig + "-" + strings.ToLower(string(t.Effort)); a.has(cand) && (ok == nil || ok(cand)) {
			return cand
		}
	}
	// 这个号不接 mapped（例：没配映射、mapped 还是 base 名，清单里只有带档位的全名；或思考关掉了）：回落到号接的
	// 同族某一档，不发号没有的裸名。思考关掉时从低档往上找，否则从高档往下找。
	if ok != nil && !ok(mapped) {
		suffixes := []string{"-xhigh", "-high", "-medium", "-low", "-minimal"}
		if t.Mode == ir.ThinkOff {
			suffixes = []string{"-minimal", "-low", "-medium", "-high", "-xhigh"}
		}
		for _, suffix := range suffixes {
			if m := orig + suffix; a.has(m) && ok(m) {
				return m
			}
		}
	}
	return mapped
}

// sameModelFamily 报告 mapped 是不是 orig 加一个档位后缀（-minimal、-low、-medium、-high、-xhigh）。
func sameModelFamily(orig, mapped string) bool {
	for _, suffix := range []string{"-minimal", "-xhigh", "-medium", "-high", "-low"} {
		if base, ok := strings.CutSuffix(mapped, suffix); ok && base == orig {
			return true
		}
	}
	return false
}

// has 报告模型目录里有没有这个模型名。
func (a *Agy) has(name string) bool {
	_, ok := a.Models[name]
	return ok
}

// model 取模型目录里的值；没有时 Enum 是 unknownEnum、Name 是模型名，不写 maxOutputTokens、thinkingLevel。
func (a *Agy) model(name string) Model {
	if m, ok := a.Models[name]; ok {
		if m.Name == "" {
			m.Name = name
		}
		return m
	}
	return Model{Enum: unknownEnum, Name: name}
}

// 请求头里只占位置的三个：传输写的 Host、Content-Length，凭据 Authorization。
const (
	hdrHost   = "Host"
	hdrLength = "Content-Length"
	hdrAuth   = "Authorization"
	hdrUA     = "User-Agent"
)

func (a *Agy) validate() error {
	var errs []error
	if a.TitleModel == "" {
		errs = append(errs, errors.New("agy.title_model 不能为空"))
	}
	for k, m := range a.Models {
		if k == "" || m.Enum == "" {
			errs = append(errs, fmt.Errorf("agy.models：%q 要写 enum", k))
		}
	}
	auth := false
	for i, h := range a.Headers {
		switch {
		case strings.TrimSpace(h.Name) == "":
			errs = append(errs, fmt.Errorf("agy.headers[%d]：name 不能为空", i))
		case strings.EqualFold(h.Name, hdrAuth):
			auth = true
		}
	}
	if !auth {
		errs = append(errs, errors.New("agy.headers 要有 Authorization（凭据的位置）"))
	}
	for k, v := range map[string]string{"chat_path": a.ChatPath, "quota_path": a.QuotaPath} {
		if !strings.HasPrefix(v, "/") {
			errs = append(errs, fmt.Errorf("agy.%s 要以 / 开头", k))
		}
	}
	if a.MaxToolName <= 0 {
		errs = append(errs, errors.New("agy.max_tool_name 要大于 0"))
	}
	errs = append(errs, a.validateBody()...)
	if a.ClientTag == "" {
		errs = append(errs, errors.New("agy.client_tag 不能为空"))
	}
	if _, err := a.PromptText.parse(promptRaw{}); err != nil { // 只查写了的段
		errs = append(errs, fmt.Errorf("agy.prompt_text：%w", err))
	}
	return errors.Join(errs...)
}

// validateBody 查请求体写法的两项：json_style、labels。
func (a *Agy) validateBody() []error {
	var errs []error
	if a.JSONStyle != styleCompact && a.JSONStyle != styleSpaced {
		errs = append(errs, fmt.Errorf("agy.json_style 只能是 %s 或 %s", styleCompact, styleSpaced))
	}
	for k := range a.Labels {
		if k == "" || slices.Contains(labelKeys, k) {
			errs = append(errs, fmt.Errorf("agy.labels：键 %q 是空的或和算出来的键重名", k))
		}
	}
	return errs
}

// ---------- 资源：官方原文 ----------

// prompt 是资源 agy.prompt 解析好的样子。资源是 JSON 对象（scripts/agy-prompt.py 生成）：
//
//	system          systemInstruction 的原文，{{workspace}}、{{home}}、{{conversation_id}} 是随会话变的值
//	metadata        ADDITIONAL_METADATA 里的一句，{{time}} 是本地时间（RFC 3339）
//	settings_change USER_SETTINGS_CHANGE 里的一段，{{model}} 是模型的显示名
//	system_message  -p 新回合的重启消息（整条用户消息），{{timestamp}} 是 UTC 时间（RFC 3339）
//	title           起标题请求的 systemInstruction
//	workspace、home 客户端没给工作目录时用的值（中性的值，不是录样本那台机器的）
type prompt struct {
	system, metadata, settings, restart tmpl
	title                               []byte // JSON 转义好的文字（不带引号）
	workspace, home                     string
}

// tmpl 是带占位的文字：lits 和 holes 交替，lits 比 holes 多一个；lits 已经按 JSON 转义（不带引号）。
type tmpl struct {
	lits  [][]byte
	holes []string
	size  int
}

// 占位的名字。
const (
	holeWorkspace = "workspace"
	holeHome      = "home"
	holeConv      = "conversation_id"
	holeTime      = "time"
	holeModel     = "model"
	holeTimestamp = "timestamp"
)

func parseTmpl(field, s string, allowed ...string) (tmpl, error) {
	var t tmpl
	for {
		i := strings.Index(s, "{{")
		if i < 0 {
			break
		}
		j := strings.Index(s[i:], "}}")
		if j < 0 {
			return t, fmt.Errorf("%s：{{ 没有配对的 }}", field)
		}
		name := s[i+2 : i+j]
		ok := false
		for _, a := range allowed {
			ok = ok || a == name
		}
		if !ok {
			return t, fmt.Errorf("%s：占位 {{%s}} 不认识", field, name)
		}
		t.lits = append(t.lits, jsonw.AppendEscaped(nil, s[:i]))
		t.holes = append(t.holes, name)
		s = s[i+j+2:]
	}
	t.lits = append(t.lits, jsonw.AppendEscaped(nil, s))
	for _, l := range t.lits {
		t.size += len(l)
	}
	return t, nil
}

// append 写转义好的文字（不带引号），占位换成 vals 里的值（转义）。
func (t *tmpl) append(dst []byte, vals map[string]string) []byte {
	for i, l := range t.lits {
		dst = append(dst, l...)
		if i < len(t.holes) {
			dst = jsonw.AppendEscaped(dst, vals[t.holes[i]])
		}
	}
	return dst
}

// promptRaw 是原文各段（资源 JSON 的键）。
type promptRaw struct {
	System        string `json:"system"`
	Metadata      string `json:"metadata"`
	Settings      string `json:"settings_change"`
	SystemMessage string `json:"system_message"`
	Title         string `json:"title"`
	Workspace     string `json:"workspace"`
	Home          string `json:"home"`
}

// readPrompt 读资源 agy.prompt：每段都要有。
func readPrompt(b []byte) (*promptRaw, error) {
	var raw promptRaw
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("要是 JSON 对象：%w", err)
	}
	for k, v := range raw.fields() {
		if v == "" {
			return nil, fmt.Errorf("缺 %s", k)
		}
	}
	return &raw, nil
}

func (r *promptRaw) fields() map[string]string {
	return map[string]string{"system": r.System, "metadata": r.Metadata, "settings_change": r.Settings,
		"system_message": r.SystemMessage, "title": r.Title, "workspace": r.Workspace, "home": r.Home}
}

// parse 把 t 叠在资源原文 base 上（t 写了的段盖 base 的），解析占位。base 为零值时只查 t 写了的段。
func (t *PromptText) parse(base promptRaw) (*prompt, error) {
	or := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	r := promptRaw{System: or(t.System, base.System), Metadata: or(t.Metadata, base.Metadata),
		Settings: or(t.SettingsChange, base.Settings), SystemMessage: or(t.SystemMessage, base.SystemMessage),
		Title: or(t.Title, base.Title), Workspace: or(t.Workspace, base.Workspace), Home: or(t.Home, base.Home)}
	p := &prompt{title: jsonw.AppendEscaped(nil, r.Title), workspace: r.Workspace, home: r.Home}
	var errs []error
	var err error
	p.system, err = parseTmpl("system", r.System, holeWorkspace, holeHome, holeConv)
	errs = append(errs, err)
	p.metadata, err = parseTmpl("metadata", r.Metadata, holeTime)
	errs = append(errs, err)
	p.settings, err = parseTmpl("settings_change", r.Settings, holeModel)
	errs = append(errs, err)
	p.restart, err = parseTmpl("system_message", r.SystemMessage, holeTimestamp)
	errs = append(errs, err)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return p, nil
}

// ---------- 编号 ----------

// agyIDs 是一段对话的编号。官方 agy 是随机生成、存在本机的对话里；网关没有对话存储，从会话种子（llm/session 的上游会话值：
// 调用方、入口、粘性键、节点）派生，同一段对话每轮相同。没有粘性键时用第一条用户消息的文字和节点当种子（照 sub2api
// generateStableSessionID 按第一条用户消息定会话的做法）。
type agyIDs struct {
	seed    string
	session string // sessionId
	cascade string // 对话编号（cascade_id、root_cascade_id、系统提示里的 Conversation ID）
	traj    string // 轨迹编号
}

func newIDs(seed string) agyIDs {
	return agyIDs{seed: seed, session: sessionNum(seed), cascade: uuidOf(seed, "cascade"), traj: uuidOf(seed, "trajectory")}
}

// uuidOf 是从种子派生的 UUID（第 4 版的写法：版本位 4、变体位 10）。
func uuidOf(seed, what string) string {
	h := sha256.Sum256([]byte(seed + "\x00" + what))
	h[6] = h[6]&0x0f | 0x40
	h[8] = h[8]&0x3f | 0x80
	x := hex.EncodeToString(h[:16])
	return x[:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:32]
}

// sessionNum 是 sessionId：种子哈希的前 8 字节当有符号 64 位整数（样本里正负都有）。
func sessionNum(seed string) string {
	h := sha256.Sum256([]byte(seed + "\x00session"))
	var v uint64
	for _, c := range h[:8] {
		v = v<<8 | uint64(c)
	}
	return strconv.FormatInt(int64(v), 10) //nolint:gosec // 有意按位当有符号数
}

// ---------- 会话状态：每个回合的时刻 ----------

// agyState 是记在核心会话状态（core.Session）里的东西：每个用户回合第一次到网关的时刻（Unix 秒）和这个回合文字的摘要。
// 下一个请求的历史里同一个回合（摘要相同）照旧写这个时刻；对不上的回合起用这次的时刻。
type agyState struct {
	T []int64  `json:"t"`
	H []uint64 `json:"h"`
}

func parseState(b []byte) agyState {
	var s agyState
	if json.Unmarshal(b, &s) != nil || len(s.T) != len(s.H) {
		return agyState{}
	}
	return s
}

// turnDigest 是一个用户回合的文字的摘要（FNV-1a 64 位；只用来认“是不是同一个回合”）。
func turnDigest(m *ir.Message) uint64 {
	h := uint64(14695981039346656037)
	for _, b := range m.Blocks {
		if b.Kind != ir.KindText {
			continue
		}
		for _, c := range []byte(b.Text.String()) {
			h = (h ^ uint64(c)) * 1099511628211
		}
		h *= 1099511628211 // 段与段之间算一个 0 字节
	}
	return h
}

// turnTimes 给每个用户回合定时刻：和记下的对得上的用记下的，从第一个对不上的起用 now。返回时刻和新状态。
func turnTimes(prev agyState, digests []uint64, now time.Time) ([]time.Time, agyState) {
	out := make([]time.Time, len(digests))
	st := agyState{T: make([]int64, len(digests)), H: digests}
	same := true
	for i, d := range digests {
		same = same && i < len(prev.H) && prev.H[i] == d
		t := now.Unix()
		if same {
			t = prev.T[i]
		}
		st.T[i] = t
		out[i] = time.Unix(t, 0)
	}
	return out, st
}

// modelSuffixes 是档位后缀，长的在前（-xhigh 也以 high 结尾，先试长的）。
var modelSuffixes = []string{"-minimal", "-xhigh", "-medium", "-high", "-low"}

// BaseModels 是清单里的模型名能拆出的 base 名（agy 网关发 base + reasoning_effort 时路由用）：
// 只在模型目录里有这个带档位的全名时拆；同一个 base 只回一次。
func (o *Options) BaseModels(listed []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range listed {
		if _, ok := o.Agy.Models[m]; !ok {
			continue
		}
		for _, suffix := range modelSuffixes {
			if base, ok := strings.CutSuffix(m, suffix); ok {
				if !seen[base] {
					seen[base] = true
					out = append(out, base)
				}
				break
			}
		}
	}
	return out
}

// AgyRouteTarget 把 agy 网关的 base 模型名 + reasoning_effort 合成模型目录里的完整名（例 gemini-4-neon + high →
// gemini-4-neon-high）；目录里没有这个档位时 ok 是假。路由阶段用它把请求先路由到支持目标档位的号
// （app 的 routeKeys）；reasoning_effort 为 none/空时不合名。
func (o *Options) AgyRouteTarget(model, effort string) (string, bool) {
	e := strings.ToLower(strings.TrimSpace(effort))
	if model == "" || e == "" || e == "none" {
		return "", false
	}
	if _, in := o.Agy.Models[model]; in {
		return "", false
	}
	target := model + "-" + e
	if _, ok := o.Agy.Models[target]; !ok {
		return "", false
	}
	return target, true
}
