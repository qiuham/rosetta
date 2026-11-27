package responses

// callID 把超过 64 个字符的调用编号缩短（Responses 接口的 call_id 上限）。照 CPA shortenCodexCallIDIfNeeded：
// 前缀 + "_" + sha256 前 8 字节的十六进制。
func CallID(id string) string {
	if len(id) <= MaxToolName {
		return id
	}
	suffix := "_" + sha8(id)
	return id[:MaxToolName-len(suffix)] + suffix
}
