-- 第 31 版的表结构，从提交 e97a9dd 的程序建的空库导出。测试用。
CREATE TABLE schema_migrations (
	version    INTEGER PRIMARY KEY,
	applied_at BIGINT NOT NULL
);
CREATE TABLE revision (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	n  BIGINT NOT NULL
);
CREATE TABLE accounts (
	id         TEXT PRIMARY KEY,
	legacy_upstream   TEXT NOT NULL,
	headers    TEXT NOT NULL,
	enabled    INTEGER NOT NULL,
	created_at BIGINT NOT NULL
, auth TEXT NOT NULL DEFAULT 'oauth', identity TEXT NOT NULL DEFAULT '{}', max_concurrency INTEGER NOT NULL DEFAULT 0, disabled_reason TEXT NOT NULL DEFAULT '', plugin TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '', proxy TEXT NOT NULL DEFAULT '', base_url TEXT NOT NULL DEFAULT '', format TEXT NOT NULL DEFAULT '', options TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT '', disable_cooling INTEGER NOT NULL DEFAULT 0);
CREATE TABLE credentials (
	account       TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	access_token  TEXT NOT NULL,
	refresh_token TEXT NOT NULL,
	id_token      TEXT NOT NULL,
	account_id    TEXT NOT NULL,
	expires_at    BIGINT NOT NULL,
	state         TEXT NOT NULL,
	updated_at    BIGINT NOT NULL
, project_id TEXT NOT NULL DEFAULT '', email TEXT NOT NULL DEFAULT '', version BIGINT NOT NULL DEFAULT 0, device_id TEXT NOT NULL DEFAULT '', organization_uuid TEXT NOT NULL DEFAULT '', organization_name TEXT NOT NULL DEFAULT '', refreshed_at BIGINT NOT NULL DEFAULT 0, refresh_error TEXT NOT NULL DEFAULT '', subscription_until BIGINT NOT NULL DEFAULT 0);
CREATE TABLE upstream_versions (
	upstream   TEXT PRIMARY KEY,
	version    TEXT NOT NULL,
	checked_at BIGINT NOT NULL,
	error      TEXT NOT NULL
);
CREATE TABLE account_models (
	account    TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	models     TEXT NOT NULL,
	fetched_at BIGINT NOT NULL,
	error      TEXT NOT NULL
);
CREATE TABLE requests (
	at          BIGINT NOT NULL,
	request_id  TEXT NOT NULL,
	key_name    TEXT NOT NULL,
	model       TEXT NOT NULL,
	account     TEXT NOT NULL,
	attempts    INTEGER NOT NULL,
	status      INTEGER NOT NULL,
	duration_ms BIGINT NOT NULL
, plugin TEXT NOT NULL DEFAULT '', user_name TEXT NOT NULL DEFAULT '', stream_failed INTEGER NOT NULL DEFAULT 0, input_tokens BIGINT, cache_read_tokens BIGINT, cache_write_tokens BIGINT, output_tokens BIGINT, test INTEGER NOT NULL DEFAULT 0, platform TEXT NOT NULL DEFAULT '', transport TEXT NOT NULL DEFAULT '', fail TEXT NOT NULL DEFAULT '', events TEXT NOT NULL DEFAULT '', upstream_transport TEXT NOT NULL DEFAULT '', harness TEXT NOT NULL DEFAULT '', first_token_ms BIGINT);
CREATE INDEX requests_at ON requests (at);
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
CREATE TABLE "keys" (
	name       TEXT PRIMARY KEY,
	sha256     TEXT NOT NULL UNIQUE,
	user_name  TEXT NOT NULL REFERENCES users (name) ON DELETE CASCADE,
	created_at BIGINT NOT NULL
);
CREATE INDEX keys_user ON keys (user_name);
CREATE TABLE refresh_leases (
	account  TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	holder   TEXT NOT NULL,
	until_at BIGINT NOT NULL
);
CREATE INDEX requests_plugin_at ON requests (plugin, at);
CREATE TABLE "usage" (
	account        TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	scope          TEXT NOT NULL,
	window_minutes INTEGER NOT NULL,
	used_percent   DOUBLE PRECISION NOT NULL,
	reset_at       BIGINT NOT NULL,
	seen_at        BIGINT NOT NULL,
	PRIMARY KEY (account, scope, window_minutes)
);
CREATE INDEX requests_platform_at ON requests (platform, at);
CREATE TABLE credits (
	account    TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	cards      TEXT NOT NULL,
	cards_at   BIGINT NOT NULL,
	balance    DOUBLE PRECISION,
	balance_at BIGINT NOT NULL
, currency TEXT NOT NULL DEFAULT '');
CREATE TABLE plans (
	account TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	name    TEXT NOT NULL,
	seen_at BIGINT NOT NULL
);
CREATE TABLE oauth_logins (
	state      TEXT PRIMARY KEY,
	plugin     TEXT NOT NULL,
	account    TEXT NOT NULL,
	relogin    INTEGER NOT NULL,
	verifier   TEXT NOT NULL,
	user       TEXT NOT NULL,
	settings   TEXT NOT NULL,
	proxy      TEXT NOT NULL,
	created_at BIGINT NOT NULL,
	expires_at BIGINT NOT NULL
);
CREATE TABLE "cooldowns" (
	account  TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	model    TEXT NOT NULL DEFAULT '',
	until_at BIGINT NOT NULL,
	reason   TEXT NOT NULL,
	rule     TEXT NOT NULL,
	level    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (account, model)
);
CREATE TABLE routing_rules (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	pattern       TEXT NOT NULL UNIQUE,
	enabled       INTEGER NOT NULL DEFAULT 1,
	strategy      TEXT NOT NULL DEFAULT 'round_robin',
	fallback_rest INTEGER NOT NULL DEFAULT 0,
	sort_order    INTEGER NOT NULL DEFAULT 0,
	note          TEXT NOT NULL DEFAULT '',
	updated_at    BIGINT NOT NULL DEFAULT 0
);
CREATE TABLE routing_targets (
	rule_id     INTEGER NOT NULL REFERENCES routing_rules (id) ON DELETE CASCADE,
	tier        INTEGER NOT NULL,
	seq         INTEGER NOT NULL,
	target_type TEXT NOT NULL,
	target_id   TEXT NOT NULL,
	weight      INTEGER NOT NULL DEFAULT 1,
	PRIMARY KEY (rule_id, tier, seq)
);
INSERT INTO revision (id, n) VALUES (1, 41);
INSERT INTO schema_migrations (version, applied_at) VALUES (31, 1);
