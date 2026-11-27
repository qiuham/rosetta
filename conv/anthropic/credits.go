package anthropic

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
)

// Claude 订阅号的查额度（类别 llm.ClassQuotaQuery）和用重置卡（类别 llm.ClassCardUse），v3-credits（11-27）。
// 没有抓包样本：请求照 Claude Code 2.1.332 的程序代码写（本机 ~/.local/share/claude/versions/2.1.332 里的字符串）。
//
// 查额度：GET https://api.anthropic.com/api/oauth/usage?cedar_ember=1&skip_spend=1。
//   - 地址：程序里 We() 的 case"cedar_ember":return"/api/oauth/usage?cedar_ember=1&skip_spend=1"（后台查有没有没用的卡用这个）。
//   - 回复里有额度窗口（five_hour、seven_day、seven_day_opus、seven_day_sonnet：{utilization 0–100, resets_at}）和重置卡
//     （cedar_ember：{eligible, grants[{id, resets_left, ends_at, paused, …}], next_grant_id, …}；字段照程序里的 zod 定义 ce()、ge()）。
//   - 窗口记成和回复头同一个窗口（anthropic.5h、anthropic.7d，见 usage.go）；Opus、Sonnet 两个窗口有就记成管这组模型的窗口。
//
// 用卡：POST https://api.anthropic.com/api/organizations/{组织编号}/reset_rate_limits，
// 体 {"program":"cedar_ember","grant_id":卡的编号,"request_id":这次的编号}（程序里 GQs()：
// qt.post(`/api/organizations/${l}/reset_rate_limits`,{program:ae,grant_id:n,request_id:o},…)，ae="cedar_ember"）。
// 编号的写法照程序：卡 ^[a-z0-9_-]{1,40}$，这次的 ^[A-Za-z0-9_-]{1,64}$；不合规的不发（同程序“refusing to claim”）。
// 回复 {result, reason, resets_left, cleared, …}，result 是 6 种之一，别的算 unavailable（程序 _e() 的 .catch("unavailable")）。
// 组织编号是号的凭据给的属性 AttrOrgUUID（登录时 /api/oauth/profile 存下的）；没有时不发（同程序“no OAuth organization; cannot claim”）。
//
// 头：两个请求都走程序的通用请求函数 Xr()（axios）：{"User-Agent":f6(),...认证头,...调用方的头}，认证头是
// {Authorization: Bearer 令牌, "anthropic-beta": "oauth-2025-04-20"}（sY()），调用方给 {"Content-Type":"application/json"}；
// axios 在前面放 Accept: application/json, text/plain, */*，后面放 Accept-Encoding: gzip, compress, deflate, br。
// 头的顺序照同一个函数发的、有样本的请求（2.1.331 p-unset/plain/side/030-organizations_metrics_enabled、
// tui-official/tool/side/013-organizations_marketplaces、p-local/plain/side/017-claude_code_metrics）：
// Accept、Content-Type、User-Agent、Authorization、anthropic-beta、（POST 时）Content-Length、Accept-Encoding、Host。
// 样本里最后还有 Connection: close；核心的传输只写 keep-alive 或不写，这里不写（差别写在报告里）。
// cca 多发的 x-app: cli、Accept: application/json 不照（程序这条路上没有）。
//
// 两个请求的错误回复不按对话的错误表处理：不摘除这个号（例：/api/oauth/usage 回 429 是这个接口限流，不是号的额度用完）。

// AttrOrgUUID 是号所在组织的编号（业务包放进凭据的 Attrs）：用卡的地址要它。
const AttrOrgUUID = "organization_uuid"

// accountHeader 是两个请求的头（见文件开头）。post 时多一个 Content-Length 占位。headers、pass_headers 选项照对话请求改。
func accountHeader(o *SubOptions, post bool) plugin.Header {
	cc := &o.ClaudeCode
	h := plugin.Header{{Name: "Accept", Value: cc.AccountAccept}, {Name: "Content-Type", Value: "application/json"}}
	if !o.ReplaceHeaders {
		h = append(h, plugin.Field{Name: "User-Agent", Value: fillVersion(cc.CLIUserAgent, o.ClientVersion)})
	}
	h = append(h, plugin.Field{Name: "Authorization", Slot: plugin.SlotRequired}, plugin.Field{Name: "anthropic-beta", Value: cc.OAuthBeta})
	if post {
		h = append(h, plugin.Field{Name: "Content-Length", Slot: plugin.SlotTransport})
	}
	h = append(h, plugin.Field{Name: "Accept-Encoding", Value: cc.AccountEncoding}, plugin.Field{Name: "Host", Slot: plugin.SlotTransport})
	return o.Apply(o.Pass(h, nil))
}

// buildUsage 组装查额度的请求。
func buildUsage(o *SubOptions) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	return &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "GET", Path: o.ClaudeCode.UsagePath, Header: accountHeader(o, false), TLS: o.TLS},
		usageReader{}, nil
}

// buildCardUse 组装用卡的请求。卡的编号、这次的编号在 a.RouteAttrs（llm.AttrCardID、llm.AttrUseID）。
func buildCardUse(a *plugin.Attempt, o *SubOptions) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	org, grant, id := a.NodeAttrs[AttrOrgUUID], a.RouteAttrs[llm.AttrCardID], a.RouteAttrs[llm.AttrUseID]
	if org == "" {
		return nil, nil, errors.New("这个号没有组织编号，用不了重置卡（重新授权后再试）")
	}
	if !grantID(grant) || !useID(id) {
		return nil, nil, errors.New("卡的编号或这次的编号写法不对，没有发")
	}
	body, err := json.Marshal(struct {
		Program string `json:"program"`
		GrantID string `json:"grant_id"`
		ReqID   string `json:"request_id"`
	}{o.ClaudeCode.CardProgram, grant, id})
	if err != nil {
		return nil, nil, err
	}
	return &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: strings.ReplaceAll(o.ClaudeCode.ResetPath, "{org}", org),
		Header: accountHeader(o, true), Body: body, TLS: o.TLS}, useReader{}, nil
}

// grantID 照程序的 A=/^[a-z0-9_-]{1,40}$/。
func grantID(s string) bool {
	return len(s) >= 1 && len(s) <= 40 && allOf(s, func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' })
}

// useID 照程序的 oe=/^[A-Za-z0-9_-]{1,64}$/。
func useID(s string) bool {
	return len(s) >= 1 && len(s) <= 64 && allOf(s, func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
	})
}

func allOf(s string, ok func(byte) bool) bool {
	for i := range len(s) {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

// usageReader 读查额度的回复：整个回复体一个事件，读出窗口和卡交成计量。
type usageReader struct{}

// ReadHead 见 plugin.UpstreamReader：整个回复体算一个事件。
func (usageReader) ReadHead(int, plugin.Header) plugin.Head { return plugin.Head{} }

// Feed 见 plugin.UpstreamReader。回复写不成 JSON 时什么都不交。
func (usageReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Meter = oauthUsageMeters(out.Meter, ev.Frame)
	out.Flush = true
}

// Finish 见 plugin.UpstreamReader。
func (usageReader) Finish(*plugin.Step[ir.Event]) bool { return true }

// Classify 见 plugin.UpstreamReader：只回错误，不摘除（见文件开头）。
func (usageReader) Classify(e *plugin.ErrReply) plugin.Verdict { return sideVerdict(e) }

// sideVerdict 是两个请求的错误：照原状态码，文字取错误体，不给信号。
func sideVerdict(e *plugin.ErrReply) plugin.Verdict {
	info := claude.ParseError(e.Status, e.Body)
	return plugin.Verdict{Failure: plugin.Failure{Status: e.Status, Code: string(info.Type), Message: info.Message, Detail: info}}
}

// usageWindow 是 /api/oauth/usage 回复里的一个窗口。
type usageWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *string  `json:"resets_at"`
}

// oauthGrant 是 cedar_ember.grants 的一张卡（只取用得上的字段）。
type oauthGrant struct {
	ID         string  `json:"id"`
	ResetsLeft int     `json:"resets_left"`
	EndsAt     *string `json:"ends_at"`
	Paused     bool    `json:"paused"`
}

// oauthUsage 是 /api/oauth/usage 回复里用得上的字段。
type oauthUsage struct {
	FiveHour  *usageWindow `json:"five_hour"`
	SevenDay  *usageWindow `json:"seven_day"`
	Opus      *usageWindow `json:"seven_day_opus"`
	Sonnet    *usageWindow `json:"seven_day_sonnet"`
	CedarEmbr *struct {
		Grants []json.RawMessage `json:"grants"`
		Next   *string           `json:"next_grant_id"`
	} `json:"cedar_ember"`
}

// oauthUsageMeters 读 /api/oauth/usage 的回复体 b（见文件开头），把窗口和卡接在 ms 后面。回复写不成 JSON 时什么都不交。
func oauthUsageMeters(ms []plugin.Meter, b []byte) []plugin.Meter {
	var v oauthUsage
	if json.Unmarshal(b, &v) != nil {
		return ms
	}
	for _, w := range [...]struct {
		name, scope string
		minutes     int
		win         *usageWindow
	}{{usageWindows[0], "", 300, v.FiveHour}, {usageWindows[1], "", 10080, v.SevenDay},
		{"anthropic.7d_opus", "Opus", 10080, v.Opus}, {"anthropic.7d_sonnet", "Sonnet", 10080, v.Sonnet}} {
		if w.win == nil || w.win.Utilization == nil {
			continue
		}
		q := llm.QuotaWindow{Scope: w.scope, Minutes: w.minutes, UsedPercent: *w.win.Utilization}
		if w.win.ResetsAt != nil {
			q.ResetAt = unixOf(*w.win.ResetsAt)
		}
		ms = llm.AppendQuota(ms, w.name, q)
	}
	return llm.AppendCards(ms, v.cards())
}

// cards 是能用的卡：resets_left 大于 0、没停用的（同程序 T8o 的筛法），next_grant_id 那张排第一（程序用卡要它：别的卡回
// not_next_grant），其余按到期早晚。没有 cedar_ember（或是 null）时是 0 张。
func (v *oauthUsage) cards() []llm.Card {
	c := v.CedarEmbr
	if c == nil {
		return nil
	}
	next := ""
	if c.Next != nil {
		next = *c.Next
	}
	var cards []llm.Card
	for _, raw := range c.Grants {
		var g oauthGrant
		if json.Unmarshal(raw, &g) != nil || !grantID(g.ID) || g.ResetsLeft <= 0 || g.Paused {
			continue // 程序也跳过写坏的卡（“ignoring a malformed grant”）
		}
		card := llm.Card{ID: g.ID, Left: g.ResetsLeft}
		if g.EndsAt != nil {
			card.ExpiresAt = unixOf(*g.EndsAt)
		}
		cards = append(cards, card)
	}
	slices.SortStableFunc(cards, func(x, y llm.Card) int {
		switch {
		case x.ID == next:
			return -1
		case y.ID == next:
			return 1
		}
		return expiresOrder(x.ExpiresAt, y.ExpiresAt)
	})
	return cards
}

// expiresOrder 按到期早晚排，不知道到期的排最后。
func expiresOrder(x, y int64) int {
	switch {
	case x == y:
		return 0
	case x == 0:
		return 1
	case y == 0:
		return -1
	case x < y:
		return -1
	}
	return 1
}

// unixOf 是 RFC 3339 时刻的 Unix 秒；写不成时刻时是 0。
func unixOf(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// useReader 读用卡的回复：result 交成计量（llm.AppendUseResult）。回复读不懂时什么都不交（业务包当结果不明）。
type useReader struct{}

// ReadHead 见 plugin.UpstreamReader。
func (useReader) ReadHead(int, plugin.Header) plugin.Head { return plugin.Head{} }

// Feed 见 plugin.UpstreamReader。
func (useReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	var v struct {
		Result *string `json:"result"`
	}
	if json.Unmarshal(ev.Frame, &v) == nil && v.Result != nil {
		out.Meter = llm.AppendUseResult(out.Meter, *v.Result)
	}
	out.Flush = true
}

// Finish 见 plugin.UpstreamReader。
func (useReader) Finish(*plugin.Step[ir.Event]) bool { return true }

// Classify 见 plugin.UpstreamReader：只回错误，不摘除。
func (useReader) Classify(e *plugin.ErrReply) plugin.Verdict { return sideVerdict(e) }
