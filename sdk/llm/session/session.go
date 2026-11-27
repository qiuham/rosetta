// Package session 算会话值（设计稿 8.1 的 llm/session）。
package session

import (
	"crypto/sha256"
	"encoding/hex"
)

// Key 是会话键：调用方、入口格式、客户端给的会话标识拼起来散列。不同调用方用同一个会话标识，会话键也不同。
// 会话标识为空时返回空串。照以前 pipeline 的 call.session。
func Key(caller, entry, sticky string) string {
	if sticky == "" {
		return ""
	}
	return hash32(caller + ":" + entry + ":" + sticky)
}

// Upstream 是发给上游的会话值：会话键加节点编号再算一次，不同节点的缓存不串。会话键为空时返回空串。
func Upstream(key, node string) string {
	if key == "" {
		return ""
	}
	return hash32(key + ":" + node)
}

// hash32 是 sha256 的前 32 个十六进制字符。
func hash32(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}
