package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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

// rewriteRoutingTargets 把路由规则里 type 为 typ 的目标 target_id 按 renames 换名；touch 为真时同时改 updated_at。
func rewriteRoutingTargets(ctx context.Context, tx *sql.Tx, typ string, renames map[string]string, touch bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, stages FROM routing_rules`)
	if err != nil {
		return fmt.Errorf("读路由规则：%w", err)
	}
	type update struct {
		id  int64
		txt string
	}
	var updates []update
	for rows.Next() {
		var id int64
		var stages string
		if err := rows.Scan(&id, &stages); err != nil {
			_ = rows.Close()
			return fmt.Errorf("读路由规则：%w", err)
		}
		dec := json.NewDecoder(strings.NewReader(stages))
		dec.UseNumber()
		var list []map[string]any
		if err := dec.Decode(&list); err != nil {
			_ = rows.Close()
			return fmt.Errorf("路由规则 %d 的 stages 读不懂：%w", id, err)
		}
		changed := false
		for _, st := range list {
			targets, _ := st["targets"].([]any)
			kept := make([]any, 0, len(targets))
			seen := map[string]bool{}
			for _, t := range targets {
				m, _ := t.(map[string]any)
				if m != nil {
					if m["type"] == typ {
						if idv, ok := m["target_id"].(string); ok {
							if nv, ok := renames[idv]; ok {
								m["target_id"] = nv
								changed = true
							}
						}
					}
					if typv, ok := m["type"].(string); ok {
						if idv, ok := m["target_id"].(string); ok {
							key := typv + "\x00" + idv
							if seen[key] {
								changed = true
								continue
							}
							seen[key] = true
						}
					}
				}
				kept = append(kept, t)
			}
			if len(kept) != len(targets) {
				st["targets"] = kept
			}
		}
		if !changed {
			continue
		}
		out, err := json.Marshal(list)
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("路由规则 %d 写不回去：%w", id, err)
		}
		updates = append(updates, update{id, string(out)})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("读路由规则：%w", err)
	}
	_ = rows.Close()
	for _, u := range updates {
		if touch {
			if _, err := tx.ExecContext(ctx, `UPDATE routing_rules SET stages = ?, updated_at = ? WHERE id = ?`, u.txt, nowMillis(), u.id); err != nil {
				return fmt.Errorf("改路由规则 %d：%w", u.id, err)
			}
		} else if _, err := tx.ExecContext(ctx, `UPDATE routing_rules SET stages = ? WHERE id = ?`, u.txt, u.id); err != nil {
			return fmt.Errorf("改路由规则 %d：%w", u.id, err)
		}
	}
	return nil
}
