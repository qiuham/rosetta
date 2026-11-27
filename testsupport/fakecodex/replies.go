package fakecodex

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"
	"unicode/utf8"
)

// 下面是常用回复的合成函数。字段照 CPA codex_claude_response.go、codex_executor_terminal.go，
// sub2api ratelimit_service.go 的解析代码（推断，没用真实抓包核对）。

// Model 是合成回复里写的模型名。
const Model = "gpt-5.5"

// Item 是合成流里的一个输出项。用 ReasoningItem、MessageItem、CallItem 生成。
type Item struct {
	typ              string // reasoning、message、function_call
	id               string
	text             string // reasoning：摘要；message：文字；function_call：参数
	encrypted, phase string
	callID, name     string
}

// ReasoningItem 是一个推理项。summary 为空时不发摘要事件（Codex 默认不回摘要）。
// summary 里的 "\n\n" 分成几个摘要部分，各发一次 reasoning_summary_part.added。
func ReasoningItem(id, summary, encrypted string) Item {
	return Item{typ: "reasoning", id: id, text: summary, encrypted: encrypted}
}

// MessageItem 是一条 assistant 最终回答，带 phase=final_answer（真上游这样标）。
func MessageItem(id, text string) Item {
	return Item{typ: "message", id: id, text: text, phase: "final_answer"}
}

// CommentaryItem 是一条 phase=commentary 的中间解说消息。
func CommentaryItem(id, text string) Item {
	return Item{typ: "message", id: id, text: text, phase: "commentary"}
}

// CallItem 是一个工具调用。args 是参数 JSON。
func CallItem(id, callID, name, args string) Item {
	return Item{typ: "function_call", id: id, callID: callID, name: name, text: args}
}

// Stream 按顺序发几个输出项：response.created → response.in_progress → 每项的事件 →
// response.completed（output 是全部项，带 usage）。回复头带几个 x-codex-* 额度头（UsageHeaders）。
// message 项在 output_text.done 之前多一个 response.metadata 事件。
func Stream(respID string, items ...Item) Reply {
	b := &builder{respID: respID}
	b.add("response.created", map[string]any{"response": response(respID, "in_progress", nil, nil)})
	b.add("response.in_progress", map[string]any{"response": response(respID, "in_progress", nil, nil)})
	var done []any
	for i, it := range items {
		done = append(done, b.item(i, it))
	}
	b.add("response.completed", map[string]any{"response": response(respID, "completed", done, usage(items))})
	return Reply{Status: http.StatusOK, Header: UsageHeaders(), Events: b.events}
}

// UsageHeaders 是合成的额度头。名字照真上游的回复头，值是编的。
func UsageHeaders() http.Header {
	return http.Header{
		"X-Codex-Plan-Type":              {"plus"},
		"X-Codex-Active-Limit":           {"premium"},
		"X-Codex-Primary-Used-Percent":   {"12"},
		"X-Codex-Primary-Reset-At":       {"1763600000"},
		"X-Codex-Primary-Window-Minutes": {"10080"},
	}
}

// Text 回一段文字：response.created → output_item.added(message) → content_part.added →
// output_text.delta → content_part.done → output_item.done → response.completed（带 usage）。
func Text(id, text string) Reply {
	return Stream(id, MessageItem("msg_"+id, text))
}

// Reasoning 回一个带 encrypted_content 的推理项，再回一段文字。summary 为空时不发摘要事件。
func Reasoning(id, summary, encrypted, text string) Reply {
	return Stream(id, ReasoningItem("rs_"+id, summary, encrypted), MessageItem("msg_"+id, text))
}

// ToolCall 回一个工具调用：output_item.added(function_call) → function_call_arguments.delta →
// function_call_arguments.done → output_item.done → response.completed。
func ToolCall(id, callID, name, args string) Reply {
	return Stream(id, CallItem("fc_"+id, callID, name, args))
}

// UsageLimit 回 429 usage_limit_reached。resetsAt 非零写 error.resets_at（Unix 秒），
// inSeconds 非零写 error.resets_in_seconds。格式照 sub2api ratelimit_service.go 第 1843 到 1851 行的注释。
func UsageLimit(status int, resetsAt time.Time, inSeconds int) Reply {
	e := map[string]any{
		"type":      "usage_limit_reached",
		"message":   "The usage limit has been reached",
		"plan_type": "plus",
	}
	if !resetsAt.IsZero() {
		e["resets_at"] = resetsAt.Unix()
	}
	if inSeconds != 0 {
		e["resets_in_seconds"] = inSeconds
	}
	return errorReply(status, e)
}

// Unauthorized 回 401（令牌过期）。错误码 token_expired 是推断。
func Unauthorized() Reply {
	return errorReply(http.StatusUnauthorized, map[string]any{
		"type":    "invalid_request_error",
		"code":    "token_expired",
		"message": "Provided authentication token is expired. Please try signing in again.",
	})
}

// InvalidEncryptedContent 回 400：请求里的加密推理内容验不过（推断：换了号）。
// 错误码和文字照 CPA codex_executor_terminal.go 认的两种写法合成，没核实。
func InvalidEncryptedContent() Reply {
	return errorReply(http.StatusBadRequest, map[string]any{
		"type": "invalid_request_error", "code": "invalid_encrypted_content",
		"message": "The encrypted content for item rs_1 could not be verified.",
	})
}

// RateLimited 回 429 临时限流（rate_limit_exceeded），带 Retry-After 头（空串不带）。
func RateLimited(retryAfter string) Reply {
	r := errorReply(http.StatusTooManyRequests, map[string]any{
		"type": "rate_limit_exceeded", "message": "Rate limit reached. Please try again later.",
	})
	if retryAfter != "" {
		r.Header = http.Header{"Retry-After": {retryAfter}}
	}
	return r
}

// ServerError 回一个 500。
func ServerError() Reply {
	return errorReply(http.StatusInternalServerError, map[string]any{
		"type": "server_error", "message": "An error occurred while processing your request.",
	})
}

// Overloaded 回 503；inStream 为真时改成 200 + 流里 response.failed（error.code=server_is_overloaded）。
func Overloaded(inStream bool) Reply {
	const msg = "Our servers are currently overloaded. Please try again later."
	if inStream {
		return Failed("resp_overloaded", "server_is_overloaded", msg)
	}
	return errorReply(http.StatusServiceUnavailable, map[string]any{
		"type": "service_unavailable_error", "code": "server_is_overloaded", "message": msg,
	})
}

// Failed 回 200，流里 response.created 之后是 response.failed（response.error 带 code、message）。
func Failed(respID, code, message string) Reply {
	b := &builder{}
	b.add("response.created", map[string]any{"response": response(respID, "in_progress", nil, nil)})
	r := response(respID, "failed", nil, nil)
	r["error"] = map[string]any{"code": code, "message": message}
	b.add("response.failed", map[string]any{"response": r})
	return Reply{Status: http.StatusOK, Events: b.events}
}

// ErrorEvent 回 200，流里 response.created 之后是一个 error 事件（code、message 在顶层）。
func ErrorEvent(respID, code, message string) Reply {
	b := &builder{}
	b.add("response.created", map[string]any{"response": response(respID, "in_progress", nil, nil)})
	b.add("error", map[string]any{"code": code, "message": message, "param": nil})
	return Reply{Status: http.StatusOK, Events: b.events}
}

// Incomplete 回一段文字后以 response.incomplete 结束，incomplete_details.reason 是 reason
// （例如 max_output_tokens）。
func Incomplete(respID, text, reason string) Reply {
	rep := Text(respID, text)
	last := &rep.Events[len(rep.Events)-1]
	var v map[string]map[string]any
	_ = json.Unmarshal([]byte(last.Data), &v)
	resp := v["response"]
	resp["status"] = "incomplete"
	resp["incomplete_details"] = map[string]any{"reason": reason}
	*last = Event{Name: "response.incomplete", Data: mustJSON(map[string]any{
		"type": "response.incomplete", "sequence_number": len(rep.Events) - 1, "response": resp,
	})}
	return rep
}

// Token 回一次刷新成功：access_token、refresh_token、id_token（含 chatgpt_account_id）、expires_in。
// id_token 是没签名的假 JWT。
func Token(access, refresh, accountID string, expiresIn time.Duration) Reply {
	return Reply{Status: http.StatusOK, Body: mustJSON(map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"id_token":      FakeIDToken(accountID),
		"token_type":    "Bearer",
		"expires_in":    int64(expiresIn / time.Second),
	})}
}

// TokenReused 回刷新失败：401 {"error":{"code":"refresh_token_reused",…}}。
// 照 sub2api token_refresh_service_test.go 第 935 行的样子。
func TokenReused() Reply {
	return errorReply(http.StatusUnauthorized, map[string]any{
		"type":    "invalid_request_error",
		"code":    "refresh_token_reused",
		"message": "Your refresh token has already been used to generate a new access token. Please try signing in again.",
	})
}

// FakeIDToken 返回一个没签名的假 JWT，载荷里有 https://api.openai.com/auth.chatgpt_account_id。
func FakeIDToken(accountID string) string {
	enc := base64.RawURLEncoding.EncodeToString
	payload := mustJSON(map[string]any{
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": accountID},
	})
	return enc([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc([]byte(payload)) + ".fake"
}

func errorReply(status int, e map[string]any) Reply {
	return Reply{Status: status, Body: mustJSON(map[string]any{"error": e})}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func response(id, status string, output []any, u any) map[string]any {
	if output == nil {
		output = []any{}
	}
	r := map[string]any{
		"id": id, "object": "response", "created_at": 1763600000, "status": status, "model": Model, "output": output,
	}
	if u != nil {
		r["usage"] = u
	}
	return r
}

// usage 是固定的假用量：输入 120（其中缓存 20），输出 30；有推理项时推理 10。
func usage(items []Item) map[string]any {
	reasoning := 0
	for _, it := range items {
		if it.typ == "reasoning" {
			reasoning = 10
		}
	}
	return map[string]any{
		"input_tokens":          120,
		"input_tokens_details":  map[string]any{"cached_tokens": 20},
		"output_tokens":         30,
		"output_tokens_details": map[string]any{"reasoning_tokens": reasoning},
		"total_tokens":          150,
	}
}

// halves 把文字切成两段（按字符切），合成两个增量。
func halves(s string) []string {
	n := utf8.RuneCountInString(s)
	if n < 2 {
		return []string{s}
	}
	i, k := 0, 0
	for i = range s {
		if k == n/2 {
			break
		}
		k++
	}
	return []string{s[:i], s[i:]}
}
