# 管理网页第二版的计划

> **用户已定（11-20）：**
> 1. 要做用户。第一批只做原子的三样：用户、key、账号。一个用户有多个 key；管理员也是用户，多一个管理员标记，用账号密码登录网页。
> 2. 每个请求记 key、用户、账号和 token 数（输入、输出、缓存读写）；仪表盘、请求记录都能按这三样分别汇总。规则能写 `match: {user: …}`、`{key: …}`、`{account: …}`。
> 3. 分组放第二批：先做账号组（一池账号，key 或用户绑定后只从池里挑号）；用户组等真有需要再做。本文第七节“组做、用户先不做”的推荐作废。
> 4. （11-20 外审后）第 1 批照第十六节第 1 问的推荐做：迁移第 2 版直接建 `users`、`user_sessions`、`keys.user`，不留 `keys.role`；正在做。管理权限只有这一套：管理员账号密码登录，没有管理 key。

写于 2026-11-20（北京时间），基于提交 `696f862` 加上工作区里没提交的第 1 批（host.md 第二十节）。
本文只是计划，没有改代码。动手前要用户点头；第十六节的问题要用户定，一次定一个。

## 一、结论

1. **管理员改用账号密码登录。**管理员是 `users` 表里管理员标记 `admin = 1` 的用户（和普通用户同一张表）；会话表 `user_sessions`，会话放在 cookie 里，库里只存它的 sha256。key 只用来发模型请求，去掉 `keys.role` 和 `--admin`（第四节）。
2. **网页登录加号只做“粘贴回调地址”一种方式。**点“登录加号”→ 新标签页登录 ChatGPT 或 Google → 浏览器跳到打不开的 `localhost` 地址 → 把地址栏整段贴回网页 → 服务端换令牌、入库。服务器在北京、浏览器在美国也能用（第五节）。
3. **两家的功能取并集，但每样都先找 rosetta 已有的概念来表达。**对照表见第三节。计费整块不做。
4. **用户要做，去掉计费（文首用户已定）。**第 1 批做用户、key、账号三样：一个用户有多个 key，key 必须属于一个用户；管理员是带管理员标记的用户。第 2 批做账号组：一池号，key 或用户绑上就只从池里挑。规则加 `user`、`group` 两个匹配键（第六节）。
5. **token 按 key、用户、账号统计，组也能看。**`requests` 每行记下当时的 key、用户、组（快照，以后改归属不改历史）和账号、token 数；小时汇总表按这几样聚合；仪表盘有排行，用户页、key 页、组页各有统计和趋势；请求记录能按它们筛（第十节）。
6. **key 能自定义、能随时再看。**推荐加一把服务端主密钥，key 明文和上游凭据的令牌都用它加密存；网页上点眼睛才显示，每次查看记日志（第七节）。
7. **每个号的设置放在一个“设置”弹窗里。**优先级、并发上限、代理、启用是账号的列；模型禁用、别名写成 `match: {account: …}` 的数据库规则，弹窗里勾选、填别名，背后生成规则（第八节）。
8. **规则是重点，单独设计一大节（第九节）。**CodeMirror 编辑器加 JSON Schema 补全和实时报错；常见场景有表单，表单和 YAML 两边同步；按范围看生效的规则和先后；保存前用真实样本试跑；样例、历史、对比、回滚都在网页上。
9. **仪表盘和可用性状态条（第十节）。**`requests` 表加 token、字节、结果分类、上游几列；另加按小时的汇总表。状态条只用真实流量被动统计，不发探测请求。
10. **界面照 CPA 改版（第十一节）。**登录页左右分栏、左边动态点阵；侧边栏分组；大标题页头；账号页有卡片和列表两种布局，可切换、记住选择。技术栈不变（React 19、Vite、Tailwind 4、shadcn）。
11. **分 11 批，预计共约 19000 行（含测试，推断）。**推荐先把管理员登录并进第 1 批一起提交，不先提交带 `keys.role` 的版本（第十五节）。

## 二、词表

host.md 第二节、kernel.md 第二节、rule-spec.md 第二节的词照用。本文新加的词：

| 叫法 | 意思 | 例子 |
|---|---|---|
| 用户 | 一个人，key 的主人；存在 `users` 表 | `bob` 有两个 key：`bob-laptop`、`bob-ci` |
| 管理员 | 带管理员标记（`users.admin = 1`）的用户，能用用户名加密码登录管理网页 | `ann` |
| 会话（登录会话） | 管理员登录后浏览器拿到的 cookie，7 天有效 | `rosetta_session=…` |
| 登录加号 | 在网页上走一次 OAuth，把一个 ChatGPT 或 Google 账号加成 rosetta 的号 | 加号 cx07 |
| 回调地址 | OAuth 登录完浏览器跳去的地址，带 `code` 和 `state` | `http://localhost:1455/auth/callback?code=…&state=…` |
| 组（账号组） | 一池账号，加上规则里能用的匹配键 `group`；key 或用户绑上一个组，就只从池里挑号 | 组 `trial` 只有 cx05、cx06 两个号 |
| 主密钥 | 服务端加密 key 明文和凭据令牌用的一把 32 字节密钥，放在数据库外面 | k8s Secret 里的 `ROSETTA_MASTER_KEY` |
| 样本 | 一次真实请求的原件和上游回复，存下来给规则试跑用 | cx02 在 10:03:12 的一次 `/v1/messages` |
| 结果分类 | 一个请求最后算成功、上游故障、额度用完、客户端错、客户端断开中的哪一种 | 429 `usage_limit_reached` 算“额度用完” |
| 小时汇总 | 按北京时间每小时、按上游、模型、账号、key 加起来的请求数和 token 数 | 11-20 10 点 cx01 用 gpt-5.5 请求 37 次 |

本文不用的词：“认证文件”（CPA 的叫法，本文叫“号”或“账号”）、“渠道”（sub2api 的叫法，本文叫“上游”）、“分组”（本文叫“组”）。

## 三、两家功能对照（取并集）

见文末附录 A（表太宽，放在最后）。这里只写读表的规矩：

1. 两家有、rosetta 要的，先找已有概念：账号的列、上游配置、规则（`match` + `do`）、组。找不到才加新东西，并写清楚它替掉了什么。
2. 和计费绑在一起的（余额、倍率、订阅、价格、兑换码、充值、返利）一律不做。
3. 两家都有、但 rosetta 的规则已经能做的，网页上给表单或模板，背后写成规则，不另加一套配置。例子：sub2api 的“错误透传规则”、CPA 的“模型禁用、别名”都写成规则（第八、九节）。

## 四、管理员登录

### 4.1 结论

用户提的方案可以用，本文改进 8 处（4.4）。最终方案：

1. 表 `users`（第六节，和普通用户同一张）：`admin = 1` 的行有 bcrypt 哈希、连续错误次数、锁到何时。只有管理员能登录。
2. 表 `user_sessions`：会话令牌的 sha256、用户、建立时刻、到期时刻。默认 7 天，到期就失效，不续期。
3. cookie：`HttpOnly`、`SameSite=Strict`、`Path=/admin/`；HTTPS 时加 `Secure`。
4. 同一个用户名连续错 5 次，锁 15 分钟。
5. 命令 `rosetta user add --admin`、`user passwd`、`user list`、`user del`（6.5）。库里没有管理员时，登录页提示用命令建。
6. 去掉 `keys.role`、`--admin`、`store.ErrLastAdmin`。key 只用来发模型请求。`/status`、`/sync` 不再认 key，只认管理员的会话（网页用 `/admin/api/` 下的同名接口）。理由：key 发给每个用户、写在 Claude Code 的配置里；`/status` 能看到全部账号、冷却和带本机路径的加载错误，`/sync` 会让 rosetta 给每个号向上游拉一次清单。命令行 `rosetta sync` 现在用 `ROSETTA_KEY` 调 `/sync`，以后怎么鉴权待用户定（docs/plan-order.md 待定问题）。

### 4.2 表

| 表 | 主键 | 列 | 说明 |
|---|---|---|---|
| `users` | `name` | `admin`（0、1）、`password_hash`（bcrypt，cost 12；只有管理员有）、`failed`（连续错误次数）、`locked_until`、`password_at`（最近改密码的时刻）、`created_at`；其余列见 6.4 | 名字规则同 `store.CheckName` |
| `user_sessions` | `token_sha256` | `user` → `users`（`ON DELETE CASCADE`）、`created_at`、`expires_at` | 只存 sha256，和 key 一样：库泄露了也拿不到能用的 cookie。去掉管理员标记或停用时删掉他的会话 |

### 4.3 流程

1. 登录：`POST /admin/api/login`，正文 `{"name","password"}`。
   1. 如果这个名字锁着，回 429，正文写“连续错了 5 次，11-20 15:20:07 以后再试”。
   2. 如果名字不存在、不是管理员、或已停用，也拿密码和一个固定的假哈希比一次，再回 401“用户名或密码不对”。这样用时和名字存在时一样，看不出名字有没有。
   3. 密码不对：`failed` 加一；到 5 就写 `locked_until = 现在 + 15 分钟`，`failed` 清零。回 401，文字同上。
   4. 密码对：`failed` 清零；生成 32 个随机字节做令牌；存 sha256；删掉这个管理员已过期的会话；回 204 和 `Set-Cookie`。
2. 每个 `/admin/api/` 请求：读 cookie → 算 sha256 → 查 `user_sessions`（主键查一次）→ 没有或过期回 401。
3. 登出：`POST /admin/api/logout`，删这一行，回一个过期的 cookie。
4. `GET /admin/api/whoami` 回 `{"name": "ann"}`。
5. 防跨站请求：除了 `SameSite=Strict`，所有写请求（POST、PUT、PATCH、DELETE）都查 `Origin` 头。如果带了 `Origin`，它必须和请求的主机相同，否则回 403。
6. `Secure` 怎么定：请求是 TLS，或带 `X-Forwarded-Proto: https`，就加。这个头只决定加不加 `Secure`，信错了最多是登录不上，不会放过坏人。

### 4.4 对原方案的改进

| # | 原方案 | 改成 | 理由 |
|---|---|---|---|
| 1 | 会话表存令牌 | 只存令牌的 sha256 | 和 key 同一种做法 |
| 2 | 没说名字不存在时怎么办 | 也比一次假哈希，回同样的话 | 看不出哪个名字存在 |
| 3 | 没说改密码、删管理员时会话怎么办 | `passwd`、`del` 时删掉他的全部会话 | 改密码就是为了踢掉别人 |
| 4 | 没说解锁 | `passwd` 顺手清掉锁 | 不加 `unlock` 命令，少一个概念 |
| 5 | 去掉 `ErrLastAdmin`？ | 去掉。最后一个管理员也能删 | 恢复办法本来就是命令行 `user add --admin`，不需要保护 |
| 6 | 密码怎么输 | 终端里不回显地输两次；不是终端时从标准输入读一行。不提供 `--password` 参数 | 参数会留在 shell 历史里 |
| 7 | 没说跨站请求 | 写请求查 `Origin` | `SameSite=Strict` 之外再挡一层，代价一个 if |
| 8 | 7 天是滑动还是固定 | 固定 7 天，不续期 | 续期要每个请求写一次库；7 天登一次可以接受 |

密码最短 12 个字符，别的不限。

**多副本：**会话、错误次数都在数据库里，几个副本看到的一样，符合 host.md 19.11 的规矩。

**风险：**有人可以故意输错 5 次，让管理员 15 分钟登不上。内网、专线上可以接受；真被这样搞了，管理员用命令行 `user passwd` 立刻解锁。

### 4.5 命令

并进 `rosetta user`（6.5）：

```
rosetta user add <配置目录> ann --admin        # 输两次密码
rosetta user passwd <配置目录> ann             # 改密码，清锁，踢掉他的全部会话
rosetta user list <配置目录>                   # 含锁到何时、有几个没过期的会话
rosetta user del <配置目录> ann                # 连同会话、key 一起删
```

### 4.6 和 sub2api、CPA 比

| | sub2api | CPA | rosetta（本文） |
|---|---|---|---|
| 登录凭证 | 邮箱 + 密码，回 JWT（`backend/internal/service/auth_service.go` 第 545 到 575 行） | 一个管理密钥，写在配置里 | 用户名 + 密码，回 cookie |
| 密码哈希 | bcrypt 默认 cost（`service/user.go` 第 99 到 110 行） | 无 | bcrypt cost 12 |
| 防猜 | Redis 限流，登录每分钟 20 次（`server/routes/auth.go` 第 35 到 42 行）；没有锁号 | 无（没查到） | 连续错 5 次锁 15 分钟 |
| 两步验证 | 有 TOTP（`auth_handler.go` 第 265 到 275 行） | 无 | 不做（不编需求） |
| 第一个管理员 | 安装向导或环境变量 `ADMIN_EMAIL`、`ADMIN_PASSWORD`（`internal/setup/setup.go` 第 423、646 行） | 配置里写密钥 | 命令 `user add --admin` |

## 五、网页登录加号（OAuth）

### 5.1 结论

1. 只做“粘贴回调地址”一种方式，不起本机端口去接回调。理由：rosetta 跑在北京的服务器上，浏览器在美国的电脑上；回调地址写死是 `localhost`，只会打到浏览器那台电脑上，服务器接不到。sub2api 也只用这一种（`frontend/src/components/account/OAuthAuthorizationFlow.vue` 第 848 行的粘贴框）。
2. 一次登录在库里存一行（新表 `oauth_logins`），不放内存。多副本时哪个副本收到粘贴都能接着做。
3. 粘贴后服务端当场换令牌、入库，网页立刻看到结果。不用轮询。CPA 要轮询，是因为它的回调走文件。
4. 同一个流程也用来给已有的号“重新登录”。这样就补上了 host.md 19.10 第 1 条的缺口（换凭据要删号再加号）。
5. 和厂商有关的部分（授权地址、换令牌、读邮箱）放进执行器，新接口 `executor.Login`。`admin` 包只管流程。
6. 和 plan-antigravity.md 第十二节第 7 问的关系：那边推荐“只做导入”，理由是号都在 sub2api 里。现在用户要网页登录，那一问改成“做，按本节”；`rosetta account login` 命令也不加，网页够用。导入（`account add --credentials`、网页“导入凭据”）照样保留。

### 5.2 两家怎么做（照源码，没真走过 OAuth）

| | CPA | sub2api |
|---|---|---|
| 开始 | `GET /v0/management/codex-auth-url`、`antigravity-auth-url`（`internal/api/server_management.go` 第 192、193 行） | `POST /admin/openai/generate-auth-url`、`/admin/antigravity/oauth/auth-url`（`backend/internal/server/routes/admin.go` 第 461、487 行） |
| 回调怎么回来 | 带 `is_webui` 时在 `0.0.0.0:1455`（或 51121）起一个临时转发器，302 到自己的 `/codex/callback`，再写成文件（`internal/api/handlers/management/auth_files_oauth_callback.go` 第 49 到 106 行）；浏览器不在服务器上时，用户把打不开的地址贴进 `POST /v0/management/oauth-callback`（`oauth_callback.go` 第 56 到 121 行），也写成文件 | 只有粘贴：网页文本框认整段地址或单独的 code（`OAuthAuthorizationFlow.vue` 第 1134 到 1162 行） |
| 等结果 | 后台 goroutine 每 500 毫秒看一次文件，最多等 5 分钟（`auth_files_provider_oauth.go` 第 322 到 355 行）；网页每 3 秒问一次状态（面板 `features/oauth/hooks/useOAuthFlows.ts` 第 46 行） | 粘贴后点“换令牌”，同步回结果 |
| 会话 | 内存 map，30 分钟（`oauth_sessions.go` 第 20 行） | 内存 map，30 分钟（`backend/internal/pkg/antigravity/oauth.go` 第 50 行） |
| PKCE | Codex 有，96 个随机字节（`internal/auth/codex/pkce.go` 第 38 到 57 行）；Antigravity 没有 | 都有，S256（`internal/pkg/antigravity/oauth.go` 第 403、404 行） |
| state | 16 个随机字节的十六进制（`internal/misc/oauth.go` 第 17 到 23 行） | 有 |
| 存什么 | 一个 JSON 文件，文件名带邮箱 | `accounts.credentials` JSON |

### 5.3 公开的 client_id 和地址

都是装在桌面客户端里的公开值，两家相同。

| 项 | Codex | Google（Antigravity） |
|---|---|---|
| client_id | `app_EMoamEEZ73f0CkXaXp7hrann`：CPA `internal/auth/codex/openai_auth.go` 第 29 行；sub2api `backend/internal/pkg/openai/oauth.go` 第 19 行；rosetta 已有 `executor/codex/codex.go` 第 32 行 | `1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com`：CPA `internal/auth/antigravity/constants.go` 第 6 行；sub2api `internal/pkg/antigravity/oauth.go` 第 28 行 |
| client_secret | 无 | 有，两家源码里同一个值（CPA `constants.go` 第 7 行）；plan-antigravity.md 4.2 已定写成常量 |
| 授权地址 | `https://auth.openai.com/oauth/authorize`（CPA `openai_auth.go` 第 27 行） | `https://accounts.google.com/o/oauth2/v2/auth`（CPA `constants.go` 第 24 行） |
| 换令牌地址 | `https://auth.openai.com/oauth/token`（同上第 28 行；rosetta `codex.go` 第 30 行） | `https://oauth2.googleapis.com/token`（CPA `constants.go` 第 23 行） |
| 回调地址 | `http://localhost:1455/auth/callback`，写死（CPA `openai_auth.go` 第 30 行；sub2api `oauth.go` 第 26 行） | 照 CPA 用 `http://localhost:51121/oauth-callback`（CPA `constants.go` 第 8 行、`auth_files_provider_oauth.go` 第 747 行）；sub2api 用 `http://localhost:8085/callback`（`antigravity/oauth.go` 第 40 行） |
| scope | `openid email profile offline_access` | 照 CPA 的 6 个：`cloud-platform`、`userinfo.email`、`userinfo.profile`、`aicode`、`cclog`、`experimentsandconfigs`（`constants.go` 第 12 到 19 行）；sub2api 少 `aicode`（`oauth.go` 第 43 到 47 行） |
| 授权地址的其他参数 | `prompt=login`、`id_token_add_organizations=true`、`codex_cli_simplified_flow=true`、`code_challenge_method=S256`（CPA `openai_auth.go` 第 88 到 94 行） | `access_type=offline`、`prompt=consent`（CPA `internal/auth/antigravity/auth.go` 第 147 到 149 行），加 PKCE（照 sub2api） |
| 读身份 | 解 `id_token`：邮箱、ChatGPT 账号编号、套餐（CPA `openai_auth.go` 第 166 到 178 行） | `GET https://www.googleapis.com/oauth2/v2/userinfo?alt=json` 拿邮箱（CPA `constants.go` 第 25 行） |

推断：Google 桌面客户端允许任意本机端口做回调，所以 51121 和 8085 都能用。没核实，第 11 批真上游验收时确认。
没核实：`aicode` 这个 scope 多了少了有没有影响。第 11 批验收时两种都试。

### 5.4 流程（Codex，Google 相同，只是地址不同）

1. 管理员在账号页点“登录加号”，选上游（只列执行器支持登录的上游），填编号。编号默认填下一个空的，例如已有 cx01 到 cx06，就填 cx07。
2. 网页 `POST /admin/api/oauth/start`，正文 `{"upstream": "codex", "account": "cx07"}`。
3. 服务端：
   1. 查编号的写法；查编号没被占。
   2. 生成 state（32 个随机字节，base64url）和 PKCE 的 verifier（64 个随机字节，base64url）。
   3. 往 `oauth_logins` 写一行，10 分钟后过期；顺手删掉已经过期的行。
   4. 回 `{"url": "<授权地址>", "state": "…", "expires_at": "…"}`。
4. 网页显示三步（照 CPA 的弹窗 `features/oauth/components/OAuthFlowDialog.tsx` 第 129 到 145 行）：
   1. “打开登录页”按钮和“复制链接”按钮。
   2. 说明：“登录完浏览器会跳到一个打不开的 localhost 页面，这是正常的。把地址栏整段复制下来。”
   3. 粘贴框和“完成”按钮。
5. 管理员登录 ChatGPT。浏览器跳到 `http://localhost:1455/auth/callback?code=…&state=…`，页面打不开。管理员复制地址，贴回来，点“完成”。
6. 网页 `POST /admin/api/oauth/finish`，正文 `{"callback": "<贴的整段>"}`。
7. 服务端：
   1. 解出 `state`、`code`；如果带 `error`，回 400 和 `error_description` 的原文。
   2. 在一个写事务里按 state 取出这一行并删掉（一次性）。没有或过期回 410“这次登录过期了，请重新开始”。这一行的 `user` 不是当前登录的管理员，回 403，不删这一行。
   3. 调执行器 `Login.Exchange`：用 code、verifier 换令牌，读出邮箱和账号编号。
   4. 新号：调 `app.AddAccount`（和命令行、导入同一个函数），凭据状态 `ok`。
   5. 重新登录：先比邮箱（Codex 还比 ChatGPT 账号编号），不同就拒绝，回 409“登进去的是 b@x.com，不是这个号的 a@x.com”（照 CPA `auth_files_provider_oauth.go` 第 546 到 552 行）；相同就 `SaveTokens`（只写令牌几列，不碰 `project_id`，plan-antigravity.md 4.5），状态改回 `ok`。
   6. 回 `{"account": "cx07", "email": "a@x.com", "plan": "plus"}`。
8. 网页提示“cx07 已加入（a@x.com，plus）”，账号列表刷新。

换令牌的请求走执行器自己的 HTTP 客户端，所以和刷新令牌走同一个出口代理。号还不存在时用上游的出口。

### 5.5 粘贴框认哪些写法

照 sub2api（`OAuthAuthorizationFlow.vue` 第 1134 到 1162 行）：

1. 整段地址：`http://localhost:1455/auth/callback?code=ac_xyz&state=Qm9…`。
2. 只有查询串：`code=ac_xyz&state=Qm9…`。
3. 只有 code：这时用本次登录的 state。

网页先在本地解析，state 对不上就直接提示“这段地址不是这次登录的”，不发请求。

服务端不信网页的解析，自己再解析一遍：

1. 整段最长 4 KB；超了回 400。
2. 只取 `code`、`state`、`error`、`error_description` 四个参数；同一个参数出现两次回 400。
3. 贴来的地址里的主机、端口、路径一律不用，只用来认出查询串。
4. 换令牌只发到执行器写死的令牌地址（Codex 是 `auth.openai.com`，Google 是 `oauth2.googleapis.com`），`redirect_uri` 用发起时定的那个。

### 5.6 表和接口

| 表 | 主键 | 列 |
|---|---|---|
| `oauth_logins` | `state` | `upstream`、`account`、`relogin`（0、1）、`verifier`、`user`（发起的管理员）、`created_at`、`expires_at` |

`verifier` 只活 10 分钟，用完就删。主密钥做了以后（第七节）它也加密存。

```go
// executor/login.go：支持网页登录的执行器实现它
type Login interface {
	AuthURL(state, challenge string) string
	Exchange(ctx context.Context, code, verifier string) (store.Credential, Identity, error)
}
type Identity struct{ Email, AccountID, Plan string } // Google 没有 AccountID、Plan
```

| 接口 | 做什么 |
|---|---|
| `POST /admin/api/oauth/start` | `{"upstream", "account"}` 加新号；`{"account"}` 重新登录已有的号 |
| `POST /admin/api/oauth/finish` | `{"callback"}`，成功回 201（新号）或 200（重新登录） |

凭据表加 `email` 列。plan-antigravity.md 第十二节第 5 问也推荐加 `email`、`project_id` 两列：哪边先做，哪边加；另一边直接用。

### 5.7 Google 的号拿到令牌以后

只存令牌和邮箱。项目编号照 plan-antigravity.md 4.3：第一次 `Build` 时开通、写回库。登录时不调 `loadCodeAssist`，少一处会失败的地方。

### 5.8 不做的

1. 本机转发器（CPA 的 `is_webui`）：只在浏览器和服务器是同一台电脑时有用。第十六节第 3 问给了备选。
2. 设备码登录、Claude、Kimi 等别的厂商：没有需求。以后有了，实现一个 `executor.Login` 就行。
3. 登录代理（CPA 的“登录代理”下拉）：换令牌已经走执行器的出口。

## 六、用户和组

### 6.1 sub2api 的模型（照源码）

路径都在 `sub2api-release-0214/backend/` 下。

| 表 | 主要的列 | 出处 |
|---|---|---|
| `users` | `email`、`password_hash`、`role`（`admin`、`user`）、`balance`、`frozen_balance`、`concurrency`（默认 5）、`status`、`username`、`notes`、TOTP 三列、`rpm_limit`、`restrict_public_groups`、`total_recharged` | `ent/schema/user.go` 第 40 到 121 行 |
| `groups` | `name`、`platform`、`is_exclusive`、`status`；计费：`rate_multiplier`、`subscription_type`、日周月限额（美元）、各种价格；路由：`model_routing`（模型 → 号）、`model_allowlist`、`claude_code_only` 和 `fallback_group_id`、`rpm_limit` | `ent/schema/group.go` 第 40 到 310 行 |
| `api_keys` | `user_id`（必填）、`key`（明文，唯一）、`name`、`group_id`（可空）、`status`、IP 黑白名单、额度和已用、过期时刻、5 小时/1 天/7 天限速 | `ent/schema/api_key.go` 第 36 到 114 行、第 123 到 131 行 |
| `account_groups` | (`account_id`, `group_id`)、`priority` | `ent/schema/account_group.go` 第 25 到 33 行 |
| `user_allowed_groups` | (`user_id`, `group_id`) | `ent/schema/user_allowed_group.go` 第 25 到 32 行 |

用户、组、key 的关系：

| 问题 | sub2api 的答案 | 出处 |
|---|---|---|
| 一个用户几个 key | 多个，没有上限 | `ent/schema/user.go` 第 128 行 |
| key 属于用户还是组 | 两个都属于：必须属于一个用户，可以属于一个组 | `ent/schema/api_key.go` 第 123 到 131 行 |
| 用户能不能属于多个组 | 用户不“属于”组，而是“能用”哪些组：公开组谁都能用（除非用户开了 `restrict_public_groups`）；专属组要在 `user_allowed_groups` 里，能有多个；订阅组要有有效订阅。用户建 key 时从能用的组里挑一个 | `internal/service/user.go` 第 84 到 97 行；`internal/service/api_key_service.go` 第 483 到 491 行 |
| 组管哪些号 | 号和组多对多（`account_groups`）；组还限定平台 | `ent/schema/group.go` 第 84、323 到 325 行 |
| 组管哪些模型 | `model_allowlist`（白名单）、`model_routing`（某模型只用某几个号）、`supported_model_scopes` | `ent/schema/group.go` 第 220 到 273 行 |
| 挑号 | 只在 key 所在组的号里挑；key 没组时，简单模式用全部号，否则只用不在任何组的号 | `internal/service/gateway_scheduling.go` 第 1014、1046 到 1051 行 |
| 管理员 | 同一张 `users` 表，`role = admin` | `ent/schema/user.go` 第 46 行 |

和计费绑在一起的（rosetta 都不做）：用户的余额、冻结余额、充值总额、订阅；组的倍率、订阅类型、限额（美元）、全部价格、利润控制；key 的额度（美元）。
和计费无关的：组的号集合、模型白名单和路由、只许 Claude Code、每分钟请求数；用户的停用、并发、能用的组；key 的停用、过期、IP 名单。

页面：`frontend/src/views/admin/UsersView.vue`（列在第 884 到 905 行：邮箱、用户名、角色、组、订阅、余额、用量、并发、状态、最近活跃；弹窗在 `components/admin/user/`：新建、编辑、能用的组、这个人的 key）；`GroupsView.vue`（列在第 4499 行起：名字、平台、号数、状态、计费方式、倍率、专属、容量、用量；列能隐藏，记在浏览器里，第 4623 到 4631 行）。普通用户自己的 key 页是 `views/user/KeysView.vue`。

CPA 没有用户和组：客户端 key 是配置里的一串字符串（`internal/config/sdk_config.go` 第 100 行），不能按 key 限制什么。

### 6.2 rosetta 的模型

**先说结论（照文首用户已定的 3 条）：**

1. 第 2 批之前只做三样：用户、key、账号。一个用户有多个 key；key 必须属于一个用户。
2. 管理员也是用户：`users` 表多一列管理员标记 `admin`（0、1），有标记的用账号密码登录网页。
3. 组只做“账号组”：一池账号。key 或用户都能绑一个组，绑了就只从池里挑号。放在第 2 批。
4. 用户组（几个用户共用一套设置）等真有需要再做。

| 问题 | rosetta |
|---|---|
| 用户是什么 | 一个人。`admin = 1` 的能登录管理网页；其余的不能登录，只是 key 的主人 |
| 一个用户几个 key | 多个，没有上限 |
| key 属于谁 | 必须属于一个用户 |
| 组是什么 | 账号组：一池号，号和组多对多（一个号能在几个池里） |
| 谁绑组 | key 能绑一个组；用户也能绑一个组。都可以不绑 |
| 挑号用哪个池 | key 绑了组，用 key 的；key 没绑、用户绑了，用用户的；都没绑，用全部号（和现在一样；sub2api 简单模式也这样）。第十六节第 6、7 问 |
| 池里没有这个上游的号 | 回 503“key bob-laptop 用的组 trial 里没有 codex 上游的号” |
| 组管模型吗 | 不加列。模型白名单、模型路由写成 `match: {group: …}` 的规则 |
| 停用用户 | 他的全部 key 回 401“用户 bob 已停用” |
| 删用户 | 连同他的 key 一起删（要确认，写出 key 数）；请求记录留着（记的是快照，10.2） |

**为什么用户和管理员是一张表：**用户已定。好处和代价记下来：

1. 好处：同一个人只有一行。`ann` 既能登录网页，也有自己的 key `ann-laptop`。照 sub2api（`users.role`）。
2. 第四节管理员登录的机制全部不变，只是表从 `admins` 换成 `users` 的 `admin = 1` 的行；会话表叫 `user_sessions`。
3. 代价：
   - 每个管理接口要确认还是管理员。做法：去掉管理员标记、停用时删掉他的会话，会话在就说明还是管理员，不用每次连表。
   - `password_hash` 只对管理员有值，表里有一列只对一部分行有意义。
   - 以后要做“普通用户自己登录看用量”，再开一个只读的网页；表不用改。

**rosetta 不照 sub2api 的：**

| sub2api 有 | rosetta | 理由 |
|---|---|---|
| 余额、充值、订阅、倍率、限额（美元）、价格 | 不做 | 计费 |
| 用户“能用”的组（`user_allowed_groups`）、公开组、专属组 | 不做：用户直接绑一个池 | 没有自助注册，用户不自己挑组；少一张表、两个概念 |
| 用户并发、每分钟请求数 | 不做 | 没有需求；号的并发上限在 plan-features 6.7 |
| key 的过期、IP 名单 | 不做 | 没有需求 |
| 邮箱、TOTP、注册 | 不做 | 名字就是登录名；没有自助注册 |

### 6.3 规则的匹配键

`match` 加 `user`、`group` 两个键。`facts.user`、`facts.group` 在 ① 起就有（从 key 得到；`group` 是 6.2 表里挑号实际用的那个池）。`key`、`account` 是已有的键。

层：全局 → 入口 → 模型 → 上游 → **组** → **用户** → key → 账号。

1. 组在用户前面：组是一池号共用的规矩，用户是对某个人的例外，例外后做才能盖掉共用的。
2. 用户在 key 前面：key 是用户名下的一把，更窄。
3. 层号已改进 rule-spec.md（6.2、9.2、附录 A、附录 C.2，11-20）：账号从 5 变成 7，组的层号 4 先留出来。`user` 随 rule-spec 的 `match` 那批登记；`group` 随本文第 2 批。第十六节第 5 问。

例子：组 `trial` 里只有 cx05、cx06；用户 bob 绑了 `trial`；bob 的 key `bob-laptop` 没绑组。

1. bob 的请求只会挑到 cx05、cx06（key 没绑，用用户的）。
2. 规则 `match: {group: trial}`，`when: 'get("model") startsWith "gpt-5.5-pro"'`，`do: [{reject: {status: 403, message: "试用组不能用 pro 模型"}}]`，就是 sub2api 的“组模型白名单”。
3. 再一条 `match: {user: bob}` 的规则给 bob 开例外，它在组的规则后面做。

### 6.4 表

| 表 | 主键 | 列 | 哪一批 |
|---|---|---|---|
| `users` | `name` | `admin`（0、1）、`enabled`、`note`、`password_hash`（只有管理员有）、`failed`、`locked_until`、`password_at`、`created_at` | 1 |
| `user_sessions` | `token_sha256` | `user` → `users`（`ON DELETE CASCADE`）、`created_at`、`expires_at` | 1 |
| `keys` | 照旧 | 加 `user`（必填，→ `users`，删用户时连 key 一起删） | 1 |
| `groups` | `name` | `note`、`created_at` | 2 |
| `group_accounts` | (`group` → `groups`, `account` → `accounts`) | 两边删了都连带删 | 2 |
| `keys`、`users` | 照旧 | 各加 `group`（可空，→ `groups`，删组时设空） | 2 |

1. 改用户、key 的归属、组都让 `revision.n` 加一，服务下一个请求就看到（host.md 19.4）。`store.Roster` 里多装：每个 key 的用户、停用的用户、每个 key 实际用的池。
2. 迁移：现有的 key 没有主人。迁移时建一个用户 `unassigned`，现有 key 全归它；网页和 `rosetta key list` 上把它标出来，管理员用 `key set --user` 改。第十六节第 4 问。

### 6.5 命令

```
rosetta user add <配置目录> <名字> [--admin] [--note 说明]      # 带 --admin 要输两次密码
rosetta user set <配置目录> <名字> [--admin true|false] [--enabled true|false] [--note …] [--group trial]
rosetta user passwd <配置目录> <名字>     # 只对管理员；改密码、清锁、踢掉他的会话
rosetta user list <配置目录>              # 名字、管理员、启用、组、key 数、今天 token、锁到何时
rosetta user del <配置目录> <名字>        # 连同他的 key 和会话

rosetta key add <配置目录> <名字> --user bob [--group trial] [--secret-stdin]
rosetta key set <配置目录> <名字> [--user …] [--group …]    # --group "" 表示不绑

rosetta group add <配置目录> <组> [--note 说明]                       # 第 2 批
rosetta group set <配置目录> <组> [--accounts cx05,cx06] [--note 说明]   # 整个换掉号的列表
rosetta group list <配置目录>             # 组、号、绑它的用户数和 key 数、今天 token
rosetta group del <配置目录> <组>
```

第四节原来的 `rosetta admin add/passwd/list/del` 不要了，并进 `rosetta user`。

### 6.6 页面

侧边栏“访问”分组：用户、key、组。

1. **用户页**（第 1 批）：表格，列：名字、管理员、启用、组、key 数、今天的 token、7 天的请求数和成功率、最近使用。
   - 新建、编辑弹窗：名字、管理员（勾上才出现密码）、启用、备注、组（第 2 批起）。
   - 点一行进用户详情：上面是这个人的统计（10.7），下面是他的 key 列表（能直接新建 key）。
2. **key 页**：多两列“用户”“组”；新建时先选用户。点一行进 key 详情：统计（10.7）。
3. **组页**（第 2 批）：表格，列：组名、说明、号（标签，最多显示 6 个，多了写“等 12 个”）、绑它的用户数和 key 数、今天的 token、作用到它的规则数。
   - 新建、编辑弹窗：名字、说明、号（按上游分组的勾选列表，带搜索）。
   - 点一行进组详情：统计、号、绑它的用户和 key、规则（跳到规则页的“按范围看”）。
4. 账号页的卡片和列表上显示号所在的组（小标签）。

## 七、key：自动生成或自定义，随时能看、能复制

### 7.1 两家怎么存

| | sub2api | CPA | rosetta 现在 |
|---|---|---|---|
| 存法 | 明文，唯一（`backend/ent/schema/api_key.go` 第 37 行），按明文查（`internal/repository/api_key_repo.go` 第 111 到 113 行） | 明文写在 `config.yaml`（`access.api-keys`） | 只存 sha256，明文只给一次 |
| 自动生成 | `sk-` 加 32 个随机字节的十六进制，共 67 个字符（`internal/service/api_key_service.go` 第 386 到 400 行） | 网页上有“生成”按钮 | `rk-` 加 32 个随机字节的 base64url |
| 自定义 | 能，至少 16 个字符，只能 `[A-Za-z0-9_-]`（同文件第 404 到 420 行） | 能（配置里直接写） | 不能 |
| 网页显示 | 打码：前 6 个字符 + `...` + 后 4 个（`frontend/src/utils/maskApiKey.ts` 第 2 行）；复制按钮随时复制完整的（`KeysView.vue` 第 124、1570 行）；没有“眼睛” | 打码，有复制（面板 `ApiKeysCardEditor.tsx` 第 136 到 179 行） | 只在新建时显示一次 |

### 7.2 推荐：主密钥加密存

1. 加一把主密钥：32 个随机字节，从环境变量 `ROSETTA_MASTER_KEY`（base64）读；k8s 上放 Secret。不放在数据库里，也不放在配置目录里。
2. `keys` 表加 `secret`（AES-256-GCM 加密后的明文，带 12 字节随机 nonce）。`sha256` 列照旧，鉴权照旧按 sha256 查，每个请求不解密，没有额外开销。
3. **凭据的令牌也用同一把主密钥加密**（`credentials` 表的 `access_token`、`refresh_token`、`id_token`，`oauth_logins.verifier`）。理由：现在令牌是明文存的，比 key 更值钱；只加密 key 不加密令牌，保护不到点子上。代价：执行器每次 `Build` 多一次解密，推断约 1 微秒（AES-GCM，几百字节）；第 5 批实测，进分配次数闸门。
4. 网页：key 列表显示打码的 `rk-AbCd…wxyz`；点“眼睛”才向服务端要明文（`GET /admin/api/keys/{name}/secret`），30 秒后自动收起；“复制”按钮直接要明文写进剪贴板。
5. 每次查看、复制都记一条操作记录（第 7.4 条）。
6. **没设主密钥时拒绝启动**，报错写清怎么设。理由：库里的令牌是密文，没有主密钥就发不了任何请求；“照常跑但不能加号”的说法自相矛盾。不留“明文存”的路（不加兼容旧路）。
7. **加解密只在 `store` 一层做。**执行器、命令行、网页拿到的都是明文，不各自加解密。要加密的列：`keys.secret`；`credentials` 的 `access_token`、`refresh_token`、`id_token`（api key 上游的 key 也存在 `access_token`，plan-features.md 3.5）；`accounts.proxy`（地址里可能带密码，plan-features.md 8.4）；`oauth_logins.verifier`；`samples` 的正文。
8. **密文带版本前缀**：存成 `enc:v1:<base64(nonce + 密文)>`。读到不带前缀的值就报错，不当明文用。以后要换主密钥，前缀里的版本号能区分新旧（换密钥的命令先不做，待用户定）。
9. **主密钥是独立的一批，排在所有加号、导入凭据的批前面**（docs/plan-order.md）。这样 plan-features.md 的 api key 号（`anthropic`、`compatible` 执行器）、plan-antigravity.md 的导入从一开始就写密文，不用回头改。
10. 升级：迁移时现有 key 没有明文，`secret` 为空，网页上写“这个 key 建得早，看不到明文；要看就重新生成”。现有凭据的明文转密文是一版明确的迁移：没设主密钥就拒绝启动；有主密钥时在一个事务里全部加密写回，写完逐条解密核对一遍再提交。多副本时只有拿到迁移锁的那个副本做（迁移本来就只跑一次）。

**安全代价，写清楚：**

| 情况 | 只存 sha256（现在） | 主密钥加密（推荐） | 明文（sub2api、CPA） |
|---|---|---|---|
| 只泄露数据库文件或备份 | key 拿不到；令牌拿得到 | key、令牌都拿不到 | 全拿到 |
| 数据库和主密钥一起泄露（例如整台机器被拿下） | key 拿不到；令牌拿得到 | 全拿到 | 全拿到 |
| 管理员会话被盗 | 看不到 key | 能看到全部 key（有记录） | 能看到全部 key |
| 主密钥丢了 | — | 全部 key 和凭据作废，要重新发 key、重新登录号 | — |

第十六节第 8 问给了备选。

### 7.3 自定义 key

1. 新建时二选一：“自动生成”（默认）或“自己填”。
2. 自己填的要求：至少 20 个字符，只能 `[A-Za-z0-9_-]`。不能和已有的 key 相同（sha256 唯一）。比 sub2api 的 16 个字符长一点：key 是唯一的门。
3. 命令：`rosetta key add <配置目录> <名字> --user bob [--group 组] [--secret-stdin]`（6.5）；`rosetta key show <配置目录> <名字>` 打印明文（也记操作记录，`by` 是本机用户名）。

### 7.4 操作记录

新表 `admin_log`：`at`、`user`（发起的管理员；命令行写本机系统用户名）、`action`、`target`、`detail`（JSON）。

记这些：登录成功和失败、查看或复制 key、建删 key、建删改用户、加号删号改号、改组、改规则、立即同步。网页上在“操作记录”页看，按时间倒序、能按管理员和动作筛。sub2api 也有这一页（`/admin/audit-logs`，`frontend/src/router/index.ts` 第 453 行）。

保留 180 天，每天删一次过期的。

## 八、每个号单独配置

### 8.1 两家能配什么

**sub2api**（`backend/` 下）：一个号的设置散在三处。

| 放在哪 | 有什么 | 出处 |
|---|---|---|
| `accounts` 的列 | `proxy_id`、`concurrency`（默认 3）、`load_factor`、`priority`（默认 50，小的先）、`rate_multiplier`（计费）、`status`、`expires_at`、`auto_pause_on_expired`、`schedulable` | `ent/schema/account.go` 第 91 到 148 行 |
| `credentials` JSON | `model_mapping`（一张表同时当白名单和映射，空表 = 全部模型，支持通配、最长的先配）、`base_url`、临时不可调度规则、池模式、自定义错误码、拦截预热请求、请求头覆盖 | `internal/service/account.go` 第 626、968 到 1002、1094、448 到 460、1234、1220 行；`account_header_override.go` 第 67、91 到 111 行 |
| `extra` JSON | TLS 指纹、会话编号打码、自定义转发地址、缓存 TTL 覆盖、日周限额、最大会话数、每分钟请求数 | `internal/service/account.go` 第 2491 到 3168 行 |

编辑弹窗 `frontend/src/components/account/EditAccountModal.vue` 有 6443 行，按顺序：名字和备注 → API key 号的地址和 key → 模型限制（白名单或映射，第 253 到 500 行）→ 池模式 → 自定义错误码 → 请求头覆盖 → 临时不可调度规则 → 代理、并发、负载系数、优先级、倍率、过期（第 1923 到 2001 行）→ 各平台选项 → 额度控制 → TLS 指纹 → 组（第 3327 行）。
模型白名单的选择器（`ModelWhitelistSelector.vue`）：已选的模型是小标签；下拉列表能搜、能勾选，列的是内置的平台模型目录，点“同步上游模型”才拉这个号自己的清单。

**CPA**：每个认证文件（号）能写这些键（读在 `internal/watcher/synthesizer/file.go`）：

| 键 | 出处 |
|---|---|
| `prefix`（模型名前缀） | 第 254 到 261 行 |
| `proxy_url` | 第 249 到 252 行 |
| `disabled` | 第 263 到 267 行 |
| `priority` | 第 290 行；`sdk/cliproxy/auth/priority.go` 第 12 到 40 行 |
| `weight`（加权轮流，整数，最大 100 万） | 第 291 行；`weight.go` 第 20 到 29 行 |
| `headers` | 第 302 行 |
| `model_aliases` | 第 269、303、427 到 440 行 |
| `excluded_models`（写了就整个替掉上游那一级的列表，不合并） | 第 112、306 行 |
| `request_retry`、`disable_cooling`、`request_scoped_errors` | `sdk/cliproxy/auth/types.go` 第 816、853 行等 |

上游一级（`config.yaml` 的 `oauth.model-alias`、`oauth.excluded-models`、`oauth.request-scoped-errors`）对这个上游的全部号生效，号自己写了的优先。

面板：卡片上的齿轮打开侧边抽屉 `AuthFileDetailsSheet.tsx`（面板 `src/features/authFiles/components/`，第 199 到 340 行）：前缀、代理、优先级、权重、不冷却、头（JSON 文本框）、备注、禁用模型、重试、别名、错误分类；底部能看原始 JSON。保存只发改了的字段，`PATCH /credentials/fields`。“模型”按钮打开只读的模型列表，禁用了的标“已禁用”（`AuthFileModelsModal.tsx` 第 55 到 85 行）。

### 8.2 rosetta 怎么表达

**先说结论：**能写成规则的写成规则；挑号用的、出口用的是账号的列。网页上一个“设置”弹窗统一编辑，用户不用知道背后哪个是列、哪个是规则。

| 设置 | 存在哪 | 已有的计划 |
|---|---|---|
| 启用、停用 | `accounts.enabled` | plan-features.md 6.11 |
| 优先级 | `accounts.priority`（默认 0，数大的先挑） | plan-features.md 6.6 |
| 并发上限 | `accounts.max_concurrency`（0 不限） | plan-features.md 6.7 |
| 代理 | `accounts.proxy` | plan-features.md 第八节 |
| 所在的组 | `group_accounts` | 本文第六节 |
| 备注 | `accounts.note`（新） | 本文 |
| 模型禁用 | 数据库规则 `account.<编号>.models`，`match: {account: cx02}` | rule-spec.md 例 2 的写法；`models` 阶段 |
| 模型别名（映射） | 同一条规则 | 同上 |
| 请求头 | 数据库规则 `match: {account: cx02}`，`stage: [outbound, models]` | rule-spec.md 例 4 |
| 错误处理（例如这个号 429 直接换号） | 数据库规则，`stage: error` | rule-spec.md 例 3 |
| 权重 | **不加** | 第十六节第 9 问 |
| 按号的上游地址 | **不加**：地址不同就是另一个上游 | 数据库规则不许改 `url.host`（plan-rewrite-scope.md 第七节） |

### 8.3 “设置”弹窗

卡片和列表的“设置”按钮打开一个右侧抽屉（照 CPA），分 4 个标签：

1. **基本**：启用开关、优先级、并发上限、代理、组、备注。保存调 `store.UpdateAccount`（plan-features.md 6.11，和命令行 `account set` 同一个函数）。代理分两个框：地址（不含密码）和密码。密码框不回显，留空表示不改；网页不把打码的 `***` 当新值回传，免得把真密码盖成 `***`。
2. **模型**：列出这个号的模型清单（`account_models` 表，就是同步拉到的）。每行：模型名、勾选框“禁用”、文本框“别名”（客户端用别名请求时改成这个模型）。上面有搜索框和“同步清单”按钮。
   - 别名：保存时网页把别名拼成一条规则 `account.cx02.models`，交给服务端编译（含样例），过了才存。例子：给 `gpt-5.5` 写别名 `claude-sonnet-4-5`，生成：

     ```yaml
     name: account.cx02.models
     stage: upstream               # account 从 ③ 起才有（rule-spec 6.2）
     match: {account: cx02}
     do:
       - {if: 'get("model") == "claude-sonnet-4-5"', json.set: {path: model, value: gpt-5.5}}
     ```

     上游走直接转发时 ③ 不跑（plan-features.md 3.4），别名规则写在 ④ `outbound`。
   - 禁用：原来写的“`stage: [request, models]` 加 `reject`”不能用：`account` 在 ② `request` 还没有；`reject` 只能用在 ①②③（rule-spec 8.4）；`models` 阶段改的是拉清单的请求，改不了拉回来的清单。禁用怎么存、挑号怎么跳过这个号，待用户定（第十六节第 10 问；docs/plan-order.md 待定问题）。
3. **规则**：列出作用到这个号的全部规则（全局、上游、组、账号各层），按执行先后排（第九节 9.5 的“按范围看”）。能点进规则页编辑。
4. **凭据**：凭据状态、令牌到期、邮箱、ChatGPT 账号编号或项目编号；“重新登录”按钮（第五节）；“导入凭据”替换。不显示令牌。

**表单表示不了的规则怎么办：**如果 `account.cx02.models` 被人在规则页手改成表单认不出的样子，模型标签页显示“这条规则改成了表单表示不了的写法，只能在规则页改”，并给链接。照 Cloudflare 的做法（9.4）。

## 九、规则的网页体验

### 9.1 结论

规则页是网页上最重要的一页。它要做到 7 件事：

1. 编辑器能补全、能看说明、实时报错带行号。
2. 不会写 YAML 也能用：常见场景有表单，表单和 YAML 两边同步。
3. 按范围看：选一个号、key、组、上游或模型，列出会作用到它的全部规则和先后。
4. 保存前试跑：用一条真实样本，看命中了哪些规则、改写前后的差异、最终发出的字节；流式回复也能试。
5. 规则里的内嵌样例能看、能加、能跑；试跑结果能一键存成样例。
6. 版本历史、对比、一键回滚。规则加载失败时，旧规则继续生效，每页顶上醒目提示。
7. 文件规则只读显示，数据库规则能改；两种在同一个列表里，标清来源。

**依赖：**规则页的大部分要等 plan-rewrite-scope.md 和 rule-spec.md 的实现：`match`、数据库规则（`rules`、`rule_history` 表）、执行表、`docs/rule.schema.json`、受限模式。本节只设计网页和管理接口，规则本身的语义以那两份为准。

### 9.2 参考了谁

| 参考 | 学什么 | 出处 |
|---|---|---|
| Cloudflare 规则编辑器 | 两种模式：表达式构建器（下拉选字段、填值，实时预览表达式文本）和表达式编辑器（直接写文本）；能来回切；构建器表示不了的（嵌套、函数调用）切回去时提示“表示不了”，让人选放弃改动或留在文本模式；保存前检查语法，报错指出位置 | https://developers.cloudflare.com/ruleset-engine/rules-language/expressions/edit-expressions/ |
| Cloudflare 规则模拟器（Rules simulator） | 填一个请求的属性，看会应用哪些规则、按什么顺序、为什么某条没命中 | https://developers.cloudflare.com/rules/trace-request/ |
| CPA 配置面板 | CodeMirror（`@uiw/react-codemirror`、`@codemirror/lang-yaml`、`@codemirror/merge`）；可视和源码两种模式（`ModeSwitch.tsx` 第 15 到 27 行）；保存前弹出差异（`DiffModal.tsx` 第 46 到 48 行用 `@codemirror/merge` 的 `Chunk.build`）；保存时先拉服务端最新版，冲突就提示（`hooks/useConfigDocument.ts` 第 190、227 行） | 面板 `src/features/config/` |
| CPA 模型规则 | 左边上游列表，右边每个上游一组；禁用模型是能搜的勾选列表，通配规则会锁住它匹配到的模型（`components/excludedModels/ExcludedModelsPanel.tsx` 第 127 到 232 行）；别名有“列表”和“连线图”两种视图（`AuthFilesOAuthModelAliasEditPage.tsx` 第 312、364 行） | 面板 `src/pages/`、`src/features/authFiles/modelRules/` |
| CPA 路由编排 | 优先级分层梯子（首选、备用 1、备用 2），每层显示状态（在用、待命、冷却、跳过）；选一个模型预览哪些层能接（`RoutingPage.tsx` 第 312 到 321 行）；保存前列出改动（`ChangeReviewDialog`） | 面板 `src/features/routing/` |
| sub2api 错误透传规则 | 一张表单：错误码（多个，任一个）、关键词（多个，不分大小写）、全部满足还是任一个、平台；动作：透传状态码或改成某个码、透传正文或自定义消息；优先级小的先看，第一条命中就停 | `backend/ent/schema/error_passthrough_rule.go` 第 44 到 115 行；`frontend/src/components/admin/ErrorPassthroughRulesModal.vue` 第 222 到 400 行 |
| sub2api 请求整流器 | 设置页里的开关和关键词，删思考签名、改思考预算 | `frontend/src/views/admin/SettingsView.vue` 第 560 行 |

sub2api 没有“内容清洗”页；最接近的是风控的拦截关键词（`/admin/risk-control`）和上面的整流器。

### 9.3 页面布局

三栏（宽屏）；窄屏时三栏变成三个标签页。

1. **左栏：规则列表。**
   - 按阶段分组（`inbound`、`request`、`upstream`、`outbound`、`models`、`response`、`event`、`error`），组内按执行先后排。
   - 每行：规则名、层（全局、上游、组、key、账号）、`match` 的摘要（例如 `account: cx02`）、来源标签（“文件 · rules/10-inbound.yaml”或“数据库”）、样例数和通过情况（绿勾、红叉）。
   - 顶上：搜索（名字、`match` 的值、操作名）、“只看数据库规则”开关、“新建规则”按钮（选模板或空白）。
2. **中栏：编辑。**上面一排：表单 / YAML 切换、保存、历史、删除。下面是表单或 CodeMirror。
3. **右栏：试跑和样例。**两个标签：“试跑”（9.6）、“样例”（9.7）。

### 9.4 编辑器和表单

**CodeMirror：**

| 功能 | 怎么做 |
|---|---|
| YAML 高亮、折叠、搜索 | `@codemirror/lang-yaml`、`@codemirror/search`（CPA 用的同一套） |
| 补全、悬停说明 | 用 `docs/rule.schema.json`（rule-spec.md 附录 A）。推断用 `codemirror-json-schema` 包，它支持 YAML；没核实版本和对 2020-12 草案的支持，第 8 批先做一个小样试 |
| 补全里的值 | 动态的值从服务端拿：`match` 的账号、key、用户、组、上游、模型；`stage` 的阶段名；分类规则定义的块名 |
| 实时报错 | 停止输入 400 毫秒后调 `POST /admin/api/rules/check`，正文是这条规则的 YAML。服务端用真的编译器编译（含表达式、路径、受限模式、内嵌样例），回错误列表 `[{line, column, message}]`。CodeMirror 用 `@codemirror/lint` 在那一行画波浪线 |
| 为什么不在浏览器里检查 | 表达式（expr）、路径、受限模式都只有 Go 那边有。只在一个地方定义规则，不在网页里再写一份（照“规则只在服务端”的规矩） |

**表单（模板）：**

| 模板 | 表单字段 | 生成的规则照 |
|---|---|---|
| 模型映射 | 范围（全局、上游、组、key、账号）；行：客户端模型 → 上游模型；回复里改回去（开关） | rule-spec.md 例 2 |
| 删系统提示里的一段话 | 范围；要删的文字或正则；只删第一处还是全部 | 例 1 |
| 改请求头 | 范围；行：头名、动作（设、加、删）、值 | 例 4 |
| 按号禁用模型、写别名 | 账号；勾选列表（8.3 的“模型”标签就是这个模板） | 8.3 |
| 遇到错误换号并冷却 | 范围；状态码（多个）；正文里的关键词（多个）；动作：同号重试几次、换号、冷却多久或冷却到回复里的重置时刻、直接回给客户端 | 例 3；表单照 sub2api 错误透传规则 |
| 拒绝请求 | 范围；条件（模型是、客户端是）；回什么状态码和消息 | rule-spec 8.4 的 `reject` |
| 工具改名 | 范围；行：原名 → 新名 | 例 5 |

**两边同步（照 Cloudflare）：**

1. 每个模板有两个函数：表单 → YAML、YAML → 表单。后一个认不出时返回“表示不了”。
2. 在表单里改，YAML 实时跟着变，下面显示生成的 YAML 预览。
3. 切到 YAML 改完再切回表单：认得出就回到表单；认不出就提示“这条规则用了表单表示不了的写法（例如 `when` 里的复杂条件），只能用 YAML 改”，给两个按钮：“放弃 YAML 里的改动”、“留在 YAML”。
4. 模板只在网页里，服务端只认 YAML，不存“这是哪个模板”。网页打开一条规则时，挨个试模板的“YAML → 表单”，第一个认得出的就用。

### 9.5 按范围看

1. 页面顶上一排选择框：入口、模型、上游、组、用户、key、账号。选几个都行，不选的当“任意”。
2. 服务端用和运行时同一个函数挑执行表（plan-rewrite-scope.md 的执行表），回每个阶段要跑的规则，按先后排，带层号和来源。
3. 网页显示成一张竖的流程：① inbound → ② request → … → ⑧ error，每个阶段下面列出规则；没命中的规则灰着、写上原因（“`match` 要 `account: cx03`”）。选的上游走同格式直接转发时，② ③ 两个阶段整段灰掉，写“直接转发，不跑”（rule-spec 9.5）。
4. 接口：`GET /admin/api/rules/plan?account=cx02&model=claude-sonnet-4-5`。
5. 账号的设置弹窗、组页、key 页都能跳到这里，并带上对应的选项。

例子：选 `account: cx02`、`model: claude-sonnet-4-5`。`request` 阶段列出：全局的 `strip-billing-header`（层 0）→ 上游的 `codex.map-models`（层 3）→ 账号的 `account.cx02.models`（层 7；它在 ③ `upstream` 阶段，这里列的是 ③）。

### 9.6 保存前试跑

**输入（三种，选一种）：**

1. 粘贴一个样本：JSON 请求体、`.http`、`.sse`（和 `rosetta rules test` 认同样的格式）。
2. 选一条存下的真实样本（9.8）。
3. 从 `requests` 表选一条最近的请求：只能用来带出事实（key、模型、账号、上游），请求体要另外给，因为 `requests` 不存内容。

**跑什么：**用正在编辑、还没保存的这一版替换快照里的同名规则，编一份临时快照，按样本走一遍。不影响线上。

**输出（和 `rosetta rules test` 同一套，kernel.md 4.8）：**

1. 命中的规则：按执行先后，每条的每处改动；挑空了的标“挑空了”；出错的写原因。
2. 改写前后差异：按结构比，一行一处（`~ header.Originator  client_a → client_b`）。
3. 最终发出的字节：请求行、头、体。令牌类的头打成 `***`。
4. 流式回复：样本里有事件时，逐个事件跑，显示每个事件的改动；能单步看。

接口：`POST /admin/api/rules/test`，正文 `{"draft": "<YAML>", "sample": …, "facts": {…}}`。服务端把 `cmd/rosetta` 里 `rules test` 的逻辑挪进一个共用包，命令行和接口调同一个函数，回 JSON（命令行再打印成文字）。

### 9.7 内嵌样例

1. “样例”标签列出这条规则的 `tests`：名字、事实、输入的摘要、期望、上次跑的结果。
2. 能改、能删、能加。加的时候可以从“试跑”的结果一键生成：输入就是试跑的样本（可以截短），期望就是试跑后的值（网页让人勾选要检查哪几个路径）。
3. “全部跑一遍”按钮：调 `POST /admin/api/rules/check`，它本来就跑样例。
4. 保存时服务端一定跑全部样例；不过就不存（规则加载的老规矩）。

### 9.8 要不要存请求内容做样本

**推荐：默认不存；管理员按范围打开“抓样本”，抓够了就停，7 天后自动删。**

1. 网页上“抓样本”：选范围（例如 `account: cx02`，或 `key: ann-laptop`）、抓几条（默认 20，最多 200）、最多抓多久（默认 30 分钟）。
2. 每条样本存：客户端原件（请求行、头、体）、上游回复的头和体或事件。一条最多 1 MB，超了截断并标记。
3. 脱敏：令牌类的头（`ops.IsSecretHeader`）存 `***`。正文不脱敏：提示词本身就是要试跑的东西，脱了就试不出来。
4. 新表 `samples`：`id`、`at`、`request_id`、`facts`（JSON）、`request`、`response`、`truncated`、`expires_at`。正文用主密钥加密（第七节）。
5. 7 天后删；“抓样本”页能手动删。

**为什么不默认全存：**提示词里有用户的代码和私人内容；全存要大量磁盘（推断一条 50 KB 到 500 KB）；sub2api 也去掉了存请求体（`backend/migrations/136_remove_ops_retry_replay.sql` 第 7 到 11 行删了 `request_body` 列），只留截短、脱敏后的错误正文（20 KB，`internal/service/ops_service.go` 第 22 行）。CPA 打开 `request-log` 时全存明文、正文不脱敏（`internal/logging/request_logger_format.go` 第 137 到 150 行）。

**另存一样东西：**失败的请求（状态码不在 200 到 299）存上游错误正文的前 8 KB，进 `requests.error_body`，脱敏同上。仪表盘的“主要错误”和规则试跑的错误样本都用它。理由：写 `error` 阶段的规则一定要看到真实的错误正文。

### 9.9 历史、对比、回滚、加载失败

1. 数据库规则：每次保存往 `rule_history` 写一版（plan-rewrite-scope.md 4.7 已设计）。“历史”抽屉列出版本：时刻、谁改的、改了几行。
2. 选两个版本看差异：用 `@codemirror/merge` 的左右对比（MergeView）。
3. “回滚到这一版”：把旧版的正文作为新的一版保存，走同样的编译和样例；不改历史。
4. 保存前也弹差异（照 CPA 的 `DiffModal`）：“你要保存的改动”。
5. 两人同时改：保存时带上打开时的版本号；服务端发现已经有更新的版本，回 409，网页显示三方差异（我的、对方的、原来的），让人决定。
6. 文件规则的历史在 git 里：网页显示文件路径和当前内容的 hash，不做历史。
7. **加载失败：**现在已经是“旧快照接着用”（kernel.md 第八节）。网页每页顶上一条红色横幅：“规则加载失败：rules/10-inbound.yaml 第 12 行：…。现在用的是 11-20 10:02:11 加载的版本。”点开看全部错误。数据来自现有的 `GET /admin/api/rules`（最近一次加载错误）。

### 9.10 文件规则和数据库规则

**推荐：文件规则在网页上只读；数据库规则能改。**

1. 理由：文件规则在配置目录里，进 git 审；k8s 上配置目录通常是只读的 ConfigMap（plan-rewrite-scope.md 4.7 的理由）。
2. 列表里两种放在一起，按真实的执行先后排；文件规则带锁的图标和文件路径。
3. 文件规则能“复制成数据库规则”：生成一条同样内容、新名字的数据库规则，并提示“原来那条文件规则还在，要在 git 里删”。
4. 数据库规则能“导出成 YAML”：复制或下载，放进配置目录。

备选：配置目录可写时网页也能改文件规则。代价：网页要写文件、要处理两人同时改和 git 的冲突；k8s 上用不了。第十六节第 11 问。

### 9.11 管理接口（规则部分）

| 接口 | 做什么 |
|---|---|
| `GET /admin/api/rules` | 现有的：版本、hash、加载时刻、加载错误；加：每条规则的名字、阶段、层、`match`、来源、样例数和结果 |
| `GET /admin/api/rules/{name}` | 一条规则的 YAML 原文（文件规则也回，只读）和版本号 |
| `PUT /admin/api/rules/{name}` | 存一条数据库规则：`{"body", "base_revision"}`；编译和样例不过回 422 和错误列表；版本不对回 409 |
| `DELETE /admin/api/rules/{name}` | 删一条数据库规则 |
| `POST /admin/api/rules/check` | 只编译不存，回错误列表（实时报错用） |
| `GET /admin/api/rules/plan` | 按范围看（9.5） |
| `POST /admin/api/rules/test` | 试跑（9.6） |
| `GET /admin/api/rules/{name}/history` | 历史版本 |
| `GET/POST/DELETE /admin/api/samples` | 样本和“抓样本” |

## 十、仪表盘和可用性状态条

### 10.1 结论

1. 仪表盘显示：号（启用、有问题）、token（输入、输出、缓存读、缓存写，今天 / 7 天 / 30 天）、模型数、成功率、流量、按上游 / 模型 / 账号 / 组 / 用户 / key 的分布和排行、趋势图、可用性状态条。
2. `requests` 表加 14 列（10.2），其中 `user`、`group` 是请求当时的快照；新加按小时的汇总表 `request_hours`（10.3），能按 key、用户、账号、组聚合。仪表盘、用户页、组页、key 页只读汇总表，不扫明细（10.7）。
3. token 从中间格式的 `ir.Usage` 取（`codec/ir/event.go` 第 65 到 71 行），pipeline 现在没记它，要加。
4. 可用性只用真实流量被动统计，不发探测请求。“成功”按客户端最后拿到的结果算；额度用完、客户端的错、客户端断开不算进可用率（10.6）。

### 10.2 `requests` 表加的列

| 列 | 意思 | 从哪来 |
|---|---|---|
| `user` | 请求当时 key 的主人（快照） | 鉴权时从 `Roster` 取 |
| `group` | 请求当时挑号实际用的池：key 绑的，没有就用户绑的（快照；都没绑时为空） | 同上 |
| `upstream` | 最后一次尝试的上游 | pipeline 已知 |
| `outcome` | 结果分类：`ok`、`upstream_error`、`quota`、`no_account`、`client_error`、`client_gone`（10.6） | pipeline 按状态码和 `error` 阶段的结论定 |
| `error_code` | 上游错误的类型字串，例如 `usage_limit_reached`、`server_error`；成功时为空 | 格式包的 `ParseError` |
| `error_body` | 失败时上游错误正文的前 8 KB，令牌打码（9.8） | 执行器拿到的回复 |
| `input_tokens`、`output_tokens`、`cache_read_tokens`、`cache_write_tokens`、`reasoning_tokens` | 和 `ir.Usage` 的 5 个字段一一对应（输入不含缓存读写；输出含推理） | 流里最后一个带 `Usage` 的事件 |
| `req_bytes` | 客户端发来的请求体字节数 | 入口 |
| `resp_bytes` | 回给客户端的字节数 | relay 写出时累加 |
| `first_byte_ms` | 收到请求到给客户端写出第一个字节的毫秒数 | relay |

**token 从哪来：**

1. Codex：`response.completed` 里的 `usage`，格式包已经解出来（`codec/codex/terminal.go` 第 86 行；缓存读来自 `input_tokens_details.cached_tokens`，`codec/codex/wire.go` 第 161、162 行）。
2. Anthropic：`message_start` 的输入和缓存，加 `message_delta` 的输出；`codec/claude` 已经按 `ir.Usage` 写回给客户端（`codec/claude/stream.go` 第 419 到 425 行）。
3. pipeline 改一处：relay 时记下最后一个非空的 `ev.Usage`（`codec/ir/event.go` 第 30 行的约定“取最后一次”），请求结束时交给 `Recorder`。
4. 同格式直接转发（plan-features.md 第三节）不生成中间格式请求，但每个上游事件照样交给上游格式包的 `StreamDecoder` 看（plan-features.md 3.4 第 7 步），用量从那里取。不另写解析器。
5. 没有 usage（例如客户端中途断开、上游没回）：5 列都是 0，`outcome` 能看出原因。

**为什么记快照：**`requests` 已经记了 key 名；用户和组也在写入时照抄当时的值。以后把 `bob-laptop` 从 bob 名下移给 carol，或从 `trial` 组移到 `team-a`，以前的请求仍算 bob、`trial` 的。例子：11-20 10:00 前 bob-laptop 在 `trial`，10:00 改到 `team-a`；`trial` 当天的 token 只含 10:00 前的部分。
不记快照、查询时连表的代价：改一次归属，历史统计全变，月底的排行对不上。

### 10.3 按小时的汇总表

| 表 | 主键 | 列 |
|---|---|---|
| `request_hours` | (`hour`, `upstream`, `model`, `account`, `group`, `user`, `key`, `outcome`, `error_code`) | `requests`（次数）、5 个 token 列的和、`req_bytes`、`resp_bytes`、`millis`（耗时的和）、`first_byte_ms`（和） |

1. `hour` 是北京时间整点的 unix 毫秒。
2. `Recorder` 写一批 `requests` 的同一个事务里，用 `INSERT … ON CONFLICT DO UPDATE SET requests = requests + …` 累加。不另开定时任务；汇总和明细不会对不上。
3. 按天看时，在查询里 `GROUP BY` 天（北京时间）。90 天 × 24 小时 = 2160 个小时；主键里有 9 列，但一个 key 只对应一个用户、一个组，所以加了用户和组不会让行数变多。推断每小时 50 到 500 行，90 天约 10 万到 100 万行，SQLite 上按索引聚合推断在 100 毫秒内。第 4 批实测，超了再加按天的表。
4. 保留：`requests` 明细 30 天；`request_hours` 400 天（够画 90 天的状态条和去年同期）。每天删一次过期的，在 `serve` 里做，一次删一批（每批 5000 行），不长时间锁库。现在 `requests` 只增不删（host.md 19.10 第 2 条），这里顺手补上。

sub2api 的做法：明细 `usage_logs` 保留 90 天，小时汇总 180 天，按天 730 天；汇总每 60 秒跑一次（`backend/internal/config/config.go` 第 2452 到 2459 行；`backend/migrations/034_usage_dashboard_aggregation_tables.sql` 第 5 到 38 行）。仪表盘结果放 Redis 缓存 15 到 30 秒（`internal/service/dashboard_service.go` 第 17、18 行）。rosetta 量小，在写入时累加，不缓存。

### 10.4 仪表盘上有什么

顶部右边选时间：今天、7 天、30 天（趋势图 24 小时按小时，7 天、30 天按天）。

| 块 | 显示 | 口径 |
|---|---|---|
| 号 | 大数字：号数；下面一行：启用几个、有问题几个 | “有问题” = 凭据不是 `ok`，或在冷却，或最近 1 小时失败过半 |
| token | 大数字：输入 + 输出；下面：输入、输出、缓存读、缓存写 4 个数 | 选中的时间范围 |
| 模型 | 大数字：各号模型清单合起来的模型数；下面：这段时间实际用到几个 | `account_models` 和 `request_hours` |
| 成功率 | 大数字：`ok` ÷ 能算的请求（10.6） | 选中的时间范围 |
| 流量 | 大数字：最近 1 小时每分钟请求数；下面：每分钟 token 数（输入 + 输出）、进出字节 | 本文“流量”的定义：请求数和 token 数为主，字节只做参考 |
| 趋势 | 堆叠柱：每段的请求数按结果分颜色；切换成 token 数时按输入、输出、缓存分颜色 | |
| 分布 | 6 个小卡片：按上游、模型、账号、组、用户、key；每个列前 8 个加“其他”，横条带数字；能切换按请求数或 token 数 | |
| 排行 | 两张表：用得最多的用户、用得最多的 key，前 10 名；列：名字、token（输入、输出、缓存读、缓存写）、请求数、成功率、比上一段多了还是少了 | 选中的时间范围 |
| 可用性 | 状态条（10.5） | |

参考：sub2api 仪表盘有 key、号、今日请求、用户、今日和累计 token、每分钟请求和 token、平均耗时几张卡，模型分布图和 token 趋势（`frontend/src/views/admin/DashboardView.vue` 第 20 到 340 行）；CPA 仪表盘是大标题、一张状态卡、4 个数字格、10 分钟一段的吞吐图（截图 B.1）。

### 10.4.1 性能指标（12-27 加）

照 sub2api 的 ops/usage 统计补首字耗时（TTFT）、总耗时分布、输出速度、RPM/TPM 和按维度性能表。口径：

| 指标 | 定义 |
|---|---|
| `first_token_ms` | 收到请求 → 上游第一个语义内容块（文字、思考或工具调用）的时间。只在成功的客户端流式对话请求上记（`ClientStream`、操作是对话、上游实际按 SSE/WS 回）；非流式、失败、旧记录是 NULL。重试只在出内容前发生，所以包含重试等待。取第一个内容块（`ir.HasContent`，跳过 `message_start` 等元数据）；Chat 纯工具调用由解码器的 `Content` 提前标出来，不等到流尾补块。 |
| 行上的 `tps` | `output_tokens × 1000 ÷ duration_ms`，只给成功、有输出、耗时大于 0 的请求；不存列，查询时算。 |
| `duration_ms` 性能 | 成功请求的总耗时（不含测试连接、本地数 token；本地数 token 没有 `transport`；第 25 版迁移以前、`transport` 为空的旧请求也不进性能统计，只进计数）。 |
| TTFT 分布 | 成功请求里 `first_token_ms` 非空的那部分，samples 是样本数；`avg`、p50、p95。分位用线性插值（同 PostgreSQL `percentile_cont`），四舍五入到整数毫秒。 |
| `avg_tps` | 端到端速度：同批请求 `1000 × 输出 token 合计 ÷ 耗时合计`（耗时加权，对齐 sub2api 的 `avg_tokens_per_sec`）；没有样本时 null，不写 0。 |
| `decode_tps` / `avg_decode_tps` | 首字后生成速度估算：行级 `output_tokens × 1000 ÷ (duration_ms - first_token_ms)`；汇总 `1000 × 输出 token 合计 ÷（duration_ms - first_token_ms）合计`。只算成功、输出至少 2 个 token、`first_token_ms` 非空且首字后 >= 50ms 的请求；`decode_tps_samples` 是汇总样本数，无样本 null。输出 token 含推理 token；上游隐藏推理（如 Codex 不流式吐思考）时分子含隐藏推理、分母却扣掉那段时间，估算会偏高，不能当纯解码速度。旧记录没有首字，显示 —。 |
| TPM | 四类 token 合计（未缓存输入、缓存读、缓存写、输出）÷ 分钟数。Dashboard 流量卡是最近 1 小时 ÷ 60；趋势图是每个时间槽 token 合计 ÷ 槽的分钟数（今天 60、7d/30d 1440；没有 token 的槽断开，未结束的当前槽按完整槽长算，偏低）。 |

- 表结构第 28 版加 `requests.first_token_ms BIGINT`（可空）；核心在 `reading.take` 记第一次 `Step.Content`（或 `Step.Flush` 带载荷），写回请求记录。
- API：`RequestRow` 加 `first_token_ms`、`tps`（端到端）、`decode_tps`（首字后估算）；`RequestSummary` 加 `performance`（翻页传 `summary=0` 跳过统计，不再每页全量重扫）；`/api/stats?metrics=1` 的行和 total 加 `performance`（others 不挂分位；总 performance 总是一个对象，没有样本时 samples=0；时间最长 400 天）；`/api/dashboard` 加 `performance`、`series[i].performance`、`traffic.tokens_per_min`。
- 网页：请求页顶部请求数/成功率/平均耗时/首字 P50、P95/整体速度/生成速度（估算）/Token/缓存命中率，表格加首字、整体速度、生成速度列，详情加首字耗时、生成速度（估算）和整体速度；仪表盘加每分钟 Token、平均首字、整体速度、生成速度（估算）卡，趋势可切首字、速度、TPM，加按模型/平台/账号/API 密钥的性能表（同时列整体速度和生成速度估算，悬停看样本数）。
- 性能口径只算成功请求，所以和 `summary.avg_duration_ms`（含失败请求，保留旧口径）可能不同；页面上的“首字”是端到端首个内容块延迟，含重试等待和思考时间，不是纯解码 TPOT。
- 实现：`Store.RequestMetrics` 一次扫描按时间槽/维度只取成功行，在 Go 里同时累计各行和总计、排序算分位。30 天几十万行仍可接受；更大时间窗（`/stats` 最多 400 天）以后要加预聚合直方图。
- 首字的语义判断：Chat 和 Antigravity 解码器显式给 `Step.Content`/`ContentSet`（只带签名的空思考块、只有 index/type 的空工具片段不算），其余读者按 `Step.Flush` 带载荷兜底；`first_token_ms` 夹在 `[0, duration_ms]`。

### 10.5 可用性状态条

**样子（照公开状态页）：**

1. 每个上游一行；点开展开成每个模型一行（只列这段时间用过的模型）。
2. 一行 90 根竖条，每根一天（北京时间），最右边是今天。能切换成“24 小时”：每根一小时。
3. 行的右边写这 90 天的可用率，例如 `99.82%`。
4. 颜色：

   | 颜色 | 条件（当天的可用率） |
   |---|---|
   | 绿 | ≥ 99% |
   | 黄（部分故障） | 95% 到 99% |
   | 红（严重故障） | < 95% |
   | 灰（没数据） | 当天没有能算的请求 |

   能算的请求少于 10 次时颜色变浅，悬停写“样本少”。
5. 悬停：日期、请求数、可用率、额度用完几次、客户端断开几次、主要错误（`error_code` 前 3 个和次数）。

**出处：**

1. status.openai.com：按“APIs”“ChatGPT”“Codex”分组，每组和每个组件写一个可用率（例如 Responses 99.995%），时间范围是最近约 3 个月；页面注明“Availability metrics are reported at an aggregate level across all tiers, models and error types.”（2026-11-20 看的）。
2. Atlassian Statuspage（很多公司的状态页用它）：最近 90 天的彩色竖条，下面写 90 天可用率；悬停显示当天部分故障、严重故障的时长和事件。它按“故障的分钟数”算：严重故障 1 分钟算 1 分钟，部分故障 1 分钟算 0.3 分钟；一天累计超过 60 分钟就全红。https://support.atlassian.com/statuspage/docs/display-historical-uptime-of-components/
3. sub2api 的“渠道监控”：竖条颜色 正常 = 翠绿、降级 = 琥珀、失败 = 红、没数据 = 灰（`frontend/src/components/user/monitor/MonitorTimeline.vue` 第 73 到 77 行）；第 1 版发探测请求，间隔 15 到 3600 秒（`backend/internal/service/channel_monitor_const.go` 第 34、35 行），第 2 版改成也统计真实流量（`internal/repository/channel_monitor_v2_aggregation.go` 第 183 到 299 行）。

**和公开状态页的不同：**它们按故障分钟算，因为有人工判定的事件；我们没有事件，只有请求。所以按“请求的成功比例”算，阈值用上面的表。

### 10.6 “成功”怎么算

**推荐：按客户端最后拿到的结果算（用户感受到的可用率）。**一个请求在 cx01 上 500、换到 cx02 成功，算成功。

| `outcome` | 什么时候 | 算进可用率吗 |
|---|---|---|
| `ok` | 回给客户端 2xx，并且流正常结束 | 算，成功 |
| `upstream_error` | 上游 5xx、529、连不上、超时、流中途断；上游的 429 但不是额度用完（限速） | 算，失败 |
| `no_account` | rosetta 没有能用的号（全在冷却、全满、组里没号），回 503 | 算，失败（用户确实没用上） |
| `quota` | 最后是额度用完（例如 Codex 的 `usage_limit_reached`） | 不算；悬停里单独写次数 |
| `client_error` | 上游 400、404、413 这类请求本身的错；rosetta 的 401（key 不对）、规则 `reject` | 不算 |
| `client_gone` | 客户端断开（状态码 0） | 不算 |

理由：

1. 额度用完是我们号的问题，不是上游坏了；算进去会把“号不够”看成“上游不稳”。号不够在号卡片和“有问题的号”里看。
2. 客户端断开、请求写错不是上游的问题。sub2api 也默认不记纯粹的客户端断开（`internal/handler/ops_error_logger.go` 第 2509 到 2521 行），并把本地的限流、鉴权错误排除在 SLA 外（第 2266 到 2282 行）；但它把上游的 429 算进 SLA（`internal/service/ops_metrics_collector.go` 第 548 到 550 行）。我们把“额度用完的 429”和“限速的 429”分开，前者不算、后者算。
3. 哪些 429 是额度用完，由 `error` 阶段的规则决定（例如 rule-spec.md 例 3 的 `usage_limit_reached`），不在代码里写死。最后一次失败的结论里 `cooldown` 的原因是 `window_exhausted` 时记 `quota`（冷却原因没有叫 `quota` 的，见 rule-spec 8.4）。
4. `outcome` 在请求结束时写进 `requests` 这一行，同时记下当时的规则修订号。以后改了规则，只影响以后的请求，历史的分类不变；网页上口径变了能查到是哪一版规则。

备选：按每次尝试算（cx01 那次 500 算一次失败）。代价：要一张每次尝试一行的新表；看到的是“上游本身多稳”，不是“用户用得顺不顺”。第十六节第 13 问。

**数据来源：**推荐只用真实流量。备选是定时发小请求探测（sub2api 渠道监控第 1 版的做法）。探测的代价：花额度；Codex、Antigravity 这类订阅号定时发固定内容，推断可能被风控盯上；没流量的时候才有用。第十六节第 13 问一起问。

### 10.7 按 key、用户、组看统计

1. 一个统计接口给所有页面用：`GET /admin/api/stats?from=…&to=…&by=user&user=bob`。
   - `by`：按什么分开（`upstream`、`model`、`account`、`group`、`user`、`key`、`hour`、`day`）。
   - 过滤：`upstream`、`model`、`account`、`group`、`user`、`key`，都是精确值，可以同时写几个。
   - 回：每一组的请求数、`outcome` 各几次、成功率（口径同 10.6）、5 个 token 列、进出字节。
   - 只读 `request_hours`。时间范围对齐到整点；“今天”从北京时间 0 点起。
2. 用户详情、组详情、key 详情页上面都是同一块“统计”：
   - 4 个数字：token（输入 + 输出，下面分输入、输出、缓存读、缓存写）、请求数、成功率、最近使用。
   - 趋势图：今天按小时，7 天、30 天按天；堆叠显示输入、输出、缓存。
   - 一张分开看的表：用户页按 key、按模型；组页按用户、按号；key 页按模型、按号。
3. 几样的关系：一个用户的数 = 当时他名下 key 的数之和；一个组的数 = 当时用这个池的请求之和。没用池的请求记在组“（没组）”下，排行和分布里单独一行。按账号看的数来自 `account` 列（最后一次尝试的号）。
4. 排行和分布用的也是这个接口（`by=user`、`by=key`，按 token 倒序取前 10）。

例子：11-20 这天 bob 有 2 个 key。`GET /admin/api/stats?from=2026-11-20T00:00:00+08:00&to=2026-11-21T00:00:00+08:00&by=key&user=bob` 回两行：`bob-laptop` 输入 120 万、输出 8 万 token，请求 340 次，成功率 99.1%；`bob-ci` 输入 30 万、输出 2 万 token，请求 85 次，成功率 100%。

## 十一、界面改版

### 11.1 结论

1. 技术栈不变：React 19、Vite、TypeScript、Tailwind 4、shadcn（`base-nova`）、TanStack Table、recharts、sonner、next-themes。只换配色变量、布局和页面结构。
2. 照 CPA 的整体风格：暖白纸色底（浅色）、近黑底（深色）、大标题、大留白、细边框的卡片、绿色竖线的副标题。
3. 登录页照 CPA：左边一大片动态点阵加一句欢迎语，右边登录框，右上角产品名和深浅色切换。
4. 侧边栏分组，可折叠；右上角一组图标按钮。
5. 账号页有卡片和列表两种布局，共用筛选、搜索、批量操作，可切换、记住选择。
6. 只做中文，不做语言切换（第十六节第 14 问）。

### 11.2 配色（照 CPA，写成 shadcn 的变量）

CPA 的值在面板 `src/styles/themes.scss` 第 8 到 46 行、`src/pages/login/_palette.scss` 第 9 到 112 行。改 `web/src/index.css` 里 shadcn 的变量：

| 变量 | 浅色 | 深色 | 用在 |
|---|---|---|---|
| `--background` | `#faf9f5`（纸色） | `#151412` | 页面底 |
| `--card` | `#ffffff` | `#1d1b18` | 卡片 |
| `--foreground` | `#1c1917` | `#f6f4f1` | 字 |
| `--muted-foreground` | `#57534e` | `#c9c3bb` | 次要的字 |
| `--border` | `rgba(28,25,23,0.12)` | `#3a3530` | 边框 |
| `--primary` | `#1c1917`（主按钮黑底白字） | `#f5f5f4`（白底黑字） | 主按钮 |
| `--success` | `#10b981` | 同左 | 副标题竖线、成功 |
| `--destructive` | `#c65746` | `#f2a59a` | 失败、删除 |
| `--radius` | `0.875rem` | 同左 | 卡片圆角 |

深色值取自 CPA `themes.scss` 第 166 到 185 行（暖灰）。登录页的深色底是纯黑 `#000`，和其他页不同（`_palette.scss` 第 65 行）。
上游的颜色标签照 CPA 卡片，按执行器（厂商）分色：openai（Codex）蓝紫、google（Antigravity）绿、anthropic（Claude）橙、compatible（DeepSeek 等）灰（截图 B.3；compatible 的颜色是新加的）。执行器按厂商分是用户 11-20 定的。

字体不变：Geist 加 Noto Sans SC；编号、模型名、时刻用等宽的 Geist Mono。

### 11.3 登录页

**样子（截图 B.1 的 `login-light.png`、`login-dark.png`、`login-390.png`）：**

1. 宽屏：左右两栏，左 1.15 份、右 1 份；右栏最窄 400 像素、最宽 640 像素（CPA `LoginPage.module.scss` 第 22 到 48 行）。
2. 左栏：整栏 canvas 点阵；右下角一句欢迎语，大字（26 到 48 像素，随宽度变）、粗体、右对齐，带和底色同色的光晕，0.4 秒后淡入。
3. 右栏：顶上一排是产品图标、“Rosetta”和深浅色切换；中间是“管理员登录”、用户名、密码（带显示/隐藏的眼睛）、全宽的“登录”按钮；错误写在按钮上面。
4. 不要 CPA 的“当前地址”（网页和接口同源）和“记住密码”（cookie 已经 7 天）。
5. 窄屏（≤ 768 像素）：点阵收成页面顶上的一条横幅（高度 200 到 340 像素），向下淡出；欢迎语不显示；表单在下面。
6. 库里没有管理员时：登录框换成说明“还没有管理员。在服务器上执行 `rosetta user add <配置目录> <名字> --admin`”，带复制按钮。接口 `GET /admin/api/setup` 回 `{"has_admin": false}`。

**点阵怎么做（照 CPA，canvas，不是 CSS）：**

CPA 的实现在面板 `src/pages/login/dotMatrixField.ts`（200 行）和 `DotMatrixHero.tsx`（188 行），MIT 许可，可以照搬，文件头保留版权说明。

1. 网格：点距 = 高度 ÷ 84，限在 9 到 14 像素；点边长 = 点距 × 0.62；从右下角往左上铺满（`dotMatrixField.ts` 第 46 到 52 行、第 116 到 160 行）。
2. 每个点亮不亮：两层值噪声叠成一片“云”，整片以每秒 2 格向左漂；云越浓，点亮的概率越大。每个点有自己的节拍（1.2 到 3.2 秒）重新掷一次，所以是一闪一闪的（`fieldAt` 第 104 到 113 行、`sampleDotTargets` 第 165 到 188 行）。
3. 亮度只有两档：0.22 和 0.47 的不透明度。按档分两遍画，不逐点切 `globalAlpha`（`DotMatrixHero.tsx` 第 46 到 66 行）。
4. 开场：从右下角（窄屏从右上角）像雷达波一样扫开，0.72 秒扫完，每个点先闪亮再落到它的亮度（`applyReveal` 第 190 到 200 行）。
5. 省电：最多每秒 30 帧；标签页隐藏或滚出屏幕就停（`IntersectionObserver`、`visibilitychange`）；设备像素比最多按 2 算。
6. 系统设了“减少动态效果”：只画一帧静止的。
7. 右边 120 像素用遮罩渐隐，和右栏衔接（`DotMatrixHero.module.scss` 第 9 到 19 行）。
8. 深浅色：点的颜色读 CSS 变量 `--login-dot`（浅色 `#1c1917`，深色 `#e2e8f0`），底色浅色 `#faf9f5`、深色纯黑 `#000`。CPA 监听 `html` 的 `data-theme`；我们的 next-themes 改的是 `class`，监听 `class` 就行。切主题时立刻重画当前帧。

在 rosetta 里写成 `web/src/components/login/dot-matrix.ts` 和 `dot-matrix-hero.tsx`，样式用 Tailwind 写，不引入 SCSS。

欢迎语：推荐 `Welcome to Rosetta.`（照 CPA，品牌标语不翻），改一个常量就能换成中文。第十六节第 14 问一起问。

### 11.4 外壳

1. **侧边栏分组（照 CPA 的“运行、网关、观测、控制”）：**

   | 分组 | 页面 |
   |---|---|
   | 运行 | 仪表盘 |
   | 网关 | 账号、上游和模型、规则 |
   | 访问 | 用户、key、组 |
   | 观测 | 请求记录、操作记录 |

   宽 240 像素，能收成只剩图标（shadcn sidebar 的 `collapsible="icon"`）；账号那一项右边显示号数，有问题的号时显示红点。
2. **右上角一组图标（照 CPA）：**刷新、深浅色、登出。悬浮在内容上方的一个小圆角框里。登出前不确认。
3. **页头（每页一样）：**大标题（30 像素粗体）；下面一行副标题，左边一根绿色竖线，例如“6 个号 · 5 个启用 · 1 个有问题”；右边是这一页的按钮，主按钮实心、其余是文字按钮带图标。
4. **规则加载失败的红色横幅**放在页头上面（9.9）。
5. 内容最宽 1440 像素，左右留白 48 像素；窄屏 16 像素。

### 11.5 账号页

**页头：**标题“账号”；副标题“6 个号 · 5 个启用 · 1 个有问题”；按钮：同步模型清单、刷新、导入凭据、登录加号（主按钮）。

**两种布局共用的一排（照 CPA 的筛选行）：**

1. 按上游分的标签页，带图标和数量：全部 6、codex 4、antigravity 2。
2. 搜索框：编号、邮箱、上游、组、错误信息。
3. 分段按钮：全部 / 启用 / 停用 / 有问题。
4. 组的下拉（含“不在组里”，照 sub2api `AccountTableFilters.vue` 第 15、42 行）。
5. 排序下拉：编号、每周用量、5 小时用量、令牌到期、最近使用、优先级。
6. 布局切换：卡片 / 列表。
7. 这些选择都记在浏览器里（`localStorage`，键 `rosetta.accounts.view`），照 sub2api 记筛选和排序（`AccountsView.vue` 第 658、683 行）。

**批量操作（两种布局共用）：**勾选后底部浮出一条（照 sub2api `AccountBulkActionsBar.vue` 第 15 到 56 行）：已选几个、全选当前筛选结果、清空；启用、停用、加入组、移出组、同步模型清单、删除（要确认，写出编号）。

**卡片（照 CPA 认证文件卡片，截图 B.3）：**宽屏一行 4 张，网格 `repeat(auto-fill, minmax(min(100%, 340px), 1fr))`（CPA `AuthFilesPage.module.scss` 第 44 行）。每张卡片从上到下：

| 位置 | 内容 | 数据从哪来 | 现在有没有 |
|---|---|---|---|
| 第 1 行 | 勾选框；上游彩色标签；凭据类型小标签（`OAuth` 或 `API key`）；编号（大字）；邮箱（灰字） | `accounts`（`auth` 列）、凭据 `email` | 凭据类型已有（`accounts.auth`）；邮箱要第 7 批 |
| 第 2 行 | 等宽小字：ChatGPT 账号编号或项目编号的前 8 位（api key 号显示 key 打码后的末 4 位）；所在的组（小标签） | 凭据、`group_accounts` | 组要第 2 批 |
| 最近请求 | 20 个小方块，每块 10 分钟（共 200 分钟）：全成功绿、有失败黄、全失败红、没请求灰；右边写成功几次、失败几次 | `requests` 按账号、按 10 分钟聚合（新接口字段 `recent`） | 第 6 批加 |
| 用量 | 5 小时、每周两根条：百分比、多久后重置；75% 起黄、90% 起红（第 1 批已有） | `usage` | 有 |
| 状态 | 小标签：凭据状态（正常、要重新登录、要人处理）；令牌还有多久到期；冷却到何时和原因（例如“冷却到 14:05（额度用完）”） | 凭据、`cooldowns` | 有 |
| 调度 | 小标签：优先级 10；并发 2/3；粘性会话 4 个 | plan-features 的 `priority`、`max_concurrency`、`session_bindings` | 等 plan-features 的挑号批；没有就不显示这一行 |
| 底部 | 图标按钮：模型（打开模型清单）、重新登录（api key 号是“换 key”）、设置、删除；右边“启用”开关 | | 开关要 `app.UpdateAccount` |

CPA 卡片上有、我们不放的：下载（我们不往外给令牌）、“点击刷新额度”（我们的用量来自回复头，不另发请求查）、WRR 权重（第十六节第 9 问）、文件大小。

**列表（照 sub2api 账号列表）：**

sub2api 的列（`frontend/src/views/admin/AccountsView.vue` 第 1824 到 1851 行）：选择、名字、编号、平台和类型、容量、状态、可调度、今日统计、组、用量窗口、代理、优先级、调度分、倍率、上游计费倍率、最近使用、创建、过期、备注、操作。默认藏起今日统计、代理、备注、调度分、倍率（第 651 行）。

rosetta 的列：

| 列 | 默认显示 | 能排序 |
|---|---|---|
| 选择 | 是（不能藏） | |
| 编号 + 邮箱 | 是（不能藏） | 是 |
| 上游 | 是 | 是 |
| 状态（凭据、冷却） | 是 | 是 |
| 启用（开关） | 是 | 是 |
| 最近请求（同卡片的 20 格，缩小） | 是 | |
| 今天：成功 / 失败 / token | 否 | 是 |
| 组 | 是 | |
| 用量（5 小时、每周两根条，同第 1 批） | 是 | 是（按每周） |
| 优先级 | 是 | 是 |
| 并发（占用 / 上限） | 否 | |
| 代理 | 否 | |
| 令牌到期 | 否 | 是 |
| 最近使用 | 是 | 是 |
| 加入时刻 | 否 | 是 |
| 备注 | 否 | |
| 操作（设置、更多） | 是（不能藏） | |

1. 列的显示和隐藏有一个“显示选项”下拉，记在浏览器里（照 sub2api 第 652 到 655 行）。
2. 排序、分页在浏览器里做：账号接口一次回全部号。推断几百个号以内都够快；sub2api 在服务端做，是因为它的号可能上万。
3. 每页 20、50、100（照 sub2api `frontend/src/utils/tablePreferences.ts` 第 4、5 行），记住选择。

**推荐默认用卡片**（用户点名喜欢），号多了切列表；切了以后记住。

**10 分钟的最近请求：**`GET /admin/api/accounts` 的每个号多一个 `recent`：20 个 `{start, ok, failed}`。服务端一条查询：`SELECT account, at / 600000, … FROM requests WHERE at >= 现在 - 200 分钟 GROUP BY 1, 2`，走 `requests_at` 索引。CPA 也是 20 格、每格 10 分钟（`sdk/cliproxy/auth/types.go` 第 326、327 行），但它放在内存里；我们从库里算，多副本也一样。

### 11.6 其他页面

| 页 | 改成什么样 | 参考 |
|---|---|---|
| 仪表盘 | 第十节 | CPA 仪表盘（B.1）、sub2api 仪表盘 |
| 上游和模型 | 每个上游一张大卡片：执行器（openai、anthropic、google、compatible）、格式（compatible 才显示）、版本号和来源（compatible 没有版本号，不显示）、上次检查、错误；下面是模型表（模型、哪些号有、上下文长度）；右上“立即同步” | CPA“AI 提供商”页的卡片 |
| 规则 | 第九节 | CPA 配置面板、Cloudflare |
| 用户 | 6.6；详情页的统计见 10.7 | sub2api `UsersView.vue` 的列（去掉余额、订阅） |
| 组 | 6.6；详情页的统计见 10.7 | sub2api `GroupsView.vue` 的列和列显示选项 |
| key | 表格：名字、打码的 key（眼睛、复制）、用户、组、今天 token、今天请求、最近使用、加入时刻；新建弹窗：用户、名字、组（可不绑）、自动生成或自己填；详情页统计见 10.7 | sub2api `KeysView.vue` 的打码和复制 |
| 请求记录 | 照 CPA 日志页：上面一排工具（搜索、结果分类、上游、账号、key、模型、时间范围、自动刷新），下面一张表；点一行右边抽屉显示详情（尝试次数、token、字节、首字节耗时、错误正文） | CPA 日志页（B.6） |
| 操作记录 | 表格：时刻、管理员、动作、对象、详情 | sub2api `/admin/audit-logs` |

空状态都照 CPA：虚线框，一句说明加一个按钮（例如“还没有号。登录加号 或 导入凭据”）。

### 11.7 截图

CPA 的截图在 本机临时目录 `cpa-shots/`（不在仓库里），清单见附录 B。sub2api 本机没有跑着，没截图，只看了源码。

## 十二、表的改动汇总

迁移版本号按实现顺序依次编，计划里不写死：第 2 版是本文第 1 批（`users`、`user_sessions`、`keys.user`），之后谁先做谁用下一版；迁移提交后冻结，后续改动新加一版，不改已提交的版本（docs/plan-order.md）。

| 表 | 改动 | 哪一批（15.2） |
|---|---|---|
| `keys` | 不加 `role`（第 1 批未提交的改动退回）；加 `user`（必填，现有 key 归 `unassigned`）、`group`、`secret` | 1、2、5 |
| `users`、`user_sessions` | 新表；`users` 同时放管理员和普通用户 | 1 |
| `users` | 加 `group` | 2 |
| `groups`、`group_accounts` | 新表 | 2 |
| `requests` | 加 14 列（10.2），含 `user`、`group` 快照 | 4 |
| `request_hours` | 新表 | 4 |
| `admin_log` | 新表 | 5 |
| `credentials` | 令牌三列改存密文（5）；加 `email`（7；plan-antigravity.md 先做就由它加） | 5、7 |
| `accounts` | `proxy` 存密文（plan-features.md 8.4 加这一列）；加 `note` | 5、6 |
| `oauth_logins` | 新表 | 7 |
| `samples` | 新表 | 10 |
| `rules`、`rule_history` | plan-rewrite-scope.md 4.7 的设计，本文不改；`updated_by` 写管理员名字 | 那份计划 |

plan-rewrite-scope.md 第七节原来写“`keys` 表加一列 `admin`，`/admin/*` 只认管理 key”。11-20 已改成管理员账号密码登录。

## 十三、测试和验收

每批都过 `scripts/check.sh`（含网页的 lint 和 build）。每批只 `git add` 自己的文件。

1. **Go 的测试**：每个新接口的鉴权（没登录 401、会话过期 401、`Origin` 不对 403）、正常路径、错误路径；契约测试 `storetest` 加新表的方法，SQLite 跑一遍。
2. **管理员登录和用户**：错 5 次锁、锁到期能登、`passwd` 解锁并踢掉会话、非管理员不能登录、去掉管理员标记或停用时会话失效、停用用户后他的 key 回 401、名字不存在和密码错的用时相近（测 100 次的中位数差小于 20%，推断的线）、会话到期。
3. **OAuth**：假的授权服务（`testsupport/fakecodex` 加 `/oauth/token`；Google 的放进 `testsupport/fakeag`）。测：state 过期、state 用两次、粘贴三种写法、`error` 参数、重新登录换了人、换令牌失败。**不连真的 auth.openai.com 和 Google**；真上游只在第 11 批由用户自己登一次验收。
4. **加密**：主密钥换了打不开、密文被改一个字节打不开、没设主密钥时的行为；`Build` 的分配次数闸门照旧。
5. **仪表盘**：写入 1000 条请求后，汇总表和明细逐项对得上；跨北京时间零点的分天；状态条的颜色边界（99%、95%、少于 10 次）。
6. **网页截图**：照第 1 批的做法（host.md 20.6）：本地起 rosetta，临时 SQLite，测试数据直接写库，上游指向不通的本机端口。每页浅色深色各一张，账号页卡片和列表各一张，登录页加 390 像素宽一张。截图前装好中文字体（本机无头浏览器没有中文字体，CPA 的截图是临时注入 Noto Sans SC 才显示中文的）。
7. **规则页**：试跑的输出和 `rosetta rules test` 对同一个样本逐项相同（同一个函数）；表单 → YAML → 表单来回一次不变（每个模板一个测试）。

## 十四、风险和推断

1. Google 回调允许任意本机端口：推断，没核实（5.3）。
2. `aicode` scope 的作用：没核实（5.3）。
3. `codemirror-json-schema` 能不能用在 YAML 上、支不支持 2020-12 草案：没核实（9.4）。不行就自己用 schema 写补全，多约 400 行。
4. 小时汇总表的行数和查询耗时：推断（10.3）。
5. 规则页大部分依赖 plan-rewrite-scope.md、rule-spec.md 的实现；那边没做完，第 8 到 10 批不能开始。
6. 账号卡片的“调度”一行依赖 plan-features.md 的挑号批。
7. 加密凭据后，现有的 `rosetta account add`、刷新令牌、契约测试都要改；改的面比看上去大（第 5 批）。
8. 行数都是推断，含测试。

## 十五、分批

### 15.1 和未提交的第 1 批怎么衔接

**推荐：不单独提交第 1 批；把第 1 批和“管理员登录”（下表第 1 批）一起改完再提交。**

1. 理由：第 1 批的 `keys.role`、`--admin`、`ErrLastAdmin`、迁移第 2 版里加的 `role` 列，第二版全要删。先提交再删，git 里会留一版没人用过的表结构，迁移也要多一版“删 `role`”。
2. 做法：迁移第 2 版直接改成建 `users`、`user_sessions`、给 `keys` 加 `user`，不加 `role`；命令行、接口、网页的登录改掉；host.md 第二十节改写。
3. 前提：没有哪个正在用的库已经升到第 2 版。没核实；本机测试用的临时库不算。如果有，就只能走备选。动手时先用 `PRAGMA user_version`（或 `schema_migrations` 表）查一遍正在用的库。
5. 11-20：用户已定照推荐做，正在做。第 2 版提交以后冻结，后面的改动一律新加一版。
4. 备选：先原样提交第 1 批，再加一版迁移删 `role`。代价：多一版迁移和一次来回的改动，git 历史里有一版作废的设计。

### 15.2 分批表

每批都能单独提交、单独验收。行数是推断，含测试。

| 批 | 内容 | 验收 | 预计行数 | 依赖 |
|---|---|---|---|---|
| 1 | 第 1 批收尾 + 用户、key、账号三样：`users` 表（带管理员标记）、管理员登录（第四节）、key 属于用户、`facts.user`、`rosetta user` 命令、用户页；新登录页（点阵）；去掉 key 角色；`/status`、`/sync` 只认管理员会话（4.1 第 6 条） | 4.3 的流程全部有测试；停用用户后他的 key 回 401；现有 key 迁到 `unassigned`；登录页浅色、深色、390 宽截图；没有管理员时的提示 | 2200 | 无 |
| 2 | 账号组：`groups`、`group_accounts`、key 和用户的 `group`；挑号按池过滤；`group` 命令；组页（先用第 1 批的样式）；`facts.group`、`match: {group}` | 池里没号回 503；key 的池优先于用户的；改组后下一个请求生效；`match: {group}`、`{user}` 等规则批 | 1600 | 1 |
| 3 | 外壳：配色变量、侧边栏分组、右上角图标、页头；已有页面（总览、请求、上游、key、用户、组、规则）改成新样子 | 全部页面截图；lint、build 过 | 1300 | 1 |
| 4 | `requests` 加 14 列（含 key、用户、组的快照）、token 收集、小时汇总、清理；统计接口（10.7）；仪表盘、排行、可用性状态条；用户、key、组详情页的统计；请求记录按用户筛 | 10.5、10.6 的边界测试；汇总和明细对得上；改了 key 的用户以后历史不变；仪表盘截图 | 2600 | 2、3 |
| 5 | 主密钥（独立前置批，排在所有加号、导入的批之前，docs/plan-order.md）；`store` 一层加解密；key 和凭据加密；key 自定义、查看、复制；操作记录 | 第十三节第 4 条；查看记一条日志；没设主密钥的行为 | 1500 | 1 |
| 6 | 账号页：卡片和列表、筛选、批量操作、10 分钟最近请求、设置抽屉的“基本”和“凭据”标签；`store.UpdateAccount` 先做启用和备注两项（plan-features.md 6.11 那批再加优先级等） | 两种布局截图；批量启用停用删除的测试；`recent` 的聚合测试 | 2000 | 3 |
| 7 | Codex 网页登录、重新登录；凭据加 `email` | 第十三节第 3 条；登录弹窗截图 | 1200 | 5、6 |
| 8 | 规则页 1：列表、CodeMirror、补全、实时报错、保存、历史、对比、回滚、加载失败横幅 | 9.11 的接口测试；编辑器截图 | 2200 | 3；plan-rewrite-scope 的数据库规则批；rule-spec 第 4 批（schema） |
| 9 | 规则页 2：7 个表单模板、按范围看、账号设置的“模型”“规则”标签 | 每个模板来回一次不变；按范围看和运行时的执行表一致 | 2000 | 8；rule-spec 的 `match` 批 |
| 10 | 规则页 3：试跑、样例、抓样本、`error_body` | 试跑和 `rules test` 输出相同；样本 7 天删；令牌打码 | 1800 | 8 |
| 11 | Google（Antigravity）网页登录；两家真上游登录验收（用户自己登一次） | 5.4 的流程真走一遍；`aicode`、回调端口核实 | 600 | 7；plan-antigravity.md 第 3 批 |

合计约 19000 行。

**并行：**第 1、2 批先做（用户已定的先后）。第 4、5、6 批文件基本不重叠，可以并行做；第 7 批要等 5（加密）和 6（账号页）。第 8 到 10 批等规则那两份计划。

## 十六、要用户定的问题

一次问一条，从第 1 条开始。

1. **第 1 批怎么提交。**
   - （已定，11-20，照推荐做，正在做。）
   - 推荐：和管理员登录一起改完再提交，迁移第 2 版直接建 `users`、`user_sessions`，不留 `keys.role`（15.1）。
   - 备选：先原样提交，再加一版迁移删 `role`。代价：多一版迁移，git 里有一版作废的设计。
   - 可以吗？

2. **管理员登录的细节（第四节）。**
   - 推荐：你的方案加 8 处改进（4.4）：令牌只存 sha256、名字不存在也比一次假哈希、改密码踢掉会话、`passwd` 顺手解锁、最后一个管理员也能删、密码不走命令行参数、写请求查 `Origin`、固定 7 天不续期。
   - 备选：照原方案，不加这些改进。代价：库泄露时会话能直接用；能试出哪些名字存在；改了密码别人的会话还在。
   - 可以吗？

3. **OAuth 回调怎么回来。**
   - 推荐：只做“粘贴回调地址”（5.1）。服务器在北京、浏览器在美国时只有这种能用。
   - 备选：再加 CPA 的本机转发器（服务端临时监听 1455、51121 端口）。代价：约 200 行；只在浏览器和 rosetta 在同一台电脑时省一步粘贴；多副本时转发到哪个副本说不清。
   - 可以吗？

4. **现有的 key 归谁（6.4）。**
   - 推荐：迁移时建一个普通用户 `unassigned`，现有 key 全归它，网页上标出来，管理员再用 `key set --user` 分给各人。
   - 备选：迁移时按 key 名前缀自动建用户（`ann-laptop` 归 `ann`）。代价：猜错了要改；名字没有 `-` 的 key 还是要兜底。
   - 可以吗？

5. **规则里组、用户、key 的先后（6.3）。**
   - 推荐：全局 → 入口 → 模型 → 上游 → 组 → 用户 → key → 账号。组是一池号共用的规矩，用户是例外，例外后做。
   - 备选：用户在组前面（上游 → 用户 → 组 → key）。代价：给某个人开的例外会被组的规则盖掉。
   - 可以吗？

6. **key 和用户都绑了组时用哪个（6.2）。**
   - 推荐：key 的优先。一个人可以有一把 key 专门用某个池（例如 `bob-ci` 绑 `ci-pool`），其余 key 跟着人走。
   - 备选：用户的优先，key 的组只在用户没绑时生效。代价：给某把 key 单独换池时，要先解开用户的绑定。
   - 可以吗？

7. **key 和用户都没绑组时能用哪些号。**
   - 推荐：全部号（和现在一样；sub2api 简单模式也这样）。
   - 备选：照 sub2api 普通模式，只能用不在任何组里的号。代价：号一进池，没绑组的 key 就用不上它了，容易踩坑。
   - 可以吗？

8. **key 怎么存（第七节）。**
   - 推荐：主密钥加密，key 和上游凭据的令牌一起加密；网页点眼睛或复制时才解密，每次记操作记录。
   - 备选 1：照 sub2api、CPA 存明文。代价：少约 600 行；数据库文件或备份泄露就泄露全部 key 和令牌。
   - 备选 2：保持只存 sha256。代价：不满足“随时能看”。
   - 可以吗？

9. **要不要加权重（CPA 的 WRR 权重）。**
   - 推荐：不加。plan-features.md 的“优先级 + 同一优先级按用量排后 + 轮流”已经能把流量往某些号上偏。
   - 备选：加 `accounts.weight`，同一优先级里按权重轮流。代价：约 300 行；和“按用量排后”一起用时，先看哪个要再定规矩。
   - 可以吗？

10. **号禁用了某个模型时，挑号要不要跳过这个号（8.3）。**
    - 推荐：跳过。请求 `gpt-5.5-pro` 时，禁用了它的 cx02 不参与挑号，换下一个号，不回错给客户端。
    - 备选：照规则的本意直接回 404 给客户端。代价：同一个上游有的号能用这个模型、有的不能时，客户端会随机拿到 404。
    - 可以吗？

11. **文件规则在网页上能不能改（9.10）。**
    - 推荐：只读，能“复制成数据库规则”。
    - 备选：配置目录可写时能改。代价：网页要写文件、处理两人同时改；k8s 上用不了。
    - 可以吗？

12. **存不存请求内容做试跑样本（9.8）。**
    - 推荐：默认不存；管理员按范围打开“抓样本”，抓够就停，7 天删，正文加密。失败请求另存错误正文前 8 KB。
    - 备选 1：完全不存，只能粘贴样本。代价：写错误规则、改写规则时找不到真实样本。
    - 备选 2：全存（像 CPA 的 `request-log`）。代价：磁盘大，提示词里的私人内容都落盘。
    - 可以吗？

13. **可用率怎么算、数据从哪来（10.6）。**
    - 推荐：只用真实流量；按客户端最后拿到的结果算；额度用完、客户端的错、客户端断开不算；没号可用算失败。
    - 备选 1：按每次尝试算。代价：一张新表；看到的是上游本身，不是用户的感受。
    - 备选 2：加定时探测。代价：花额度；订阅号可能被风控。
    - 可以吗？

14. **登录页右上角和欢迎语。**
    - 推荐：右上角只放深浅色切换，不做语言切换（网页只有中文）；欢迎语用 `Welcome to Rosetta.`（照 CPA）。
    - 备选：做中英两种语言。代价：全部文字走翻译表，约 800 行，以后每加一句话都要写两份。
    - 可以吗？

15. **账号页默认用哪种布局。**
    - 推荐：默认卡片，切过以后记住。
    - 备选：默认列表。代价：第一眼没有你喜欢的卡片样子；号多时列表更省地方。
    - 可以吗？

## 附录 A：功能对照表（取并集）

“—”表示没有。sub2api 路径在 `sub2api-release-0214/` 下；CPA 后端在 `cpa-src/CLIProxyAPI/` 下，面板在 `cpa-panel-src/` 下（第 B 节的截图目录旁边）。

| 功能 | sub2api | CPA | rosetta 怎么做 |
|---|---|---|---|
| 管理员登录 | 邮箱密码、JWT、TOTP、验证码（`backend/internal/service/auth_service.go` 第 545 行） | 一个管理密钥 | 带管理员标记的用户用名字密码登录，cookie 会话（第四节） |
| 网页登录加号 | 粘贴回调（`frontend/src/components/account/OAuthAuthorizationFlow.vue`） | 本机转发 + 粘贴回调 + 轮询（`internal/api/handlers/management/oauth_callback.go`） | 只粘贴（第五节）；账号页“登录加号” |
| 导入凭据 | 批量 refresh token、会话等文本框（同上第 81 到 136 行） | 上传 JSON 文件 | 已有（第 1 批“导入账号”） |
| 重新登录已有的号 | `ReAuthAccountModal.vue` | 带 `target_auth_id` 的登录 | 第五节，卡片上的按钮 |
| 用户 | 有，带余额、订阅；管理员是 `role = admin` 的用户（`backend/ent/schema/user.go`） | — | 做，去掉计费：`users` 表加管理员标记，管理员和普通用户同一张表；用户页（第六节） |
| 组 | 号多对多、key 属于一个组、用户能用哪些组、带计费和模型路由（`ent/schema/group.go`） | — | 账号组 = 一池号 + 匹配键 `group`；key 或用户绑一个池，不做“用户能用哪些组”和用户组（第六节）；组页 |
| 按 key、用户、账号统计 token | `usage_logs` 按 key、用户、组；用户页有用量列 | 只按上游的 api key 统计（`/observability/usage/api-keys`） | `requests` 记快照，`request_hours` 按 key、用户、账号、组聚合；仪表盘排行，用户、key、组详情页（10.7） |
| 客户端 key | 明文存，自定义，打码显示随时复制（`api_key_service.go` 第 386 到 420 行） | 明文在配置里，打码显示可复制 | 主密钥加密，自定义，眼睛和复制（第七节）；key 页 |
| key 的限额、过期、IP 名单 | 有（`ent/schema/api_key.go` 第 54 到 114 行） | — | 不做（限额是计费；过期、IP 名单没有需求） |
| 每号优先级 | `accounts.priority`，默认 50 | 认证文件的 `priority` | `accounts.priority`，默认 0，数大的先挑（plan-features 6.6）；设置抽屉“基本” |
| 每号权重 | `load_factor` | `weight`（WRR） | 不加（第十六节第 9 问） |
| 每号并发上限 | `accounts.concurrency`，默认 3 | — | `accounts.max_concurrency`（plan-features 6.7） |
| 每号代理 | `proxy_id` → `proxies` 表 | `proxy_url` | `accounts.proxy`（plan-features 第八节） |
| 代理池管理页 | `/admin/proxies` | — | 不做（每号写一个地址就够；没有需求） |
| 启用停用 | `status`、`schedulable` | `disabled` | `accounts.enabled`；卡片开关、批量 |
| 每号模型禁用 | `credentials.model_mapping` 白名单模式（`internal/service/account.go` 第 968 到 985 行） | 文件的 `excluded_models`；上游一级 `oauth.excluded-models` | 数据库规则 `match: {account}`，`models` + `request` 阶段（8.3） |
| 模型别名、映射 | 每号 `model_mapping`；组的 `model_routing` | 文件的 `model_aliases`；上游一级 `oauth.model-alias`（别名页有列表和连线图） | 规则（rule-spec 例 2）；按号的在设置抽屉“模型”，全局和按上游的在规则页模板 |
| 按模型选号 | 组的 `model_routing`（模型 → 号） | 路由编排的“模型预览” | 号的模型清单（`account_models`）已经决定哪些号能接；禁用模型时挑号跳过（第十六节第 10 问） |
| 挑号策略 | 优先级 → 负载 → 最久没用；粘性会话 1 小时 | 轮流 / 加权轮流 / 先用满一个；粘性会话（路由编排页） | plan-features 第五、六节；配置文件里的 `pick:` 在上游页只读显示，不做网页编辑 |
| 粘性会话 | Redis，1 小时 | 内存，可配 TTL | `session_bindings` 表（plan-features 第五节）；卡片显示绑定数 |
| 重试、换号、冷却 | 池模式、临时不可调度规则、自定义错误码 | `routing.retry.*`、`cooldown.*`、`request-scoped-errors` | `error` 阶段的规则；模板“遇到错误换号并冷却” |
| 错误改写、透传 | 错误透传规则（`ent/schema/error_passthrough_rule.go`） | `request-scoped-errors` | `error` 阶段规则的 `return`、`reject`；同一个模板 |
| 改请求体、头 | 请求整流器、请求头覆盖、转发行为设置 | `payload.default/override/replace/filter`；`headers` | 规则（kernel.md、rule-spec.md）；规则页模板 |
| 规则编辑器 | 各设置页的表单 | 配置面板：CodeMirror、可视和源码两种模式、保存前差异 | 第九节：CodeMirror + schema + 表单模板 + 试跑 + 历史 |
| TLS 指纹 | 有（`TLSFingerprintProfilesModal.vue`） | 文件的 `fingerprint_profile` | 不做（plan-features 6.12） |
| 用量、额度 | 用量条（`AccountUsageCell.vue`），可主动查 | 配额页，点了才查 | 回复头里的用量（已有）；卡片和列表的用量条 |
| 仪表盘 | key、号、请求、token、费用；趋势和模型分布 | 状态卡、4 个数字、10 分钟吞吐 | 第十节 |
| 可用性状态 | 渠道监控：探测 + 真实流量（`ChannelMonitorView.vue`） | — | 第十节状态条，只用真实流量 |
| 请求日志 | `usage_logs` 明细，90 天 | 打开 `request-log` 时全存明文文件 | `requests` 明细 30 天 + 小时汇总 400 天；不存内容，抓样本另说 |
| 运维监控（耗时分位、告警） | ops 页（`views/admin/ops/`） | — | 不做；首字节耗时进 `requests`，以后要再说 |
| 操作记录 | `/admin/audit-logs` | — | `admin_log`（7.4） |
| 计费、订阅、兑换码、充值、返利 | 有 | 商业模式开关 | 不做 |
| 公告、插件、多语言 | 有公告、插件 | 插件、插件商店、7 种语言 | 不做 |
| 配置文件编辑 | — | 网页改 `config.yaml` | 不做：配置走 git；规则页只改数据库规则 |

## 附录 B：截图

目录：本机临时目录 `cpa-shots/`（不在仓库里）。本机 CPA 里有 6 个假号（codex 2、claude 2、antigravity 2），出网已断。截图用 Playwright，1440 × 900，浅色、深色各一张。

| 编号 | 文件 | 看什么 |
|---|---|---|
| B.1 | `login-light.png`、`login-dark.png`、`login-390.png` | 登录页：左边点阵、右边登录框；窄屏的横幅 |
| B.2 | `dashboard-light.png`、`dashboard-dark.png` | 仪表盘：大标题、状态卡、4 个数字格、10 分钟吞吐 |
| B.3 | `auth-files-light.png`、`auth-files-dark.png` | 认证文件页：页头、上游标签页、筛选行、卡片网格 |
| B.4 | `oauth-light.png`、`oauth-dark.png` | OAuth 登录页：厂商卡片 |
| B.5 | `quota-light.png`、`quota-dark.png` | 配额页：按上游分标签、三种视图切换 |
| B.6 | `logs-light.png`、`logs-dark.png` | 日志页：工具条和表 |
| B.7 | `ai-providers-*.png`、`routing-*.png`、`config-*.png`、`system-*.png` | AI 提供商、路由编排、配置面板、中心信息 |

注意：

1. 本机的无头浏览器没有中文字体。截图时临时注入了 Noto Sans SC，个别字仍显示成方块。
2. CPA 的页面在内部滚动，整页截图只截到第一屏。
3. 截图脚本：本机临时目录里的 `cpa-shots.mjs`（不在仓库里）。
