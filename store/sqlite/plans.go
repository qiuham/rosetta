package sqlite

import (
	"context"
	"database/sql"

	"rosetta/store"
)

// SavePlans 见 store.Store。一批在一个事务里写；旧的不盖新的；账号已删、世代对不上的跳过。
func (d *DB) SavePlans(ctx context.Context, ps []store.Plan) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		for _, p := range ps {
			if _, err := tx.ExecContext(ctx, `INSERT INTO plans (account, name, subscription_until, seen_at)
	SELECT ?, ?, 0, ? WHERE EXISTS (SELECT 1 FROM accounts WHERE id = ? AND (? = 0 OR generation = ?))
	ON CONFLICT (account) DO UPDATE SET name = excluded.name, seen_at = excluded.seen_at WHERE plans.seen_at <= excluded.seen_at`,
				p.Account, p.Name, millis(p.SeenAt), p.Account, p.Gen, p.Gen); err != nil {
				return err
			}
		}
		return nil
	})
}

// Plans 见 store.Store。
func (d *DB) Plans(ctx context.Context) ([]store.Plan, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT account, name, subscription_until, seen_at FROM plans ORDER BY account`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.Plan
	for rows.Next() {
		var p store.Plan
		var at, until int64
		if err := rows.Scan(&p.Account, &p.Name, &until, &at); err != nil {
			return nil, err
		}
		p.SeenAt, p.SubscriptionUntil = fromMillis(at), fromMillis(until)
		out = append(out, p)
	}
	return out, rows.Err()
}
