package claude_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// 这几个场景从 sub2api apicompat/responses_to_anthropic_tool_pairing_test.go 搬来：
// Responses 历史里 developer 夹在 function_call 和 output 之间、parallel 调用只回了一个、孤立的 output、
// 末尾没有回答的调用，转成 Claude 请求都要满足 Anthropic 的工具配对和角色交替要求。

type testClaudeReq struct {
	System   json.RawMessage `json:"system"`
	Messages []testClaudeMsg `json:"messages"`
}

type testClaudeMsg struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type testClaudeBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"`
	Text      string          `json:"text"`
	Content   json.RawMessage `json:"content"`
	Source    *struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	} `json:"source"`
}

func contentBlocks(t *testing.T, raw json.RawMessage) []testClaudeBlock {
	t.Helper()
	var blocks []testClaudeBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		return blocks
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("content 既不是数组也不是字符串：%s", raw)
	}
	return []testClaudeBlock{{Type: "text", Text: s}}
}

func hasToolUse(blocks []testClaudeBlock, id string) bool {
	for _, b := range blocks {
		if b.Type == "tool_use" && b.ID == id {
			return true
		}
	}
	return false
}

func hasToolResult(blocks []testClaudeBlock, id string) bool {
	for _, b := range blocks {
		if b.Type == "tool_result" && b.ToolUseID == id {
			return true
		}
	}
	return false
}

func toolResultText(t *testing.T, b testClaudeBlock) string {
	t.Helper()
	if len(b.Content) == 0 {
		return ""
	}
	var blocks []testClaudeBlock
	if err := json.Unmarshal(b.Content, &blocks); err == nil {
		var sb strings.Builder
		for _, x := range blocks {
			sb.WriteString(x.Text)
		}
		return sb.String()
	}
	var s string
	if err := json.Unmarshal(b.Content, &s); err != nil {
		t.Fatalf("tool_result content：%s", b.Content)
	}
	return s
}

func convertResponsesToClaude(t *testing.T, input string) testClaudeReq {
	t.Helper()
	body := `{"model":"claude-opus-4-6","input":` + input + `}`
	r, err := (responses.Codec{}).DecodeRequest(jsonv.ParseBody([]byte(body)), nil)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	var req testClaudeReq
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("生成的请求不是 JSON：%v\n%s", err, out)
	}
	for i, m := range req.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			t.Fatalf("messages[%d] 的角色是 %q", i, m.Role)
		}
		if i > 0 && req.Messages[i-1].Role == m.Role {
			t.Fatalf("messages[%d] 和前一条同为 %s", i, m.Role)
		}
		blocks := contentBlocks(t, m.Content)
		if len(blocks) == 0 {
			t.Fatalf("messages[%d] 的 content 是空的", i)
		}
		seenUse := map[string]bool{}
		seenResult := map[string]bool{}
		sawNonResult := false
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				if i == 0 {
					t.Fatalf("tool_result %s 前面没有消息", b.ToolUseID)
				}
				if b.ToolUseID == "" || seenResult[b.ToolUseID] {
					t.Fatalf("messages[%d] 的 tool_result 编号为空或重复：%q", i, b.ToolUseID)
				}
				seenResult[b.ToolUseID] = true
				if !hasToolUse(contentBlocks(t, req.Messages[i-1].Content), b.ToolUseID) {
					t.Fatalf("tool_result %s 的前一条消息里没有对应的 tool_use", b.ToolUseID)
				}
				if sawNonResult {
					t.Fatalf("messages[%d] 的 tool_result %s 排在普通内容后面", i, b.ToolUseID)
				}
			case "tool_use":
				if b.ID == "" || seenUse[b.ID] {
					t.Fatalf("messages[%d] 的 tool_use 编号为空或重复：%q", i, b.ID)
				}
				seenUse[b.ID] = true
				if i+1 >= len(req.Messages) {
					t.Fatalf("tool_use %s 后面没有消息", b.ID)
				}
				if !hasToolResult(contentBlocks(t, req.Messages[i+1].Content), b.ID) {
					t.Fatalf("tool_use %s 的下一条消息里没有对应的 tool_result", b.ID)
				}
			default:
				sawNonResult = true
			}
		}
	}
	return req
}

func encodeResponses(t *testing.T, input string) (testClaudeReq, ir.Dropped) {
	t.Helper()
	body := `{"model":"claude-opus-4-6","input":` + input + `}`
	r, err := (responses.Codec{}).DecodeRequest(jsonv.ParseBody([]byte(body)), nil)
	if err != nil {
		t.Fatal(err)
	}
	out, drops, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	var req testClaudeReq
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("生成的请求不是 JSON：%v\n%s", err, out)
	}
	return req, drops
}

func TestResponsesToClaudeToolPairing(t *testing.T) {
	t.Run("developer 消息夹在调用和结果之间", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"do it"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"Approved command prefix saved"}]},
			{"type":"function_call_output","call_id":"call_A","output":"ok"}
		]`)
		if !strings.Contains(string(req.System), "Approved command prefix saved") {
			t.Errorf("developer 文字没有进 system：%s", req.System)
		}
		for i, m := range req.Messages {
			if hasToolUse(contentBlocks(t, m.Content), "call_A") {
				if i+1 >= len(req.Messages) || !hasToolResult(contentBlocks(t, req.Messages[i+1].Content), "call_A") {
					t.Fatalf("call_A 后面不是它的结果：%s", req.Messages)
				}
			}
		}
	})

	t.Run("parallel 两个都回答", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"features?"}]},
			{"type":"function_call","call_id":"call_c0","name":"exec","arguments":"{}"},
			{"type":"function_call","call_id":"call_c1","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_c0","output":"log"},
			{"type":"function_call_output","call_id":"call_c1","output":"tags"}
		]`)
		sawGrouped := false
		for _, m := range req.Messages {
			blocks := contentBlocks(t, m.Content)
			if hasToolUse(blocks, "call_c0") && hasToolUse(blocks, "call_c1") {
				sawGrouped = true
			}
		}
		if !sawGrouped {
			t.Fatalf("parallel 的两个 tool_use 不在同一条 assistant 消息里：%s", req.Messages)
		}
	})

	t.Run("parallel 一个没回答", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call","call_id":"call_B","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"oa"}
		]`)
		foundA := false
		for _, m := range req.Messages {
			blocks := contentBlocks(t, m.Content)
			if hasToolUse(blocks, "call_A") {
				foundA = true
			}
			if hasToolUse(blocks, "call_B") {
				t.Fatal("没回答的 tool_use call_B 应该丢掉")
			}
		}
		if !foundA {
			t.Fatal("有回答的 tool_use call_A 应该保留")
		}
	})

	t.Run("孤立的 tool_result", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call_output","call_id":"call_ghost","output":"orphan"}
		]`)
		for _, m := range req.Messages {
			if hasToolResult(contentBlocks(t, m.Content), "call_ghost") {
				t.Fatal("没有调用的 tool_result 应该丢掉")
			}
		}
	})

	t.Run("末尾悬空的调用", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"}
		]`)
		for _, m := range req.Messages {
			if hasToolUse(contentBlocks(t, m.Content), "call_A") {
				t.Fatal("没有结果的 tool_use call_A 应该丢掉")
			}
		}
	})

	t.Run("单个调用", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"latest sha?"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{\"cmd\":\"git rev-parse HEAD\"}"},
			{"type":"function_call_output","call_id":"call_A","output":"deadbeef"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"It is deadbeef."}]}
		]`)
		if len(req.Messages) < 4 {
			t.Fatalf("消息不够：%s", req.Messages)
		}
		if req.Messages[0].Role != "user" || !hasToolUse(contentBlocks(t, req.Messages[1].Content), "call_A") ||
			!hasToolResult(contentBlocks(t, req.Messages[2].Content), "call_A") {
			t.Fatalf("配对错了：%s", req.Messages)
		}
	})

	t.Run("parallel 结果逆序返回", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_c0","name":"exec","arguments":"{}"},
			{"type":"function_call","call_id":"call_c1","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_c1","output":"two"},
			{"type":"function_call_output","call_id":"call_c0","output":"one"}
		]`)
		var got []string
		for _, m := range req.Messages {
			for _, b := range contentBlocks(t, m.Content) {
				if b.Type == "tool_result" {
					got = append(got, b.ToolUseID+"="+toolResultText(t, b))
				}
			}
		}
		want := []string{"call_c0=one", "call_c1=two"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("结果顺序：%v，要 %v", got, want)
		}
	})

	t.Run("重复调用编号只保留一个", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"one"},
			{"type":"function_call_output","call_id":"call_A","output":"two"}
		]`)
		var uses, results []string
		for _, m := range req.Messages {
			for _, b := range contentBlocks(t, m.Content) {
				switch b.Type {
				case "tool_use":
					uses = append(uses, b.ID)
				case "tool_result":
					results = append(results, b.ToolUseID+"="+toolResultText(t, b))
				}
			}
		}
		if strings.Join(uses, ",") != "call_A" {
			t.Fatalf("重复的 tool_use：%v", uses)
		}
		if len(results) != 1 || results[0] != "call_A=one" {
			t.Fatalf("工具结果应该只剩第一个：%v", results)
		}
	})

	t.Run("跨轮复用编号各用各的结果", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"one"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"second"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"two"}
		]`)
		var got []string
		for _, m := range req.Messages {
			for _, b := range contentBlocks(t, m.Content) {
				if b.Type == "tool_result" {
					got = append(got, toolResultText(t, b))
				}
			}
		}
		if strings.Join(got, ",") != "one,two" {
			t.Fatalf("两轮的结果：%v", got)
		}
	})

	t.Run("结果早于调用不能配给后面的调用", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"function_call_output","call_id":"call_A","output":"old"},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"}
		]`)
		for _, m := range req.Messages {
			for _, b := range contentBlocks(t, m.Content) {
				if b.Type == "tool_use" || b.Type == "tool_result" {
					t.Fatalf("前面的孤立结果不能配给后面的调用：%s", req.Messages)
				}
			}
		}
	})

	t.Run("developer 夹在两个调用之间", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"notice"}]},
			{"type":"function_call","call_id":"call_B","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"a"},
			{"type":"function_call_output","call_id":"call_B","output":"b"}
		]`)
		if !strings.Contains(string(req.System), "notice") {
			t.Errorf("developer 文字没有进 system：%s", req.System)
		}
		grouped := false
		for _, m := range req.Messages {
			blocks := contentBlocks(t, m.Content)
			if hasToolUse(blocks, "call_A") && hasToolUse(blocks, "call_B") {
				grouped = true
			}
		}
		if !grouped {
			t.Fatalf("移除 developer 后两个调用应在同一条 assistant 消息里：%s", req.Messages)
		}
	})

	t.Run("developer 夹在两个结果之间", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call","call_id":"call_B","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"a"},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"notice"}]},
			{"type":"function_call_output","call_id":"call_B","output":"b"}
		]`)
		if !strings.Contains(string(req.System), "notice") {
			t.Errorf("developer 文字没有进 system：%s", req.System)
		}
	})

	t.Run("普通对话里的中途 developer", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"rule changed"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}
		]`)
		if !strings.Contains(string(req.System), "rule changed") {
			t.Errorf("developer 文字没有进 system：%s", req.System)
		}
	})

	t.Run("思考加悬空调用不留空消息", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"reasoning","summary":[{"type":"summary_text","text":"想"}],"encrypted_content":"opaque"},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"}
		]`)
		for _, m := range req.Messages {
			if len(contentBlocks(t, m.Content)) == 0 {
				t.Fatalf("出现空消息：%s", req.Messages)
			}
		}
	})

	t.Run("工具结果排在用户文字前面", func(t *testing.T) {
		req := convertResponsesToClaude(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"result"},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"extra"}]}
		]`)
		last := contentBlocks(t, req.Messages[len(req.Messages)-1].Content)
		if len(last) != 2 || last[0].Type != "tool_result" || last[1].Type != "text" || last[1].Text != "extra" {
			t.Fatalf("工具结果和文字的顺序：%s", req.Messages[len(req.Messages)-1].Content)
		}
	})

	t.Run("前一轮悬空调用不能抢后一轮的结果", func(t *testing.T) {
		req, _ := encodeResponses(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"second"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"second result"}
		]`)
		uses := 0
		var result string
		for _, m := range req.Messages {
			for _, b := range contentBlocks(t, m.Content) {
				if b.Type == "tool_use" {
					uses++
				}
				if b.Type == "tool_result" {
					result = toolResultText(t, b)
				}
			}
		}
		if uses != 1 || result != "second result" {
			t.Fatalf("后一轮调用和结果应保留：uses=%d result=%q messages=%s", uses, result, req.Messages)
		}
	})

	t.Run("developer 隔开重复调用同轮只留一个", func(t *testing.T) {
		req, _ := encodeResponses(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"notice"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"ok"}
		]`)
		uses := 0
		for _, m := range req.Messages {
			for _, b := range contentBlocks(t, m.Content) {
				if b.Type == "tool_use" {
					uses++
				}
			}
		}
		if uses != 1 {
			t.Fatalf("重复编号应只保留一个：uses=%d messages=%s", uses, req.Messages)
		}
	})

	t.Run("悬空调用和不可写思考的丢弃路径", func(t *testing.T) {
		_, drops := encodeResponses(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"reasoning","summary":[],"encrypted_content":"opaque"}
		]`)
		got := map[string]string{}
		for _, d := range drops {
			got[d.Path] = d.What
		}
		if got["messages[1].blocks[0]"] != "tool_use" || got["messages[1].blocks[1]"] != "thinking.signature" {
			t.Fatalf("丢弃路径：%+v", drops)
		}
	})

	t.Run("system 移走后用原始消息下标", func(t *testing.T) {
		_, drops := encodeResponses(t, `[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"notice"}]},
			{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"working"}]}
		]`)
		found := false
		for _, d := range drops {
			if d.Path == "messages[2].blocks[0]" && d.What == "text.phase" {
				found = true
			}
		}
		if !found {
			t.Fatalf("text.phase 路径应按原始下标：%+v", drops)
		}
	})
}

func TestResponsesToClaudeFunctionOutputContentArray(t *testing.T) {
	req := convertResponsesToClaude(t, `[
		{"type":"function_call","call_id":"call_A","name":"view_image","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_A","output":[
			{"type":"input_text","text":"image loaded"},
			{"type":"input_image","image_url":"data:image/png;base64,YQ=="}
		]}
	]`)
	if len(req.Messages) != 2 {
		t.Fatalf("消息数：%s", req.Messages)
	}
	blocks := contentBlocks(t, req.Messages[1].Content)
	if len(blocks) != 1 || blocks[0].Type != "tool_result" {
		t.Fatalf("第二条应该是 tool_result：%s", req.Messages[1].Content)
	}
	var content []testClaudeBlock
	if err := json.Unmarshal(blocks[0].Content, &content); err != nil {
		t.Fatal(err)
	}
	if len(content) != 2 || content[0].Type != "text" || content[0].Text != "image loaded" {
		t.Fatalf("结果内容：%s", blocks[0].Content)
	}
	if content[1].Type != "image" || content[1].Source == nil ||
		content[1].Source.MediaType != "image/png" || content[1].Source.Data != "YQ==" {
		t.Fatalf("结果里的图片：%s", blocks[0].Content)
	}
}

// 整理后的消息块保留原来的块级附加上下文（例如 cache_control）。
func TestResponsesToClaudeKeepsBlockExt(t *testing.T) {
	r := &ir.Request{Model: "m", Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{{
			Kind: ir.KindText, Text: ir.S("q"),
			Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"cache_control": json.RawMessage(`{"type":"ephemeral"}`)}}},
		}}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{{
			Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "call_A", Name: "exec", Input: json.RawMessage(`{}`)},
		}}},
		{Role: ir.RoleUser, Blocks: []ir.Block{{
			Kind:       ir.KindToolResult,
			ToolResult: &ir.ToolResult{ToolUseID: "call_A", Content: []ir.Block{{Kind: ir.KindText, Text: ir.S("ok")}}},
		}}},
	}}
	out, drops, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	if len(drops) != 0 || !strings.Contains(string(out), `"cache_control":{"type":"ephemeral"}`) {
		t.Fatalf("编码结果或丢弃清单不对：%s %+v", out, drops)
	}
}

// 纯工具结果消息的消息级附加信息跟着结果消息走，不丢。
func TestResponsesToClaudeMovesPureResultMessageExt(t *testing.T) {
	md := json.RawMessage(`{"a":1}`)
	r := &ir.Request{Model: "m", Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("q")}}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{{
			Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "call_A", Name: "exec", Input: json.RawMessage(`{}`)},
		}}},
		{Role: ir.RoleUser, Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"metadata": md}}},
			Blocks: []ir.Block{{
				Kind:       ir.KindToolResult,
				ToolResult: &ir.ToolResult{ToolUseID: "call_A", Content: []ir.Block{{Kind: ir.KindText, Text: ir.S("ok")}}},
			}}},
	}}
	out, drops, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"metadata":{"a":1}`) {
		t.Fatalf("消息级附加信息没保留：%s drops=%+v", out, drops)
	}
}

// 编码不改原请求。
func TestResponsesToClaudeDoesNotMutateRequest(t *testing.T) {
	r, err := (responses.Codec{}).DecodeRequest(jsonv.ParseBody([]byte(`{"model":"m","input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]},
		{"type":"message","role":"developer","content":[{"type":"input_text","text":"notice"}]},
		{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_A","output":"ok"}
	]}`)), nil)
	if err != nil {
		t.Fatal(err)
	}
	before := r.Clone()
	if _, _, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r, before) {
		t.Fatalf("EncodeRequest 改了原请求：\n%+v\n原：%+v", r, before)
	}
}

// 相邻同角色消息合并后，别的格式的消息级附加字段删除记录仍指向原消息。
func TestResponsesToClaudeMergedMessageDropsOtherExtAtOriginal(t *testing.T) {
	r := &ir.Request{Model: "m", Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("q")}}},
		{Role: ir.RoleUser, Ext: ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{"foo": json.RawMessage(`1`)}}},
			Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("extra")}}},
	}}
	_, drops, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range drops {
		if d.Path == "messages[1]" && d.What == "responses.foo" {
			found = true
		}
	}
	if !found {
		t.Fatalf("删除路径应指向原消息第二条：%+v", drops)
	}
}

// 合并后的孤立结果和有效结果各有消息级附加信息时，只搬有效结果那条。
func TestResponsesToClaudeOnlyMovesMatchedResultExt(t *testing.T) {
	r := &ir.Request{Model: "m", Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("q")}}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{{
			Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "A", Name: "exec", Input: json.RawMessage(`{}`)},
		}}},
		{Role: ir.RoleUser, Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"metadata": json.RawMessage(`{"src":"X"}`)}}},
			Blocks: []ir.Block{{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "X"}}}},
		{Role: ir.RoleUser, Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"metadata": json.RawMessage(`{"src":"A"}`)}}},
			Blocks: []ir.Block{{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "A"}}}},
	}}
	out, drops, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"metadata":{"src":"A"}`) || strings.Contains(string(out), `"metadata":{"src":"X"}`) {
		t.Fatalf("只应搬匹配结果的消息级附加信息：%s", out)
	}
	found := false
	for _, d := range drops {
		if d.Path == "messages[2]" && d.What == "claude.metadata" && d.Action == "delete" {
			found = true
		}
	}
	if !found {
		t.Fatalf("孤立结果的消息级附加信息应记丢弃：%+v", drops)
	}
}

// 整条被删掉的消息，Claude 自有消息级附加字段也要记丢弃。
func TestResponsesToClaudeDropsClaudeMessageExtOnRemovedMessage(t *testing.T) {
	r := &ir.Request{Model: "m", Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("q")}}},
		{Role: ir.RoleAssistant, Ext: ir.Ext{llm.FormatClaude: {Unknown: map[string]json.RawMessage{"metadata": json.RawMessage(`{"src":"gone"}`)}}},
			Blocks: []ir.Block{{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "A", Name: "exec", Input: json.RawMessage(`{}`)}}}},
	}}
	out, drops, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `"src":"gone"`) {
		t.Fatalf("被删消息的附加信息不应出现：%s", out)
	}
	found := false
	for _, d := range drops {
		if d.Path == "messages[1]" && d.What == "claude.metadata" && d.Action == "delete" {
			found = true
		}
	}
	if !found {
		t.Fatalf("被删消息的 Claude 自有字段应记丢弃：%+v", drops)
	}
}

// 预合并时，只含不可写块的原始消息，其消息级附加信息不能挂到相邻可写消息上。
func TestResponsesToClaudeUnwritableOriginExtNotKept(t *testing.T) {
	foreign := ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"x"`)}}}
	r := &ir.Request{Model: "m", Messages: []ir.Message{
		{Role: ir.RoleAssistant, Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"metadata": json.RawMessage(`{"src":"A"}`)}}},
			Blocks: []ir.Block{{Kind: ir.KindThinking, Text: ir.S("想"), Ext: foreign}}},
		{Role: ir.RoleAssistant, Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"metadata": json.RawMessage(`{"src":"B"}`)}}},
			Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("ok")}}},
	}}
	out, drops, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"metadata":{"src":"B"}`) || strings.Contains(string(out), `"metadata":{"src":"A"}`) {
		t.Fatalf("应保留可写消息的附加信息 B，不能留 A：%s", out)
	}
	found := false
	for _, d := range drops {
		if d.Path == "messages[0]" && d.What == "claude.metadata" && d.Action == "delete" {
			found = true
		}
	}
	if !found {
		t.Fatalf("不可写消息的附加信息应记删除：%+v", drops)
	}
}
