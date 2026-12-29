package llm

import (
	"strings"

	"rosetta/sdk/convert"
)

// 额度窗口（名字暂定）。转换器从上游的回复里读出额度窗口，交成计量（convert.Meter）；业务包按这里的写法认出来、记进数据库。
// 核心只转交计量，不认这些名字。一个窗口交三个数：
//
//	<窗口>.minutes        窗口长度（分钟）；0 表示上游没说（例：Antigravity 每个模型的 quotaInfo）
//	<窗口>.used_permille  已用百分比乘 1000 取整（例：42.5% 是 42500）
//	<窗口>.reset_at       重置时刻（Unix 秒）；不知道时不交
//
// 窗口名在一次回复里唯一。名字里 @ 后面是这个窗口管哪些模型（例：google.gemini-5h@Gemini Models），没有 @ 是整个号。
// 例：{codex.primary.minutes 300}、{codex.primary.used_permille 42500}、{codex.primary.reset_at 1763600000}。
const (
	quotaMinutes = ".minutes"
	quotaUsed    = ".used_permille"
	quotaReset   = ".reset_at"
)

// ClassQuotaQuery 是管理员手动查额度（名字暂定）：发官方客户端自己查额度的那个请求（例：交互式 Codex 的 GET wham/usage、
// agy 的 retrieveUserQuotaSummary），回复里读出额度窗口。和 ClassQuotaProbe 不同：那个是一个很小的对话请求。
const ClassQuotaQuery = "quota_query"

// QuotaWindow 是一个额度窗口。例：{Scope: "Gemini Models", Minutes: 300, UsedPercent: 0.5, ResetAt: 1795644576}。
type QuotaWindow struct {
	Scope       string  // 管哪些模型（一组模型的名字，或一个模型名）；空是整个号
	Minutes     int     // 窗口长度（分钟）；0 表示上游没说
	UsedPercent float64 // 已用百分比
	ResetAt     int64   // 重置时刻（Unix 秒）；0 表示不知道
}

// AppendQuota 把窗口 w 写成计量，接在 ms 后面。name 是窗口名（不含 @ 和后面的部分），例 "codex.primary"。
func AppendQuota(ms []convert.Meter, name string, w QuotaWindow) []convert.Meter {
	if w.Scope != "" {
		name += "@" + w.Scope
	}
	ms = append(ms, convert.Meter{Name: name + quotaMinutes, Value: int64(w.Minutes)},
		convert.Meter{Name: name + quotaUsed, Value: int64(w.UsedPercent*1000 + 0.5)})
	if w.ResetAt > 0 {
		ms = append(ms, convert.Meter{Name: name + quotaReset, Value: w.ResetAt})
	}
	return ms
}

// Quotas 从计量里认出额度窗口，按 .minutes 出现的先后。别的计量（例：token 数）不管。
func Quotas(ms []convert.Meter) []QuotaWindow {
	var out []QuotaWindow
	for _, m := range ms {
		name, ok := strings.CutSuffix(m.Name, quotaMinutes)
		if !ok {
			continue
		}
		w := QuotaWindow{Minutes: int(m.Value)}
		_, w.Scope, _ = strings.Cut(name, "@")
		for _, x := range ms {
			switch x.Name {
			case name + quotaUsed:
				w.UsedPercent = float64(x.Value) / 1000
			case name + quotaReset:
				w.ResetAt = x.Value
			}
		}
		out = append(out, w)
	}
	return out
}
