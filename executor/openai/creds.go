package openai

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	conv "rosetta/conv/codex"
	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
)

// jwtClaims 是 access_token、id_token 里本包用到的字段。
type jwtClaims struct {
	Exp   float64 `json:"exp"`
	Email string  `json:"email"` // id_token 里登录的邮箱（CPA jwt_parser.go 第 20 行）
	Auth  struct {
		AccountID string `json:"chatgpt_account_id"`
		PlanType  string `json:"chatgpt_plan_type"` // 套餐，例 plus、team（CPA jwt_parser.go 第 45 行）
		// SubscriptionUntil 是订阅到期时刻：RFC 3339 字符串或 Unix 秒（CPA jwt_parser.go 第 47 行写成 any；
		// CPA 管理网页 utils/quota/resolvers.ts 第 134 行读 idToken.chatgpt_subscription_active_until）。
		SubscriptionUntil any `json:"chatgpt_subscription_active_until"`
	} `json:"https://api.openai.com/auth"` // 照 CPA internal/auth/codex/jwt_parser.go 第 23、44 行
}

// parseJWT 读 JWT 中间一段的 JSON，不验签名（令牌是上游发的，只用来取过期时刻和账号编号）。
func parseJWT(tok string) (jwtClaims, bool) {
	var c jwtClaims
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return c, false
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return c, false
	}
	return c, json.Unmarshal(b, &c) == nil
}

// expiresAt 返回令牌的过期时刻：先看 ExpiresAt，再看 access_token 的 exp。都没有时返回零值，表示不知道。
func expiresAt(c cred.Stored) time.Time {
	if !c.ExpiresAt.IsZero() {
		return c.ExpiresAt
	}
	if cl, ok := parseJWT(c.AccessToken); ok && cl.Exp > 0 {
		return time.Unix(int64(cl.Exp), 0)
	}
	return time.Time{}
}

// accountID 返回 Chatgpt-Account-Id 头的值：先看 AccountID，再看 id_token 的 chatgpt_account_id。
func accountID(c cred.Stored) string {
	if c.AccountID != "" {
		return c.AccountID
	}
	if cl, ok := parseJWT(c.IDToken); ok {
		return cl.Auth.AccountID
	}
	return ""
}

// subscriptionUntil 读 id_token 里的订阅到期时刻（RFC 3339 字符串或 Unix 秒）；读不到是零值。
func subscriptionUntil(idToken string) time.Time {
	cl, ok := parseJWT(idToken)
	if !ok {
		return time.Time{}
	}
	switch v := cl.Auth.SubscriptionUntil.(type) {
	case float64:
		if v > 0 {
			return time.Unix(int64(v), 0).UTC()
		}
	case string:
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t.UTC()
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return time.Unix(n, 0).UTC()
		}
	}
	return time.Time{}
}

// FillCredential 补齐导入的凭据：ExpiresAt 空时取 access_token 的 exp，AccountID 空时取 id_token 的
// chatgpt_account_id，State 空时写 ok；id_token 里有订阅到期时刻时写 SubscriptionUntil（没有时留着导入带来的）。
// rosetta account add、导入、网页登录都经过它，所以 account list 能显示过期时刻。
func FillCredential(c cred.Stored) cred.Stored {
	c.ExpiresAt, c.AccountID = expiresAt(c), accountID(c)
	if t := subscriptionUntil(c.IDToken); !t.IsZero() {
		c.SubscriptionUntil = t
	}
	if c.State == "" {
		c.State = cred.StateOK
	}
	return c
}

// planAttrs 是给转换器的套餐属性（conv/codex plan.go）：id_token 的 chatgpt_plan_type；id_token 没有时看 access_token
// （同一个声明，sub2api pkg/openai/oauth.go 第 256–263 行 OpenAIAuthClaims 两种令牌共用）。都没有时返回 nil。例：{plan_type: pro}。
func planAttrs(c cred.Stored) convert.Attrs {
	for _, tok := range []string{c.IDToken, c.AccessToken} {
		cl, ok := parseJWT(tok)
		if !ok || cl.Auth.PlanType == "" {
			continue
		}
		return convert.Attrs{conv.AttrPlanType: cl.Auth.PlanType}
	}
	return nil
}

// plan 是号 acct 的订阅套餐显示名：令牌里的 chatgpt_plan_type（planAttrs）按号合并后的选项 plans 认；没有时为空。
// 登录（Redeem）、刷新（TokenRules.Plan）都用它，不另发请求。
func (e *Executor) plan(acct cred.Account, c cred.Stored) string {
	return e.opt.Settings(acct).PlanOf(planAttrs(c)[conv.AttrPlanType])
}
