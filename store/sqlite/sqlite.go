// Package sqlite 是 store.Store 的 SQLite 实现，驱动是纯 Go 的 modernc.org/sqlite（不用 cgo）。
//
// 一个文件可以被几个进程同时打开（rosetta serve 在跑时用命令行加号）：开 WAL，读写互不挡；
// 写事务一开始就拿写锁（_txlock=immediate），拿不到时等 busy_timeout（5 秒）。
// 数据库文件权限 0600（WAL 和 shm 文件跟着它的权限建）。
package sqlite

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"rosetta/account"
	"rosetta/store"
)

// BusyTimeout 是等别的进程放开写锁的上限。
const BusyTimeout = 5 * time.Second

// DB 是一个打开的 SQLite 数据库。并发安全。
type DB struct {
	db   *sql.DB
	rev  *sql.Stmt // 查修订号：每个请求一次，预先准备好
	cred *sql.Stmt // 查凭据：每次尝试一次，预先准备好
}

var _ store.Store = (*DB)(nil)

// Open 打开 path 的数据库，没有就建（目录权限 0700，文件 0600），再把表结构升到最新。
func Open(ctx context.Context, path string) (*DB, error) {
	if strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("数据库路径里不能有 ? 和 #：%s", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("建数据库目录：%w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("打开数据库文件：%w", err)
	}
	_ = f.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, fmt.Errorf("改数据库文件权限：%w", err)
	}
	dsn := fmt.Sprintf("%s?_txlock=immediate&_pragma=busy_timeout(%d)&_pragma=foreign_keys(1)", path, BusyTimeout.Milliseconds())
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if err := retryBusy(ctx, func() error { return setup(ctx, db) }); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("数据库 %s：%w", path, err)
	}
	d := &DB{db: db}
	if d.rev, err = db.PrepareContext(ctx, `SELECT n FROM revision WHERE id = 1`); err == nil {
		d.cred, err = db.PrepareContext(ctx, `SELECT `+bindingColumns+`
	FROM account_credentials c WHERE c.account = ? AND c.slot = ?`)
	}
	if err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

// Close 关掉数据库。
func (d *DB) Close() error {
	var errs []error
	for _, st := range []*sql.Stmt{d.rev, d.cred} {
		if st != nil {
			errs = append(errs, st.Close())
		}
	}
	return errors.Join(append(errs, d.db.Close())...)
}

// setup 开 WAL（记在文件里，以后每次打开都是 WAL），再升级表结构。
func setup(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `PRAGMA journal_mode = WAL`); err != nil {
		return fmt.Errorf("开 WAL：%w", err)
	}
	return migrate(ctx, db)
}

// retryBusy 在 fn 回 SQLITE_BUSY 时隔 20 毫秒重试，最多 BusyTimeout。
// 两个进程同时第一次打开同一个文件时，切 WAL、建表要的锁不走 busy_timeout，会直接回 SQLITE_BUSY。
func retryBusy(ctx context.Context, fn func() error) error {
	deadline := time.Now().Add(BusyTimeout)
	for {
		err := fn()
		var se *sqlite.Error
		if err == nil || !errors.As(err, &se) || se.Code()&0xff != sqlite3.SQLITE_BUSY || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func nowMillis() int64 { return time.Now().UnixMilli() }

// millis 把时刻写成 unix 毫秒；零值写 0。
func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// fromMillis 是 millis 的反向：0 读成零值。
func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// isConstraint 报告 err 是不是违反了唯一约束或主键。
func isConstraint(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	c := se.Code()
	return c == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY || c == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}

// inTx 在一个写事务里跑 fn。
func (d *DB) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func bump(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE revision SET n = n + 1 WHERE id = 1`)
	return err
}

// mustAffect 在 res 没改到任何行时返回 store.ErrNotFound。
func mustAffect(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// Revision 见 store.Store。
func (d *DB) Revision(ctx context.Context) (int64, error) {
	var n int64
	err := d.rev.QueryRowContext(ctx).Scan(&n)
	return n, err
}

// AddAccount 见 store.Store。
func (d *DB) AddAccount(ctx context.Context, a store.Account, c store.Credential) error {
	if a.Platform == "" {
		return fmt.Errorf("账号 %s 要写平台", a.ID)
	}
	if a.MaxConcurrency < 0 {
		return errors.New("并发数不能是负数")
	}
	headers, err := json.Marshal(a.Headers)
	if err != nil {
		return err
	}
	if a.Headers == nil {
		headers = []byte("{}")
	}
	auth := a.Auth
	if auth == "" {
		auth = account.AuthOAuth
	}
	billing := a.Billing
	if billing == "" {
		if auth == account.AuthOAuth {
			billing = account.BillingSubscription
		} else {
			billing = account.BillingMetered
		}
	}
	identity, err := identityJSON(a.Identity)
	if err != nil {
		return err
	}
	inferenceSlot := a.InferenceSlot
	if inferenceSlot == "" {
		inferenceSlot = defaultInferenceSlot(string(auth))
	}
	return d.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO accounts (id, platform, preset, inference_slot, auth, billing, note, proxy, base_url, format,
	options, headers, enabled, created_at, identity, max_concurrency, disabled_reason, disable_cooling)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ID, a.Platform, a.Preset, inferenceSlot, string(auth), string(billing), a.Note, a.Proxy, a.BaseURL, a.Format, a.Options, string(headers),
			boolInt(a.Enabled), millis(orNow(a.CreatedAt)), identity, a.MaxConcurrency, a.DisabledReason, boolInt(a.DisableCooling))
		if isConstraint(err) {
			return fmt.Errorf("账号 %s：%w", a.ID, store.ErrExists)
		}
		if err != nil {
			return err
		}
		if err := insertCredential(ctx, tx, a.ID, inferenceSlot, string(auth), c); err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

func defaultInferenceSlot(auth string) string {
	if auth == "apikey" {
		return "api_key"
	}
	return "oauth"
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func orNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now()
	}
	return t
}

func insertCredential(ctx context.Context, tx *sql.Tx, account, slot, kind string, c store.Credential) error {
	if c.State == "" {
		c.State = store.StateOK
	}
	now := nowMillis()
	_, err := tx.ExecContext(ctx, `INSERT INTO account_credentials
	(account, slot, kind, access_token, refresh_token, id_token, account_id, expires_at, state, project_id, email, updated_at, device_id,
	organization_uuid, organization_name, refreshed_at, refresh_error)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		account, slot, kind, c.AccessToken, c.RefreshToken, c.IDToken, c.AccountID, millis(c.ExpiresAt), c.State, c.ProjectID, c.Email, now, c.DeviceID,
		c.OrganizationUUID, c.OrganizationName, millis(c.Refreshed.At), c.Refreshed.Error)
	if err != nil {
		return err
	}
	if !c.SubscriptionUntil.IsZero() {
		_, err = tx.ExecContext(ctx, `INSERT INTO plans (account, source_slot, name, subscription_until, seen_at) VALUES (?, ?, '', ?, 0)
	ON CONFLICT (account) DO UPDATE SET subscription_until = excluded.subscription_until WHERE plans.source_slot = excluded.source_slot`,
			account, slot, millis(c.SubscriptionUntil))
	}
	return err
}

// DeleteAccount 见 store.Store。凭据、冷却、模型清单、用量靠外键 ON DELETE CASCADE 一起删。
func (d *DB) DeleteAccount(ctx context.Context, id string) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if err := mustAffect(tx.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, id)); err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

// Accounts 见 store.Store。
func (d *DB) Accounts(ctx context.Context) ([]store.Account, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT generation,id, platform, preset, inference_slot, auth, billing, note, proxy, base_url, format, options,
	headers, enabled, created_at, identity, max_concurrency, disabled_reason, disable_cooling
	FROM accounts ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.Account
	for rows.Next() {
		var a store.Account
		var headers, identity string
		var enabled, disableCooling int
		var created int64
		if err := rows.Scan(&a.Gen, &a.ID, &a.Platform, &a.Preset, &a.InferenceSlot, &a.Auth, &a.Billing, &a.Note, &a.Proxy, &a.BaseURL, &a.Format,
			&a.Options, &headers, &enabled, &created, &identity, &a.MaxConcurrency, &a.DisabledReason, &disableCooling); err != nil {
			return nil, err
		}
		a.DisableCooling = disableCooling != 0
		if err := json.Unmarshal([]byte(identity), &a.Identity); err != nil {
			return nil, fmt.Errorf("账号 %s 的身份覆盖不是 JSON：%w", a.ID, err)
		}
		if len(a.Identity) == 0 {
			a.Identity = nil
		}
		if err := json.Unmarshal([]byte(headers), &a.Headers); err != nil {
			return nil, fmt.Errorf("账号 %s 的请求头不是 JSON：%w", a.ID, err)
		}
		if len(a.Headers) == 0 {
			a.Headers = nil
		}
		a.Enabled, a.CreatedAt = enabled != 0, fromMillis(created)
		out = append(out, a)
	}
	return out, rows.Err()
}

// bindingColumns 是 account_credentials 读一行的列（c 是表别名）；订阅到期从来源是这个槽位的订阅快照带出。
const bindingColumns = `c.slot, c.kind, c.access_token, c.refresh_token, c.id_token, c.account_id, c.expires_at, c.state,
	c.project_id, c.email, c.updated_at, c.version, c.device_id, c.organization_uuid, c.organization_name, c.refreshed_at, c.refresh_error,
	COALESCE((SELECT p.subscription_until FROM plans p WHERE p.account = c.account AND p.source_slot = c.slot), 0)`

// Credential 见 store.Store。
func (d *DB) Credential(ctx context.Context, account, slot string) (store.Credential, error) {
	b, err := scanBinding(d.cred.QueryRowContext(ctx, account, slot))
	if errors.Is(err, sql.ErrNoRows) {
		return store.Credential{}, fmt.Errorf("账号 %s 的凭据槽位 %s：%w", account, slot, store.ErrNotFound)
	}
	return b.Credential, err
}

// Credentials 见 store.Store。
func (d *DB) Credentials(ctx context.Context, account string) ([]store.CredentialBinding, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT `+bindingColumns+` FROM account_credentials c WHERE c.account = ? ORDER BY c.slot`, account)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.CredentialBinding
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("账号 %s 的凭据：%w", account, store.ErrNotFound)
	}
	return out, nil
}

// CredentialSlot 见 store.Store。
func (d *DB) CredentialSlot(ctx context.Context, account, slot string) (store.CredentialBinding, error) {
	row := d.db.QueryRowContext(ctx, `SELECT `+bindingColumns+` FROM account_credentials c WHERE c.account = ? AND c.slot = ?`, account, slot)
	b, err := scanBinding(row)
	if errors.Is(err, sql.ErrNoRows) {
		return store.CredentialBinding{}, fmt.Errorf("账号 %s 的凭据槽位 %s：%w", account, slot, store.ErrNotFound)
	}
	return b, err
}

func scanBinding(sc interface{ Scan(...any) error }) (store.CredentialBinding, error) {
	var b store.CredentialBinding
	var exp, upd, refreshed, sub int64
	err := sc.Scan(&b.Slot, &b.Kind, &b.AccessToken, &b.RefreshToken, &b.IDToken, &b.AccountID, &exp, &b.State,
		&b.ProjectID, &b.Email, &upd, &b.Version, &b.DeviceID, &b.OrganizationUUID, &b.OrganizationName, &refreshed, &b.Refreshed.Error, &sub)
	if err != nil {
		return b, err
	}
	b.ExpiresAt, b.UpdatedAt, b.Refreshed.At, b.SubscriptionUntil = fromMillis(exp), fromMillis(upd), fromMillis(refreshed), fromMillis(sub)
	return b, nil
}

// SaveTokens 见 store.Store。
func (d *DB) SaveTokens(ctx context.Context, account, slot string, c store.Credential) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		now := nowMillis()
		res, err := tx.ExecContext(ctx, `UPDATE account_credentials SET access_token = ?, refresh_token = ?, id_token = ?,
	account_id = ?, expires_at = ?, state = ?, updated_at = ?, version = version + 1,
	refresh_error = CASE WHEN ? = 'ok' THEN '' ELSE refresh_error END WHERE account = ? AND slot = ? AND version = ?`,
			c.AccessToken, c.RefreshToken, c.IDToken, c.AccountID, millis(c.ExpiresAt), c.State, now, c.State,
			account, slot, c.Version)
		if err = mustAffect(res, err); err == nil {
			if !c.SubscriptionUntil.IsZero() {
				if _, err := tx.ExecContext(ctx, `INSERT INTO plans (account, source_slot, name, subscription_until, seen_at) VALUES (?, ?, '', ?, 0)
	ON CONFLICT (account) DO UPDATE SET subscription_until = excluded.subscription_until WHERE plans.source_slot = excluded.source_slot`,
					account, slot, millis(c.SubscriptionUntil)); err != nil {
					return err
				}
			} else {
				// 这个槽位的令牌里明确没有到期信息时清掉同来源的旧到期（plan 名和别的来源不动）。
				if _, err := tx.ExecContext(ctx, `UPDATE plans SET subscription_until = 0 WHERE account = ? AND source_slot = ?`, account, slot); err != nil {
					return err
				}
			}
			return nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_credentials WHERE account = ? AND slot = ?`, account, slot).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("账号 %s 的凭据槽位 %s：%w", account, slot, store.ErrNotFound)
		}
		return fmt.Errorf("账号 %s 的凭据槽位 %s：%w", account, slot, store.ErrConflict)
	})
}

// AcquireRefreshLease 见 store.Store。
func (d *DB) AcquireRefreshLease(ctx context.Context, account, slot, holder string, now, until time.Time) (bool, error) {
	if slot == "" {
		return false, errors.New("凭据槽位不能为空")
	}
	var got bool
	err := d.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = ?`, account).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("账号 %s：%w", account, store.ErrNotFound)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO refresh_leases (account, slot, holder, until_at) VALUES (?, ?, ?, ?)
	ON CONFLICT (account, slot) DO UPDATE SET holder = excluded.holder, until_at = excluded.until_at
	WHERE refresh_leases.until_at <= ? OR refresh_leases.holder = excluded.holder`,
			account, slot, holder, millis(until), millis(now))
		if err != nil {
			return err
		}
		k, err := res.RowsAffected()
		got = k > 0
		return err
	})
	return got, err
}

// ReleaseRefreshLease 见 store.Store。
func (d *DB) ReleaseRefreshLease(ctx context.Context, account, slot, holder string) error {
	if slot == "" {
		return errors.New("凭据槽位不能为空")
	}
	_, err := d.db.ExecContext(ctx, `DELETE FROM refresh_leases WHERE account = ? AND slot = ? AND holder = ?`, account, slot, holder)
	return err
}

// SaveRefreshResult 见 store.Store。
func (d *DB) SaveRefreshResult(ctx context.Context, account, slot string, r store.RefreshResult) error {
	return d.updateCredential(ctx, account, slot, `UPDATE account_credentials SET refreshed_at = ?, refresh_error = ? WHERE account = ? AND slot = ?`,
		millis(r.At), r.Error, account, slot)
}

// SaveProjectID 见 store.Store。
func (d *DB) SaveProjectID(ctx context.Context, account, slot, projectID string) error {
	return d.updateCredential(ctx, account, slot, `UPDATE account_credentials SET project_id = ?, updated_at = ? WHERE account = ? AND slot = ?`,
		projectID, nowMillis(), account, slot)
}

// SaveClientIdentity 见 store.Store。
func (d *DB) SaveClientIdentity(ctx context.Context, account, slot string, id store.ClientIdentity) error {
	return d.updateCredential(ctx, account, slot, `UPDATE account_credentials SET
	device_id = CASE WHEN ? = '' THEN device_id ELSE ? END,
	account_id = CASE WHEN ? = '' THEN account_id ELSE ? END,
	email = CASE WHEN ? = '' THEN email ELSE ? END,
	organization_uuid = CASE WHEN ? = '' THEN organization_uuid ELSE ? END,
	organization_name = CASE WHEN ? = '' THEN organization_name ELSE ? END,
	updated_at = ? WHERE account = ? AND slot = ?`, id.DeviceID, id.DeviceID, id.AccountID, id.AccountID, id.Email, id.Email,
		id.OrganizationUUID, id.OrganizationUUID, id.OrganizationName, id.OrganizationName, nowMillis(), account, slot)
}

// SetAccountIdentity 见 store.Store。
func (d *DB) SetAccountIdentity(ctx context.Context, id string, identity map[string]string) error {
	s, err := identityJSON(identity)
	if err != nil {
		return err
	}
	return d.inTx(ctx, func(tx *sql.Tx) error {
		err := mustAffect(tx.ExecContext(ctx, `UPDATE accounts SET identity = ? WHERE id = ?`, s, id))
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("账号 %s：%w", id, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

// UpdateAccount 见 store.Store。
func (d *DB) UpdateAccount(ctx context.Context, id string, ch store.AccountChange) error {
	if ch.RenameTo != nil {
		if err := store.CheckName("名称", *ch.RenameTo); err != nil {
			return err
		}
	}
	if ch.MaxConcurrency != nil && *ch.MaxConcurrency < 0 {
		return fmt.Errorf("账号 %s 的并发上限不能是负数：%d", id, *ch.MaxConcurrency)
	}
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if ch.RenameTo != nil && *ch.RenameTo != id {
			// 改父表 accounts.id 和子表外键在同一事务里做：把外键检查推迟到提交时，提交时两边已经一致。
			if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
				return err
			}
		}
		if err := updateAccount(ctx, tx, id, ch); err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

// updateAccount 在事务里改 ch 里非 nil 的项。一项都没有时只查号在不在。
// 计费方式或产品预设变了，旧的额度快照和套餐名在同一个事务里删掉。
// InferenceSlot 变化时把凭据、租约和来源快照一起迁到新槽位。
// RenameTo 变化时把账号和所有引用（凭据、租约、冷却、模型清单、用量、点数、套餐、待完成的网页登录、请求记录、路由规则里的账号目标）
// 一起换到新名字。
func updateAccount(ctx context.Context, tx *sql.Tx, id string, ch store.AccountChange) error {
	oldBilling, oldPreset, oldInference := "", "", ""
	snapshots := ch.Billing != nil || ch.Preset != nil
	if snapshots || ch.InferenceSlot != nil {
		err := tx.QueryRowContext(ctx, `SELECT billing, preset, inference_slot FROM accounts WHERE id = ?`, id).Scan(&oldBilling, &oldPreset, &oldInference)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("账号 %s：%w", id, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
	}
	newInference := oldInference
	if ch.InferenceSlot != nil {
		newInference = *ch.InferenceSlot
		if newInference == "" {
			return errors.New("推理槽位不能为空")
		}
	}
	newBilling, newPreset := oldBilling, oldPreset
	if ch.Billing != nil {
		newBilling = string(*ch.Billing)
	}
	if ch.Preset != nil {
		newPreset = *ch.Preset
	}
	cleans := snapshots && (newBilling != oldBilling || newPreset != oldPreset)
	if ch.InferenceSlot != nil && newInference != oldInference {
		if oldInference == "" {
			return fmt.Errorf("账号 %s 没有推理槽位，不能改成 %s", id, newInference)
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_credentials WHERE account = ? AND slot = ?`, id, oldInference).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("账号 %s 的推理槽位 %s 没有凭据", id, oldInference)
		}
		if !cleans {
			for _, c := range []struct{ what, query string }{
				{"凭据", `SELECT COUNT(*) FROM account_credentials WHERE account = ? AND slot = ?`},
				{"租约", `SELECT COUNT(*) FROM refresh_leases WHERE account = ? AND slot = ?`},
				{"用量", `SELECT COUNT(*) FROM usage WHERE account = ? AND source_slot = ?`},
			} {
				if err := tx.QueryRowContext(ctx, c.query, id, newInference).Scan(&n); err != nil {
					return err
				}
				if n > 0 {
					return fmt.Errorf("账号 %s 的目标推理槽位 %s 已有%s，不能迁移", id, newInference, c.what)
				}
			}
		}
	}
	sets, args := []string{}, []any{}
	add := func(col string, v any) {
		sets = append(sets, col+" = ?")
		args = append(args, v)
	}
	for _, c := range []struct {
		col string
		v   *string
	}{{"note", ch.Note}, {"proxy", ch.Proxy}, {"base_url", ch.BaseURL}, {"format", ch.Format}, {"preset", ch.Preset}, {"options", ch.Options}} {
		if c.v != nil {
			add(c.col, *c.v)
		}
	}
	if ch.InferenceSlot != nil {
		add("inference_slot", *ch.InferenceSlot)
	}
	if ch.Billing != nil {
		add("billing", string(*ch.Billing))
	}
	if ch.DisableCooling != nil {
		add("disable_cooling", boolInt(*ch.DisableCooling))
	}
	if ch.MaxConcurrency != nil {
		add("max_concurrency", *ch.MaxConcurrency)
	}
	if ch.Enabled != nil {
		if *ch.Enabled {
			add("enabled", 1)
			add("disabled_reason", "")
		} else {
			add("enabled", 0)
			add("disabled_reason", store.ReasonManualDisable)
		}
	}
	if ch.Headers != nil {
		h := []byte("{}")
		if len(*ch.Headers) > 0 {
			var err error
			if h, err = json.Marshal(*ch.Headers); err != nil {
				return err
			}
		}
		add("headers", string(h))
	}
	q := `UPDATE accounts SET id = id WHERE id = ?`
	if len(sets) > 0 {
		q = `UPDATE accounts SET ` + strings.Join(sets, ", ") + ` WHERE id = ?`
	}
	err := mustAffect(tx.ExecContext(ctx, q, append(args, id)...))
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("账号 %s：%w", id, store.ErrNotFound)
	}
	if err != nil {
		return err
	}
	if ch.Enabled != nil && *ch.Enabled {
		if _, err := tx.ExecContext(ctx, `DELETE FROM cooldowns WHERE account = ?`, id); err != nil {
			return err
		}
	}
	if cleans {
		if _, err := tx.ExecContext(ctx, `DELETE FROM usage WHERE account = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM plans WHERE account = ?`, id); err != nil {
			return err
		}
		keep := oldInference
		if keep == "" {
			keep = newInference
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_credentials WHERE account = ? AND slot <> ?`, id, keep); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM refresh_leases WHERE account = ? AND slot <> ?`, id, keep); err != nil {
			return err
		}
	}
	if newInference != oldInference && oldInference != "" {
		for _, c := range []struct{ table, col string }{
			{"account_credentials", "slot"}, {"refresh_leases", "slot"}, {"usage", "source_slot"},
			{"plans", "source_slot"}, {"credits", "source_slot"}, {"oauth_logins", "slot"},
		} {
			if _, err := tx.ExecContext(ctx, `UPDATE `+c.table+` SET `+c.col+` = ? WHERE account = ? AND `+c.col+` = ?`, newInference, id, oldInference); err != nil {
				return err
			}
		}
	}
	if ch.RenameTo != nil && *ch.RenameTo != id {
		to := *ch.RenameTo
		res, err := tx.ExecContext(ctx, `UPDATE accounts SET id = ? WHERE id = ?`, to, id)
		if isConstraint(err) {
			return fmt.Errorf("账号 %s：%w", to, store.ErrExists)
		}
		if err = mustAffect(res, err); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("账号 %s：%w", id, store.ErrNotFound)
			}
			return err
		}
		for _, table := range []string{"account_credentials", "refresh_leases", "cooldowns", "account_models", "usage", "credits",
			"plans", "oauth_logins", "requests"} {
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET account = ? WHERE account = ?`, to, id); err != nil {
				return err
			}
		}
		if err := rewriteRoutingTargets(ctx, tx, store.RoutingAccount, map[string]string{id: to}, true); err != nil {
			return err
		}
	}
	return nil
}

// SetAccountMaxConcurrency 见 store.Store。
func (d *DB) SetAccountMaxConcurrency(ctx context.Context, id string, n int) error {
	if n < 0 {
		return fmt.Errorf("账号 %s 的并发上限不能是负数：%d", id, n)
	}
	return d.inTx(ctx, func(tx *sql.Tx) error {
		err := mustAffect(tx.ExecContext(ctx, `UPDATE accounts SET max_concurrency = ? WHERE id = ?`, n, id))
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("账号 %s：%w", id, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

// SetAccountEnabled 见 store.Store。
func (d *DB) SetAccountEnabled(ctx context.Context, id string, enabled bool, reason string) error {
	return d.setEnabled(ctx, id, 0, enabled, reason)
}

// DisableAccount 见 store.Store。
func (d *DB) DisableAccount(ctx context.Context, id string, gen uint64, reason string) error {
	return d.setEnabled(ctx, id, gen, false, reason)
}

// setEnabled 启用或停用账号；gen 不是 0 时只改这一代的。
func (d *DB) setEnabled(ctx context.Context, id string, gen uint64, enabled bool, reason string) error {
	if enabled {
		reason = ""
	}
	return d.inTx(ctx, func(tx *sql.Tx) error {
		err := mustAffect(tx.ExecContext(ctx, `UPDATE accounts SET enabled = ?, disabled_reason = ? WHERE id = ? AND (? = 0 OR generation = ?)`,
			boolInt(enabled), reason, id, gen, gen))
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("账号 %s：%w", id, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

// identityJSON 把身份覆盖写成 JSON；nil 写 {}。
func identityJSON(m map[string]string) (string, error) {
	if len(m) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// updateCredential 在一个事务里改一个账号槽位的凭据行。没有这一行时返回带账号、槽位的 ErrNotFound。
func (d *DB) updateCredential(ctx context.Context, account, slot, query string, args ...any) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		err := mustAffect(tx.ExecContext(ctx, query, args...))
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("账号 %s 的凭据槽位 %s：%w", account, slot, store.ErrNotFound)
		}
		return err
	})
}

// SaveSlotCredential 见 store.Store。
func (d *DB) SaveSlotCredential(ctx context.Context, account, slot, kind string, c store.Credential) error {
	if slot == "" {
		return errors.New("凭据槽位不能为空")
	}
	now := nowMillis()
	state := c.State
	if state == "" {
		state = store.StateOK
	}
	return d.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = ?`, account).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("账号 %s：%w", account, store.ErrNotFound)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_credentials
	(account, slot, kind, access_token, refresh_token, id_token, account_id, expires_at, state, updated_at, version, project_id, email, device_id,
	 organization_uuid, organization_name, refreshed_at, refresh_error)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', '', '', '', '', 0, '')
ON CONFLICT (account, slot) DO UPDATE SET kind = excluded.kind, access_token = excluded.access_token, refresh_token = excluded.refresh_token,
	id_token = excluded.id_token, account_id = excluded.account_id, expires_at = excluded.expires_at, state = excluded.state,
	updated_at = excluded.updated_at, version = account_credentials.version + 1, refreshed_at = 0, refresh_error = ''`,
			account, slot, kind, c.AccessToken, c.RefreshToken, c.IDToken, c.AccountID, millis(c.ExpiresAt), state, now); err != nil {
			return err
		}
		// 重新授权了新凭据：旧凭据的刷新租约作废。
		_, err := tx.ExecContext(ctx, `DELETE FROM refresh_leases WHERE account = ? AND slot = ?`, account, slot)
		return err
	})
}

// ReplaceSlotCredential 见 store.Store。
func (d *DB) ReplaceSlotCredential(ctx context.Context, account, slot, fromRefreshToken, refreshToken, accessToken string, expiresAt time.Time) (bool, error) {
	if slot == "" {
		return false, errors.New("凭据槽位不能为空")
	}
	now := nowMillis()
	res, err := d.db.ExecContext(ctx, `UPDATE account_credentials SET refresh_token = ?, access_token = ?, expires_at = ?, state = ?,
	updated_at = ?, refreshed_at = ?, version = version + 1, refresh_error = '' WHERE account = ? AND slot = ? AND refresh_token = ?`,
		refreshToken, accessToken, millis(expiresAt), store.StateOK, now, now, account, slot, fromRefreshToken)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteSlotCredential 见 store.Store。
func (d *DB) DeleteSlotCredential(ctx context.Context, account, slot string) error {
	if slot == "" {
		return errors.New("凭据槽位不能为空")
	}
	return d.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = ?`, account).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("账号 %s：%w", account, store.ErrNotFound)
		}
		for _, q := range []string{
			`DELETE FROM account_credentials WHERE account = ? AND slot = ?`,
			`DELETE FROM refresh_leases WHERE account = ? AND slot = ?`,
			`DELETE FROM usage WHERE account = ? AND source_slot = ?`,
			`DELETE FROM plans WHERE account = ? AND source_slot = ?`,
			`DELETE FROM credits WHERE account = ? AND source_slot = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, account, slot); err != nil {
				return err
			}
		}
		return nil
	})
}

// AddKey 见 store.Store。
func (d *DB) AddKey(ctx context.Context, k store.Key) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if err := userExists(ctx, tx, k.User); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO keys (name, sha256, user_name, created_at) VALUES (?, ?, ?, ?)`,
			k.Name, hex.EncodeToString(k.SHA256[:]), k.User, millis(orNow(k.CreatedAt)))
		if isConstraint(err) {
			return fmt.Errorf("key %s（名字或 sha256 重复）：%w", k.Name, store.ErrExists)
		}
		if err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

// userExists 在 name 这个用户不存在时返回带名字的 ErrNotFound。
func userExists(ctx context.Context, tx *sql.Tx, name string) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE name = ?`, name).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("用户 %s：%w", name, store.ErrNotFound)
	}
	return nil
}

// SetKeyUser 见 store.Store。
func (d *DB) SetKeyUser(ctx context.Context, name, user string) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if err := userExists(ctx, tx, user); err != nil {
			return err
		}
		if err := mustAffect(tx.ExecContext(ctx, `UPDATE keys SET user_name = ? WHERE name = ?`, user, name)); err != nil {
			return fmt.Errorf("key %s：%w", name, err)
		}
		return bump(ctx, tx)
	})
}

// DeleteKey 见 store.Store。
func (d *DB) DeleteKey(ctx context.Context, name string) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		if err := mustAffect(tx.ExecContext(ctx, `DELETE FROM keys WHERE name = ?`, name)); err != nil {
			return err
		}
		return bump(ctx, tx)
	})
}

// Keys 见 store.Store。
func (d *DB) Keys(ctx context.Context) ([]store.Key, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT name, sha256, user_name, created_at FROM keys ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.Key
	for rows.Next() {
		var k store.Key
		var sum string
		var created int64
		if err := rows.Scan(&k.Name, &sum, &k.User, &created); err != nil {
			return nil, err
		}
		b, err := hex.DecodeString(sum)
		if err != nil || len(b) != len(k.SHA256) {
			return nil, fmt.Errorf("key %s 的 sha256 写坏了", k.Name)
		}
		copy(k.SHA256[:], b)
		k.CreatedAt = fromMillis(created)
		out = append(out, k)
	}
	return out, rows.Err()
}
