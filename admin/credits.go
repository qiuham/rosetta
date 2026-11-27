package admin

import (
	"errors"
	"net/http"
	"time"

	"rosetta/store"
)

// creditsItem 是号卡片上的重置卡（v3-credits）和 API key 号的账户余额（v4-billing）。卡的编号不给网页（用卡时后端自己挑第一张）。
// 例：{"cards":2,"cards_expire_at":"2026-12-03T08:00:00+08:00","cards_at":…,"balance":null,"balance_at":null}。
type creditsItem struct {
	Cards         int      `json:"cards"`           // 还能用几次（没到期的卡合计）；0 是没有卡或没查过
	CardsExpireAt *string  `json:"cards_expire_at"` // 这些卡里最早的到期时刻；不知道时 null
	CardsAt       *string  `json:"cards_at"`        // 卡是哪个时刻查到的；没查过是 null
	Balance       *float64 `json:"balance"`         // 账户余额（API key 号）；没有余额接口、没查过是 null
	BalanceAt     *string  `json:"balance_at"`
	Currency      string   `json:"currency"` // 余额的币种，例 CNY、USD；余额接口不说时为空
}

// creditsOf 把存下的卡、余额写成网页用的样子。到期了的、次数用完的卡不算。
func creditsOf(c store.Credits, now time.Time) creditsItem {
	out := creditsItem{CardsAt: stamp(c.CardsAt), BalanceAt: stamp(c.BalanceAt)}
	var first time.Time
	for _, k := range c.Cards {
		if k.Left <= 0 || !k.ExpiresAt.IsZero() && !k.ExpiresAt.After(now) {
			continue
		}
		out.Cards += k.Left
		if !k.ExpiresAt.IsZero() && (first.IsZero() || k.ExpiresAt.Before(first)) {
			first = k.ExpiresAt
		}
	}
	out.CardsExpireAt = stamp(first)
	if c.HasBalance && !c.BalanceAt.IsZero() {
		b := c.Balance
		out.Balance, out.Currency = &b, c.Currency
	}
	return out
}

// useCard 在一个号上用一张重置卡（Deps.UseCard）。
func (a *Admin) useCard(w http.ResponseWriter, r *http.Request) {
	if a.d.UseCard == nil {
		writeError(w, http.StatusNotFound, "不支持重置卡")
		return
	}
	res, err := a.d.UseCard(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, ErrCardUnsupported):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusOK, res)
	}
}
