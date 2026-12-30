package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"rosetta/store"
)

// cardRow 是 credits.cards 里一张卡的写法：到期时刻存 Unix 秒（0 是不知道）。
type cardRow struct {
	ID      string `json:"id"`
	Left    int    `json:"left"`
	Expires int64  `json:"expires_at"`
	Source  string `json:"source"`
}

// SaveCredits 见 store.Store。一批在一个事务里写；卡和余额各看各的时刻，旧的不盖新的；账号已删、世代对不上的跳过。
func (d *DB) SaveCredits(ctx context.Context, cs []store.Credits) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		for _, c := range cs {
			var inference string
			err := tx.QueryRowContext(ctx, `SELECT inference_slot FROM accounts WHERE id = ? AND (? = 0 OR generation = ?)`, c.Account, c.Gen, c.Gen).Scan(&inference)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if c.SourceSlot != "" && c.SourceSlot != inference {
				return fmt.Errorf("credits 来源槽位 %q 和账号 %s 的推理槽位 %q 不一致", c.SourceSlot, c.Account, inference)
			}
			// 有这个号（世代也对）时总影响一行：没有这一行就加，有就原样
			err = mustAffect(tx.ExecContext(ctx, `INSERT INTO credits (account, source_slot, cards, cards_at, balance, currency, balance_at)
	SELECT id, ?, '[]', 0, NULL, '', 0 FROM accounts WHERE id = ? AND (? = 0 OR generation = ?)
	ON CONFLICT (account) DO UPDATE SET account = excluded.account`, inference, c.Account, c.Gen, c.Gen))
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if !c.CardsAt.IsZero() {
				rows := make([]cardRow, 0, len(c.Cards))
				for _, k := range c.Cards {
					r := cardRow{ID: k.ID, Left: k.Left, Source: k.Source}
					if !k.ExpiresAt.IsZero() {
						r.Expires = k.ExpiresAt.Unix()
					}
					rows = append(rows, r)
				}
				b, err := json.Marshal(rows)
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE credits SET cards = ?, cards_at = ? WHERE account = ? AND cards_at <= ?`,
					string(b), millis(c.CardsAt), c.Account, millis(c.CardsAt)); err != nil {
					return err
				}
			}
			if !c.BalanceAt.IsZero() {
				var bal any
				if c.HasBalance {
					bal = c.Balance
				}
				if _, err := tx.ExecContext(ctx, `UPDATE credits SET balance = ?, currency = ?, balance_at = ? WHERE account = ? AND balance_at <= ?`,
					bal, c.Currency, millis(c.BalanceAt), c.Account, millis(c.BalanceAt)); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// Credits 见 store.Store。
func (d *DB) Credits(ctx context.Context) ([]store.Credits, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT account, source_slot, cards, cards_at, balance, currency, balance_at FROM credits ORDER BY account`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.Credits
	for rows.Next() {
		var c store.Credits
		var cards string
		var cardsAt, balanceAt int64
		var bal sql.NullFloat64
		if err := rows.Scan(&c.Account, &c.SourceSlot, &cards, &cardsAt, &bal, &c.Currency, &balanceAt); err != nil {
			return nil, err
		}
		var rs []cardRow
		if err := json.Unmarshal([]byte(cards), &rs); err != nil {
			return nil, err
		}
		for _, r := range rs {
			k := store.Card{ID: r.ID, Left: r.Left, Source: r.Source}
			if r.Expires > 0 {
				k.ExpiresAt = time.Unix(r.Expires, 0)
			}
			c.Cards = append(c.Cards, k)
		}
		c.CardsAt, c.BalanceAt = fromMillis(cardsAt), fromMillis(balanceAt)
		c.Balance, c.HasBalance = bal.Float64, bal.Valid
		out = append(out, c)
	}
	return out, rows.Err()
}
