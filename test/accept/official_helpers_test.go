package accept_test

// 照官方 Codex 组装的请求体（第 2 步）：工具在 input 第一项 additional_tools，系统提示是一条 developer 消息，
// 各项带 id 和 internal_chat_message_metadata_passthrough。

// officialSystem 是请求体里的系统提示（基本指令那条 developer 消息的文字）；没有时返回 nil。
func officialSystem(m map[string]any) any {
	for _, it := range m["input"].([]any) {
		x := it.(map[string]any)
		if x["type"] == "message" && x["role"] == "developer" {
			return x["content"].([]any)[0].(map[string]any)["text"]
		}
	}
	return nil
}

// officialTools 是请求体里的函数工具（additional_tools 的 functions 命名空间）。
func officialTools(m map[string]any) []any {
	in := m["input"].([]any)
	if len(in) == 0 || in[0].(map[string]any)["type"] != "additional_tools" {
		return nil
	}
	return in[0].(map[string]any)["tools"].([]any)[0].(map[string]any)["tools"].([]any)
}

// officialItems 是对话项（去掉 additional_tools、基本指令），每项去掉 id 和元数据（编号、时刻按会话算，测别的东西时不看）。
func officialItems(m map[string]any) []any {
	var out []any
	for _, it := range m["input"].([]any) {
		x := it.(map[string]any)
		if x["type"] == "additional_tools" || x["type"] == "message" && x["role"] == "developer" {
			continue
		}
		c := map[string]any{}
		for k, v := range x {
			if k != "id" && k != "internal_chat_message_metadata_passthrough" {
				c[k] = v
			}
		}
		out = append(out, c)
	}
	return out
}
