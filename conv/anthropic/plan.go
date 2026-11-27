package anthropic

import (
	"encoding/json"
	"strings"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
)

// Claude 订阅号的套餐（类别 llm.ClassPlanQuery，v4-plans，11-27）。
//
// 套餐不在 /api/oauth/usage 的回复里（Claude Code 2.1.332 程序里这个回复的 zod 定义 Di() 只有窗口、extra_usage、limits），
// 在账号资料里：GET https://api.anthropic.com/api/oauth/profile。这是官方已有的请求：Claude Code 启动时发（样本
// 2.1.331 tui-official/two-turn/side/004-oauth_profile），换令牌、刷新令牌后也发（程序 Qfe() 刷新后调 C9n() 取 profile）；
// rosetta 的执行器在登录、缺账号编号时也发同一个（executor/anthropic identity.go profile）。
// 头照样本 004 的先后：Accept、Content-Type、User-Agent: claude-code/{版本}、Authorization、Cache-Control: no-cache、
// Accept-Encoding、Host（样本最后的 Connection: close 不写，同 credits.go）。没有 anthropic-beta（程序 yE() 只给这几个头）。
//
// 回复（样本 004 的字段）：
//
//	{"account":{"uuid":…,"has_claude_max":true,"has_claude_pro":false,…},
//	 "organization":{"organization_type":"claude_team","rate_limit_tier":"default_claude_max_5x","seat_tier":"team_tier_1",
//	  "subscription_status":"active","subscription_created_at":…,…}}
//
// 认套餐照 CPA 管理网页 features/quota/providers/claude/data.ts 第 164–205 行 resolveClaudePlanType 的先后：
//  1. organization_type 是 claude_team 且 subscription_status 是 active：Team。Enterprise（claude_enterprise）同样认
//     （Claude Code 程序 UUo 表：claude_max→max、claude_pro→pro、claude_enterprise→enterprise、claude_team→team）。
//     座位类型照 Claude Code 程序的 Ye 表（seat_tier → premium、standard），编号写成 claude_team.premium，查不到再查 claude_team。
//  2. rate_limit_tier 以 claude_max_20x、claude_max_5x 结尾：default_claude_max_20x、default_claude_max_5x。
//  3. has_claude_max 或 organization_type 是 claude_max：claude_max。
//  4. has_claude_pro 或 organization_type 是 claude_pro：claude_pro。
//  5. has_claude_max、has_claude_pro 都是 false：free。都没写：认不出，不交。
//
// 显示名查选项 plans（official.yaml）；表里没有的编号原样显示。回复里没有订阅到期时刻（只有 subscription_created_at），不读。
// 错误回复不摘除这个号（sideVerdict）。

// seatTypes 是座位档位 → 座位类型：照 Claude Code 2.1.332 程序里的 Ye 表（ie() 写 anthropic.seat_type 用）。
var seatTypes = map[string]string{
	"team_tier_1": "premium", "team_bendep_nonprofit_premium": "premium", "team_labs_premium": "premium",
	"enterprise_tier_1": "premium", "enterprise_bendep_premium": "premium",
	"team_standard": "standard", "team_bendep_nonprofit_standard": "standard", "team_labs_standard": "standard",
	"enterprise_standard": "standard", "enterprise_nonprofit": "standard", "enterprise_higher_ed": "standard",
}

// buildProfile 组装取账号资料的请求（见文件开头）。路径、User-Agent 用执行器取资料的同一组选项（profile_path、profile_user_agent），
// Accept、Accept-Encoding 同查额度（claude_code.account_accept、account_accept_encoding）；headers、pass_headers 选项照对话请求改。
func buildProfile(o *SubOptions) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	cc := &o.ClaudeCode
	h := plugin.Header{{Name: "Accept", Value: cc.AccountAccept}, {Name: "Content-Type", Value: "application/json"}}
	if !o.ReplaceHeaders {
		h = append(h, plugin.Field{Name: "User-Agent", Value: fillVersion(o.ProfileUserAgent, o.ClientVersion)})
	}
	h = append(h, plugin.Field{Name: "Authorization", Slot: plugin.SlotRequired}, plugin.Field{Name: "Cache-Control", Value: "no-cache"},
		plugin.Field{Name: "Accept-Encoding", Value: cc.AccountEncoding}, plugin.Field{Name: "Host", Slot: plugin.SlotTransport})
	return &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "GET", Path: o.ProfilePath, Header: o.Apply(o.Pass(h, nil)), TLS: o.TLS},
		profileReader{plans: o.Plans}, nil
}

// profileReader 读账号资料的回复：认出套餐交成计量。
type profileReader struct {
	plans map[string]string
}

// ReadHead 见 plugin.UpstreamReader：整个回复体算一个事件。
func (profileReader) ReadHead(int, plugin.Header) plugin.Head { return plugin.Head{} }

// Feed 见 plugin.UpstreamReader。
func (r profileReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Meter = llm.AppendPlan(out.Meter, PlanName(r.plans, ev.Frame))
	out.Flush = true
}

// Finish 见 plugin.UpstreamReader。
func (profileReader) Finish(*plugin.Step[ir.Event]) bool { return true }

// Classify 见 plugin.UpstreamReader：只回错误，不摘除。
func (profileReader) Classify(e *plugin.ErrReply) plugin.Verdict { return sideVerdict(e) }

// PlanName 从 /api/oauth/profile 的回复体 b 认出套餐的显示名（见文件开头）。认不出时为空。
func PlanName(plans map[string]string, b []byte) string {
	keys := planKeys(b)
	if len(keys) == 0 {
		return ""
	}
	if name := llm.PlanName(plans, keys...); name != "" {
		return name
	}
	return keys[len(keys)-1]
}

// planKeys 是回复认出的套餐编号，具体的在前（例 [claude_team.premium claude_team]）。认不出时为空。
func planKeys(b []byte) []string {
	var v struct {
		Account struct {
			Max *bool `json:"has_claude_max"`
			Pro *bool `json:"has_claude_pro"`
		} `json:"account"`
		Org struct {
			Type   string `json:"organization_type"`
			Tier   string `json:"rate_limit_tier"`
			Seat   string `json:"seat_tier"`
			Status string `json:"subscription_status"`
		} `json:"organization"`
	}
	if json.Unmarshal(b, &v) != nil {
		return nil
	}
	typ := strings.ToLower(v.Org.Type)
	if (typ == "claude_team" || typ == "claude_enterprise") && strings.EqualFold(v.Org.Status, "active") {
		if s := seatTypes[strings.ToLower(v.Org.Seat)]; s != "" {
			return []string{typ + "." + s, typ}
		}
		return []string{typ}
	}
	tier := strings.ToLower(v.Org.Tier)
	switch {
	case strings.HasSuffix(tier, "claude_max_20x"):
		return []string{"default_claude_max_20x"}
	case strings.HasSuffix(tier, "claude_max_5x"):
		return []string{"default_claude_max_5x"}
	case isTrue(v.Account.Max) || typ == "claude_max":
		return []string{"claude_max"}
	case isTrue(v.Account.Pro) || typ == "claude_pro":
		return []string{"claude_pro"}
	case v.Account.Max != nil && v.Account.Pro != nil:
		return []string{"free"}
	}
	return nil
}

func isTrue(b *bool) bool { return b != nil && *b }
