package ir

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"rosetta/sdk/llm"
)

// SigPrefix 是 rosetta 打包签名的开头。值的样子：rs1.<格式名>.<base64url(JSON)>，
// base64 用 URL 字母表、不补 =。例子：rs1.responses.eyJleHQiOnsiaWQiOiJyc18xIn0sIm1vZGVsIjoiZ3B0LTUifQ。
const SigPrefix = "rs1."

// SigPack 是打包进签名的内容（docs/host.md 第八节）。
type SigPack struct {
	Ext   map[string]json.RawMessage `json:"ext"`            // 别家 Known 里的签名字段，例如 encrypted_content、id
	Model string                     `json:"model"`          // 产生签名的模型
	Dir   string                     `json:"dir,omitempty"`  // 只有签名的块才有：prev 或 next
	Kind  string                     `json:"kind,omitempty"` // 只有签名的块才有：目标块的种类
}

// PackSig 把别家的签名打包成一个字符串，写给客户端原样带回的地方。
func PackSig(f llm.Format, p SigPack) (string, error) {
	if f == "" || strings.Contains(string(f), ".") {
		return "", fmt.Errorf("格式名 %q 不能为空、不能含点", f)
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return SigPrefix + string(f) + "." + base64.RawURLEncoding.EncodeToString(b), nil
}

// ErrNotPacked 表示签名不是 rosetta 打包的（不以 rs1. 开头），例如真的 Claude 签名。
var ErrNotPacked = errors.New("不是 rs1 签名")

// UnpackSig 拆开 PackSig 打的包。不以 rs1. 开头返回 ErrNotPacked；开头对但内容坏了返回别的错误。
func UnpackSig(s string) (llm.Format, SigPack, error) {
	var p SigPack
	rest, ok := strings.CutPrefix(s, SigPrefix)
	if !ok {
		return "", p, ErrNotPacked
	}
	f, enc, ok := strings.Cut(rest, ".")
	if !ok || f == "" {
		return "", p, errors.New("rs1 签名缺格式名")
	}
	b, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return "", p, fmt.Errorf("rs1 签名的 base64 坏了：%w", err)
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return "", p, fmt.Errorf("rs1 签名的 JSON 坏了：%w", err)
	}
	return llm.Format(f), p, nil
}

// AcctTag 是写进签名的账号标记：sha256("rosetta-acct:" + 账号名) 的前 16 个十六进制字符。
// 签名会交给客户端，所以不写账号名原文。账号名为空时返回空串。
// 上游格式包在签名里写它，下一轮生成请求时比对：换了账号就丢掉或换掉签名（docs/host.md 第八节）。
func AcctTag(name string) string {
	if name == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("rosetta-acct:" + name))
	return hex.EncodeToString(sum[:8])
}
