package claude_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
)

// 从 sub2api responses_to_anthropic_tools_test.go 搬来的场景：
// Responses 客户端（例如 Codex）的工具定义转成 Claude 请求时，普通 schema 原样保留；
// 缺 parameters 的补空 object；根层 oneOf/anyOf/allOf 摊平，嵌套层联合保留。
// tool_choice 和 parallel_tool_calls 转成 Claude 的 tool_choice/disable_parallel_tool_use，并在没有工具时去掉孤立字段。

func responsesReqToClaudeMap(t *testing.T, body string) map[string]json.RawMessage {
	t.Helper()
	m, _ := responsesReqToClaudeWithDrops(t, body)
	return m
}

func responsesReqToClaudeWithDrops(t *testing.T, body string) (map[string]json.RawMessage, ir.Dropped) {
	t.Helper()
	r, err := (responses.Codec{}).DecodeRequest(jsonv.ParseBody([]byte(body)), nil)
	if err != nil {
		t.Fatal(err)
	}
	out, drops, err := (claude.Codec{}).EncodeRequest(r, claude.EncodeOptions{MaxTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("生成的请求不是 JSON：%v\n%s", err, out)
	}
	return m, drops
}

func testTool(t *testing.T, m map[string]json.RawMessage, i int) map[string]json.RawMessage {
	t.Helper()
	var tools []map[string]json.RawMessage
	if err := json.Unmarshal(m["tools"], &tools); err != nil {
		t.Fatalf("tools 不是数组：%v", err)
	}
	if i >= len(tools) {
		t.Fatalf("tools 只有 %d 个，要第 %d 个", len(tools), i)
	}
	return tools[i]
}

func jsonEq(t *testing.T, got []byte, want string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("不是 JSON：%s：%v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("期望值不是 JSON：%s：%v", want, err)
	}
	ao, _ := json.Marshal(a)
	bo, _ := json.Marshal(b)
	if !bytes.Equal(ao, bo) {
		t.Fatalf("得到 %s\n要   %s", got, want)
	}
}

func TestClaudeToolSchemaNormalization(t *testing.T) {
	for _, c := range []struct {
		name   string
		params string
		want   string // 空表示和输入逐字节相同
	}{
		{
			name:   "普通对象 schema 原样保留",
			params: `{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`,
		},
		{
			name:   "嵌套联合原样保留",
			params: `{"type":"object","properties":{"value":{"anyOf":[{"type":"string"},{"type":"array","items":{"type":"string"}}]}}}`,
		},
		{
			name:   "省略 properties 的 object schema 原样保留",
			params: `{"type":"object"}`,
		},
		{
			name:   "带 additionalProperties 的 object schema 原样保留",
			params: `{"type":"object","additionalProperties":false}`,
		},
		{
			name:   "properties 是 null 时补空对象",
			params: `{"type":"object","properties":null}`,
			want:   `{"type":"object","properties":{}}`,
		},
		{
			name:   "缺 parameters 补空 object",
			params: ``,
			want:   `{"type":"object","properties":{}}`,
		},
		{
			name:   "空 schema 补空 object",
			params: `{}`,
			want:   `{"type":"object","properties":{}}`,
		},
		{
			name: "根层 oneOf 摊平对象分支",
			params: `{
				"oneOf": [
					{"type":"object","properties":{"id":{"type":"string"}}},
					{"anyOf":[{"type":"object"},{"type":"object","properties":{}}]}
				]
			}`,
			want: `{"type":"object","properties":{"id":{"type":"string"}}}`,
		},
		{
			name: "anyOf 合并属性并保留同名约束",
			params: `{
				"anyOf": [
					{"type":"object","properties":{"mode":{"enum":["view"]},"id":{"type":"string"}},"required":["mode","id"]},
					{"type":"object","properties":{"mode":{"enum":["update"]},"prompt":{"type":"string"}},"required":["mode","prompt"]}
				]
			}`,
			want: `{"type":"object","properties":{"id":{"type":"string"},"prompt":{"type":"string"},"mode":{"anyOf":[{"enum":["view"]},{"enum":["update"]}]}},"required":["mode"]}`,
		},
		{
			name: "allOf 的 required 取并集",
			params: `{
				"allOf": [
					{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]},
					{"type":"object","properties":{"encoding":{"type":"string"}},"required":["encoding"]}
				]
			}`,
			want: `{"type":"object","properties":{"path":{"type":"string"},"encoding":{"type":"string"}},"required":["path","encoding"]}`,
		},
		{
			name:   "根层 oneOf 丢掉非对象分支",
			params: `{"oneOf":[{"type":"object","properties":{"path":{"type":"string"}}},{"type":"string"}]}`,
			want:   `{"type":"object","properties":{"path":{"type":"string"}}}`,
		},
		{
			name: "根节点原有 properties 和 required 保留",
			params: `{
				"type":"object",
				"properties":{"shared":{"type":"string"}},
				"required":["shared"],
				"oneOf":[{"type":"object","properties":{"extra":{"type":"integer"}}}]
			}`,
			want: `{"type":"object","properties":{"shared":{"type":"string"},"extra":{"type":"integer"}},"required":["shared"]}`,
		},
		{
			name: "allOf 同名属性用 allOf 合并",
			params: `{
				"allOf": [
					{"type":"object","properties":{"x":{"type":"integer","minimum":1}}},
					{"type":"object","properties":{"x":{"type":"integer","maximum":10}}}
				]
			}`,
			want: `{"type":"object","properties":{"x":{"allOf":[{"type":"integer","minimum":1},{"type":"integer","maximum":10}]}}}`,
		},
		{
			name: "根属性与分支同名属性用 allOf 合并",
			params: `{
				"type":"object",
				"properties":{"x":{"type":"integer","minimum":1}},
				"anyOf":[{"type":"object","properties":{"x":{"type":"integer","maximum":10}}}]
			}`,
			want: `{"type":"object","properties":{"x":{"allOf":[{"type":"integer","minimum":1},{"type":"integer","maximum":10}]}}}`,
		},
		{
			name: "oneOf 和 anyOf 的共同必填字段都保留",
			params: `{
				"oneOf":[
					{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]},
					{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}
				],
				"anyOf":[
					{"type":"object","properties":{"token":{"type":"string"}},"required":["token"]},
					{"type":"object","properties":{"token":{"type":"string"}},"required":["token"]}
				]
			}`,
			want: `{"type":"object","properties":{"id":{"type":"string"},"token":{"type":"string"}},"required":["id","token"]}`,
		},
		{
			name:   "非对象分支不影响对象分支的必填",
			params: `{"oneOf":[{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]},{"type":"string"}]}`,
			want:   `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`,
		},
		{
			name:   "allOf 里只写 required 的分支保留必填",
			params: `{"type":"object","properties":{"path":{"type":"string"}},"allOf":[{"required":["path"]}]}`,
			want:   `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`,
		},
		{
			name:   "anyOf 的只写 required 分支和空分支取交集",
			params: `{"type":"object","properties":{"path":{"type":"string"}},"anyOf":[{"required":["path"]},{}]}`,
			want:   `{"type":"object","properties":{"path":{"type":"string"}}}`,
		},
		{
			name:   "部分分支约束根属性时不能收紧根属性",
			params: `{"type":"object","properties":{"x":{"type":"integer","minimum":1}},"anyOf":[{"type":"object","properties":{"x":{"type":"integer","maximum":10}}},{"type":"object"}]}`,
			want:   `{"type":"object","properties":{"x":{"type":"integer","minimum":1}}}`,
		},
		{
			name:   "纯非对象嵌套联合不当成对象分支",
			params: `{"oneOf":[{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]},{"anyOf":[{"type":"string"},{"type":"number"}]}]}`,
			want:   `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`,
		},
		{
			name:   "带 properties 的纯非对象嵌套联合仍不算对象分支",
			params: `{"anyOf":[{"type":"object","required":["path"]},{"properties":{},"anyOf":[{"type":"string"},{"type":"number"}]}]}`,
			want:   `{"type":"object","properties":{},"required":["path"]}`,
		},
		{
			name:   "allOf 的共同约束先于 anyOf 部分分支合并",
			params: `{"anyOf":[{"properties":{"x":{"enum":["A"]}}},{}],"allOf":[{"properties":{"x":{"type":"string"}}}]}`,
			want:   `{"type":"object","properties":{"x":{"type":"string"}}}`,
		},
		{
			name:   "显式 object 分支里的非对象 anyOf 仍不算对象分支",
			params: `{"anyOf":[{"type":"object","required":["path"]},{"type":"object","anyOf":[{"type":"string"},{"type":"number"}]}]}`,
			want:   `{"type":"object","properties":{},"required":["path"]}`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			toolJSON := `{"type":"function","name":"t","parameters":` + c.params + `}`
			if c.params == "" {
				toolJSON = `{"type":"function","name":"t"}`
			}
			body := `{"model":"m","input":"q","tools":[` + toolJSON + `]}`
			tool := testTool(t, responsesReqToClaudeMap(t, body), 0)
			raw := tool["input_schema"]
			if c.want == "" {
				if !bytes.Equal(raw, []byte(c.params)) {
					t.Fatalf("input_schema 被改了：\n得到 %s\n要   %s", raw, c.params)
				}
				return
			}
			if c.params == "" {
				if string(raw) != c.want {
					t.Fatalf("input_schema 是 %s，要 %s", raw, c.want)
				}
				return
			}
			jsonEq(t, raw, c.want)
			var m map[string]json.RawMessage
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			for _, k := range []string{"oneOf", "anyOf", "allOf"} {
				if _, ok := m[k]; ok {
					t.Fatalf("根层还留着 %s：%s", k, raw)
				}
			}
		})
	}
}

func TestClaudeToolChoiceAndParallel(t *testing.T) {
	t.Run("指定工具且禁用并行", func(t *testing.T) {
		body := `{"model":"m","input":"q","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}],"tool_choice":{"type":"function","name":"get_weather"},"parallel_tool_calls":false}`
		m := responsesReqToClaudeMap(t, body)
		jsonEq(t, m["tool_choice"], `{"type":"tool","name":"get_weather","disable_parallel_tool_use":true}`)
	})

	t.Run("没有工具时不写孤立 tool_choice", func(t *testing.T) {
		body := `{"model":"m","input":"q","parallel_tool_calls":false}`
		m := responsesReqToClaudeMap(t, body)
		if _, ok := m["tool_choice"]; ok {
			t.Fatalf("没有工具却写了 tool_choice：%s", m["tool_choice"])
		}
	})

	t.Run("tool_choice none 不带 disable_parallel_tool_use", func(t *testing.T) {
		body := `{"model":"m","input":"q","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}],"tool_choice":"none","parallel_tool_calls":false}`
		m := responsesReqToClaudeMap(t, body)
		jsonEq(t, m["tool_choice"], `{"type":"none"}`)
	})

	t.Run("显式并行 true 写成 false", func(t *testing.T) {
		body := `{"model":"m","input":"q","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}],"parallel_tool_calls":true}`
		m := responsesReqToClaudeMap(t, body)
		jsonEq(t, m["tool_choice"], `{"type":"auto","disable_parallel_tool_use":false}`)
	})
}

func TestClaudeUnsupportedToolsAndChoice(t *testing.T) {
	t.Run("只有不支持的文档搜索工具时不写 tools 和 tool_choice，仍记丢弃", func(t *testing.T) {
		body := `{"model":"m","input":"q","tools":[{"type":"file_search"}],"tool_choice":"required"}`
		m, drops := responsesReqToClaudeWithDrops(t, body)
		if _, ok := m["tools"]; ok {
			t.Fatalf("不该写 tools：%s", m["tools"])
		}
		if _, ok := m["tool_choice"]; ok {
			t.Fatalf("没有工具却写了 tool_choice：%s", m["tool_choice"])
		}
		if len(drops) != 1 || drops[0].Path != "tools[0]" || drops[0].Action != "delete" {
			t.Fatalf("丢弃清单：%+v", drops)
		}
	})

	t.Run("混着不支持的工具有普通工具时记录每次丢弃但只写普通工具", func(t *testing.T) {
		body := `{"model":"m","input":"q","tools":[{"type":"file_search"},{"type":"code_interpreter"},{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}]}`
		m, drops := responsesReqToClaudeWithDrops(t, body)
		if len(m["tools"]) == 0 || string(m["tools"]) == "[]" {
			t.Fatalf("应该写出普通工具：%s", m["tools"])
		}
		var tools []map[string]json.RawMessage
		if err := json.Unmarshal(m["tools"], &tools); err != nil || len(tools) != 1 || string(tools[0]["name"]) != `"f"` {
			t.Fatalf("tools 不对：%s %v", m["tools"], err)
		}
		if len(drops) != 2 || drops[0].Path != "tools[0]" || drops[1].Path != "tools[1]" {
			t.Fatalf("丢弃清单：%+v", drops)
		}
	})

	t.Run("指定工具被过滤时不写悬空 tool_choice", func(t *testing.T) {
		body := `{"model":"m","input":"q","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}],"tool_choice":{"type":"function","name":"gone"}}`
		m := responsesReqToClaudeMap(t, body)
		if _, ok := m["tool_choice"]; ok {
			t.Fatalf("指定工具不存在却写了 tool_choice：%s", m["tool_choice"])
		}
	})
}
