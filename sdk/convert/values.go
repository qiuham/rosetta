package convert

import (
	"io"
	"time"
)

// Caller 是业务包认出的来访身份。
type Caller struct {
	Name  string // 例："alice-laptop"；记录、粘性、会话都用它
	User  string
	Strip []string // 带着调用方密钥的请求头名字，核心不转给转换器，例：["X-Api-Key", "Authorization"]
	// Harness 是业务包认出的客户端（客户端目录里的名字，例 claude_code）；认不出是空串。核心转交给 Record 和 Attempt。
	Harness string
}

// Credential 是一个节点的一版凭据。
type Credential struct {
	Version uint64 // 每换一次加 1
	Header  Header // 例：[{Authorization, "Bearer eyJ…"}]，按名字填进凭据槽
	// Attrs 是随凭据来的节点属性，不是秘密，转换器在 Attempt.NodeAttrs 里看到（同名时盖节点的）。
	// 例：Antigravity 的项目编号，第一次用这个号时由业务包开通得到。
	Attrs Attrs
}

// Attrs 是不透明的键值，转换器能看。
type Attrs map[string]string

// Session 是交还给转换器的会话状态。
type Session struct {
	Data []byte    // 转换器上次给的字节；只读。只留着连接、没记过状态时为 nil
	At   time.Time // 记下的时刻（Config.Now）
	// Held：核心为这条会话在这个节点上留着一条上游 WebSocket 连接，已经借给这次尝试（held.go）。
	// 转换器用它就写 OutRequest.Reuse；不用的话核心放回去。
	Held bool
}

// WholeBody 是整段分帧器：整个回复体算一个事件（非流式回复用）。
func WholeBody(r io.Reader) FrameReader { return &wholeBody{r: r} }

type wholeBody struct {
	r    io.Reader
	done bool
}

func (w *wholeBody) Next() (RawEvent, error) {
	if w.done {
		return RawEvent{}, io.EOF
	}
	w.done = true
	b, err := io.ReadAll(w.r)
	if err != nil {
		return RawEvent{}, err
	}
	return RawEvent{Frame: b}, nil
}
