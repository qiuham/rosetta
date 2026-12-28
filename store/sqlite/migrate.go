package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

// migrations 是按序执行的表结构改动。第 i 项是版本 i+1。只往后加，不改已有的项。
//
// 写法照顾以后的 PostgreSQL：时刻存 BIGINT（unix 毫秒），布尔存 INTEGER（0、1），JSON 存 TEXT，
// 改写用 INSERT … ON CONFLICT … DO UPDATE，两边语义一样。
//
// upstream_versions（第 1 版建的）：以前后台同步到的客户端版本号。11-25 起不再同步，代码不读不写这张表。
// 表先留着，好让切回旧版 rosetta 时数据库还能用；要删就往后加一版 DROP TABLE。
var migrations = []string{
	`
CREATE TABLE revision (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	n  BIGINT NOT NULL
);
INSERT INTO revision (id, n) VALUES (1, 0);

CREATE TABLE accounts (
	id         TEXT PRIMARY KEY,
	upstream   TEXT NOT NULL,
	headers    TEXT NOT NULL,
	enabled    INTEGER NOT NULL,
	created_at BIGINT NOT NULL
);

CREATE TABLE credentials (
	account       TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	access_token  TEXT NOT NULL,
	refresh_token TEXT NOT NULL,
	id_token      TEXT NOT NULL,
	account_id    TEXT NOT NULL,
	expires_at    BIGINT NOT NULL,
	state         TEXT NOT NULL,
	updated_at    BIGINT NOT NULL
);

CREATE TABLE cooldowns (
	account  TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	until_at BIGINT NOT NULL,
	reason   TEXT NOT NULL,
	rule     TEXT NOT NULL
);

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

CREATE TABLE usage (
	account        TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	window_minutes INTEGER NOT NULL,
	used_percent   DOUBLE PRECISION NOT NULL,
	reset_at       BIGINT NOT NULL,
	seen_at        BIGINT NOT NULL,
	PRIMARY KEY (account, window_minutes)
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
);
CREATE INDEX requests_at ON requests (at);

CREATE TABLE keys (
	name       TEXT PRIMARY KEY,
	sha256     TEXT NOT NULL UNIQUE,
	created_at BIGINT NOT NULL
);
`,
	// 第 2 版：用户和管理员登录会话；key 必须属于一个用户。
	// 已有的 key 归到用户 unassigned（只在有 key 时建它）。keys 表要重建：SQLite 不能给已有的表加带外键的必填列。
	// 列名写 user_name 不写 user：user 在 PostgreSQL 里是保留字。
	`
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
INSERT INTO users (name, admin, enabled, note, password_hash, failed, locked_until, password_at, created_at)
	SELECT 'unassigned', 0, 1, '迁移时建的：以前的 key 都归到这里，用 rosetta key set --user 分给各人', '', 0, 0, 0, MIN(created_at)
	FROM keys HAVING COUNT(*) > 0;
CREATE TABLE keys_v2 (
	name       TEXT PRIMARY KEY,
	sha256     TEXT NOT NULL UNIQUE,
	user_name  TEXT NOT NULL REFERENCES users (name) ON DELETE CASCADE,
	created_at BIGINT NOT NULL
);
INSERT INTO keys_v2 (name, sha256, user_name, created_at) SELECT name, sha256, 'unassigned', created_at FROM keys;
DROP TABLE keys;
ALTER TABLE keys_v2 RENAME TO keys;
CREATE INDEX keys_user ON keys (user_name);
`,
	// 第 3 版：账号的凭据类型 oauth 或 apikey。以前的号都是 oauth（Codex 订阅号）。
	// api key 和 OAuth 令牌存在同一处：credentials.access_token。
	`
ALTER TABLE accounts ADD COLUMN auth TEXT NOT NULL DEFAULT 'oauth';
`,
	// 第 4 版：Antigravity 号的项目编号和邮箱（plan-antigravity.md 4.5）。别的号为空。
	`
ALTER TABLE credentials ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN email TEXT NOT NULL DEFAULT '';
`,
	// 第 5 版：凭据的版本号（SaveTokens 比较并交换）和刷新租约（交班时新旧进程不同时刷新同一个号）。
	`
ALTER TABLE credentials ADD COLUMN version BIGINT NOT NULL DEFAULT 0;
CREATE TABLE refresh_leases (
	account  TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	holder   TEXT NOT NULL,
	until_at BIGINT NOT NULL
);
`,
	// 第 6 版：装成官方客户端时号的身份。凭据里存自动的设备编号（账号编号用已有的 account_id）；账号层存覆盖（JSON）。
	`
ALTER TABLE credentials ADD COLUMN device_id TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN identity TEXT NOT NULL DEFAULT '{}';
`,
	// 第 7 版：号所在的组织（Claude 订阅号的 /api/oauth/profile 回复里的，照 CPA 存下，只给人看）。
	`
ALTER TABLE credentials ADD COLUMN organization_uuid TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN organization_name TEXT NOT NULL DEFAULT '';
`,
	// 第 8 版：每个号的并发上限（0 表示用 limits.account_concurrency）。
	`
ALTER TABLE accounts ADD COLUMN max_concurrency INTEGER NOT NULL DEFAULT 0;
`,
	// 第 9 版：号停用的原因（上游说号被停用时自动写；人工停用写“人工停用”；启用时清空）。
	`
ALTER TABLE accounts ADD COLUMN disabled_reason TEXT NOT NULL DEFAULT '';
`,
	// 第 10 版：请求记录加上游、key 的主人、流开始后上游出错（仪表盘、统计、可用率按上游和用户分，算结局要它）。
	// 上游和主人在请求时就知道，存快照：号删了、key 改归别人后，旧记录照旧算在当时的上游和主人上。
	// 已有的行按现在的号、key 补上（号已删的上游留空）；旧行不知道流有没有出错，记 0。
	// 索引：统计按时间范围查用已有的 requests_at；按上游的可用率用 (upstream, at)。
	`
ALTER TABLE requests ADD COLUMN upstream TEXT NOT NULL DEFAULT '';
ALTER TABLE requests ADD COLUMN user_name TEXT NOT NULL DEFAULT '';
ALTER TABLE requests ADD COLUMN stream_failed INTEGER NOT NULL DEFAULT 0;
UPDATE requests SET
	upstream = COALESCE((SELECT a.upstream FROM accounts a WHERE a.id = requests.account), ''),
	user_name = COALESCE((SELECT k.user_name FROM keys k WHERE k.name = requests.key_name), '');
CREATE INDEX requests_upstream_at ON requests (upstream, at);
`,
	// 第 11 版：去掉上游，号记用哪个插件（用户 11-26 定，照 CPA：一个号一份完整配置）。
	// 号原来的上游名挪到 legacy_upstream，plugin 先空着：上游换成哪个插件、地址和格式是什么要看旧配置的 upstreams，
	// 由 rosetta migrate 按旧配置写上（表结构不认识插件）。新加的号 legacy_upstream 写空串。
	// 请求记录的 upstream 列改叫 plugin：旧行里还是当时的上游名。
	`
ALTER TABLE accounts RENAME COLUMN upstream TO legacy_upstream;
ALTER TABLE accounts ADD COLUMN plugin TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN note TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN proxy TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN base_url TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN format TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN priority INTEGER NOT NULL DEFAULT 0;
ALTER TABLE accounts ADD COLUMN options TEXT NOT NULL DEFAULT '';
DROP INDEX requests_upstream_at;
ALTER TABLE requests RENAME COLUMN upstream TO plugin;
CREATE INDEX requests_plugin_at ON requests (plugin, at);
`,
	// 第 12 版：请求记录加 4 个 token 数：未缓存输入、缓存读取、缓存写入、输出（store.Tokens）。
	// 拿不到用量的请求 4 列都是 NULL（不记 0）；旧行也是 NULL。命中率查询时算，不存。
	`
ALTER TABLE requests ADD COLUMN input_tokens BIGINT;
ALTER TABLE requests ADD COLUMN cache_read_tokens BIGINT;
ALTER TABLE requests ADD COLUMN cache_write_tokens BIGINT;
ALTER TABLE requests ADD COLUMN output_tokens BIGINT;
`,
	// 第 13 版：预置插件改名（用户 11-26 定）：claude → anthropic，codex → openai，antigravity → google。
	// 号的插件和请求记录的插件一起改。旧名对照表在 config.RenamedPlugins。
	`
UPDATE accounts SET plugin = CASE plugin WHEN 'claude' THEN 'anthropic' WHEN 'codex' THEN 'openai' ELSE 'google' END
	WHERE plugin IN ('claude', 'codex', 'antigravity');
UPDATE requests SET plugin = CASE plugin WHEN 'claude' THEN 'anthropic' WHEN 'codex' THEN 'openai' ELSE 'google' END
	WHERE plugin IN ('claude', 'codex', 'antigravity');
`,
	// 第 14 版：请求记录标出管理员测试连接发的请求（store.RequestRecord.Test）。旧行都是客户端的，记 0。
	`
ALTER TABLE requests ADD COLUMN test INTEGER NOT NULL DEFAULT 0;
`,
	// 第 15 版：额度窗口加 scope（这个窗口管哪些模型：空是整个号；例 Antigravity 的一组模型、一个模型）。
	// 主键改成 (account, scope, window_minutes)：SQLite 改不了主键，表要重建；旧行的 scope 写空串。
	`
CREATE TABLE usage_v2 (
	account        TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	scope          TEXT NOT NULL,
	window_minutes INTEGER NOT NULL,
	used_percent   DOUBLE PRECISION NOT NULL,
	reset_at       BIGINT NOT NULL,
	seen_at        BIGINT NOT NULL,
	PRIMARY KEY (account, scope, window_minutes)
);
INSERT INTO usage_v2 (account, scope, window_minutes, used_percent, reset_at, seen_at)
	SELECT account, '', window_minutes, used_percent, reset_at, seen_at FROM usage;
DROP TABLE usage;
ALTER TABLE usage_v2 RENAME TO usage;
`,
	// 第 16 版：每个号上次刷新令牌的结果（时刻、失败原因；空表示成功），网页的号卡片显示。
	`
ALTER TABLE credentials ADD COLUMN refreshed_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE credentials ADD COLUMN refresh_error TEXT NOT NULL DEFAULT '';
`,
	// 第 17 版：号记它属于插件的哪个平台（reg.Platform；用户 11-26 定）。只有一个平台的插件不用记，留空串。
	// 已有的 compatible 号按地址认（用户 11-26 定）：含 deepseek 的记 deepseek，含 moonshot 的记 kimi，别的记 other（“其他”）。
	`
ALTER TABLE accounts ADD COLUMN platform TEXT NOT NULL DEFAULT '';
UPDATE accounts SET platform = CASE
	WHEN lower(base_url) LIKE '%deepseek%' THEN 'deepseek'
	WHEN lower(base_url) LIKE '%moonshot%' THEN 'kimi'
	ELSE 'other' END
	WHERE plugin = 'compatible';
`,
	// 第 18 版：请求记录加平台（最后一次尝试的号的平台；用户 11-27 定：插件只在插件页出现，别处按平台分）。
	// 旧行的平台、号和请求记录里插件类型换成插件编号，由 rosetta 启动时补（store.MigratePlugins：插件编号在插件目录里）。
	`
ALTER TABLE requests ADD COLUMN platform TEXT NOT NULL DEFAULT '';
CREATE INDEX requests_platform_at ON requests (platform, at);
`,
	// 第 19 版：每个号的重置卡和点数余额（v3-credits，用户 11-27 批）。卡是 JSON 数组（store.Card）；余额没有时 balance 为 NULL。
	`
CREATE TABLE credits (
	account    TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	cards      TEXT NOT NULL,
	cards_at   BIGINT NOT NULL,
	balance    DOUBLE PRECISION,
	balance_at BIGINT NOT NULL
);
`,
	// 第 20 版：订阅到期时刻（store.Credential.SubscriptionUntil；v4-cards，用户 11-27 提）。0 表示不知道。
	`
ALTER TABLE credentials ADD COLUMN subscription_until BIGINT NOT NULL DEFAULT 0;
`,
	// 第 21 版：每个号的订阅套餐（store.Plan；v4-plans，用户 11-27 提）：显示名，和哪个时刻的回复里看到的。
	`
CREATE TABLE plans (
	account TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	name    TEXT NOT NULL,
	seen_at BIGINT NOT NULL
);
`,
	// 第 22 版：余额的币种（store.Credits.Currency；v4-billing，用户 11-27 提）：API key 号查到的账户余额，例 CNY、USD。
	`
ALTER TABLE credits ADD COLUMN currency TEXT NOT NULL DEFAULT '';
`,
	// 第 23 版：订阅号的点数不要了（用户 11-27 定）：清掉 oauth 号存下的点数余额。余额只留 API key 号的账户余额。
	`
UPDATE credits SET balance = NULL, currency = '', balance_at = 0 WHERE account IN (SELECT id FROM accounts WHERE auth = 'oauth');
`,
	// 第 24 版：请求记录记上游怎么连的（transport：http、sse、ws，照 sub2api 的 request_type）、没正常完成时失败的原因（fail）、
	// 最后一次尝试收到的消息种类（events，不含内容）。用户 11-29 提：查 502 要知道走的哪条路、上游回了什么。
	`
ALTER TABLE requests ADD COLUMN transport TEXT NOT NULL DEFAULT '';
ALTER TABLE requests ADD COLUMN fail TEXT NOT NULL DEFAULT '';
ALTER TABLE requests ADD COLUMN events TEXT NOT NULL DEFAULT '';
`,
	// 第 25 版：transport 改记客户端要的回复方式（照 sub2api，用户 11-29 定）；上游怎么连的挪到 upstream_transport。
	// 旧记录的 transport 是上游的，搬到 upstream_transport，transport 留空。
	`
ALTER TABLE requests ADD COLUMN upstream_transport TEXT NOT NULL DEFAULT '';
UPDATE requests SET upstream_transport = transport, transport = '';
`,
	// 第 26 版：请求记录记发请求的客户端（store.RequestRecord.Harness，客户端目录里的名字；用户 11-30 定）。旧记录空着。
	`
ALTER TABLE requests ADD COLUMN harness TEXT NOT NULL DEFAULT '';
`,
	// 第 27 版：网页 OAuth 登录还没完成的一行（store.OAuthLogin；plan-web-v2 5.4/5.6）：按 state 存，重启、多副本都能接着完成。
	`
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
`,
	// 第 28 版：请求记录加首字耗时（store.RequestRecord.FirstTokenMS，毫秒）。成功流式请求才有；旧记录留空。
	`
ALTER TABLE requests ADD COLUMN first_token_ms BIGINT;
`,
	// 第 29 版：冷却支持按模型（Model 非空只冷却那个模型）和指数退避级数（Level）；旧行 model 填空串、level 填 0。
	// 主键改成 (account, model)，SQLite 改不了主键，表要重建。
	`
CREATE TABLE cooldowns_v2 (
	account  TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	model    TEXT NOT NULL DEFAULT '',
	until_at BIGINT NOT NULL,
	reason   TEXT NOT NULL,
	rule     TEXT NOT NULL,
	level    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (account, model)
);
INSERT INTO cooldowns_v2 (account, model, until_at, reason, rule, level)
SELECT account, '', until_at, reason, rule, 0 FROM cooldowns;
DROP TABLE cooldowns;
ALTER TABLE cooldowns_v2 RENAME TO cooldowns;
ALTER TABLE accounts ADD COLUMN disable_cooling INTEGER NOT NULL DEFAULT 0;
`,
	// 第 30 版：模型路由规则（store.RoutingRule、RoutingTarget）。
	`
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
`,
	// 第 31 版：调度顺序全归路由规则，删掉旧账号优先级列。
	`
ALTER TABLE accounts DROP COLUMN priority;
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
	if top > len(migrations) {
		return fmt.Errorf("表结构是第 %d 版，这个 rosetta 只认识到第 %d 版，换新的 rosetta", top, len(migrations))
	}
	for i, m := range migrations {
		if err := migrateOne(ctx, db, i+1, m); err != nil {
			return fmt.Errorf("升到表结构第 %d 版：%w", i+1, err)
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
