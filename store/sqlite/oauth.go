package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"rosetta/store"
)

// SaveOAuthLogin 见 store.Store。顺手清掉 now 时已经过期的行。
func (d *DB) SaveOAuthLogin(ctx context.Context, l store.OAuthLogin, now time.Time) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_logins WHERE expires_at <= ?`, millis(now)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO oauth_logins
	(state, platform, slot, account, relogin, verifier, user_name, settings, proxy, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (state) DO UPDATE SET platform = excluded.platform, slot = excluded.slot, account = excluded.account, relogin = excluded.relogin,
	verifier = excluded.verifier, user_name = excluded.user_name, settings = excluded.settings, proxy = excluded.proxy,
	created_at = excluded.created_at, expires_at = excluded.expires_at`,
			l.State, l.Platform, l.Slot, l.Account, boolInt(l.Relogin), l.Verifier, l.User, l.Settings, l.Proxy, millis(l.CreatedAt), millis(l.ExpiresAt))
		return err
	})
}

// TakeOAuthLogin 见 store.Store：在一个事务里取、判断用户和过期、删行；别的管理员来取时不删。
func (d *DB) TakeOAuthLogin(ctx context.Context, state, user string, now time.Time) (*store.OAuthLogin, bool, error) {
	var l store.OAuthLogin
	var relogin int
	var created, expires int64
	found := false
	err := d.inTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT state, platform, slot, account, relogin, verifier, user_name, settings, proxy, created_at, expires_at
FROM oauth_logins WHERE state = ?`, state).Scan(&l.State, &l.Platform, &l.Slot, &l.Account, &relogin, &l.Verifier, &l.User,
			&l.Settings, &l.Proxy, &created, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		if !fromMillis(expires).After(now) {
			_, err = tx.ExecContext(ctx, `DELETE FROM oauth_logins WHERE state = ?`, state)
			l = store.OAuthLogin{}
			found = false
			return err
		}
		if l.User != user {
			return nil // 不动这一行
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_logins WHERE state = ?`, state); err != nil {
			return err
		}
		l.Relogin = relogin != 0
		l.CreatedAt, l.ExpiresAt = fromMillis(created), fromMillis(expires)
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	if l.User != user {
		l.Relogin = relogin != 0
		l.CreatedAt, l.ExpiresAt = fromMillis(created), fromMillis(expires)
		return &l, true, nil
	}
	return &l, false, nil
}

// PeekOAuthLogin 见 store.Store：取一行但不删；过期或不是 user 的语义同 TakeOAuthLogin。
func (d *DB) PeekOAuthLogin(ctx context.Context, state, user string, now time.Time) (*store.OAuthLogin, bool, error) {
	var l store.OAuthLogin
	var relogin int
	var created, expires int64
	found := false
	err := d.inTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT state, platform, slot, account, relogin, verifier, user_name, settings, proxy, created_at, expires_at
FROM oauth_logins WHERE state = ?`, state).Scan(&l.State, &l.Platform, &l.Slot, &l.Account, &relogin, &l.Verifier, &l.User,
			&l.Settings, &l.Proxy, &created, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !fromMillis(expires).After(now) {
			_, err = tx.ExecContext(ctx, `DELETE FROM oauth_logins WHERE state = ?`, state)
			l = store.OAuthLogin{}
			return err
		}
		found = true
		l.Relogin = relogin != 0
		l.CreatedAt, l.ExpiresAt = fromMillis(created), fromMillis(expires)
		return nil
	})
	if err != nil || !found {
		return nil, false, err
	}
	if l.User != user {
		return &l, true, nil
	}
	return &l, false, nil
}

// DeleteOAuthLogin 见 store.Store。
func (d *DB) DeleteOAuthLogin(ctx context.Context, state string) error {
	_, err := d.db.ExecContext(ctx, `DELETE FROM oauth_logins WHERE state = ?`, state)
	return err
}
