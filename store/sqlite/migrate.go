package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"rosetta/store"
)

// baseVersion 是下面 migrations 第一项的版本号。更早的表结构（按插件编号记号的）不在这里升级：
// 用 scripts/v4convert 离线转换。
const baseVersion = 32

// migrations 是按序执行的表结构改动。第 i 项是版本 baseVersion+i。只往后加，不改已有的项。
//
// 写法照顾以后的 PostgreSQL：时刻存 BIGINT（unix 毫秒），布尔存 INTEGER（0、1），JSON 存 TEXT，
// 改写用 INSERT … ON CONFLICT … DO UPDATE，两边语义一样。
var migrations = []string{
	// 第 32 版：整份表结构。列的意思见 store 包里对应的类型。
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
	auth            TEXT NOT NULL,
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
	refresh_error      TEXT NOT NULL DEFAULT '',
	subscription_until BIGINT NOT NULL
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
	account TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	name    TEXT NOT NULL,
	seen_at BIGINT NOT NULL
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
	// 第 33 版：账号计费方式和产品预设；平台改名（bailian→aliyun、kimi→moonshot、zhipu→zai）；凭据加可选查询凭据列。
	`
ALTER TABLE accounts ADD COLUMN preset TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN billing TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN query_access_key_id TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN query_secret_access_key TEXT NOT NULL DEFAULT '';

UPDATE accounts SET platform = CASE platform
	WHEN 'bailian' THEN 'aliyun'
	WHEN 'kimi' THEN 'moonshot'
	WHEN 'zhipu' THEN 'zai'
	ELSE platform END;

-- 默认先保守设为按量；订阅入口按旧地址/Key 证据识别，认不出的不猜成订阅。
UPDATE accounts SET billing = 'subscription' WHERE billing = '' AND auth = 'oauth';
UPDATE accounts SET billing = 'metered' WHERE billing = '';
UPDATE accounts SET preset = 'claude_sub' WHERE preset = '' AND platform = 'anthropic' AND auth = 'oauth';
UPDATE accounts SET preset = 'anthropic_api' WHERE preset = '' AND platform = 'anthropic' AND auth <> 'oauth';
UPDATE accounts SET preset = 'chatgpt_codex' WHERE preset = '' AND platform = 'openai' AND auth = 'oauth';
UPDATE accounts SET preset = 'antigravity' WHERE preset = '' AND platform = 'google' AND auth = 'oauth';
UPDATE accounts SET preset = 'deepseek_api' WHERE preset = '' AND platform = 'deepseek';

UPDATE accounts SET billing = 'subscription', preset = 'bailian_token_plan'
	WHERE preset = '' AND platform = 'aliyun' AND lower(base_url) LIKE '%token-plan.%maas.aliyuncs.com%';
UPDATE accounts SET billing = 'subscription', preset = 'qianwen_token_plan'
	WHERE preset = '' AND platform = 'aliyun' AND lower(base_url) LIKE '%token-plan.maas.qianwenaiapi.com%';
UPDATE accounts SET billing = 'subscription', preset = 'qwencloud_token_plan'
	WHERE preset = '' AND platform = 'aliyun' AND lower(base_url) LIKE '%token-plan.maas.qwencloudapi.com%';
UPDATE accounts SET preset = 'bailian_api'
	WHERE preset = '' AND platform = 'aliyun' AND lower(base_url) LIKE '%dashscope.aliyuncs.com%';

UPDATE accounts SET billing = 'subscription', preset = 'bailian_token_plan'
	WHERE preset = '' AND platform = 'aliyun' AND base_url = ''
		AND EXISTS (SELECT 1 FROM credentials c WHERE c.account = accounts.id AND c.access_token LIKE 'sk-sp-%');

UPDATE accounts SET preset = 'zai_api'
	WHERE preset = '' AND platform = 'zai' AND lower(base_url) LIKE '%/api/paas/v4%';
UPDATE accounts SET billing = 'subscription', preset = 'glm_coding_plan'
	WHERE preset = '' AND platform = 'zai' AND (
		base_url = '' OR
		lower(base_url) LIKE '%open.bigmodel.cn/api/coding/%' OR lower(base_url) LIKE '%open.bigmodel.cn/api/anthropic%' OR
		lower(base_url) LIKE '%open.bigmodel.cn/api/v1%' OR lower(base_url) LIKE '%api.z.ai/api/coding/%' OR
		lower(base_url) LIKE '%api.z.ai/api/anthropic%');
UPDATE accounts SET preset = 'moonshot_api'
	WHERE preset = '' AND platform = 'moonshot' AND (lower(base_url) LIKE '%api.moonshot.cn%' OR lower(base_url) LIKE '%api.moonshot.ai%');
UPDATE accounts SET billing = 'subscription', preset = 'kimi_code'
	WHERE preset = '' AND platform = 'moonshot' AND (base_url = '' OR lower(base_url) LIKE '%api.kimi.com/coding%'
		OR EXISTS (SELECT 1 FROM credentials c WHERE c.account = accounts.id AND c.access_token LIKE 'sk-kimi-%'));
UPDATE accounts SET billing = 'subscription', preset = 'minimax_token_plan'
	WHERE preset = '' AND platform = 'minimax' AND EXISTS (SELECT 1 FROM credentials c WHERE c.account = accounts.id AND c.access_token LIKE 'sk-cp-%');
UPDATE accounts SET preset = 'minimax_api'
	WHERE preset = '' AND platform = 'minimax';

UPDATE requests SET platform = CASE platform
	WHEN 'bailian' THEN 'aliyun'
	WHEN 'kimi' THEN 'moonshot'
	WHEN 'zhipu' THEN 'zai'
	ELSE platform END;

UPDATE oauth_logins SET platform = CASE platform
	WHEN 'bailian' THEN 'aliyun'
	WHEN 'kimi' THEN 'moonshot'
	WHEN 'zhipu' THEN 'zai'
	ELSE platform END;

`,
	// 第 34 版：额度查询凭据改成阿里云 OAuth 会话（删掉旧的直接配置列）。
	`
ALTER TABLE credentials DROP COLUMN query_access_key_id;
ALTER TABLE credentials DROP COLUMN query_secret_access_key;
ALTER TABLE credentials ADD COLUMN query_oauth_refresh_token TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN query_oauth_access_token TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN query_oauth_expires_at BIGINT NOT NULL DEFAULT 0;
`,
	// 第 35 版：凭据拆成按槽位的多行表；用量、套餐、订阅到期记来源槽位；刷新租约加槽位；OAuth 登录状态记槽位。
	// 旧查询 OAuth 凭据按平台搬到查询 OAuth 槽位（百炼 aliyun_oauth、MiniMax minimax_oauth），不自动切换推理入口。
	`
CREATE TABLE account_credentials (
	account           TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	slot              TEXT NOT NULL,
	kind              TEXT NOT NULL,
	access_token      TEXT NOT NULL,
	refresh_token     TEXT NOT NULL,
	id_token          TEXT NOT NULL,
	account_id        TEXT NOT NULL,
	expires_at        BIGINT NOT NULL,
	state             TEXT NOT NULL,
	updated_at        BIGINT NOT NULL,
	version           BIGINT NOT NULL DEFAULT 0,
	project_id        TEXT NOT NULL,
	email             TEXT NOT NULL,
	device_id         TEXT NOT NULL,
	organization_uuid TEXT NOT NULL,
	organization_name TEXT NOT NULL,
	refreshed_at      BIGINT NOT NULL DEFAULT 0,
	refresh_error     TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (account, slot)
);

INSERT INTO account_credentials
	(account, slot, kind, access_token, refresh_token, id_token, account_id, expires_at, state, updated_at, version,
	 project_id, email, device_id, organization_uuid, organization_name, refreshed_at, refresh_error)
SELECT c.account, 'primary', a.auth, c.access_token, c.refresh_token, c.id_token, c.account_id, c.expires_at, c.state,
	c.updated_at, c.version, c.project_id, c.email, c.device_id, c.organization_uuid, c.organization_name, c.refreshed_at, c.refresh_error
FROM credentials c JOIN accounts a ON a.id = c.account;

INSERT INTO account_credentials
	(account, slot, kind, access_token, refresh_token, id_token, account_id, expires_at, state, updated_at, version,
	 project_id, email, device_id, organization_uuid, organization_name, refreshed_at, refresh_error)
SELECT c.account,
	CASE a.platform WHEN 'aliyun' THEN 'aliyun_oauth' WHEN 'minimax' THEN 'minimax_oauth' ELSE 'query_oauth' END,
	'oauth', c.query_oauth_access_token, c.query_oauth_refresh_token, '', '', c.query_oauth_expires_at, 'ok', c.updated_at, 0,
	'', '', '', '', '', 0, ''
FROM credentials c JOIN accounts a ON a.id = c.account
WHERE (c.query_oauth_refresh_token <> '' OR c.query_oauth_access_token <> '')
	AND ((a.platform = 'aliyun' AND a.preset = 'bailian_token_plan') OR (a.platform = 'minimax' AND a.preset = 'minimax_token_plan'));

CREATE TABLE refresh_leases_new (
	account  TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	slot     TEXT NOT NULL DEFAULT 'primary',
	holder   TEXT NOT NULL,
	until_at BIGINT NOT NULL,
	PRIMARY KEY (account, slot)
);
INSERT INTO refresh_leases_new (account, slot, holder, until_at)
SELECT account, 'primary', holder, until_at FROM refresh_leases;
DROP TABLE refresh_leases;
ALTER TABLE refresh_leases_new RENAME TO refresh_leases;

CREATE TABLE usage_new (
	account        TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	source_slot    TEXT NOT NULL DEFAULT 'primary',
	scope          TEXT NOT NULL,
	window_minutes INTEGER NOT NULL,
	used_percent   DOUBLE PRECISION NOT NULL,
	reset_at       BIGINT NOT NULL,
	seen_at        BIGINT NOT NULL,
	PRIMARY KEY (account, source_slot, scope, window_minutes)
);
INSERT INTO usage_new (account, source_slot, scope, window_minutes, used_percent, reset_at, seen_at)
SELECT u.account,
	CASE WHEN a.platform = 'aliyun' AND a.preset = 'bailian_token_plan' THEN 'aliyun_oauth' ELSE 'primary' END,
	u.scope, u.window_minutes, u.used_percent, u.reset_at, u.seen_at
FROM usage u JOIN accounts a ON a.id = u.account;
DROP TABLE usage;
ALTER TABLE usage_new RENAME TO usage;

ALTER TABLE credits ADD COLUMN source_slot TEXT NOT NULL DEFAULT 'primary';

CREATE TABLE plans_new (
	account            TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	source_slot        TEXT NOT NULL DEFAULT 'primary',
	name               TEXT NOT NULL,
	subscription_until BIGINT NOT NULL DEFAULT 0,
	seen_at            BIGINT NOT NULL
);
INSERT OR IGNORE INTO plans_new (account, source_slot, name, subscription_until, seen_at)
SELECT p.account,
	CASE
		WHEN a.platform = 'aliyun' AND a.preset = 'bailian_token_plan' THEN 'aliyun_oauth'
		WHEN a.platform = 'minimax' AND a.preset = 'minimax_token_plan' THEN 'minimax_oauth'
		ELSE 'primary'
	END,
	p.name, COALESCE(c.subscription_until, 0), p.seen_at
FROM plans p JOIN accounts a ON a.id = p.account LEFT JOIN credentials c ON c.account = p.account;
INSERT OR IGNORE INTO plans_new (account, source_slot, name, subscription_until, seen_at)
SELECT c.account,
	CASE
		WHEN a.platform = 'aliyun' AND a.preset = 'bailian_token_plan' THEN 'aliyun_oauth'
		WHEN a.platform = 'minimax' AND a.preset = 'minimax_token_plan' THEN 'minimax_oauth'
		ELSE 'primary'
	END,
	'', c.subscription_until, c.updated_at
FROM credentials c JOIN accounts a ON a.id = c.account
WHERE c.subscription_until <> 0;
DROP TABLE plans;
ALTER TABLE plans_new RENAME TO plans;
DROP TABLE credentials;

ALTER TABLE oauth_logins ADD COLUMN slot TEXT NOT NULL DEFAULT 'primary';
`,
	// 第 36 版：凭据槽位改成对称的语义名。账号记 inference_slot（预设里带 inference 能力的槽位）；
	// 旧 primary 槽位按 kind 迁成 api_key / oauth，来源表里的 primary 跟着换成该账号的 inference_slot。
	`
ALTER TABLE accounts ADD COLUMN inference_slot TEXT NOT NULL DEFAULT '';
UPDATE accounts SET inference_slot = CASE auth WHEN 'apikey' THEN 'api_key' ELSE 'oauth' END WHERE inference_slot = '';
UPDATE account_credentials SET slot = (SELECT a.inference_slot FROM accounts a WHERE a.id = account_credentials.account) WHERE slot = 'primary';
UPDATE refresh_leases SET slot = (SELECT a.inference_slot FROM accounts a WHERE a.id = refresh_leases.account) WHERE slot = 'primary';
UPDATE usage SET source_slot = (SELECT a.inference_slot FROM accounts a WHERE a.id = usage.account) WHERE source_slot = 'primary';
UPDATE plans SET source_slot = (SELECT a.inference_slot FROM accounts a WHERE a.id = plans.account) WHERE source_slot = 'primary';
UPDATE credits SET source_slot = (SELECT a.inference_slot FROM accounts a WHERE a.id = credits.account) WHERE source_slot = 'primary';
UPDATE oauth_logins SET slot = COALESCE((SELECT a.inference_slot FROM accounts a WHERE a.id = oauth_logins.account), '') WHERE slot IN ('', 'primary');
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
		return fmt.Errorf("表结构是第 %d 版，太旧，这个 rosetta 从第 %d 版起；先停掉服务，用 scripts/v4convert 转换", top, baseVersion)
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
	if version == 33 {
		if err := renameRoutingPlatforms(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, nowMillis()); err != nil {
		return err
	}
	return tx.Commit()
}

// renameRoutingPlatforms 把路由规则里平台目标的旧平台名换成新名（第 33 版平台改名）。
// 只改 type 是 platform 的目标，账号目标的名字不动。
func renameRoutingPlatforms(ctx context.Context, tx *sql.Tx) error {
	return rewriteRoutingTargets(ctx, tx, store.RoutingPlatform, map[string]string{"bailian": "aliyun", "kimi": "moonshot", "zhipu": "zai"}, false)
}
