package sqlite

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"rosetta/store"
)

// AddUser 见 store.Store。
func (d *DB) AddUser(ctx context.Context, u store.User) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO users
	(name, admin, enabled, note, password_hash, failed, locked_until, password_at, created_at)
	VALUES (?, ?, ?, ?, ?, 0, 0, ?, ?)`,
			u.Name, boolInt(u.Admin), boolInt(u.Enabled), u.Note, u.PasswordHash, millis(u.PasswordAt), millis(orNow(u.CreatedAt)))
		if isConstraint(err) {
			return fmt.Errorf("用户 %s：%w", u.Name, store.ErrExists)
		}
		if err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

// UpdateUser 见 store.Store。
func (d *DB) UpdateUser(ctx context.Context, name string, ch store.UserChange) error {
	var sets []string
	var args []any
	if ch.Admin != nil {
		sets, args = append(sets, "admin = ?"), append(args, boolInt(*ch.Admin))
	}
	if ch.Enabled != nil {
		sets, args = append(sets, "enabled = ?"), append(args, boolInt(*ch.Enabled))
	}
	if ch.Note != nil {
		sets, args = append(sets, "note = ?"), append(args, *ch.Note)
	}
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if err := userExists(ctx, tx, name); err != nil {
			return err
		}
		if len(sets) > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET `+strings.Join(sets, ", ")+` WHERE name = ?`, append(args, name)...); err != nil {
				return err
			}
		}
		if (ch.Admin != nil && !*ch.Admin) || (ch.Enabled != nil && !*ch.Enabled) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM user_sessions WHERE user_name = ?`, name); err != nil {
				return err
			}
		}
		return bump(ctx, tx)
	})
}

// SetPassword 见 store.Store。
func (d *DB) SetPassword(ctx context.Context, name, hash string, at time.Time) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		err := mustAffect(tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, password_at = ?, failed = 0, locked_until = 0
	WHERE name = ?`, hash, millis(at), name))
		if err != nil {
			return fmt.Errorf("用户 %s：%w", name, err)
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM user_sessions WHERE user_name = ?`, name)
		return err
	})
}

// DeleteUser 见 store.Store。key 和会话靠外键 ON DELETE CASCADE 一起删。
func (d *DB) DeleteUser(ctx context.Context, name string) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if err := mustAffect(tx.ExecContext(ctx, `DELETE FROM users WHERE name = ?`, name)); err != nil {
			return fmt.Errorf("用户 %s：%w", name, err)
		}
		return bump(ctx, tx)
	})
}

const userColumns = `name, admin, enabled, note, password_hash, failed, locked_until, password_at, created_at`

func scanUser(sc interface{ Scan(...any) error }) (store.User, error) {
	var u store.User
	var admin, enabled int
	var locked, pwAt, created int64
	err := sc.Scan(&u.Name, &admin, &enabled, &u.Note, &u.PasswordHash, &u.Failed, &locked, &pwAt, &created)
	u.Admin, u.Enabled = admin != 0, enabled != 0
	u.LockedUntil, u.PasswordAt, u.CreatedAt = fromMillis(locked), fromMillis(pwAt), fromMillis(created)
	return u, err
}

// User 见 store.Store。
func (d *DB) User(ctx context.Context, name string) (store.User, error) {
	u, err := scanUser(d.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return u, fmt.Errorf("用户 %s：%w", name, store.ErrNotFound)
	}
	return u, err
}

// Users 见 store.Store。
func (d *DB) Users(ctx context.Context) ([]store.User, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT `+userColumns+` FROM users ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// LoginFailed 见 store.Store。读和写在同一个写事务里，几个请求同时输错也一次不漏。
func (d *DB) LoginFailed(ctx context.Context, name string, now time.Time, maxFailed int, lock time.Duration) (time.Time, error) {
	var until time.Time
	err := d.inTx(ctx, func(tx *sql.Tx) error {
		var failed int
		err := tx.QueryRowContext(ctx, `SELECT failed FROM users WHERE name = ?`, name).Scan(&failed)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("用户 %s：%w", name, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		failed++
		if failed >= maxFailed {
			until, failed = now.Add(lock), 0
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET failed = ?, locked_until = ? WHERE name = ?`, failed, millis(until), name)
		return err
	})
	return until, err
}

// StartSession 见 store.Store。
func (d *DB) StartSession(ctx context.Context, s store.Session) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET failed = 0, locked_until = 0 WHERE name = ?`, s.User); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_sessions WHERE user_name = ? AND expires_at <= ?`,
			s.User, millis(orNow(s.CreatedAt))); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO user_sessions (token_sha256, user_name, created_at, expires_at) VALUES (?, ?, ?, ?)`,
			hex.EncodeToString(s.SHA256[:]), s.User, millis(orNow(s.CreatedAt)), millis(s.ExpiresAt))
		return err
	})
}

// Session 见 store.Store。
func (d *DB) Session(ctx context.Context, sum [32]byte) (store.Session, error) {
	s := store.Session{SHA256: sum}
	var created, expires int64
	err := d.db.QueryRowContext(ctx, `SELECT user_name, created_at, expires_at FROM user_sessions WHERE token_sha256 = ?`,
		hex.EncodeToString(sum[:])).Scan(&s.User, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return s, store.ErrNotFound
	}
	s.CreatedAt, s.ExpiresAt = fromMillis(created), fromMillis(expires)
	return s, err
}

// DeleteSession 见 store.Store。
func (d *DB) DeleteSession(ctx context.Context, sum [32]byte) error {
	_, err := d.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE token_sha256 = ?`, hex.EncodeToString(sum[:]))
	return err
}

// ActiveSessions 见 store.Store。
func (d *DB) ActiveSessions(ctx context.Context, now time.Time) (map[string]int, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT user_name, COUNT(*) FROM user_sessions WHERE expires_at > ? GROUP BY user_name`, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var name string
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			return nil, err
		}
		out[name] = n
	}
	return out, rows.Err()
}
