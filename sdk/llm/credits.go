package llm

import (
	"slices"
	"strings"

	"rosetta/sdk/convert"
)

// 重置卡（名字暂定，v3-credits）。转换器从上游的回复里读出来，交成计量（convert.Meter）；业务包按这里的写法认出来、记进数据库。
// 核心只转交计量，不认这些名字。订阅号的“点数”（Codex 的 credits 余额、Antigravity 的 AI 点数）用户 11-27 定不要了，不读。
//
//	card@<卡的编号>.left        这张卡还能用几次（Claude 一张卡可以有几次；Codex 一张一次）
//	card@<卡的编号>.expires_at  到期时刻（Unix 秒）；不知道时不交
//	cards                      回复里说了这个号有几张卡（值是张数，0 也交）。没有这个计量 = 这条回复没说卡，业务包不改存的卡
//	card_use.<结果>            用卡的结果，值 1；结果见 UseResults
//
// 卡按“先用哪张”的顺序交：业务包用卡时挑第一张还能用的。
// 例：{card@g1.left 2}、{card@g1.expires_at 1796256000}、{cards 1}、{card_use.reset 1}。
const (
	cardPrefix  = "card@"
	cardLeft    = ".left"
	cardExpires = ".expires_at"
	cardsCount  = "cards"
	usePrefix   = "card_use."
)

// 请求类别（名字暂定）：
//   - ClassCardQuery 查重置卡：发官方客户端自己查的那个请求（例：交互式 Codex 的 GET wham/rate-limit-reset-credits）。
//     Claude 订阅号的卡在查额度（ClassQuotaQuery）的回复里，不用这个类别。
//   - ClassCardUse 用一张重置卡：卡的编号、这次的编号放在 convert.Side.Attrs（AttrCardID、AttrUseID）。只发一次，不重试。
const (
	ClassCardQuery = "card_query"
	ClassCardUse   = "card_use"
)

// 用卡时业务包给转换器的属性（convert.Side.Attrs → Attempt.RouteAttrs）。
const (
	AttrCardID = "card_id" // 卡的编号
	AttrUseID  = "use_id"  // 这次用卡的编号：上游按它去重（结果不明时拿同一个编号再发，不会多扣一张）
)

// 用卡的 6 种结果（照 Claude Code 2.1.358 的 reset_rate_limits 回复；Codex 的结果对过来，见 conv/codex）。
const (
	UseReset       = "reset"        // 已重置
	UseAlreadyUsed = "already_used" // 这张卡已用过
	UseNotLimited  = "not_limited"  // 没撞额度，不用卡（没扣卡）
	UseCooldown    = "cooldown"     // 冷却中
	UseIneligible  = "ineligible"   // 不符合条件
	UseUnavailable = "unavailable"  // 暂不可用；认不出的结果也算这个
)

// UseResults 是用卡的 6 种结果。
var UseResults = []string{UseReset, UseAlreadyUsed, UseNotLimited, UseCooldown, UseIneligible, UseUnavailable}

// Card 是一张重置卡。例：{ID: "g1", Left: 2, ExpiresAt: 1796256000}。
type Card struct {
	ID        string
	Left      int   // 还能用几次
	ExpiresAt int64 // 到期时刻（Unix 秒）；0 表示不知道
}

// AppendCards 把这条回复里的卡写成计量，接在 ms 后面（cs 为空也写 cards 0：回复说了没有卡）。
func AppendCards(ms []convert.Meter, cs []Card) []convert.Meter {
	for _, c := range cs {
		ms = append(ms, convert.Meter{Name: cardPrefix + c.ID + cardLeft, Value: int64(c.Left)})
		if c.ExpiresAt > 0 {
			ms = append(ms, convert.Meter{Name: cardPrefix + c.ID + cardExpires, Value: c.ExpiresAt})
		}
	}
	return append(ms, convert.Meter{Name: cardsCount, Value: int64(len(cs))})
}

// Cards 从计量里认出卡，按交的先后。第二个返回值说这些计量里有没有说卡（没有 cards 计量时是 false）。
func Cards(ms []convert.Meter) ([]Card, bool) {
	said := false
	var out []Card
	for _, m := range ms {
		if m.Name == cardsCount {
			said = true
			continue
		}
		rest, ok := strings.CutPrefix(m.Name, cardPrefix)
		if !ok {
			continue
		}
		if id, ok := strings.CutSuffix(rest, cardLeft); ok {
			c := Card{ID: id, Left: int(m.Value)}
			for _, x := range ms {
				if x.Name == cardPrefix+id+cardExpires {
					c.ExpiresAt = x.Value
				}
			}
			out = append(out, c)
		}
	}
	return out, said
}

// AppendUseResult 把用卡的结果写成计量。r 不是 6 种之一时写成 UseUnavailable。
func AppendUseResult(ms []convert.Meter, r string) []convert.Meter {
	if !isUseResult(r) {
		r = UseUnavailable
	}
	return append(ms, convert.Meter{Name: usePrefix + r, Value: 1})
}

// UseResult 从计量里认出用卡的结果；没有时是空串。
func UseResult(ms []convert.Meter) string {
	for _, m := range ms {
		if r, ok := strings.CutPrefix(m.Name, usePrefix); ok && isUseResult(r) {
			return r
		}
	}
	return ""
}

func isUseResult(r string) bool { return slices.Contains(UseResults, r) }
