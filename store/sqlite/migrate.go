package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

// baseVersion 是下面 migrations 第一项的版本号。更早的表结构不在这里升级：旧库直接拒绝启动，
// 要重建数据库（一次性离线搬运凭据等静态配置）。
const baseVersion = 37

// migrations 是按序执行的表结构改动。第 i 项是版本 baseVersion+i。只往后加，不改已有的项。
//
// 写法照顾以后的 PostgreSQL：时刻存 BIGINT（unix 毫秒），布尔存 INTEGER（0、1），JSON 存 TEXT，
// 改写用 INSERT … ON CONFLICT … DO UPDATE，两边语义一样。
var migrations = []string{
	// 第 37 版：整份干净的 schema（单账号单主凭据 + 可选固定 account_quota_oauth）。
	// 列名写 user_name 不写 user：user 在 PostgreSQL 里是保留字。
	`
CREATE TABLE revision (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	n  BIGINT NOT NULL
);
INSERT INTO revision (id, n) VALUES (1, 0);

CREATE TABLE accounts (
 generation INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
	platform        TEXT NOT NULL,
	preset          TEXT NOT NULL DEFAULT '',
	auth            TEXT NOT NULL,
	billing         TEXT NOT NULL DEFAULT '',
	format          TEXT NOT NULL,
	note            TEXT NOT NULL,
	proxy           TEXT NOT NULL,
	base_url        TEXT NOT NULL,
	options         TEXT NOT NULL,
	headers         TEXT NOT NULL,
	identity        TEXT NOT NULL,
	max_concurrency INTEGER NOT NULL,
	enabled         INTEGER NOT NULL,
	disabled_reason TEXT NOT NULL,
	disable_cooling INTEGER NOT NULL,
	created_at      BIGINT NOT NULL
);

CREATE TABLE credentials (
	account            TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	access_token       TEXT NOT NULL,
	refresh_token      TEXT NOT NULL,
	id_token           TEXT NOT NULL,
	account_id         TEXT NOT NULL,
	expires_at         BIGINT NOT NULL,
	state              TEXT NOT NULL,
	updated_at         BIGINT NOT NULL,
	version            BIGINT NOT NULL DEFAULT 0,
	project_id         TEXT NOT NULL,
	email              TEXT NOT NULL,
	device_id          TEXT NOT NULL,
	organization_uuid  TEXT NOT NULL,
	organization_name  TEXT NOT NULL,
	refreshed_at       BIGINT NOT NULL DEFAULT 0,
	refresh_error      TEXT NOT NULL DEFAULT ''
);

CREATE TABLE refresh_leases (
	account  TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	holder   TEXT NOT NULL,
	until_at BIGINT NOT NULL
);

CREATE TABLE cooldowns (
	account  TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	model    TEXT NOT NULL,
	until_at BIGINT NOT NULL,
	reason   TEXT NOT NULL,
	rule     TEXT NOT NULL,
	level    INTEGER NOT NULL,
	PRIMARY KEY (account, model)
);

CREATE TABLE account_models (
	account    TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	models     TEXT NOT NULL,
	fetched_at BIGINT NOT NULL,
	error      TEXT NOT NULL
);

CREATE TABLE usage (
	account        TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	scope          TEXT NOT NULL,
	window_minutes INTEGER NOT NULL,
	used_percent   DOUBLE PRECISION NOT NULL,
	reset_at       BIGINT NOT NULL,
	seen_at        BIGINT NOT NULL,
	PRIMARY KEY (account, scope, window_minutes)
);

CREATE TABLE credits (
	account    TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	cards      TEXT NOT NULL,
	cards_at   BIGINT NOT NULL,
	balance    DOUBLE PRECISION,
	currency   TEXT NOT NULL,
	balance_at BIGINT NOT NULL
);

CREATE TABLE plans (
	account            TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	name               TEXT NOT NULL,
	subscription_until BIGINT NOT NULL DEFAULT 0,
	seen_at            BIGINT NOT NULL
);

CREATE TABLE account_quota_oauth (
	account       TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	refresh_token TEXT NOT NULL,
	access_token  TEXT NOT NULL,
	expires_at    BIGINT NOT NULL,
	updated_at    BIGINT NOT NULL,
	lease_holder  TEXT NOT NULL DEFAULT '',
	lease_until   BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE requests (
	at                 BIGINT NOT NULL,
	request_id         TEXT NOT NULL,
	key_name           TEXT NOT NULL,
	user_name          TEXT NOT NULL,
	harness            TEXT NOT NULL,
	model              TEXT NOT NULL,
	platform           TEXT NOT NULL,
	account            TEXT NOT NULL,
	attempts           INTEGER NOT NULL,
	status             INTEGER NOT NULL,
	stream_failed      INTEGER NOT NULL,
	duration_ms        BIGINT NOT NULL,
	first_token_ms     BIGINT,
	input_tokens       BIGINT,
	cache_read_tokens  BIGINT,
	cache_write_tokens BIGINT,
	output_tokens      BIGINT,
	test               INTEGER NOT NULL,
	transport          TEXT NOT NULL,
	upstream_transport TEXT NOT NULL,
	fail               TEXT NOT NULL,
	events             TEXT NOT NULL
);
CREATE INDEX requests_at ON requests (at);
CREATE INDEX requests_platform_at ON requests (platform, at);

CREATE TABLE users (
	name          TEXT PRIMARY KEY,
	admin         INTEGER NOT NULL,
	enabled       INTEGER NOT NULL,
	note          TEXT NOT NULL,
	password_hash TEXT NOT NULL,
	failed        INTEGER NOT NULL,
	locked_until  BIGINT NOT NULL,
	password_at   BIGINT NOT NULL,
	created_at    BIGINT NOT NULL
);

CREATE TABLE user_sessions (
	token_sha256 TEXT PRIMARY KEY,
	user_name    TEXT NOT NULL REFERENCES users (name) ON DELETE CASCADE,
	created_at   BIGINT NOT NULL,
	expires_at   BIGINT NOT NULL
);
CREATE INDEX user_sessions_user ON user_sessions (user_name);

CREATE TABLE keys (
	name       TEXT PRIMARY KEY,
	sha256     TEXT NOT NULL UNIQUE,
	user_name  TEXT NOT NULL REFERENCES users (name) ON DELETE CASCADE,
	created_at BIGINT NOT NULL
);
CREATE INDEX keys_user ON keys (user_name);

CREATE TABLE oauth_logins (
	state      TEXT PRIMARY KEY,
	platform   TEXT NOT NULL,
	account    TEXT NOT NULL,
	relogin    INTEGER NOT NULL,
	verifier   TEXT NOT NULL,
	user_name  TEXT NOT NULL,
	settings   TEXT NOT NULL,
	proxy      TEXT NOT NULL,
	created_at BIGINT NOT NULL,
	expires_at BIGINT NOT NULL
);

CREATE TABLE routing_rules (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	pattern      TEXT NOT NULL UNIQUE,
	enabled      INTEGER NOT NULL,
	position     INTEGER NOT NULL,
	stages       TEXT NOT NULL,
	strategy     TEXT NOT NULL,
	rebind_on    TEXT NOT NULL,
	on_exhausted TEXT NOT NULL,
	note         TEXT NOT NULL,
	updated_at   BIGINT NOT NULL
);
`,
}

// migrate 把表结构升到最新。每个版本一个事务；事务一开始就拿写锁（_txlock=immediate），
// 所以两个进程同时打开同一个文件时，后来的等前一个做完，再看版本号，不会重复执行。
func migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
	version    INTEGER PRIMARY KEY,
	applied_at BIGINT NOT NULL
)`); err != nil {
		return fmt.Errorf("建版本号表：%w", err)
	}
	var top int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&top); err != nil {
		return err
	}
	latest := baseVersion + len(migrations) - 1
	if top > latest {
		return fmt.Errorf("表结构是第 %d 版，这个 rosetta 只认识到第 %d 版，换新的 rosetta", top, latest)
	}
	if top > 0 && top < baseVersion {
		return fmt.Errorf("表结构是第 %d 版，太旧，这个 rosetta 从第 %d 版起；先停掉服务，重建数据库再启动", top, baseVersion)
	}
	for i, m := range migrations {
		if err := migrateOne(ctx, db, baseVersion+i, m); err != nil {
			return fmt.Errorf("升到表结构第 %d 版：%w", baseVersion+i, err)
		}
	}
	return nil
}

func migrateOne(ctx context.Context, db *sql.DB, version int, stmts string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, stmts); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, nowMillis()); err != nil {
		return err
	}
	return tx.Commit()
}
