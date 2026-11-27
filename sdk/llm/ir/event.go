package ir

import "rosetta/sdk/sse"

// EventKind 是中间格式流事件的种类，照 Claude 的“块开始 / 增量 / 结束”结构。
type EventKind string

// 事件种类。
const (
	EvMessageStart EventKind = "message_start" // Message 有值
	EvBlockStart   EventKind = "block_start"   // Block 有值：种类、工具编号和名字、Phase、Ext
	EvBlockDelta   EventKind = "block_delta"   // Delta 有值
	EvBlockStop    EventKind = "block_stop"
	EvMessageDelta EventKind = "message_delta" // Stop、StopSeq、Usage
	EvMessageStop  EventKind = "message_stop"  // 结束事件；见过它流才算完整
	EvError        EventKind = "error"         // Err 有值
	EvPing         EventKind = "ping"
	EvRaw          EventKind = "raw" // 只带原事件，中间格式字段都没有
)

// Event 是一个中间格式流事件。
type Event struct {
	Kind    EventKind
	Index   int          // 中间格式自己的块序号，按块开始的顺序从 0 数；同一时刻只开一个块
	Message *MessageInfo // MessageStart
	Block   *Block       // BlockStart
	Delta   Delta        // BlockDelta
	Stop    StopReason   // MessageDelta
	StopSeq string       // Stop=stop_sequence 时命中的停止词
	Usage   *Usage       // MessageDelta；也可以挂在别的事件上，pipeline 取最后一次
	Err     *ErrorInfo   // Error
	Raw     *sse.Event   // 上游原事件（response_raw 改过的）；入口格式和上游格式相同时才用
}

// MessageInfo 是消息开始时的信息。
type MessageInfo struct {
	ID      string // 例如 resp_abc → 入口格式包按自己的规矩写；上游没给时 pipeline 填请求编号
	Model   string
	Created int64 // 回复创建的时刻（Unix 秒）；上游没给时 pipeline 填收到请求的时刻。格式包不读时钟
}

// Delta 是块增量。一次只有一个字段有值。
type Delta struct {
	Text     string // text 块
	Thinking string // thinking 块的文字
	ArgsJSON string // tool_use 块的参数片段
	Ext      Ext    // 签名增量：例如 Ext[responses].Known{encrypted_content, id}，Model 填上
}

// StopReason 是停止原因。
type StopReason string

// 停止原因，对照表见设计稿 9.4。
const (
	StopEndTurn         StopReason = "end_turn"
	StopToolUse         StopReason = "tool_use"
	StopMaxTokens       StopReason = "max_tokens"
	StopSequence        StopReason = "stop_sequence"
	StopPauseTurn       StopReason = "pause_turn"
	StopRefusal         StopReason = "refusal"
	StopContextExceeded StopReason = "context_exceeded"
	StopOther           StopReason = "other"
)

// Usage 是用量，各家都换算成这个口径。
type Usage struct {
	Input      int // 不含缓存读写的输入 token
	CacheRead  int
	CacheWrite int
	Output     int // 含推理 token
	Reasoning  int // Output 里推理的部分
}

// HasContent 说明这批事件里有没有内容块开始（文字、思考、工具调用）。
// relay 用它决定什么时候开始往客户端写：第一个内容块到了才写。
func HasContent(evs []Event) bool {
	for _, e := range evs {
		if e.Kind == EvBlockStart {
			return true
		}
	}
	return false
}
