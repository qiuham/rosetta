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

// RoutingRules 见 store.Store。
func (d *DB) RoutingRules(ctx context.Context) ([]store.RoutingRule, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT id, pattern, enabled, position, stages, strategy, rebind_on, on_exhausted, note, updated_at
	FROM routing_rules ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []store.RoutingRule{}
	for rows.Next() {
		var r store.RoutingRule
		var enabled int
		var stages string
		var updated int64
		if err := rows.Scan(&r.ID, &r.Pattern, &enabled, &r.Position, &stages, &r.Strategy, &r.RebindOn, &r.OnExhausted, &r.Note, &updated); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(stages), &r.Stages); err != nil {
			return nil, fmt.Errorf("路由规则 %s 的阶段不是 JSON：%w", r.Pattern, err)
		}
		r.Enabled, r.UpdatedAt = enabled != 0, fromMillis(updated)
		out = append(out, r)
	}
	return out, rows.Err()
}

// SaveRoutingRule 见 store.Store。
func (d *DB) SaveRoutingRule(ctx context.Context, r *store.RoutingRule) error {
	if r == nil {
		return errors.New("路由规则不能为空")
	}
	if err := r.Normalize(); err != nil {
		return err
	}
	stages, err := json.Marshal(r.Stages)
	if err != nil {
		return err
	}
	now := time.UnixMilli(nowMillis())
	id := r.ID
	err = d.inTx(ctx, func(tx *sql.Tx) error {
		args := []any{r.Pattern, boolInt(r.Enabled), r.Position, string(stages), r.Strategy, r.RebindOn, r.OnExhausted, r.Note, millis(now)}
		var res sql.Result
		var err error
		if id == 0 {
			res, err = tx.ExecContext(ctx, `INSERT INTO routing_rules
	(pattern, enabled, position, stages, strategy, rebind_on, on_exhausted, note, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
		} else {
			res, err = tx.ExecContext(ctx, `UPDATE routing_rules SET pattern = ?, enabled = ?, position = ?, stages = ?, strategy = ?,
	rebind_on = ?, on_exhausted = ?, note = ?, updated_at = ? WHERE id = ?`, append(args, id)...)
		}
		if isConstraint(err) {
			return fmt.Errorf("模型匹配模式 %s 的路由规则%w", r.Pattern, store.ErrExists)
		}
		if err := mustAffect(res, err); err != nil {
			return err
		}
		if id == 0 {
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		}
		return bump(ctx, tx)
	})
	if err != nil {
		return err
	}
	r.ID, r.UpdatedAt = id, now
	return nil
}

// DeleteRoutingRule 见 store.Store。
func (d *DB) DeleteRoutingRule(ctx context.Context, id int64) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if err := mustAffect(tx.ExecContext(ctx, `DELETE FROM routing_rules WHERE id = ?`, id)); err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

// ReorderRoutingRules 见 store.Store。
func (d *DB) ReorderRoutingRules(ctx context.Context, ids []int64) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		var total int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM routing_rules`).Scan(&total); err != nil {
			return err
		}
		if total != len(ids) {
			return store.ErrNotFound
		}
		seen := make(map[int64]bool, len(ids))
		for i, id := range ids {
			if seen[id] {
				return store.ErrNotFound
			}
			seen[id] = true
			if err := mustAffect(tx.ExecContext(ctx, `UPDATE routing_rules SET position = ? WHERE id = ?`, i, id)); err != nil {
				return err
			}
		}
		return bump(ctx, tx)
	})
}
