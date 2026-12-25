// Package ir 是中间格式：rosetta 内部统一的请求和流事件结构。
//
// 规矩（详见 docs/host.md 第四节）：
//  1. 只放各家都有、意思也相同的东西；只有一家有的放进 Ext。
//  2. json.RawMessage 和 Str 的值一律当不可变用：要改就换一个新值。Clone 共享它们。
//     大块内容引用客户端请求的原始字节（docs/host.md 17.3）：文字、图片数据是 Str，
//     工具 schema、工具参数、附加信息的值是原文切出来的 json.RawMessage。
//     这些 json.RawMessage（Tool.Schema、ToolUse.Input、OutputFormat、ExtData.Known、ExtData.Unknown 的值、
//     SigPayload.Ext 的值）必须是合法的 JSON：规则阶段的视图用 jsonv.Lazy 包它们，规则第一次读到里面时才解析，
//     不合法会 panic。来源只能是：校验过的树上切出的 Raw()、Encode 的结果、encoding/json 解出或写出的值。
//  3. 请求能写成 JSON（Marshal）给 request、upstream 两个规则阶段改，改完再读回（Unmarshal）。
//     JSON 的键名就是下面结构的 json 标签。
package ir

import (
	"encoding/json"

	"rosetta/sdk/llm"
)

// Request 是一个请求的中间格式。
type Request struct {
	Model         string          `json:"model"`
	System        []Block         `json:"system,omitempty"` // 系统提示，一段一个 text 块
	Messages      []Message       `json:"messages"`
	Tools         []Tool          `json:"tools,omitempty"`
	ToolChoice    ToolChoice      `json:"tool_choice,omitzero"`
	ParallelTools *bool           `json:"parallel_tools,omitempty"` // nil 表示客户端没写
	OutputFormat  json.RawMessage `json:"output_format,omitempty"`  // 结构化输出的 JSON schema
	Thinking      Thinking        `json:"thinking,omitzero"`
	MaxTokens     int             `json:"max_tokens,omitempty"` // 0 表示客户端没写
	Sampling      Sampling        `json:"sampling,omitzero"`
	Stream        bool            `json:"stream,omitempty"` // 客户端要不要流式

	// 会话标识，见 docs/host.md 6.3。
	SessionCands    map[string]string `json:"session_cands,omitempty"`    // 入口格式包读出的全部候选，带名字
	SessionID       string            `json:"session_id,omitempty"`       // pipeline 按配置顺序取的原始会话标识
	UpstreamSession string            `json:"upstream_session,omitempty"` // 每次尝试由 pipeline 填：sha256(会话键:账号)前 32 个十六进制字符
	Account         string            `json:"account,omitempty"`          // 每次尝试由 pipeline 填：账号名。格式包只用它给签名打账号标记，不写进上游请求

	// ToolNames：发给上游的工具名 → 客户端的原名。上游编码缩短名字时写，DecodeStream 读。
	ToolNames map[string]string `json:"tool_names,omitempty"`

	Ext Ext `json:"ext,omitempty"`
}

// Role 是消息的角色。
type Role string

// 三种角色。system 只用于对话中途的系统消息。
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleSystem    Role = "system"
)

// Message 是一条消息。
type Message struct {
	Role   Role    `json:"role"`
	Blocks []Block `json:"blocks"`
	Ext    Ext     `json:"ext,omitempty"`
}

// BlockKind 是内容块的种类。
type BlockKind string

// 本步的块种类。网页搜索的两种块（server_tool_use、web_search_result）以后加。
const (
	KindText       BlockKind = "text"
	KindThinking   BlockKind = "thinking"
	KindImage      BlockKind = "image"
	KindDocument   BlockKind = "document"
	KindToolUse    BlockKind = "tool_use"
	KindToolResult BlockKind = "tool_result"
	KindOpaque     BlockKind = "opaque" // 中间格式不懂、原样保管的块；全部内容在 Ext[原格式]
)

// Block 是一个内容块。按 Kind 只用其中几个字段。
type Block struct {
	Kind       BlockKind   `json:"kind"`
	Text       Str         `json:"text,omitzero"`   // text、thinking；thinking 可以为空
	Phase      string      `json:"phase,omitempty"` // 只对 text：""，或 codex 的 phase（commentary 中间解说、final_answer 最终回答）
	Media      *Media      `json:"media,omitempty"` // image、document
	ToolUse    *ToolUse    `json:"tool_use,omitempty"`
	ToolResult *ToolResult `json:"tool_result,omitempty"`
	Ext        Ext         `json:"ext,omitempty"` // 例子：Ext[claude].Known["cache_control"]、Ext[responses].Known["encrypted_content"]
}

// Media 是图片或文件。Data、URL、FileID 三选一。
type Media struct {
	MediaType string `json:"media_type,omitempty"` // 例如 image/png、application/pdf
	Data      Str    `json:"data,omitzero"`        // base64；引用原文，可能很大
	URL       string `json:"url,omitempty"`
	FileID    string `json:"file_id,omitempty"`
}

// ToolUse 是一次工具调用。Input 是完整的参数 JSON（对象）。
type ToolUse struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input,omitempty"`
}

// ToolResult 是工具调用的结果。Content 里只有 text、image、document 块。
type ToolResult struct {
	ToolUseID string  `json:"tool_use_id"`
	Content   []Block `json:"content,omitempty"`
	IsError   bool    `json:"is_error,omitempty"`
}

// ToolKind 是工具的种类。
type ToolKind string

// 工具种类。web_search 本步不转换：上游编码遇到就报错（docs/host.md 9.2）。
const (
	ToolFunction  ToolKind = "function"
	ToolWebSearch ToolKind = "web_search"
	ToolOpaque    ToolKind = "opaque"
)

// Tool 是一个工具定义。
type Tool struct {
	Kind        ToolKind        `json:"kind"`
	Name        string          `json:"name"`
	Description Str             `json:"description,omitzero"`
	Schema      json.RawMessage `json:"schema,omitempty"`
	Ext         Ext             `json:"ext,omitempty"`
}

// ToolChoice 是工具选择。Mode 为空表示客户端没写。
type ToolChoice struct {
	Mode string `json:"mode,omitempty"` // auto、any、none、tool
	Name string `json:"name,omitempty"` // Mode=tool 时：指定的工具名
}

// ThinkMode 是思考模式。
type ThinkMode string

// 思考模式。空串表示客户端没写。
const (
	ThinkOff      ThinkMode = "off"
	ThinkBudget   ThinkMode = "budget"
	ThinkAdaptive ThinkMode = "adaptive"
)

// Effort 是思考档位：minimal、low、medium、high、xhigh、max。
type Effort string

// Thinking 是思考参数，换算表见设计稿 9.6。
type Thinking struct {
	Mode   ThinkMode `json:"mode,omitempty"`
	Budget int       `json:"budget,omitempty"` // Mode=budget：token 预算；-1 表示上游自己定（只由规则设）
	Effort Effort    `json:"effort,omitempty"` // Mode=adaptive 时的档位
}

// Sampling 是采样参数。nil 表示客户端没写。
type Sampling struct {
	Temperature *float64 `json:"temperature,omitempty"`
	TopP        *float64 `json:"top_p,omitempty"`
	Stop        []string `json:"stop,omitempty"`
}

// Ext 是附加信息：按格式名存只有那种格式懂的字段。
type Ext map[llm.Format]ExtData

// ExtData 是一种格式的附加信息。
type ExtData struct {
	Known   map[string]json.RawMessage `json:"known,omitempty"`   // 本格式懂、中间格式没有的字段；嵌套用点号路径，例如 reasoning.summary
	Unknown map[string]json.RawMessage `json:"unknown,omitempty"` // 解析时不认识的字段
	Shape   map[string]string          `json:"shape,omitempty"`   // 写法信息，例如 content=string、item_start=1
	Model   string                     `json:"model,omitempty"`   // 产生这些附加信息的模型；只对上游回来的签名有用
}

// Dropped 是丢弃清单：生成上游请求时去掉或改写的内容，逐条列出。
type Dropped []Drop

// Drop 是丢弃清单的一条。
// 例子：{Path: messages[3].blocks[0], Action: delete, What: thinking.signature, Reason: 签名来自别家格式}。
type Drop struct {
	Path   string `json:"path"`
	Action string `json:"action"` // delete、rewrite
	What   string `json:"what"`
	Reason string `json:"reason"`
	// Routine 为真：按设计每个请求都会丢的东西（例如 Claude Code 每次都带的 max_tokens）。
	// pipeline 只记 Debug 日志，不记 Warn。
	Routine bool `json:"routine,omitempty"`
}

// Failure 是流里出现的失败事件（上游回了 200，但流里报错）。
type Failure struct {
	Status int    // 上游格式包推断的状态码，例如 server_is_overloaded 推断成 503
	Body   []byte // 统一包成 {"error":{...}}
}

// ErrType 是中间格式的错误种类，入口格式包按它写自己的错误体。
type ErrType string

// 错误种类。例子：Codex 的 429 交给 Claude 客户端时写成 rate_limit_error。
const (
	ErrInvalidRequest ErrType = "invalid_request"
	ErrAuth           ErrType = "authentication"
	ErrPermission     ErrType = "permission"
	ErrNotFound       ErrType = "not_found"
	ErrTooLarge       ErrType = "request_too_large"
	ErrRateLimit      ErrType = "rate_limit"
	ErrOverloaded     ErrType = "overloaded"
	ErrTimeout        ErrType = "timeout"
	ErrAPI            ErrType = "api_error"
)

// ErrorInfo 是交给入口格式包写错误体的信息。
type ErrorInfo struct {
	Status  int
	Type    ErrType
	Code    string // 客户端错误体里更具体的 wire code（可选）；空时用格式自己的默认值
	Message string
}
