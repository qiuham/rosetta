package codex

import (
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/errtab"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/plugin"
)

// classify 把 Codex 的错误翻成信号（设计稿 6.3 第 8 条：先跑 Go 逻辑，没结论再查错误表）。
// 以前写在 examples/codex/rules/90-error.yaml 的 ⑦ error 规则里。现在能精确匹配的（状态码、错误码）在错误表里
// （默认值在 official.yaml 的 errors，选项 errors 能改），要看头、看错误文字、按先后的写在这里，照以前规则的先后：
//
//  1. 429：额度用完（表里查到 usage_limit）→ 头说窗口用满 → 临时限流（表里查到 retry_after，或文字说 model is at capacity）；
//  2. 过载（表里查到 retry_other）；
//  3. 上游说可以重试（server_error 且文字含 you can retry your request）：等 1 秒同一个号再试 1 次；
//  4. 别的查表结果（401 刷新、加密内容验不过删思考块、回错）；加密内容验不过也认错误文字。
//
// 最先看号是不是被停用（封号）：错误码查到 disable，或错误信息含 disable_messages 的片段，就用 disable（换号、摘除、业务包停用这个号）。
//
// 错误码先取 error.code，再取 error.type。规则名照旧写进 Signal.Reason（冷却记录、日志看它）；
// 查表命中、但不是以前那几条规则的，Reason 是预设名。凭据读不了、令牌不可用两条归业务包的 plugin.Credentials（设计稿 6.7）。
//
// status、h、body：非 2xx 时是上游的回复；流里失败（response.failed）时是推断的状态码、2xx 回复的头和包好的 {"error":{...}}。
func classify(c *llm.Common, status int, h plugin.Header, body []byte, now time.Time, marks []string) plugin.Signal {
	e := responses.ErrorFields(body)
	code, st := c.LookupCode(status, e.Code, e.Detail, e.Type), c.Lookup(status)
	is := func(p string) bool { return code.Signal == p || st.Signal == p } // 按以前规则的先后一条一条看，不按表的优先级
	f := errtab.Facts{Now: now, Marks: marks, Wait: retryAfter(h, now)}
	if code.Signal == llm.PresetDisable {
		return preset(c, code, f, "")
	}
	if m, ok := c.Disabled(e.Message); ok {
		return preset(c, errtab.Row{Signal: llm.PresetDisable, Code: m}, f, "")
	}
	if responses.IsContextLengthField(e) {
		return plugin.Signal{Then: plugin.Return, Reason: "codex.context-too-large"}
	}
	if status == 429 {
		if s, ok := classify429(c, code, e, h, f); ok {
			return s
		}
	}
	if s, ok := classifyOrdered(c, status, e, is, f); ok {
		return s
	}
	r := code
	if r.Signal == "" {
		r = st
	}
	switch r.Signal {
	case "":
		return plugin.Signal{Then: plugin.Return}
	case llm.PresetReturn:
		return preset(c, r, f, returnReason(status, e))
	case llm.PresetUsageLimit:
		f.ResetAt = until(now, e.ResetsAt, e.ResetsIn, time.Hour, 0)
	}
	return preset(c, r, f, "")
}

// classifyOrdered 是 429 以外按以前规则先后看的几条：过载、可以重试、401、加密内容验不过。
func classifyOrdered(c *llm.Common, status int, e responses.ErrorField, is func(string) bool, f errtab.Facts) (plugin.Signal, bool) {
	serverRetry := (e.Type == "server_error" || e.Code == "server_error") && strings.Contains(strings.ToLower(e.Message), "you can retry your request")
	// 过载：写了错误码的行优先（设计稿 6.3 第 2 条）；只按状态码查到的（例：500、503）让给“上游说可以重试”和写了错误码的行
	byCode := c.LookupCode(status, e.Code, e.Detail, e.Type).Signal
	switch {
	case byCode == llm.PresetRetryOther || byCode == "" && is(llm.PresetRetryOther) && !serverRetry:
		return preset(c, errtab.Row{Signal: llm.PresetRetryOther}, f, "codex.overloaded"), true
	case serverRetry:
		f.Wait = time.Second
		return preset(c, errtab.Row{Signal: llm.PresetRetryAfter}, f, "codex.server-retry"), true
	case is(llm.PresetCredentialInvalid):
		return preset(c, rowFor(c, status, e, llm.PresetCredentialInvalid), f, "codex.401"), true
	case is(llm.PresetStripThinking) || status == 400 &&
		(strings.Contains(e.Message, "invalid_encrypted_content") || strings.Contains(e.Message, "could not be verified")):
		return preset(c, errtab.Row{Signal: llm.PresetStripThinking}, f, "codex.400-encrypted-content"), true
	}
	return plugin.Signal{}, false
}

// classify429 是 429 的几条：先看表里是不是额度用完，再看头，再看临时限流。
func classify429(c *llm.Common, code errtab.Row, e responses.ErrorField, h plugin.Header, f errtab.Facts) (plugin.Signal, bool) {
	now := f.Now
	switch {
	case code.Signal == llm.PresetUsageLimit:
		// 额度窗口用完：冷却到 resets_at；没有就用 resets_in_seconds；都没有冷却 1 小时。然后换号。
		f.ResetAt = until(now, e.ResetsAt, e.ResetsIn, time.Hour, 0)
		return preset(c, code, f, "codex.429-usage-limit"), true
	case windowFull(h, "X-Codex-Secondary-Used-Percent"):
		// 头说窗口用到了 100%：冷却到这个窗口重置，至少 1 分钟，换号。secondary 排在 primary 前面。
		f.ResetAt = until(now, "", h.Get("X-Codex-Secondary-Reset-After-Seconds"), time.Hour, 0)
		return preset(c, errtab.Row{Signal: llm.PresetUsageWindow}, f, "codex.429-window-secondary"), true
	case windowFull(h, "X-Codex-Primary-Used-Percent"):
		f.ResetAt = until(now, "", h.Get("X-Codex-Primary-Reset-After-Seconds"), time.Hour, 0)
		return preset(c, errtab.Row{Signal: llm.PresetUsageWindow}, f, "codex.429-window-primary"), true
	case code.Signal == llm.PresetRetryAfter || strings.Contains(e.Message, "model is at capacity"):
		// 临时限流：不冷却，按 Retry-After 等（最多 RetryPolicy.MaxWait；更长时核心摘除到那时、换号），同一个号再试 1 次。
		return preset(c, errtab.Row{Signal: llm.PresetRetryAfter}, f, "codex.429-transient"), true
	}
	return plugin.Signal{}, false
}

// rowFor 是 name 这个预设在表里查到的那一行（带 cooldown）：先按错误码，再按状态码；都不是 name 时只给名字。
func rowFor(c *llm.Common, status int, e responses.ErrorField, name string) errtab.Row {
	if r := c.LookupCode(status, e.Code, e.Detail, e.Type); r.Signal == name {
		return r
	}
	if r := c.Lookup(status); r.Signal == name {
		return r
	}
	return errtab.Row{Signal: name}
}

// returnReason 是回错的几条以前的规则名；都不是时为空。
func returnReason(status int, e responses.ErrorField) string {
	switch {
	case status == 413 || e.Code == "context_length_exceeded" || e.Code == "context_too_large":
		return "codex.context-too-large"
	case e.Code == "previous_response_not_found":
		return "codex.prev-not-found"
	case status == 400 && (e.Code == "cyber_policy" || e.Code == "invalid_prompt" || e.Code == "content_policy_violation"):
		return "codex.400-policy"
	}
	return ""
}

// preset 用预设算信号，Reason 写成以前的规则名 reason（为空时是预设给的）。预设这个转换器不许用时回错。
func preset(c *llm.Common, r errtab.Row, f errtab.Facts, reason string) plugin.Signal {
	s, ok := c.Signal(r, f)
	if !ok {
		return plugin.Signal{Then: plugin.Return}
	}
	if reason != "" {
		s.Reason = reason
	}
	return s
}

// retryAfter 读 Retry-After；读不到时是 -1（预设等 1 秒）。
func retryAfter(h plugin.Header, now time.Time) time.Duration {
	if d, ok := llm.RetryAfter(h.Get("Retry-After"), now); ok {
		return d
	}
	return -1
}

// MarkStripThinking 是重试标记：下一次尝试删掉全部思考块再发。
const MarkStripThinking = llm.MarkStripThinking

// windowFull：头里的百分比不小于 100。
func windowFull(h plugin.Header, name string) bool {
	v := h.Get(name)
	if v == "" {
		return false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	return err == nil && f >= 100
}

// until 照以前 pool.Until：按 at（Unix 秒或 RFC 3339 时刻）→ seconds → def 取第一个有效的时长，不短于 lo，最多 8 天。
func until(now time.Time, at, seconds string, def, lo time.Duration) time.Time {
	d := def
	if t, ok := responses.ParseInstant(at); ok && t.After(now) {
		d = t.Sub(now)
	} else if sec, ok := responses.ParseNumber(seconds); ok && sec > 0 {
		d = time.Duration(min(sec, plugin.MaxEject.Seconds()) * float64(time.Second))
	}
	if d <= 0 {
		return time.Time{}
	}
	d = min(max(d, lo), plugin.MaxEject)
	return now.Add(d)
}
