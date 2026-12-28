package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"rosetta/store"
)

// RoutingRules 见 store.Store。
func (d *DB) RoutingRules(ctx context.Context) ([]store.RoutingRule, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT id, pattern, enabled, strategy, fallback_rest, sort_order, note, updated_at
	FROM routing_rules ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	var rules []store.RoutingRule
	at := map[int64]int{}
	for rows.Next() {
		var r store.RoutingRule
		var enabled, fallback int
		var updated int64
		if err := rows.Scan(&r.ID, &r.Pattern, &enabled, &r.Strategy, &fallback, &r.SortOrder, &r.Note, &updated); err != nil {
			_ = rows.Close()
			return nil, err
		}
		r.Enabled, r.FallbackRest, r.UpdatedAt = enabled != 0, fallback != 0, fromMillis(updated)
		at[r.ID] = len(rules)
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(rules) == 0 {
		return []store.RoutingRule{}, nil
	}
	trows, err := d.db.QueryContext(ctx, `SELECT rule_id, tier, seq, target_type, target_id, weight
	FROM routing_targets ORDER BY rule_id, tier, seq`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = trows.Close() }()
	for trows.Next() {
		var id int64
		var t store.RoutingTarget
		if err := trows.Scan(&id, &t.Tier, &t.Seq, &t.Type, &t.TargetID, &t.Weight); err != nil {
			return nil, err
		}
		if i, ok := at[id]; ok {
			rules[i].Targets = append(rules[i].Targets, t)
		}
	}
	return rules, trows.Err()
}

// SaveRoutingRule 见 store.Store。
func (d *DB) SaveRoutingRule(ctx context.Context, r *store.RoutingRule) error {
	if r == nil {
		return errors.New("路由规则不能为空")
	}
	r.Pattern = strings.TrimSpace(r.Pattern)
	if r.Pattern == "" {
		return errors.New("路由规则要写模型匹配模式")
	}
	if r.Strategy == "" {
		r.Strategy = "round_robin"
	}
	now := time.Now().UTC()
	if !r.UpdatedAt.IsZero() {
		now = r.UpdatedAt
	}
	err := d.inTx(ctx, func(tx *sql.Tx) error {
		if r.ID == 0 {
			res, err := tx.ExecContext(ctx, `INSERT INTO routing_rules (pattern, enabled, strategy, fallback_rest, sort_order, note, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, r.Pattern, boolInt(r.Enabled), r.Strategy, boolInt(r.FallbackRest), r.SortOrder, r.Note, millis(now))
			if isConstraint(err) {
				return fmt.Errorf("%w：模型匹配模式 %s 已经有规则了", store.ErrExists, r.Pattern)
			}
			if err != nil {
				return err
			}
			r.ID, err = res.LastInsertId()
			if err != nil {
				return err
			}
		} else {
			res, err := tx.ExecContext(ctx, `UPDATE routing_rules SET pattern = ?, enabled = ?, strategy = ?, fallback_rest = ?, sort_order = ?,
			note = ?, updated_at = ? WHERE id = ?`, r.Pattern, boolInt(r.Enabled), r.Strategy, boolInt(r.FallbackRest), r.SortOrder, r.Note, millis(now), r.ID)
			if isConstraint(err) {
				return fmt.Errorf("%w：模型匹配模式 %s 已经有规则了", store.ErrExists, r.Pattern)
			}
			if err := mustAffect(res, err); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM routing_targets WHERE rule_id = ?`, r.ID); err != nil {
			return err
		}
		for i := range r.Targets {
			t := &r.Targets[i]
			if t.Weight <= 0 {
				t.Weight = 1
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO routing_targets (rule_id, tier, seq, target_type, target_id, weight)
			VALUES (?, ?, ?, ?, ?, ?)`, r.ID, t.Tier, t.Seq, t.Type, t.TargetID, t.Weight); err != nil {
				return err
			}
		}
		return bump(ctx, tx)
	})
	if err != nil {
		return err
	}
	r.UpdatedAt = now
	return nil
}

// DeleteRoutingRule 见 store.Store。
func (d *DB) DeleteRoutingRule(ctx context.Context, id int64) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM routing_targets WHERE rule_id = ?`, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM routing_rules WHERE id = ?`, id)
		if err := mustAffect(res, err); err != nil {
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
		for _, id := range ids {
			if seen[id] {
				return store.ErrNotFound
			}
			seen[id] = true
		}
		for i, id := range ids {
			res, err := tx.ExecContext(ctx, `UPDATE routing_rules SET sort_order = ? WHERE id = ?`, i, id)
			if err := mustAffect(res, err); err != nil {
				return err
			}
		}
		return bump(ctx, tx)
	})
}
