package ir

import (
	"bytes"
	"fmt"
	"strings"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
)

// Str 是中间格式里的一段文字（docs/host.md 17.3）。
//
// 从请求原文解析来的 Str 引用原文里的 JSON 字符串节点：生成别家格式时直接复制带转义的原始字节，
// 不解码再转义。要看文字时才解码（String），解码结果缓存在节点上。新写的文字用 S 建。
//
// 规矩：
//  1. 零值是空串。Str 是值类型，复制只复制一个指针；不可变，几次尝试、几个 goroutine 共享没问题。
//  2. 比较文字用 Equal 或 String()，不要用 ==（== 比的是指针）。
//  3. 写成 JSON 用 AppendJSON；几段拼成一个 JSON 字符串用 AppendInner。
type Str struct{ n *jsonv.Node }

// S 用一段 Go 字符串建 Str。
func S(s string) Str {
	if s == "" {
		return Str{}
	}
	return Str{jsonv.NewString(s)}
}

// StrOf 引用 doc 树上的一个字符串节点。n 是 nil 或不是字符串时返回零值（空串）：
// 调用方要先查 Kind，种类不对该报错就报错。
func StrOf(n *jsonv.Node) Str {
	if n == nil || n.Kind() != jsonv.KindString {
		return Str{}
	}
	return Str{n}
}

// String 返回文字（已解码转义）。没有转义的原文不复制。
func (s Str) String() string {
	if s.n == nil {
		return ""
	}
	return s.n.Str()
}

// IsEmpty 报告是不是空串。不解码。
func (s Str) IsEmpty() bool {
	if s.n == nil {
		return true
	}
	if r := s.n.Raw(); r != nil {
		// 只有根节点的原文带首尾空白；Str 引用的一般不是根节点，先看最常见的情况。
		if len(r) > 2 && r[0] == '"' && r[len(r)-1] == '"' {
			return false
		}
		return len(bytes.TrimSpace(r)) == 2
	}
	return s.n.Str() == ""
}

// IsZero 同 IsEmpty。encoding/json 的 omitzero 用它。
func (s Str) IsZero() bool { return s.IsEmpty() }

// Equal 报告两段文字是否相同。
func (s Str) Equal(t Str) bool { return s.String() == t.String() }

// Node 返回 doc 节点：引用原文的返回原节点，新写的返回新建的字符串节点。给 JSON 视图用。
func (s Str) Node() *jsonv.Node {
	if s.n == nil {
		return jsonv.NewString("")
	}
	return s.n
}

// AppendJSON 把文字写成 JSON 字符串（带引号）追加到 dst。引用原文的、原文干净的直接复制原始字节。
func (s Str) AppendJSON(dst []byte) []byte {
	if r := s.lit(); r != nil {
		return append(dst, r...)
	}
	return jsonw.AppendQuoted(dst, s.String())
}

// AppendInner 把转义后的文字追加到 dst，不加引号。几段文字拼成一个 JSON 字符串时用。
// 例子：'"' + S("Error: ").AppendInner + 原文.AppendInner + '"'。
func (s Str) AppendInner(dst []byte) []byte {
	if r := s.lit(); r != nil {
		return append(dst, r[1:len(r)-1]...)
	}
	return jsonw.AppendEscaped(dst, s.String())
}

// HasPrefix 报告文字是不是以 p 开头。只解码开头一段，不解码整段。
func (s Str) HasPrefix(p string) bool {
	if s.n == nil {
		return p == ""
	}
	head, _ := s.n.StrHead(len(p))
	return strings.HasPrefix(head, p)
}

// Is 报告文字是不是正好是 t。原文比 t 短（解码只会变短）时不解码。
func (s Str) Is(t string) bool {
	if s.n == nil {
		return t == ""
	}
	if r := s.n.Raw(); r != nil && len(r) < len(t)+2 {
		return false
	}
	return s.String() == t
}

// size 估计写成 JSON 的字节数，不解码。
func (s Str) size() int {
	if s.n == nil {
		return 0
	}
	if r := s.n.Raw(); r != nil {
		return len(r)
	}
	return len(s.n.Str()) + 2
}

// lit 返回可以照搬的原文 JSON 字符串字面量（带引号，去掉首尾空白）。
// 新写的、原文不干净的（坏的 UTF-8、落单的代理对转义，见 jsonv.Node.CleanRaw）返回 nil：
// 调用方退回解码再转义，不合法的地方换成 U+FFFD，和改前 encoding/json 的结果一样（docs/host.md 17.8）。
func (s Str) lit() []byte {
	if s.n == nil {
		return nil
	}
	r := s.n.CleanRaw()
	if len(r) < 2 {
		return nil
	}
	return r
}

// MarshalJSON 给 encoding/json 用（ir.Marshal、测试）。热路径用 AppendJSON。
func (s Str) MarshalJSON() ([]byte, error) { return s.AppendJSON(nil), nil }

// UnmarshalJSON 给 encoding/json 用（ir.Unmarshal、测试）。b 会被复制：解码器的缓冲区会复用。
func (s *Str) UnmarshalJSON(b []byte) error {
	n, err := jsonv.Parse(append([]byte(nil), b...))
	if err != nil {
		return err
	}
	if n.Kind() == jsonv.KindNull {
		*s = Str{}
		return nil
	}
	if n.Kind() != jsonv.KindString {
		return fmt.Errorf("应该是字符串，实际是 %s", n.Kind())
	}
	*s = Str{n}
	return nil
}
