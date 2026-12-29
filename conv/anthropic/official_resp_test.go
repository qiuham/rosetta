package anthropic_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
)

// 第四关的 Responses 入口：一个 Responses 客户端（标准写法：instructions、input、tools）说同样的对话，anthropic-sub 把它
// 装成 claude -p（cloak），再和样本 p-unset 比。
//
// Responses 客户端表示不了的东西，比之前先从官方请求里去掉（projectResp），不进允许清单：
//  1. role: system 的消息（Claude Code 的环境说明、新加工具的 tool_addition 块，带消息级的 output_config）；
//  2. 消息里各块的 cache_control（Claude Code 自己挪的缓存标记）；
//  3. 延迟加载的占位工具（defer_loading: true 的 DeferredToolPlaceholder）；
//  4. 历史里工具调用块的 caller（服务端给的，Responses 的 function_call 带不回来）。
// 输入只取对话内容：system[2] + 空行 + system[3] 当 instructions（Claude Code 的提示就是这个客户端的系统提示）。

// respConv 是反推 Responses 请求用的、到这个请求为止的完整对话（官方形状，去掉表示不了的以后）。
type respConv struct {
	instructions string
	tools        *jsonv.Node
	msgs         []*jsonv.Node
}

// projectResp 去掉 Responses 客户端表示不了的东西（见文件开头 1–4）。
func projectResp(t *testing.T, body []byte) []byte {
	t.Helper()
	n, err := jsonv.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	ms := n.Get("messages")
	var keep []*jsonv.Node
	for i := range ms.Len() {
		m := ms.Index(i)
		if str(m.Get("role")) == "system" {
			continue
		}
		c := m.Get("content")
		if c.Kind() == jsonv.KindArray {
			vals := make([]*jsonv.Node, c.Len())
			for j := range c.Len() {
				vals[j] = c.Index(j).DelKey("cache_control").DelKey("caller")
			}
			m = m.SetKey("content", jsonv.NewArray(vals))
		}
		keep = append(keep, m)
	}
	n = n.SetKey("messages", jsonv.NewArray(keep))
	if tl := n.Get("tools"); tl != nil {
		var vals []*jsonv.Node
		for i := range tl.Len() {
			if x := tl.Index(i); x.Get("defer_loading") == nil || x.Get("type") != nil {
				vals = append(vals, x)
			}
		}
		n = n.SetKey("tools", jsonv.NewArray(vals))
	}
	return n.Encode(nil)
}

// toResp 反推 Responses 请求：完整对话（Responses 没有服务端会话），推理项带打包的 Claude 签名。
func toResp(t *testing.T, c *respConv, model, effort string, maxTokens int) []byte {
	t.Helper()
	type obj = map[string]any
	var input []obj
	for _, m := range c.msgs {
		role := str(m.Get("role"))
		cont := m.Get("content")
		if cont.Kind() == jsonv.KindString {
			typ := "input_text"
			if role == "assistant" {
				typ = "output_text"
			}
			input = append(input, obj{"type": "message", "role": role, "content": []obj{{"type": typ, "text": cont.Str()}}})
			continue
		}
		input = append(input, respItems(t, role, cont, model)...)
	}
	var tools []obj
	for i := range c.tools.Len() {
		x := c.tools.Index(i)
		if x.Get("type") != nil || x.Get("defer_loading") != nil {
			continue
		}
		tools = append(tools, obj{"type": "function", "name": str(x.Get("name")), "description": str(x.Get("description")),
			"strict": false, "parameters": json.RawMessage(x.Get("input_schema").Encode(nil))})
	}
	req := obj{"model": model, "instructions": c.instructions, "input": input, "tools": tools, "stream": true,
		"reasoning": obj{"effort": effort}, "max_output_tokens": maxTokens, "prompt_cache_key": "client-session-1", "store": false}
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// respItems 把一条消息的各块写成 Responses 的输入项：文字连着的并成一条消息，思考块写成推理项（打包 Claude 签名），
// 工具调用、工具结果各一项。
func respItems(t *testing.T, role string, cont *jsonv.Node, model string) []map[string]any {
	type obj = map[string]any
	var input, parts []obj
	flush := func() {
		if len(parts) > 0 {
			input = append(input, obj{"type": "message", "role": role, "content": parts})
			parts = nil
		}
	}
	for j := range cont.Len() {
		b := cont.Index(j)
		typ := str(b.Get("type"))
		if typ != "text" {
			flush()
		}
		switch typ {
		case "text":
			pt := "input_text"
			if role == "assistant" {
				pt = "output_text"
			}
			parts = append(parts, obj{"type": pt, "text": str(b.Get("text"))})
		case "thinking":
			sig, err := ir.PackSig(llm.FormatClaude, ir.SigPack{Model: model,
				Ext: map[string]json.RawMessage{"signature": json.RawMessage(b.Get("signature").Encode(nil))}})
			if err != nil {
				t.Fatal(err)
			}
			input = append(input, obj{"type": "reasoning", "summary": []obj{}, "encrypted_content": sig})
		case "tool_use":
			input = append(input, obj{"type": "function_call", "call_id": str(b.Get("id")), "name": str(b.Get("name")),
				"arguments": string(b.Get("input").Encode(nil))})
		case "tool_result":
			out := b.Get("content")
			o := str(out)
			if out.Kind() != jsonv.KindString {
				o = string(out.Encode(nil))
			}
			input = append(input, obj{"type": "function_call_output", "call_id": str(b.Get("tool_use_id")), "output": o})
		default:
			t.Fatalf("反推不了的块：%s", typ)
		}
	}
	flush()
	return input
}

// sendRespChain 按顺序把一段 claude -p 对话反推成 Responses 请求发出；返回每个请求的（官方去掉表示不了的以后，我们）。
func sendRespChain(t *testing.T, c chain) (offs, ours []*testkit.Wire, names []string) {
	t.Helper()
	now := time.Date(2026, 11, 24, 4, 47, 50, 0, time.UTC)
	r := runner(&now, nil)
	defer r.Close()
	var conv respConv
	var lastReply *jsonv.Node
	for i, name := range reqsOf(c) {
		parts, file := c.parts, name
		if d, f, ok := strings.Cut(name, "/"); ok {
			parts, file = append(append([]string(nil), c.parts...), d), f
		}
		o := loadReq(t, file, parts...)
		switch {
		case i < len(c.gaps) && c.gaps[i] > 0:
			now = now.Add(c.gaps[i])
		case toolMS(o.wire) > 0:
			now = now.Add(time.Duration(toolMS(o.wire)) * time.Millisecond)
		default:
			now = now.Add(2 * time.Second)
		}
		n, _ := jsonv.Parse(projectResp(t, o.wire.Body))
		sys := n.Get("system")
		if str(n.Get("thread").Get("type")) != "continue" {
			conv.instructions = str(sys.Index(2).Get("text")) + "\n\n" + str(sys.Index(3).Get("text"))
			conv.tools = n.Get("tools")
			conv.msgs = nodes(n.Get("messages"))
		} else {
			conv.msgs = append(conv.msgs, lastReply)
			conv.msgs = append(conv.msgs, nodes(n.Get("messages"))...)
		}
		r.Cred = convert.Header{{Name: "Authorization", Value: o.wire.Header.Get("Authorization")}}
		r.Reply = o.reply
		body := toResp(t, &conv, str(n.Get("model")), str(n.Get("output_config").Get("effort")), int(num(n.Get("max_tokens"))))
		w, status, rep := r.Send(t, "POST /v1/responses", http.Header{}, body)
		if status != 200 {
			t.Fatalf("%s：客户端收到 %d %.300s", o.name, status, rep)
		}
		off := *o.wire
		off.Body = projectResp(t, o.wire.Body)
		offs, ours, names = append(offs, splitBilling(t, &off)), append(ours, splitBilling(t, w)), append(names, o.name+"/responses")
		if os.Getenv("CC_DUMP") != "" {
			_ = os.WriteFile(filepath.Join(os.Getenv("CC_DUMP"), strings.ReplaceAll(o.name, "/", "_")+".resp.ours"), w.Body, 0o600)
			_ = os.WriteFile(filepath.Join(os.Getenv("CC_DUMP"), strings.ReplaceAll(o.name, "/", "_")+".resp.off"), off.Body, 0o600)
		}
		lastReply = stripCache(replyMessage(t, o.reply))
		if lastReply.Get("content").Len() > 0 {
			c := lastReply.Get("content")
			vals := make([]*jsonv.Node, c.Len())
			for j := range c.Len() {
				vals[j] = c.Index(j).DelKey("caller")
			}
			lastReply = lastReply.SetKey("content", jsonv.NewArray(vals))
		}
	}
	return offs, ours, names
}

func num(n *jsonv.Node) float64 {
	if n == nil || n.Kind() != jsonv.KindNumber {
		return 0
	}
	var f float64
	_ = json.Unmarshal([]byte(n.Num()), &f)
	return f
}

// respChains 是经 Responses 入口比的对话：claude -p 的 plain、tool、two-turn（Responses 入口装成 claude -p）。
func respChains() []chain {
	return []chain{{parts: []string{"p-unset", "plain"}}, {parts: []string{"p-unset", "tool"}},
		{parts: []string{"p-unset", "two-turn"}, reqs: []string{"run-1/011-v1_messages", "run-2/015-v1_messages"}, gaps: []time.Duration{0, 10 * time.Minute}}}
}
