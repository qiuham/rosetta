# rosetta 下一批功能的计划

写于 2026-11-19（北京时间），基于提交 696f862。本文只是计划，没有改代码。要用户定的事集中在第十节。

## 一、结论

1. 用户要的六件事，加上后来追加的挑号几件、CPA 的路由编排，都写成了计划。做的先后：格式改名 → 同格式直接转发和 api key 号的执行器 → OpenAI 入口直接转发 → 账号列和 `account set` → 粘性会话 → 挑号方式和用量平衡 → 并发上限 → 重试轮次和冷却 → 工具表 → 联网搜索 → `count_tokens` 和 `/v1/models` → 账号代理 → OpenAI 入口的转换那一半 → 按内容认会话。分 14 批，见 10.2。
2. 同格式直接转发是地基：DeepSeek、Anthropic 官方 key、OpenAI 入口接 Codex 都走它。它和设计稿 8.3 第 4 条（“同格式也解析再生成”）不同，请用户知悉。
3. 执行器按厂商分（用户 11-20 定）：`openai`、`anthropic`、`google`、`compatible`；每个号带凭据类型 `oauth` 或 `apikey`。Anthropic 官方 key 和 Claude 订阅号用 `anthropic`；DeepSeek、以后的 Kimi、智谱这类只有 api key 的兼容接口用 `compatible`，配地址和格式，key 存数据库。（原计划是一个通用的 `executor/apikey`，已改，见 3.5。）
4. 挑号、粘性会话、重试、冷却照 CPA 的 `routing` 段学全（第五、六节）：三种挑号方式、优先级分层、会话标识的取法顺序、子代理继承、`rebind_on` 三档、重试轮次、冷却默认值。配置和规则的分工照 docs/rule-spec.md：算法和全局默认值是配置（顶层 `routing`），“这次失败怎么办”和冷却时长是 `error` 规则，每个号的数是账号表的列（6.3）。
5. 共享状态照 host.md 19.11：会话绑定、前缀索引、加权额度、并发名额、冷却都经过 `store` 接口。CPA 全放进程内存；我们单进程用内存或 SQLite 实现，多副本换 PostgreSQL 实现（6.10）。
6. 推荐把格式名 `codex` 改成 `responses`，包 `codec/codex` 改名 `codec/responses`。理由：Codex、DeepSeek、OpenAI 入口吃的是同一种 Responses 格式；只属于 Codex 的要求放进 `executor/openai`（原名 `executor/codex`）。
7. 工具表不再是单独的配置，照 rule-spec 例 5 写成规则（第四节）。TLS 指纹现在不做（6.12）。按号改请求头、改报文不在本文，见 docs/plan-rewrite-scope.md。
8. 预计总改动约 15150 行（含测试，推断）。和 Antigravity 那边能并行；要先合、要错开的是格式改名、`codec/codec.go` 和 `executor/executor.go` 的接口、`codec/ir` 的搜索块，见 10.1。
9. 要用户定的有 14 问，见 10.3，一次定一个。

## 二、词表

host.md 第二节、kernel.md 第二节的词照用。本文新加的词：

| 叫法 | 意思 | 例子 |
|---|---|---|
| Anthropic 入口 | `POST /v1/messages`，入口格式 `claude` | Claude Code 发的请求 |
| OpenAI 入口 | `POST /v1/responses`，入口格式 `responses`（第九节） | pi、Codex 命令行发的请求 |
| 直接转发 | 入口格式和上游格式相同，不经过中间格式，客户端的请求体原样发出，只跑规则 | Claude Code → Anthropic 官方 key |
| 转换路 | 现在的做法：入口格式 → 中间格式 → 上游格式 | Claude Code → Codex |
| 线上要求 | 某家上游必须改的请求体字段，由这家的执行器改（设计稿 5.9 的 W1 到 W11） | Codex 要 `store: false` |
| api key 号 | 凭据类型 `apikey` 的号：令牌是一个固定的 key，不刷新。由 `executor/anthropic`（官方 key）或 `executor/compatible`（兼容接口）发请求 | DeepSeek 的 key、Anthropic 官方 key |
| 工具表 | ③ 阶段删工具、改名、拒绝的规则（rule-spec 例 5），不是单独的配置 | `tool.rename: {from: mcp__github__add_issue_comment, to: gh_add_comment}` |
| 会话绑定 | 一个会话键当前用哪个账号，存数据库，带过期时刻；CPA 叫 session affinity | 会话 `9f2c…` 绑在 cx01，到 11:20 过期 |
| 账号代理 | 一个账号发请求走的出口代理，存在 `accounts.proxy` | `socks5://10.10.3.7:1080` |
| 优先级 | 账号的整数 `priority`，数大的先挑，默认 0（照 CPA）；同一优先级的号是一层 | cx01 优先级 10，比 cx03 的 0 先挑 |
| 挑号方式 | `routing.strategy`：`round-robin`、`weighted-round-robin`、`fill-first` | 加权时 cx01 权重 5、cx02 权重 1，挑中比例约 5:1 |
| 加权额度 | 加权轮流时每个号攒的分数，挑中就扣（照 CPA 的平滑加权轮流） | 额度上限 ±32 × 权重之和 |
| 重试轮次 | 一轮把能用的号各试一次；`routing.retry.rounds` 是第一轮之后再来几轮 | 两个号都 503，冷却 10 秒后来第 2 轮 |
| 改绑 | 绑定的号出错后，会话的绑定跟不跟着换到新号；`routing.rebind_on` 三档 | `quota` 档：503 不改绑，429 改绑 |
| 并发名额 | 一个号同时在跑的请求数；`max_concurrency` 是上限，0 表示不限 | cx02 上限 3，第 4 个请求挑别的号 |

## 三、功能 1：同格式直接转发，和 api key 号的执行器

### 3.1 结论

入口格式和上游执行器的格式相同时，pipeline 不调 `DecodeRequest`、`EncodeRequest`、`EncodeStream`。客户端请求体经 `inbound` 改过以后原样交给执行器；回复的每个事件经 `response_raw` 改过以后原样交给 `client_out`。

### 3.2 现在的代码

1. `pipeline/call.go` 的 `run` 一律先 `DecodeRequest`，再按模型找上游（`route`）。所以模型名、流式、会话候选都从中间格式里取。
2. `pipeline/attempt.go` 一律 `EncodeRequest` → `Build` → `Send`，回复一律 `DecodeStream` → `enc.Write`。
3. `codec/ir/event.go` 的 `Event.Raw` 已经挂着上游原事件（host.md 4.2 第 3 条）。这一条是给直接转发留的，现在没用上。
4. `executor.Request.Body` 是 `[]byte`；`executor/codex` 的 `Build` 再 `doc.ParseBodyTrusted` 一次。
5. 只有一个执行器 `executor/codex`。`app/app.go` 的 `newExecutor` 只认 `codex`。

### 3.3 照谁的做法

| 做法 | 出处 |
|---|---|
| 没有翻译器的格式对，请求体原样转发，只改 `model` | CPA `sdk/translator/registry.go` 第 114 到 171 行（第 141 到 148 行改 `model`） |
| Claude → Claude 没有翻译器，等于原样转发 | CPA `internal/translator/claude/` 下只有 `gemini`、`interactions`、`openai` |
| Responses → Codex 不是原样转发，要改字段 | CPA `internal/translator/codex/openai/responses/codex_openai-responses_request.go` 第 14 到 83 行；执行器再删一批，`internal/runtime/executor/codex_executor_execute.go` 第 160 到 174 行、`codex_executor_stream.go` 第 82 到 95 行 |
| Codex 线上要求表 W1 到 W11 | 设计稿 `skeleton-v1.md` 5.9（逐条出处在那里） |

**和设计稿的差异（要用户知悉）：**设计稿 8.3 第 4 条定的是“同格式也解析再生成”。这次用户要求“不经过中间格式，原样转发”，所以改成真的原样转发。代价：`request`、`upstream` 两个中间格式阶段在这条路上没有报文可改（3.4 第 5 步）。

### 3.4 设计

**一次请求怎么走（直接转发）：**

1. `server` 照旧鉴权、解析请求体，交给 pipeline。
2. 跑 ① `inbound`。
3. 入口格式包的新方法 `Peek` 只读三样东西：模型名、要不要流式、会话标识候选。不建中间格式。
4. 按模型找上游（现有的 `route`）。上游执行器的 `Format()` 等于入口格式，就走直接转发；不等就走转换路（现在的代码）。
5. ② `request`、③ `upstream` 不跑。理由：这两个阶段的报文体是中间格式的 JSON，直接转发没有中间格式。要改请求，写 ①（每个请求一次）或 ④（每次尝试一次，已经知道账号）。第十节第 2 问。
   - 不能让 ② ③ 的规则悄悄不生效：一条 ② ③ 规则按它的 `match` 算，挑中的请求全部走直接转发时，`rules check` 和保存前编译报错，例如“上游 deepseek 走直接转发，② ③ 不跑；改写到 ① 或 ④”。只有一部分走直接转发时（例如不写 `upstream` 的全局规则）不报错，执行表和网页的“按范围看”把这两个阶段标成“直接转发，不跑”（rule-spec 9.5）。这条在第 2 批就做。
6. 每次尝试：`pool.Pick` → 执行器 `Build`（做这家的线上要求、写令牌头）→ ④ `outbound` → `Send`。
7. 2xx：每个上游事件跑 ⑤ `response_raw`，交给上游格式包的 `StreamDecoder.Feed`。产出的中间格式事件**只用来看**：开没开内容块（决定还能不能换号）、有没有失败事件、用量。写给客户端的是 ⑤ 改过的原事件，经 `codec.Out` 跑 ⑥ `client_out`。
8. 失败：和现在一样跑 ⑤、⑦，按决定换号、重试、回错。回错时的错误体是上游原样的（同格式，客户端认得），不经 `ParseError` 改写。

**流里先攒后写照旧。**第一个内容块到之前，原事件先攒着（换号时丢掉）。这和转换路的规矩一样（host.md 5.1 第 8 步）。

**非流式。**

| 情况 | 怎么办 |
|---|---|
| 客户端 `stream: false`，上游也收非流式（Anthropic、DeepSeek） | 原样转发；上游回的整个 JSON 当一个事件（事件名为空）交给 `Feed` 和 `client_out`。上游格式包的 `StreamDecoder` 要认这种整包事件：从里面读出用量、停止原因或失败，`Finish()` 回 `complete=true`；不认的话非流式会被当成 `incomplete_stream`。第 2 批给 `codec/claude` 加这项和测试，`codec/responses` 在第 3 批加 |
| 客户端 `stream: false`，上游只收流式（Codex） | 走转换路（入口格式包把流拼成一条回复）。OpenAI 入口的“当入口用”那一半做好以前，回 400“上游 codex 只支持流式” |

**丢弃清单。**直接转发不生成请求，所以没有丢弃清单。执行器按线上要求改的字段（例如删 `temperature`），记一条 Debug 日志“线上要求改写”，带改了哪几个字段。理由：这些改写每个请求都一样，和 `Drop.Routine` 一个级别。

**规则看得出走的哪条路。**`facts` 加一个键：

| 键 | 意思 | 从哪个阶段起有 | 例子 |
|---|---|---|---|
| `direct` | 这个请求走直接转发 | ② 以后的全部阶段（直接转发时就是 ④ 起） | `true` |

**接口改动：**

```go
// codec/codec.go
type RequestInfo struct { Model string; Stream bool; SessionCands map[string]string }
// Entry 加一个方法：
Peek(body doc.Body, h http.Header) (RequestInfo, error) // 只读模型名、流式、会话候选；读不出模型名回 400

// executor/executor.go
type Request struct {
	Body doc.Body // 改：以前是 []byte。转换路传 doc.ParseBodyTrusted(格式包写的字节)，直接转发传客户端的树
	Direct bool   // 新：直接转发。执行器按它决定做不做线上要求（转换路时格式包已经写对）
	…其余不变
}
```

`Entry.Peek` 和 `DecodeRequest` 读会话候选用同一个函数，不写两份。

**线上要求放在哪：**

| 上游 | 谁改 | 改什么 |
|---|---|---|
| Codex（`executor/codex`） | 执行器，`Direct` 为真时 | W1 到 W11 里实际用到的：`store: false`、`stream: true`、`include` 加 `reasoning.encrypted_content`、`prompt_cache_key` 换成上游会话值、删 `previous_response_id` 等（第九节 9.4） |
| DeepSeek、Anthropic 官方、以后的 Kimi | 规则，不进代码 | `examples/deepseek/rules` 写 ④ 规则删不收的字段（第九节 9.5） |

理由：Codex 的要求是“不改就一定错”，所以进执行器；`compatible` 执行器不认识任何一家，所以各家的差别写成规则，改了不用编译。

### 3.5 api key 号的执行器：anthropic 和 compatible

**结论：**执行器按厂商分（用户 11-20 定）。Anthropic 官方 key 用 `executor/anthropic`（同一个执行器也接 Claude 订阅号，用户 11-20 加）；DeepSeek、Kimi 这类兼容接口用 `executor/compatible`，按配置的格式发请求。令牌就是一个固定的 key，不刷新。已在 backend 分支实现，细节见 host.md 第二十一节。

配置（`upstreams[]` 新加的键）：

| 键 | 取值 | 默认 | 例子 |
|---|---|---|---|
| `executor` | `anthropic`、`compatible` | — | `executor: compatible` |
| `format` | `claude`、`responses` | `compatible` 必填；`anthropic` 只吃 `claude`，不用写 | DeepSeek 的 Anthropic 地址写 `claude` |
| `base_url` | 地址前缀；`claude` 格式发 `{base_url}/v1/messages`，`responses` 格式发 `{base_url}/responses` | `compatible` 必填；`anthropic` 默认 `https://api.anthropic.com` | `https://api.deepseek.com/anthropic` |
| `count_tokens` | `local`、`upstream` | `local` | Anthropic 官方写 `upstream`（第七节，还没做） |

鉴权头按格式定，不加配置键（用户 11-20 定）：`claude` 格式 `x-api-key`，`responses` 格式 `Authorization: Bearer`。原计划的 `auth`、`models_url` 两个键不做；哪家要别的写法，以后再说。

路径拼法的例子：

| 上游 | `format` | `base_url` | 发到 |
|---|---|---|---|
| Anthropic 官方（`executor: anthropic`） | `claude` | `https://api.anthropic.com` | `https://api.anthropic.com/v1/messages?beta=true`（sub2api、CPA 都带 `?beta=true`） |
| DeepSeek（Anthropic 格式） | `claude` | `https://api.deepseek.com/anthropic` | `https://api.deepseek.com/anthropic/v1/messages`（推断：官方文档只给了前缀，SDK 会补 `/v1/messages`，没核实） |
| DeepSeek（Responses 格式） | `responses` | `https://api.deepseek.com` | `https://api.deepseek.com/responses` |

**请求头：**照 plan-rewrite-scope.md 第六节改过以后的 3 层：① 默认身份档案 → ⑤ 固定头 → 规则（④ `outbound`）。api key 号的①默认身份和⑤固定头按 `format` 定（Claude 订阅号见 host.md 21.2）：

| 层 | `claude` 格式 | `responses` 格式 |
|---|---|---|
| ① 默认身份 | `anthropic-version: 2023-06-01` | 没有 |
| ⑤ 固定头 | `x-api-key: <key>`、`Content-Type`、`Accept` | `Authorization: Bearer <key>`、`Content-Type`、`Accept` |

**Claude Code 发来的 `anthropic-version`、`anthropic-beta` 怎么办：**

（11-20 改，照 sub2api、CPA，见 host.md 21.3）

1. `anthropic` 执行器从客户端原件照转这两个头和别的 Claude Code 头（`x-stainless-*`、`User-Agent` 等，名单是两家的并集，host.md 21.3），两种号都转；oauth 号在代码里把 `oauth-2025-04-20` 合并进 `anthropic-beta`（合并，不覆盖）。不用写规则，oauth 号和 apikey 号能放在同一个上游。④ outbound 规则仍能再改。
2. 原来的做法（④ 规则从 `origin.header` 抄）不再需要：规则在执行器之后跑，抄过来会盖掉 oauth 值。
3. apikey 号的 `anthropic-beta` 原样转，不删值（sub2api 默认的去除名单是空的）。真上游对 OAuth 专用值的反应没核实。
4. 接 DeepSeek 时不转 `anthropic-beta`。DeepSeek 认不认这些 beta 值，没核实。

**key 存哪：**存数据库 `credentials` 表的 `access_token` 列，`refresh_token` 写空，`state` 写 `ok`。不加新列。理由：`access_token` 就是“写进鉴权头的那个值”，意思不变。这一列由 `store` 用主密钥加密存、读出时解密（plan-web-v2.md 7.2；主密钥那一批排在加号的批前面，见 docs/plan-order.md），执行器只见明文。

**加号的命令：**凭据 JSON 写 `{"api_key": "sk-…"}`，账号的凭据类型记 `apikey`（`accounts.auth`）。`--credentials -` 从标准输入读：

```
rosetta account add <配置目录> ds01 --upstream deepseek --credentials - < secrets/ds01.json
```

- key 只从文件或标准输入读，不从命令行参数读。理由：命令行参数会进 shell 历史和 `ps` 的输出。原计划的 `--api-key-env` 不做：凭据 JSON 一种写法就够，网页导入也用它。
- 执行器不接这种凭据类型时加号报错：`openai` 只接 `oauth`，`compatible` 只接 `apikey`，`anthropic` 两种都接。

**401 怎么办：**api key 不会刷新。`Refresh` 直接返回 `*AuthError{Reason: relogin}`，例子规则冷却 8 天、换号。`rosetta account del` 再 `add` 以后，账号池查过凭据就撤冷却（现有的 `SetProbe`）。

**模型清单：**两个执行器都实现 `Models`：

| 格式 | 地址 | 回复 |
|---|---|---|
| `claude` | `GET {base_url}/v1/models?limit=1000`，有 `has_more` 就带 `after_id` 接着拉 | `{"data":[{"type":"model","id":…}],"has_more":…,"last_id":…}` |
| `responses` | `GET {base_url}/models` | `{"object":"list","data":[{"id":…}]}` |

DeepSeek 的 Anthropic 地址有没有 `/v1/models`，没核实；没有时同步报错，`models` 写通配列表照样能用。

api key 号没有“客户端版本号”。`executor.Syncer` 要求两个方法都实现，所以拆成两个可选接口（已做）：

| 新名字 | 意思 |
|---|---|
| `executor.VersionSource` | 只有 `LatestVersion`。`openai`（Codex）、`anthropic`（Claude Code，给订阅号用）实现，`compatible` 不实现 |
| `executor.ModelLister` | 只有 `Models`。三个执行器都实现 |

`catalog` 对没有 `VersionSource` 的上游不查版本号，`/status` 里 `version` 写空。

**额度头接进用量：**见 3.7。

### 3.6 Anthropic 官方 key：sub2api 怎么做

sub2api 的代码在 `sub2api-release-0214/backend` 下（下面省掉这个前缀）。

| 做什么 | sub2api 出处 | rosetta 照不照 |
|---|---|---|
| 地址 `https://api.anthropic.com/v1/messages?beta=true`；配了 `base_url` 就换前缀 | `internal/service/gateway_service.go` 第 36 行；`gateway_upstream_request.go` 第 60 到 70、260 到 268 行 | 照；`?beta=true` 由客户端带来，原样保留 |
| 鉴权默认 `x-api-key`；账号配置能改成 `Authorization: Bearer` | `internal/service/anthropic_apikey_auth.go` 第 8 到 10、21 到 37、51 到 61 行 | 只照默认：按格式定，不加 `auth` 键（3.5，用户 11-20 定）。官方文档现在两种都收，Bearer 是主方式（https://platform.claude.com/docs/en/api/overview） |
| 客户端头白名单：`anthropic-version`、`anthropic-beta`、`anthropic-dangerous-direct-browser-access`、`x-app`、`user-agent`、`x-stainless-*`、`x-claude-code-session-id`、`x-client-request-id` 等 | `gateway_service.go` 第 429 到 451 行；api key 账号用它在第 182 到 192 行 | 照：执行器转，名单取 sub2api 白名单和 CPA 的并集，不转 `accept`、`accept-encoding`、`content-type`（host.md 21.3） |
| `anthropic-version` 转客户端的；客户端没发就写 `2023-06-01` | `gateway_upstream_request.go` 第 203 到 205 行 | 照：①层默认 `2023-06-01`，执行器从原件转来的盖掉它（11-20 改，host.md 21.3） |
| `anthropic-beta`：转客户端的，去掉策略里列的值，再整个重写 | `gateway_upstream_request.go` 第 611 到 622、219 到 222 行 | 照：执行器转客户端的值，oauth 号合并 `oauth-2025-04-20`；sub2api 默认去除名单是空的，我们也不去（11-20 改，host.md 21.3）。要去值时写 ④ 规则 |
| 原样转发模式：删客户端的 `authorization`、`x-api-key`、`cookie` | `gateway_anthropic_passthrough.go` 第 295 到 371 行（第 351 到 354 行删头） | 已经是这样：`server` 鉴权后删 key 头，默认不转任何客户端头 |
| `count_tokens` 转发到 `{base}/v1/messages/count_tokens?beta=true`；上游回 404 就原样回 404 | `gateway_count_tokens.go` 第 466 到 479、335 到 342 行 | 照，见第七节 |
| 读额度头：只读订阅号的 `anthropic-ratelimit-unified-*`；api key 的 `anthropic-ratelimit-requests-*` 等**一处都没读** | `ratelimit_service.go` 第 2060 到 2170 行 | 不照：我们读 api key 的额度头，见 3.7 |
| 429 不看 `Retry-After`，没有 unified 头时冷却 5 秒 | `ratelimit_service.go` 第 1347 到 1358 行 | 不照：用 error 规则 `retry_same: {wait_header: retry-after}`，官方文档说 `retry-after` 是秒数（https://platform.claude.com/docs/en/api/rate-limits） |
| 拉模型清单：`GET {base}/v1/models`，带 key，走账号代理 | `upstream_models.go` 第 1093 到 1148 行 | 照（3.5） |
| key 存账号的 `credentials` JSONB 列里的 `api_key`，不加密 | `ent/schema/account.go` 第 74 到 81 行；`account.go` 第 1835 到 1840 行 | 照意思：存 `credentials.access_token`；不照“不加密”：经 `store` 用主密钥加密（和 Codex 令牌一样，plan-web-v2.md 7.2） |

**注意：**官方最新的 `anthropic-version` 是 `2026-10-21`。用它时发 `temperature`、`top_p`、`top_k` 任何一个都回 400（https://platform.claude.com/docs/en/api/versioning）。所以①层默认值用 `2023-06-01`，不跟最新的走。

**DeepSeek 的 Anthropic 地址：**`x-api-key`、Bearer 都收；`anthropic-version` 忽略；`anthropic-beta` 只认 `files-api-2025-04-14`；`cache_control`、`top_k` 忽略；`claude-opus*` 自动走 `deepseek-v4-pro`，别的 `claude*` 走 `deepseek-flash`（https://api-docs.deepseek.com/guides/anthropic_api）。所以 Claude Code 直连 DeepSeek 不用写模型映射规则。

### 3.7 额度头和用量表

Codex 的额度头是“窗口用了百分之几”；Anthropic api key 的是“还剩多少”：请求数、token、输入 token、输出 token 四类，每类有 `-limit`、`-remaining`、`-reset`，`-reset` 是 RFC 3339 时刻（https://platform.claude.com/docs/en/api/rate-limits）。sub2api 不读这些头（3.6），这一条是我们新加的，第十节第 13 问。

现在的用量表主键是（账号，窗口长度）。Anthropic 这四类没有“窗口长度”，硬塞进去主键会撞。

做法：

1. `usage` 表加一列 `name`，主键改成（`account`，`name`）。Codex 的两行 `name` 是 `primary`、`secondary`；Anthropic 的是 `requests`、`tokens`、`input_tokens`、`output_tokens`。
2. `UsedPercent` 按 `(limit - remaining) / limit × 100` 算。例子：`requests-limit` 50，`requests-remaining` 45，记 10%。
3. `ResetAt` 读 `anthropic-ratelimit-*-reset`（RFC 3339 时刻）。`Minutes` 填 0，表示“不是固定窗口”。
4. 挑号还不看用量（19.10 第 3 条不变）。只给 `/status`、`rosetta account list` 看。
5. 解析在执行器里：`anthropic` 执行器认 `anthropic-ratelimit-*`（`compatible` 的 `claude` 格式要不要认，到时再定）；`responses` 格式没有统一的额度头，不读。

迁移：`store/sqlite/migrate.go` 加下一版（迁移版本号按实现顺序依次编，本文不写死：第 2 版是管理网页第二版第 1 批（`users`、`user_sessions`、`keys.user`），之后谁先做谁用下一版；迁移提交后冻结，后续改动新加一版（docs/plan-order.md））：建新表、搬旧数据（`name` 按 `window_minutes` 填：300 是 `primary`，10080 是 `secondary`，别的长度写 `m<分钟数>`，例如 `m60`，免得两个非 300 的窗口撞主键；推断 Codex 的 primary 就是 5 小时窗口，18.1 实测过两个窗口的长度）、删旧表。

### 3.8 和别的功能的关系

- 工具表（第四节）是 ③ 阶段的规则，直接转发时不跑。要改工具，写 ① 或 ④ 规则。只给直接转发的上游写的 ③ 规则，`rules check` 报错（3.4 第 5 步）。
- 粘性会话（第五节）两条路都用：会话键在 `Peek` 之后就有了。
- OpenAI 入口接 Codex、DeepSeek（第九节）就是这条路。
- `count_tokens`（第七节）在上游是 `claude` 格式时直接转发。

### 3.9 性能目标

| 项目 | 目标 | 对比 |
|---|---|---|
| 60 个抓包，rosetta 自己花的（`TestOverhead` 口径） | 中位数 ≤ 0.15 毫秒 | 转换路目标 0.6 毫秒（17.2） |
| 1 MB 请求，从读完请求体到发出 | ≤ 1.5 毫秒；其中解析约 0.8 毫秒（17.1 实测 `doc.Parse` 1308 MB/s） | 转换路 ≤ 5 毫秒 |
| 回复每个事件多花的 | ≤ 2 微秒、≤ 2 次分配（不算 SSE 切分本身） | — |

做法上的要点：

1. 请求体不复制：`server` 解析出的树直接交给执行器。没有规则改它、执行器也不用改时，`Body.Bytes()` 返回原始字节。
2. Codex 的线上要求只改顶层几个键，用 `doc` 的 `SetKey`、`DelKey`，没改的子树写出时直接复制原文。
3. 回复事件不重新编码：⑤ 没改就写原始字节。

数字都是目标，要实测。

### 3.10 测试和验收

**假服务：**

1. 新写 `testsupport/fakeapi`：一个 httptest 服务，按路径回 Anthropic 格式（`/v1/messages`、`/v1/messages/count_tokens`、`/v1/models`）和 Responses 格式（`/responses`、`/models`）。回复从样本文件读，样本全部合成。
2. 端到端测试（`app`）：
   - Claude Code 请求 → `executor: anthropic`（或 `compatible`、`format: claude`）→ 假服务收到的请求体和客户端发的逐字节相同（没有规则时）；客户端收到的 SSE 和假服务发的逐字节相同。
   - ④ 规则删一个字段，假服务收到的少这个字段。
   - 假服务第一次回 429，换号成功。
   - 流里先发一个内容块再断：客户端收到上游原样的前半段，最后是错误事件。
   - `stream: false`：客户端收到上游原样的 JSON。
   - 鉴权头：`format: claude` 发 `x-api-key`，`responses` 发 `Authorization: Bearer`；客户端的 key 不会转给上游。
3. 性能：`TestOverhead` 加直接转发的一组，`check.sh` 加分配次数闸门。

**真上游（要用户做或批准）：**

| 步骤 | 向哪发 | 要用户给什么 |
|---|---|---|
| DeepSeek，Anthropic 格式：`claude -p "hi"` 一轮、带一次工具调用一轮 | `https://api.deepseek.com/anthropic/v1/messages` | 一个 DeepSeek key |
| DeepSeek，Responses 格式：pi 发一轮 | `https://api.deepseek.com/responses` | 同上 |
| Anthropic 官方 key：`claude -p "hi"` 一轮 | `https://api.anthropic.com/v1/messages` | 一个 Anthropic key（可选） |
| 拉模型清单：`rosetta sync` | 上面两家的 `/models` | 同上 |

先用 `rosetta` 的抓样本功能存下请求和回复，存在 `testdata/private/`，不提交。

### 3.11 风险和推断

1. **推断：**Anthropic 官方地址对 `anthropic-beta` 里 OAuth 专用的值会回 400。要抓包看 Claude Code 实际发什么，再写规则。
2. **已查文档：**DeepSeek 的 Anthropic 地址 `x-api-key`、Bearer 都收（3.6）。**没核实：**它的路径是不是 `{前缀}/v1/messages`。
3. **风险：**直接转发时没有丢弃清单。客户端发了上游不收的字段，上游回 400，用户要看日志里的原始错误才知道。缓解：回错时错误体原样给客户端，客户端能看到上游的原话。
4. **风险：**②③ 阶段在这条路上不跑，已有的 ②③ 规则对这类请求不生效。`rules check` 加一条提示：“② request、③ upstream 只在转换路上跑”。

## 四、功能 2：工具表和联网搜索

### 4.1 结论

分两层：

1. **格式包写结构转换。**中间格式已有 `Tool.Kind`（`function`、`web_search`、`opaque`）。格式包负责“这种工具在本格式里长什么样”，例如 Claude 的 `web_search_20250305` ↔ Responses 的 `{"type":"web_search"}`。
2. **规则写策略。**按 docs/rule-spec.md 例 5，“工具表”不是单独的配置，写成 ③ `upstream` 阶段的规则：删工具用 `json.remove`，改名用宿主操作 `tool.rename`（往还原表写“新名 → 原名”），拒绝用 `reject`；什么都不写就是交给格式包转换。回复里格式包按还原表自动换回原名。

超过 64 个字符的缩短留在格式包（rule-spec 例 5 末尾），和 `tool.rename` 共用同一张还原表 `r.ToolNames`。联网搜索在 codex（以后叫 responses）格式包里做双向转换，删掉 `ErrWebSearch`。

**改动（2026-11-20）：**本节原来设计的配置键 `upstreams[].tools` 删了，改照 rule-spec。理由：rule-spec 定了“能写成规则的就写成规则”，工具表的四种做法规则都写得出。

### 4.2 现在的代码

| 地方 | 现在怎样 |
|---|---|
| `codec/claude/params.go` 第 166 到 217 行 | `web_search_*` 读成 `ToolWebSearch`，别的带 `type` 的读成 `ToolOpaque`，原样进 `Ext[claude]` |
| `codec/codex/request.go` 第 20 到 24 行 | 遇到 `ToolWebSearch` 返回 `ErrWebSearch`，pipeline 回 400 |
| `codec/codex/tools.go` 第 14 到 19 行 | 不是 `function` 的工具丢掉，记丢弃清单 |
| `codec/codex/toolname.go` | 超过 64 个字符的名字缩短（照 CPA），撞名加 `_1`；反向表写进 `r.ToolNames` |
| `codec/codex/stream.go` 第 154 行 | `web_search_call` 输出项只带原事件，不变成块 |
| `codec/ir/ir.go` 第 67 行 | 注释写着“网页搜索的两种块以后加” |
| `app/e2e_test.go` 的 `TestWebSearchRejected` | 查“带网页搜索工具回 400” |

### 4.3 照谁的做法

CPA 的做法（都在 `cpa-src/CLIProxyAPI` 下）：

| 做什么 | 出处 | 照不照 |
|---|---|---|
| 只认 `web_search_20250305`、`web_search_20260209` 两个类型 | `internal/translator/codex/claude/codex_claude_request.go` 第 704 到 706 行 | 不照：我们认 `web_search_` 开头的全部（现有的 `params.go` 第 209 行），新版本不用改代码 |
| `allowed_domains` → `filters.allowed_domains`，`user_location` 原样搬 | 同文件第 768 到 777 行 | 照 |
| `max_uses`、`blocked_domains` 不搬，也不报 | 同上 | 不照“不报”：记进丢弃清单 |
| 指定 `web_search` 的 `tool_choice` → `{"type":"web_search"}` | 同文件第 708 到 728、746 到 750 行 | 照 |
| 有网页搜索工具时 `include` 加 `web_search_call.action.sources` | 同文件第 636 到 641 行 | 照：不加的话回复里没有来源网址 |
| 历史里的 `server_tool_use`、`web_search_tool_result` 块悄悄丢掉 | 同文件第 327 到 531 行的 `switch` 里没有这两种 | 照丢，但记进丢弃清单 |
| 流：`web_search_call.searching/in_progress/completed` 三个事件不管，等 `output_item.done` | `codex_claude_response.go` 第 190、191、249、250 行 | 照 |
| 流：`output_item.done` 的 `web_search_call` 先出一个 `server_tool_use` 块（`input` 用 `input_json_delta` 发 `{"query":…}`），再出一个 `web_search_tool_result` 块 | `codex_claude_response_web_search.go` 第 12 到 89 行 | 照 |
| 查询词从 `action.query`、`query`、`input.query` 找 | 同文件第 116 到 126 行 | 照 |
| 结果从 `results` 或 `action.sources` 取，每条 `{type: web_search_result, title, url, page_age: null}`，没有标题就用网址 | 同文件第 128 到 164 行 | 照 |
| 非流式同样两个块，按项编号去重 | 同文件第 166 到 200 行 | 照 |
| `url_citation` 标注不转，没有 `citations` | `internal/translator/codex/claude/` 里没有 annotation、citation | 不照：用户要引用，见 4.6 |
| 用量里没有 `server_tool_use.web_search_requests` | `codex_claude_response.go` 第 204 到 210、465 到 472 行 | 不照：我们记搜索次数 |
| 工具名缩短、反向表 | `codex_claude_request.go` 第 785 到 853 行；回复里第 952 到 959 行重算反向表 | 已照做（`toolname.go`）；留在格式包，和 `tool.rename` 共用还原表（4.4） |

### 4.4 工具表：写成规则

写法全部照 docs/rule-spec.md 例 5，本文不重复。和原来设计的对应：

| 原来的工具表（已删） | 现在的规则 |
|---|---|
| `{match: {kind: web_search}, do: convert}` | 不写规则：格式包默认就转换 |
| `{match: {name: "mcp__slow_*"}, do: drop}` | `json.remove: 'tools[?@.kind == "function" && search(@.name, "^mcp__slow_")]'` |
| `{match: {name: X}, rename: Y}` | `tool.rename: {from: X, to: Y}`（rule-spec 8.4） |
| `{match: {kind: opaque}, do: reject}` | `reject: {status: 400, message: …}`（rule-spec 8.4） |

本文这一项只剩两件事：

1. **还原表合一。**`tool.rename` 写的“新名 → 原名”，和格式包缩短超长名字写的“短名 → 原名”放进同一个 `r.ToolNames`。格式包缩短时看到已经改过名的，按改后的名字再缩短，还原表合成一条“最终名 → 原名”。撞名时加 `_1`、`_2`（现有 `toolname.go` 的做法）。
2. **丢弃清单。**规则删掉的工具不进丢弃清单（规则命中日志已经记了）；格式包表示不了而丢掉的，照旧记。

`tool.rename`、`reject` 两个宿主操作由 rule-spec 第 9 批做，本文不再估行数。

### 4.5 联网搜索：中间格式加什么

| 新名字 | 意思 | 对应 Claude | 对应 Responses |
|---|---|---|---|
| `Tool.WebSearch *WebSearchSpec` | 搜索工具的参数：`AllowedDomains`、`BlockedDomains`、`UserLocation`（原始 JSON）、`MaxUses` | `web_search_*` 工具的同名字段 | `filters.allowed_domains`、`user_location`；`BlockedDomains`、`MaxUses` 表示不了，记丢弃清单 |
| `KindWebSearchCall` | 块种类：模型发起一次搜索 | `server_tool_use`（`name: web_search`） | `web_search_call` 项（前半） |
| `KindWebSearchResult` | 块种类：搜索结果 | `web_search_tool_result` | `web_search_call` 项的 `action.sources` |
| `Block.WebSearch *WebSearch` | `ID`、`Query`、`Results []WebResult{URL, Title, PageAge}`、`ErrorCode` | — | — |
| `Block.Citations []Citation` | 文字块的引用：`URL`、`Title`、`CitedText` | `citations`（`web_search_result_location`） | `output_text.annotations`（`url_citation`） |
| `Delta.Citation *Citation` | 流里一条引用 | `citations_delta` | `response.output_text.annotation.added` |
| `Usage.WebSearches int` | 本次回复搜了几次 | `usage.server_tool_use.web_search_requests` | 数 `web_search_call` 项 |

不新加 `ToolKind`：`web_search` 已有。

### 4.6 联网搜索：转换的细节

**请求（Claude → Responses）：**

1. 工具：`{"type":"web_search"}`，按 4.5 的表搬参数。
2. `include` 加 `web_search_call.action.sources`。
3. 历史里的 `KindWebSearchCall`、`KindWebSearchResult` 块：丢掉，记丢弃清单。理由：`store: false` 时 Codex 能不能收 `web_search_call` 输入项，没核实；CPA 也丢。上一轮的回答文字还在，模型看得到结论。

**回复（Responses 流 → 中间格式 → Claude 流）：**

1. `output_item.done` 的 `web_search_call`：出一个 `KindWebSearchCall` 块（带 `Query`），紧接着一个 `KindWebSearchResult` 块（带 `Results`）。claude 格式包写成 `server_tool_use`（`input` 先 `{}`，再一个 `input_json_delta`）和 `web_search_tool_result`。编号用项的 `id`，写给 Claude 时加 `srvtoolu_` 前缀（推断 Claude Code 不查前缀，没核实）。
2. `url_citation` 标注：变成 `Delta.Citation`。claude 格式包写成 `citations_delta`，`type: web_search_result_location`，带 `url`、`title`、`cited_text`（按标注的起止位置从这段文字里切出来），`encrypted_index` 写空串（我们没有真值）。
3. 标注里的网址不在结果块里时，补进结果块。理由：Claude Code 显示的来源推断来自结果块（没核实）。补的做法：结果块在文字之前已经写出了，补不回去；所以 codex 解析器把 `web_search_call` 的结果块推迟到这个回复的文字结束（`output_item.done` 的 `message`）再出，出之前收齐标注。代价：结果块的位置在文字后面，和 Claude 官方的顺序不同（官方是结果在前、文字在后）。第十节第 11 问。
4. `response.completed` 时 `Usage.WebSearches` = 本回复的 `web_search_call` 项数。

**Claude Code 的 WebSearch 怎么走：**

1. 主对话里，模型调用客户端工具 `WebSearch`（普通的函数工具）。
2. Claude Code 另发一个 `POST /v1/messages`：工具表里只有一个服务端工具 `web_search_20250305`，消息是“搜索某某”。官方文档只说 WebSearch 用 Anthropic 的服务端搜索（https://code.claude.com/docs/en/tools-reference）；子请求用哪个模型、系统提示是什么、`max_uses` 写几，**没核实**，要抓包（4.8）。
3. rosetta：① `inbound` 的模型映射照常 → 按模型找上游（Codex）→ 转换路 → 没有规则删它，格式包转换 → 发出带 `{"type":"web_search"}` 的请求。
4. Codex 回 `web_search_call` 项和带 `url_citation` 的文字 → 按上面转成 `server_tool_use`、`web_search_tool_result`、带引用的文字。
5. Claude Code 把结果整理成 `WebSearch` 工具的输出，放回主对话。主对话的下一轮里只有这个普通的 `tool_result`，没有服务端工具块。

上游不支持搜索时（例如 DeepSeek 的 Responses 地址只有 `deepseek-v4-pro` 支持搜索，`deepseek-flash` 上会被忽略，https://api-docs.deepseek.com/guides/responses_api），可以写 ① 规则，把带搜索工具的请求换到 Codex 的模型上。不用改代码。DeepSeek 的 Anthropic 地址说 Claude Code 接入时原生支持搜索（https://api-docs.deepseek.com/quick_start/agent_integrations/claude_code），这条路是直接转发，不经过这里。

```yaml
- name: web-search-to-codex          # 写法照 docs/rule-spec.md 例 5
  stage: inbound
  when: 'exists("tools[?search(@.type, \"^web_search_\")]")'
  do:
    - json.set: {path: model, value: gpt-6.1-sol}
```

### 4.7 和别的功能的关系

- 直接转发（第三节）不经过中间格式，③ 阶段的工具规则不跑，搜索工具原样发给上游。
- OpenAI 入口（第九节）接 Antigravity 时，Responses 的 `web_search` 工具读成 `ToolWebSearch`，再由 Antigravity 格式包转成 `googleSearch`（那边的计划写）。
- 工具的删、改名、拒绝是规则（rule-spec 例 5），热加载；不影响内核。

### 4.8 测试和验收

**假服务：**

1. `codec/claude`、`codec/codex` 的单元测试：合成的 `web_search` 工具请求、带 `web_search_call` 和 `url_citation` 的 codex 流（`testdata/stream/web_search.sse`，自己写）→ 查 Claude SSE 的块顺序、`server_tool_use` 的查询词、结果块的网址、`citations_delta`、`web_search_requests`。用 `testsupport/claudesse` 严格检查（它要先认识这两种块和 `citations_delta`）。
2. 还原表：`tool.rename` 之后再缩短、撞名、`tool_choice` 指向被删的工具（`tool.rename` 本身的测试在 rule-spec 第 9 批）。
3. 端到端：`TestWebSearchRejected` 改成 `TestWebSearchRoundTrip`。
4. 丢弃清单：`max_uses`、`blocked_domains`、历史里的搜索块各记一条。

**真上游：**

| 步骤 | 向哪发 | 要用户给什么 |
|---|---|---|
| 抓 Claude Code 的 WebSearch 子请求（指向 rosetta，存样本），核对 4.6 的推断 | 只到 rosetta | 用户在本机跑一次 Claude Code，让它搜一次 |
| Codex 真搜一次，看 `web_search_call`、`action.sources`、`url_citation` 的真实样子 | `https://chatgpt.com/backend-api/codex/responses` | 一个 Codex 号（已有） |
| Claude Code 走完一次 WebSearch，看输出里有没有来源网址 | 同上 | 同上 |

### 4.9 风险和推断

1. **推断：**Codex 订阅号的模型都支持 `web_search` 工具。不支持时上游回 400，error 规则按回错处理。
2. **推断：**Codex 流里 `url_citation` 的 `start_index`、`end_index` 按字符算（不是字节）。切 `cited_text` 前要核实。
3. **风险：**`encrypted_index` 写空串。Claude Code 下一轮如果把带引用的文字发回来，我们读进 `Citations`，发给 Codex 时丢掉（记丢弃清单），不影响。发给真 Claude 上游会怎样，没核实。
4. 规则删掉工具以后，历史里还有这个工具的调用记录。推断上游接受“历史里调用过、本轮工具表里没有”的工具（没核实）。

## 五、功能 3：粘性会话（照 CPA 的 session-affinity）

本节 2026-11-20 按“CPA 的路由编排都要学”重写。CPA 的代码在 `cpa-src/CLIProxyAPI` 下（提交 `db7f177d`），下面只写相对路径。

### 5.1 结论

1. 同一个会话尽量落在同一个账号上。默认打开，过期 1 小时，用一次续一次。
2. 会话标识按 CPA 的顺序取：各客户端的会话头 → `X-Session-ID` 等通用头 → 请求体的 `prompt_cache_key` → Responses 的 `conversation` → 旧的请求体编号 → 前缀匹配（LCP）→ 首条消息哈希兜底（5.4、5.5）。
3. **已建立的绑定优先于账号的优先级**：会话绑在低优先级的号上，高优先级的号恢复了也不搬（照 CPA）。
4. 子代理继承父会话的号（5.6）。
5. 改绑看 `rebind_on`：`any`、`quota`、`never` 三档，语义照 CPA（5.8）。推荐 `quota`（第十节第 5 问）。
6. 绑定、前缀索引都经过 `store` 接口（host.md 19.11）。CPA 全放进程内存，多副本时各管各的；我们单进程用数据库表或内存实现，多副本换 PostgreSQL（6.10）。

### 5.2 现在的代码

1. 会话键已经有了：`pipeline/call.go` 的 `session` 按 `session_id.<入口格式>` 的顺序取候选，算 `sha256(key 名:入口格式:会话标识)` 的前 32 个十六进制字符（host.md 第六节）。
2. claude 格式的候选默认顺序：`metadata.user_id.session_id`、`header.x-claude-code-session-id`、`header.x-session-affinity`（`codec/claude/claude.go` 的 `SessionOrder`）。没有按内容认会话的兜底（host.md 6.3 当时定的不做）。
3. 挑号是轮流的（`pool.Pick`），不看会话。两个号时同一会话的相邻两轮常落到不同号上（host.md 6.2）。
4. 换号后思考块的处理已有两层：签名带账号标记，生成上游请求时丢掉别的号的思考块（host.md 第八节第 4 条）；error 规则 `codex.400-encrypted-content` 兜底。

### 5.3 照谁的做法

| CPA 的做法 | 出处 | rosetta |
|---|---|---|
| `session-affinity` 默认关，`session-affinity-ttl` 默认 1 小时（最少 1 秒） | `config.example.yaml` 第 207、209 行；`sdk/cliproxy/service_config.go` 第 83 到 101 行 | 照 TTL；默认改成开（理由：Claude Code、pi 都带会话头，开了不花什么） |
| 绑定放内存：最多 65536 条，每 TTL/2 清一次；命中就续期；成功时 `Touch`，失败时按条件删 | `sdk/cliproxy/auth/session_cache.go` 第 10 到 69、124 到 142、477 到 492 行；`selector.go` 第 2362 到 2373 行 | 照意思，经过 `store` 接口（5.7） |
| 绑定的键是 `上游::会话::模型` | `selector.go` 第 1700、1710 行 | 键是（会话键，上游），不带模型：我们的账号按上游分，不按模型分 |
| 已绑定的号在全部优先级里查；只有没绑定时的挑号限在最高一层 | `selector.go` 第 1617 到 1620、1691 到 1697、1733 到 1738 行 | 照 |
| 会话标识的取法顺序（5.4） | `sdk/cliproxy/session/info.go` 第 96 到 899 行 | 照，改成两个入口格式包各自的候选表 |
| 前缀匹配（LCP）和压缩匹配 | `sdk/cliproxy/session/lcp.go` | 照，见 5.5 |
| 首条消息哈希：FNV-64a，取系统提示、第一条用户消息、第一条助手消息各前 100 个字；另存一份不含助手消息的，好让第 1 轮的绑定接到第 2 轮 | `selector.go` 第 2726 到 2746 行 | 照 |
| 子代理继承父会话的号；`guardian` 跨模型继承 | `selector.go` 第 1712 到 1716、1768 到 1802、2446 到 2470 行 | 照，见 5.6 |
| `session-affinity-rebind-on` 三档，默认 `any` | `config.example.yaml` 第 221 到 229 行；`selector.go` 第 1456 到 1469、1550 到 1565、1741 到 1763、2289 到 2298 行 | 照三档；默认推荐 `quota` |
| 号被删或停用时删掉指向它的绑定 | `sdk/cliproxy/auth/conductor_lifecycle.go` 第 867 到 875 行 | 照：外键 `ON DELETE CASCADE`；停用的号挑号时当作不可用 |

sub2api 的做法（host.md 6.2 之后查过，`sub2api-release-0214/backend` 下）：成功后只在“原来没绑”或“用的就是绑定的号”时写绑定（`internal/handler/gateway_handler.go` 第 1122 到 1131 行）；这和 CPA 的 `quota` 档一致。

### 5.4 会话标识的取法顺序

格式包给候选名和默认顺序；配置 `session_id.<入口格式>` 能改顺序（现有机制，host.md 6.1）。下面的顺序照 CPA `info.go` 的实际代码（它文件开头的注释和代码对不上，以代码为准）。

**Anthropic 入口（claude 格式）：**

| 顺序 | 候选名 | 从哪读 | CPA 出处（`info.go`） |
|---|---|---|---|
| 1 | `header.x-claude-code-session-id` | 头；有 `X-Claude-Code-Agent-Id` 或 `metadata.agent_id` 时是子代理，见 5.6 | 第 174 到 223 行 |
| 2 | `metadata.user_id.session_id` | 请求体（现有） | 第 226 到 281 行 |
| 3 | `header.x-session-id` | 通用头 | 第 476 行 |
| 4 | `header.x-session-affinity` | OpenCode | 第 500 行 |
| 5 | `header.x-slot-session-id` | pi | 第 524 行 |
| 6 | `header.x-task-id`、`header.x-conversation-id`、`header.x-thread-id` | 别的客户端 | 第 551、588、606 行 |
| 7 | `body.metadata.session_id` 等请求体字段 | | 第 711 到 749 行 |
| 8 | `lcp` | 前缀匹配，5.5 | `selector.go` 第 1644 到 1648 行 |
| 9 | `first_message` | 首条消息哈希，5.5 | `selector.go` 第 2726 到 2746 行 |

**OpenAI 入口（responses 格式）：**

| 顺序 | 候选名 | 从哪读 | CPA 出处（`info.go`） |
|---|---|---|---|
| 1 | `header.session_id` | Codex 命令行的 `Session-Id`、`Session_id`；pi 在 `sessionAffinityFormat: openai` 时发 `session-id` | 第 285 到 447 行 |
| 2 | `header.thread_id` | Codex 的 `Thread-Id`；和会话编号不同时是子代理（5.6） | 同上 |
| 3 | `header.x-session-id`、`header.x-session-affinity`、`header.x-slot-session-id` | 同上表第 3 到 5 行 | 第 476、500、524 行 |
| 4 | `body.prompt_cache_key` | pi 开缓存时发（9.7） | 第 796 到 816 行 |
| 5 | `body.conversation` | Responses 的 `conversation`（字符串或 `{id}`） | 第 817 到 827 行；`selector.go` 第 2546 到 2548 行 |
| 6 | `body.conversation_id`、`body.chat_id` | 旧客户端的请求体编号 | 第 842 行 |
| 7 | `lcp` | 5.5 | |
| 8 | `first_message` | 5.5 | |

不做的 CPA 候选：`X-Http-Session-Id`（Antigravity，那边的计划写）、`X-Client-Request-Id`（推断是每个请求一个新值，当会话标识没用；CPA 第 624 行收了它，没核实为什么）、`cachedContent`（Gemini）、`execution_session_id`（CPA 内部的）、`derived:`（CPA 从它自己的元数据派生，`selector.go` 第 2559 行，我们没有这种元数据）。

**改动：**claude 格式的默认顺序从“请求体在前”改成“头在前”（照 CPA）。Claude Code 的两个值相同（60 个抓包查过，host.md 6.3），顺序只影响别的客户端。

### 5.5 按内容认会话：前缀匹配和首条消息哈希

只在前面的候选都没有值时用。我们的两个主要客户端（Claude Code、pi）都带会话头，所以这两种兜底主要给别的客户端用。实现排在后面一批（10.2），第十节第 14 问。

**首条消息哈希（`first_message`）：**照 CPA：系统提示、第一条用户消息、第一条助手消息各取前 100 个字，算 FNV-64a。同时算一个不含助手消息的值。第 1 轮只有不含助手消息的值，绑定时两个值都写；第 2 轮按含助手消息的值找，找不到再按不含的找。所以第 1 轮的绑定能接到第 2 轮。

注意：Claude Code 的系统提示开头有计费头（`cch=` 每个请求都变，`examples/codex/rules/10-inbound.yaml` 的 `drop-billing-header` 删它）。哈希在 ① 之后算，删过计费头再算。

**前缀匹配（`lcp`）：**照 CPA `lcp.go`：

1. 每一轮（一条消息）算一个滚动哈希：`h[i] = sha256(h[i-1] + 第 i 轮的规范写法)`（第 1702 到 1717 行）。系统提示不算一轮。
2. 找最长的、已经记过的前缀：按 `h[i]` 二分查找（第 1398 到 1420 行）。最短要包含第一条非系统消息（第 1694 到 1700 行）。
3. 找到就用那个前缀记下的会话；前缀后面分叉了，算一个新会话（第 1432 到 1446 行）。
4. **压缩匹配：**客户端把早先的对话压缩成一段摘要以后，前缀对不上。这时在最后 32 轮里找，和某个已知会话至少有 2 轮共同的尾部，就认成那个会话（第 29、30、1462 到 1513 行）。客户端把全部早先的轮次换成一段摘要、只剩 1 轮时认不出，开一个新绑定（CPA 文档原话，`config.example.yaml` 第 200 到 202 行）。
5. 范围：键前缀是（key 名，上游，模型），不跨客户端 key（CPA 也要求“调用方范围”，`selector.go` 第 2036 到 2044 行）。
6. 上限：每个范围最多记 1024 轮；全部最多 4096 组（CPA 第 24 到 26 行）。

**存哪：**新接口 `store.Prefixes`（5.7）。单进程用内存实现（满了丢最旧的，丢了只是少认出一个会话）；多副本用 PostgreSQL 表（`hash` 主键 → 会话键、过期时刻），一次查询带上全部候选哈希（`WHERE hash IN (…)`），不逐个二分查。

**代价（推断，要测）：**每个请求多算一遍每轮的哈希。1 MB、200 轮的请求约 1 毫秒（sha256 约 1 GB/s）。只在没有会话头时才算。

### 5.6 子代理继承父会话的号

**结论：**子代理（父会话派生出的会话）第一次来时，用父会话绑定的号，并给自己建一个绑定。理由：父子共用大段前缀，同一个号能命中前缀缓存。照 CPA，`session_subagents` 默认开。

**怎么认出子代理：**

| 客户端 | 认法 | 子会话标识 | 父会话标识 | CPA 出处 |
|---|---|---|---|---|
| Claude Code | 带 `X-Claude-Code-Agent-Id` 头或请求体 `metadata.agent_id` | `会话:agent:代理编号` | `会话` | `info.go` 第 174 到 223 行 |
| Codex 命令行 | 带 `X-Openai-Subagent` 头；或 `X-Codex-Turn-Metadata` 里 `subagent_kind=thread_spawn`；或线程编号和会话编号不同 | 线程编号 | 会话编号 | `info.go` 第 394 到 427 行 |
| Codex 的 `guardian`（审查） | `X-Openai-Subagent: guardian` | 同上 | 同上；可以跨模型 | `selector.go` 第 2446 到 2453、1768 到 1789 行 |

**规矩（照 CPA）：**

1. 子会话自己已有绑定，就用自己的（`selector.go` 第 1712 到 1716 行）。
2. 没有，就查父会话的绑定（同一个上游）。查父会话不给它续期（`config.example.yaml` 第 216 行）。
3. 父会话的号能用（在候选里），子会话绑到它；不能用，子会话照常挑号。
4. CPA 要求父子同一个模型，`guardian` 例外。我们的绑定不带模型（账号按上游分），同一个上游里换模型也继承，所以 `guardian` 不用特殊处理。
5. `session_subagents: false` 时不查父会话，子代理照常挑号，并发更散（CPA `config.example.yaml` 第 217、218 行的说法）。

入口格式包要多给一个东西：`RequestInfo.ParentSession`（父会话标识，空表示不是子代理）。会话键照旧算；父会话键用同样的算法算。

**没核实：**Claude Code 的子代理是不是都带 `X-Claude-Code-Agent-Id`。要抓包（5.11）。

### 5.7 绑定存哪、怎么用

**数据表（下一版迁移）：**

| 表 | 列 | 说明 |
|---|---|---|
| `session_bindings` | `session_key`、`upstream`、`account`（外键，`ON DELETE CASCADE`）、`expires_at`、`updated_at` | 主键（`session_key`，`upstream`）。按上游分开存：WebSearch 子请求可能按模型去了别的上游（4.6），两边各绑各的 |

**接口：**

| 新名字 | 在哪 | 意思 |
|---|---|---|
| `store.SessionBinding` | `store` | `{SessionKey, Upstream, Account string; ExpiresAt, UpdatedAt time.Time}` |
| `Store.SessionBinding(ctx, key, upstream, now)`、`SaveSessionBinding`、`DeleteSessionBinding`、`DeleteExpiredBindings` | `store.Store` | 读（过期回 `ErrNotFound`）、写或续期、删、清过期的 |
| `store.Prefixes` | `store` | 前缀索引：`Lookup(ctx, scope, hashes) (sessionKey, matched int, err)`、`Record(ctx, scope, hashes, sessionKey, expires)` |
| `store/memprefixes` | 新包 | `Prefixes` 的内存实现 |

**一次请求怎么用：**

1. 会话键为空：不粘，照常挑号。
2. 第 1 次尝试前读绑定（主键查询，约 5 微秒，和读凭据同类，host.md 19.4）。没有绑定、是子代理时查父会话（5.6）。
3. 挑号时把绑定的号交给账号池：这个号在候选里（启用、没被本请求排除、没在冷却、并发没满），就排第一个，**不管它在哪个优先级**（5.1 第 3 条）。
4. 请求成功后：
   - 没有绑定，或这次改绑了（5.8）：写新绑定。
   - 用的就是绑定的号：离上次写超过 1 分钟才续期（每轮都写数据库没必要，1 分钟误差对 1 小时过期无所谓；CPA 每次命中都续期，因为它在内存里）。
5. 写绑定失败只记 Warn，不影响回复。
6. `app` 的后台每小时调一次 `DeleteExpiredBindings`。

**配置（`routing` 段，6.3）：**`session_affinity`（默认 `true`）、`session_ttl`（默认 `1h`）、`session_subagents`（默认 `true`）、`rebind_on`（默认 `quota`）。上游能覆盖（`upstreams[].routing`）。

### 5.8 改绑：`rebind_on`

照 CPA `config.example.yaml` 第 221 到 229 行和 `selector.go` 第 1456 到 1469 行。“自动换号总是开着的”：绑定的号不可用时这次一定换号（CPA `config.example.yaml` 第 203 行），三档只管**换号以后绑定跟不跟着走**，`never` 例外。

| 档 | 意思 | 例子 |
|---|---|---|
| `any`（CPA 默认） | 绑定的号这次出了任何算在号上的错，这次换号，绑定也改到新号 | cx01 回 503，这次用 cx02，会话改绑 cx02 |
| `quota`（推荐） | 额度和登录类错误改绑；临时错误只这一次换号，绑定不变 | cx01 回 503，这次用 cx02，下一轮还先试 cx01；cx01 回 429 额度用完，改绑 cx02 |
| `never` | 不换号也不改绑：同号重试或回错 | cx01 回 429，直接回给客户端；cx01 在冷却时回 429“绑定的号不可用” |

**什么算“额度和登录类”（`quota` 档改绑的）：**CPA 写死在代码里：401、402、403、404、429、模型不支持、Cloudflare 拦截、`invalid_grant`、余额不足（`selector.go` 第 1456 到 1469 行）。我们不写死状态码，按 ⑦ `error` 阶段的结论分（规则说了算，6.3）：

1. 结论里有 `cooldown`，原因是 `window_exhausted`、`rate_limited`、`auth`、`model_missing` 之一 → 额度和登录类，改绑。
2. 失败种类（`facts.kind`）是 `auth`、`credentials` → 改绑。
3. 其余（例如 `capacity` 冷却、不冷却的 503、`idle_timeout`、`incomplete_stream`）→ 临时错误，不改绑。
4. 规则可以显式写，盖过上面三条：新宿主操作 `rebind: true` 或 `rebind: false`（只在 `error` 阶段）。例子：只对 research 这个 key 的 503 也改绑。

```yaml
- name: research-503-rebind
  stage: error
  match: {key: research}
  when: 'resp.status == 503'
  do:
    - switch_account: true
    - rebind: true
```

`rebind` 已加进 rule-spec 8.4 的宿主操作表和附录 A 的 schema（11-20）。

**`never` 档的细节（照 CPA `selector.go` 第 1550 到 1565、1741 到 1746 行，`conductor_selection.go` 第 1872 到 1886 行）：**

- 绑定的号在冷却：回 429“会话绑定的号不可用，最早 X 恢复”（CPA 临时不可用回 503，别的回 429；我们统一按冷却原因：`capacity` 回 503，其余回 429）。
- 规则说 `switch_account`：当作 `return`。`retry_same` 照常（同号重试）。

### 5.9 换号时思考块怎么处理

| 路 | 做法 |
|---|---|
| 转换路（Claude Code → Codex） | 不变：签名里的账号标记和这次的号不同就丢掉这个思考块（记丢弃清单）；漏网的靠 error 规则删全部思考块重试 |
| 直接转发到 `claude` 格式上游（Anthropic、DeepSeek） | 新加：`retry_same` 的修正 `strip_thinking` 在直接转发时也要能用。入口格式包加 `StripThinking(doc.Body) doc.Body`，在原始请求体上删思考块。例子规则：上游回 400 且文字含 `signature`，`retry_same: {fixes: [strip_thinking]}`（照 sub2api `gateway_upstream_response.go` 第 165 到 200 行认签名错的写法） |
| 直接转发到 Responses 上游（Codex） | 同上：responses 格式包的 `StripThinking` 删 `reasoning` 输入项。`codex.400-encrypted-content` 两条路共用 |

**没核实：**同一个 Anthropic 组织下不同 key 的思考签名能不能互用。

### 5.10 和别的功能的关系

- 依赖第三节的 `Peek`：`RequestInfo` 加 `ParentSession`，直接转发时也要会话键。
- 挑号的总顺序见 6.4：绑定 → 优先级 → 用量 → 挑号方式 → 并发。
- 加权轮流时，粘性请求也消耗权重额度（6.5）。
- OpenAI 入口（第九节）的 responses 格式包要给 5.4 第二张表的候选。

### 5.11 测试和验收

**假服务：**

1. `store/storetest`：绑定的写、读、过期、续期、删号连带删、清过期；`Prefixes` 的契约测试（内存实现跑）。
2. `pool`：绑定的号在低优先级、高优先级的号空着，仍然用绑定的号；绑定的号在冷却时按三档各测一遍。
3. 前缀匹配：同一段对话逐轮加长，每轮认出同一个会话；中间分叉成新会话；压缩成摘要后保留 2 轮尾部认得出，只剩 1 轮认不出。数据照 CPA `selector_lcp_test.go` 的情形自己合成。
4. 首条消息哈希：第 1 轮绑定，第 2 轮（多了助手消息）接得上。
5. 子代理：带 `X-Claude-Code-Agent-Id` 的请求用父会话的号；`session_subagents: false` 时不用；子会话已有绑定时用自己的。
6. `app` 端到端：两个号，同一会话连发 4 轮都落在同一个号；第 2 轮 429 冷却后改绑；503 换号后下一轮回到原来的号（`quota` 档）；重启后绑定还在。

**真上游：**

| 步骤 | 向哪发 | 要用户给什么 |
|---|---|---|
| Claude Code 起一个子代理，看请求头里有没有 `X-Claude-Code-Agent-Id`，和父会话落在同一个号 | 只到 rosetta | 用户本机跑一次 |
| 两个 Codex 号，Claude Code 连跑 10 轮，回复用量里的缓存读（`cached_tokens`）从第 2 轮起不为 0 | `https://chatgpt.com/backend-api/codex/responses` | 第二个 Codex 号 |

### 5.12 风险和推断

1. **推断：**一个会话一直绑一个号，号的额度用得不均。用量平衡只影响新会话和改绑（6.6）。
2. **风险：**每个请求多一次数据库读。SQLite 约 5 微秒；PostgreSQL 一次网络往返，推断 0.2 到 0.5 毫秒（同机房）。
3. **风险：**首条消息哈希会把“开头一样的两段不同对话”认成同一个会话（例如同一个 key 下两次都只问“你好”）。CPA 同样有这个问题；只在没有任何会话标识时才用。
4. **推断：**前缀匹配的规范写法（每一轮怎么序列化）要排除每次都变的内容（计费头、时间戳）。先照 CPA，测出问题再加排除。

## 六、挑号、重试、冷却（照 CPA 的 routing）

本节 2026-11-20 按“CPA 的路由编排都要学”重写。CPA 的路由配置在 `config.example.yaml` 第 176 到 269 行；代码出处见各小节。

### 6.1 结论

1. **配置段 `routing`**（`rosetta.yaml` 顶层，上游能用 `upstreams[].routing` 覆盖）照 CPA 的 `routing` 段：挑号方式、粘性会话、重试轮次、冷却总开关。键名见 6.3。
2. **挑号方式三种**：`round-robin`（默认）、`weighted-round-robin`（每个号一个权重）、`fill-first`（先把一个号用到不能用）。照 CPA。
3. **挑号的先后**：绑定的号 → 最高优先级那一层 → 层里用量没到 `usage_high` 的 → 按挑号方式 → 占并发名额（6.4）。优先级照 CPA“数大的先挑”，默认 0（第十节第 3 问；sub2api 是数小的先挑）。
4. **重试轮次**照 CPA 的 `retry`：一轮把能用的号各试一次；还有号可试就再来一轮，两轮之间等最早结束的冷却，最多 `max_wait`。替掉现在的 `limits.max_attempts`、`limits.max_retry_wait`（6.8，第十节第 9 问）。
5. **冷却**：哪种错误冷却多久，照 CPA 的默认值写成 `error` 阶段的默认规则，不写死在代码里；全局、上游、账号三级能关掉冷却（6.9）。冷却已经存数据库（host.md 19.5）。
6. **状态**：会话绑定、前缀索引、权重额度、并发名额、冷却都经过 `store` 接口。CPA 全在进程内存里（“Credits are process-local”）；我们单进程用内存或 SQLite 实现，多副本换 PostgreSQL 实现（6.10）。
7. 启用、停用、优先级、权重、并发上限、代理用一个命令 `rosetta account set`（6.11）。TLS 指纹现在不做（6.12，第十节第 10 问）。

### 6.2 现在的代码

1. `pool.Pick` 按上游轮流挑，跳过排除的、冷却的（`pool/pool.go` 第 127 到 168 行）。不看优先级、权重、用量、并发。
2. 尝试循环：最多 `limits.max_attempts`（默认 4）次；号都试过了回最后一次真实错误；号都在冷却回 429（`pipeline/call.go` 的 `loop`、`pick`，host.md 5.5）。不等冷却结束。
3. 冷却由 `error` 规则的 `cooldown` 操作定（host.md 5.4），只有 Codex 的 13 条例子规则；没有 5xx、403、404 的通用规则（host.md 第十二节第 29 条当时不加）。
4. `accounts` 表有 `enabled` 列，`store.Roster` 只装启用的号；没有改它的命令（host.md 19.10 第 1 条）。

### 6.3 配置和规则的分工

照 docs/rule-spec.md：**规则**管“报文怎么改”和“这次失败怎么办”（`error` 阶段的决定）；**配置**管全局的默认值和挑号的算法（规则写不出来的）；**账号的列**管每个号自己的数。CPA 的每一项落在哪：

| CPA 的键（`config.example.yaml` 行号） | rosetta | 类别 |
|---|---|---|
| `routing.strategy`（178） | `routing.strategy` | 配置 |
| 每个号的 `weight`（179 到 194；按号写在凭据 JSON 或 api-keys 里，691、694 行） | 账号列 `weight` | 账号 |
| 每个号的 `priority`（649，“数大的优先”） | 账号列 `priority` | 账号 |
| `session-affinity`（207） | `routing.session_affinity` | 配置 |
| `session-affinity-ttl`（209） | `routing.session_ttl` | 配置 |
| `session-affinity-subagents`（218） | `routing.session_subagents` | 配置 |
| `session-affinity-rebind-on`（229） | `routing.rebind_on`；单条规则用宿主操作 `rebind` 覆盖（5.8） | 配置 + 规则 |
| `force-model-prefix`（232） | 不做：我们没有“模型前缀”这个概念 | — |
| `retry.request-retry`（245） | `routing.retry.rounds`；账号列 `retry_rounds` 覆盖 | 配置 + 账号 |
| `retry.max-retry-credentials`（251） | `routing.retry.max_accounts` | 配置 |
| `retry.max-retry-interval`（256） | `routing.retry.max_wait`（也管 `retry_same` 的等待，替掉 `limits.max_retry_wait`） | 配置 |
| 哪些状态码进下一轮（240 行：403、408、429、500、502、503、504） | 规则：`error` 规则的结论是 `switch_account` 的失败才进下一轮；默认规则覆盖这几个状态码 | 规则 |
| `cooldown.disable-cooling`（261；每个号、每个 provider 能覆盖） | `routing.cooldown: false`；上游 `upstreams[].routing.cooldown`；账号列 `cooling` | 配置 + 账号 |
| `cooldown.save-cooldown-status`（265） | 不要这个键：冷却一直存数据库 | — |
| `cooldown.transient-error-cooldown-seconds`（269，默认 60 秒） | 默认规则 `default.transient` 里的 `for: 60s`；要按上游、按号改，写上游层、账号层的规则（rule-spec 5.2 的层） | 规则 |
| 每个 key 的 `request-scoped-errors`（653 到 660：按状态码和文字定 `stop`、`continue`、带不带冷却） | 就是 `error` 规则：`stop` = `return`，`continue` = `switch_account`，`-and-cooldown` = 加 `cooldown` | 规则 |
| `quota-exceeded.switch-project`（1450 到 1457，旧写法） | 不做：CPA 自己也标成旧的 | — |

**`routing` 段的全部键：**

```yaml
routing:
  strategy: round-robin        # round-robin | weighted-round-robin | fill-first
  usage_high: 90               # 任一额度窗口用量到这个百分比，排到同一层的最后；0 表示不看用量（6.6）
  wait: 30s                    # 并发名额全满时最多等多久（6.7）
  session_affinity: true       # 第五节
  session_ttl: 1h
  session_subagents: true
  rebind_on: quota             # any | quota | never
  retry:
    rounds: 3                  # 第一轮之后再来几轮；0 = 只有一轮
    max_accounts: 0            # 每轮最多试几个号；0 = 不限
    max_wait: 30s              # 一个请求全部等待（并发排队、两轮之间、retry_same）加起来的上限；0 = 不等
  cooldown: true               # false = 不冷却：规则里的 cooldown 只记日志
```

`upstreams[].routing` 能写同样的键（`session_*` 除外：会话是跨上游的），写了的盖全局的。热加载。

**一个请求的等待总量：**并发排队（`wait`）、两轮之间的等待、`retry_same` 的等待，加起来不超过 `retry.max_wait`；每一次等待都跟着请求的 context，客户端断开就停、马上放掉并发名额。理由：不设总量时，`wait: 30s` 加上 3 轮各等 30 秒，一个请求能在网关里卡 2 分钟以上，超过客户端的超时。

**删掉的旧键：**`limits.max_attempts`（被 `retry.rounds` × 号数替掉）、`limits.max_retry_wait`（改名 `retry.max_wait`）。本文前几版写的 `sticky.ttl`、`pick.*` 也不要了，并进 `routing`。不留旧写法：配置里还写着就加载失败，报错写清改成什么（照 host.md 11 节 `keys`、`accounts` 搬走时的做法）。

**账号的列（下一版迁移）：**

| 列 | 类型 | 默认 | 意思 |
|---|---|---|---|
| `priority` | `INTEGER` | 0 | 数大的先挑（照 CPA） |
| `weight` | `INTEGER` | 1 | 加权轮流的权重；0 或负数在 `weighted-round-robin` 时不挑；最大 1,000,000（照 CPA `internal/credentialweight/weight.go` 第 13 到 30 行） |
| `max_concurrency` | `INTEGER` | 0 | 并发上限；0 不限（6.7） |
| `retry_rounds` | `INTEGER`，可空 | 空 | 这个号最多参加到第几轮；空 = 跟上游、全局 |
| `cooling` | `INTEGER`，可空 | 空 | 0 = 这个号不冷却，1 = 冷却；空 = 跟上游、全局 |
| `proxy` | `TEXT` | 空串 | 第八节 |

### 6.4 挑号的总顺序

一次尝试挑号（新文件 `pool/order.go`，不含格式名；`pool.Pick` 改成 `pool.Order`，返回排好的列表，由 pipeline 逐个占并发名额）：

1. **候选：**本上游启用的号，去掉本请求排除的、在冷却的（`auth` 原因的冷却先查凭据，现有的 `SetProbe`）、本轮不该参加的（`retry_rounds` 小于当前轮，6.8）。`weighted-round-robin` 时再去掉权重不大于 0 的。
2. **绑定的号：**在候选里就排第一，不看优先级（5.7）。
3. **优先级：**只留候选里优先级最高的那一层（CPA `selector.go` 第 1024 到 1034 行）。这一层的号都占不到并发名额时，才看下一层。
4. **用量：**层里任一窗口用量 ≥ `usage_high` 的放到后面（6.6）。
5. **挑号方式：**按 `strategy` 排（6.5）。
6. **并发：**按排好的顺序逐个占名额（6.7）；全满就等，最多 `wait`。

例子：codex 上游有 cx01（优先级 10，每周用量 95%）、cx02（优先级 10，40%）、cx03（优先级 0）。新会话的顺序是 cx02 → cx01 → cx03。已绑在 cx03 上的会话继续用 cx03，即使 cx02 空着。

### 6.5 挑号方式

**照 CPA：**

| 方式 | CPA 的做法 | 出处 |
|---|---|---|
| `round-robin` | 记住上一次挑的号，下一次挑编号比它大的下一个（按身份，不按下标；号增减时不乱跳）。记录满 4096 条清空 | `sdk/cliproxy/auth/selector.go` 第 1074 到 1112 行；设计说明第 31 到 34 行 |
| `fill-first` | 总是挑最高优先级层里编号最小的那个，直到它冷却、不可用 | 同文件第 1233 到 1243 行 |
| `weighted-round-robin` | 平滑加权轮流（nginx 那种）：每个号的分数 = 当前额度 + 进行中的预留 + 权重，分数最高的赢；结算时每个号加自己的权重，赢的减全体权重之和 | `selector_weighted.go` 第 399 到 417、833 到 886 行 |
| 额度上限 | 结算后的额度截在 ±32 × 全体权重之和 | 同文件第 848、895 到 921 行 |
| 粘性请求也扣额度 | 绑定的号照用，但也记一次“赢”；整笔扣不下（会超上限）就不扣，新会话照常攒额度，免得饿死 | 同文件第 421 到 425、853 到 870 行；`config.example.yaml` 第 181、182、189、190 行 |
| 池的范围 | 按（上游、模型、成员集合）分池；不同优先级层、重试子集各算各的额度 | 同文件第 105 到 112、364 行 |
| 改权重 | 这个池的额度清零 | 同文件第 279 到 301 行 |
| 按用量排序 | 没有 | 代理只看优先级、编号、额度；冷却只是把号滤掉（`selector.go` 第 1255 到 1376 行） |

**rosetta 的做法：**

1. `round-robin`、`fill-first` 照 CPA。`fill-first` 的先后按加号的先后（`store.Roster` 的顺序），不按编号排：先加的先用，好懂。轮流的位置（上一次挑的号）放内存，不经过 `store`：理由见 6.10。
2. `weighted-round-robin` 照 CPA 的算法和上限。池的键：（上游，优先级，成员集合的摘要）。不带模型：我们的账号按上游分。
3. 额度经过新接口 `store.Credits`（6.10），因为它是要跨请求共享的状态（host.md 19.11）。

| 新名字 | 意思 |
|---|---|
| `store.Credits` | `Pick(ctx, pool string, members []Weighted, prefer string) (winner string, err)`：在一个原子操作里算分、挑号（`prefer` 是绑定的号，照扣但不改挑中的号）、预留；`Settle(ctx, pool, winner string, ok bool)`：这次尝试结束时结算 |
| `store.Weighted` | `{Account string; Weight int}` |
| `store/memcredits` | 内存实现 |

### 6.6 优先级和按用量平衡

**优先级：**照 CPA，数大的先挑，默认 0。sub2api 相反（数小的先挑，默认 50，`ent/schema/account.go` 第 105 到 108 行），设计稿 `features-v1.md` 8.4 记过两家相反。第十节第 3 问。

**按用量平衡：**CPA 没有。sub2api 有（阈值暂停、额度余量打分），默认都关着（`internal/service/account_scheduling_threshold_eval.go` 第 33 到 77 行，`setting_update.go` 第 565 到 570 行；`openai_account_scheduler.go` 第 994 到 1039 行，权重 `internal/config/config.go` 第 2546 到 2555 行）。我们只做一条（第十节第 6 问）：

- 同一层里，任一额度窗口用量 ≥ `usage_high`（默认 90%）的号排到后面；不暂停，快满的号还能用，只是少用。
- 挑号方式只在“没到阈值的”里先排，再在“到了的”里排。`weighted-round-robin` 时两组各是一个额度池。
- 粘性的号不因用量高而改绑（照 sub2api：粘性的号在软上限区间照样用，`gateway_scheduling.go` 第 524 到 622 行）。号真用完了会回 429，进冷却，那时按 `rebind_on` 改绑。

本文前一版的 `order: soonest_reset`（先用先重置的号）删了：CPA 没有，sub2api 默认关，概念少。

**用量从哪读：**`usage` 表（3.7 改过以后带 `name`）。加一个能随时丢掉、重读就能恢复的内存副本（合 19.11）：`store.UsageLoader`，每 5 秒最多读一次表。`seen_at` 超过 8 小时、或 `reset_at` 已经过去的窗口按 0% 算（照 sub2api `openai_account_scheduler.go` 第 38 到 41 行）。

### 6.7 并发上限

**照谁的做法（sub2api）：**

| 做什么 | 出处 |
|---|---|
| 每个号默认并发 3；0 或负数表示不限 | `ent/schema/account.go` 第 100、101 行；`concurrency_service.go` 第 343 到 349 行 |
| Redis 有序集合 `concurrency:account:{id}`，成员是请求编号，分数是时刻；占名额的 Lua 先删过期的，再看人数，没满才加 | `internal/repository/concurrency_cache.go` 第 28 到 44、71 到 106 行 |
| 释放：删成员，后台 5 秒超时 | 同文件第 645 到 653 行；`concurrency_service.go` 第 362 到 369 行 |
| 进程崩溃留下的名额 30 分钟过期；另有每 30 秒的清理和启动时清理 | `config.go` 第 2601、2618 行；`concurrency_cache.go` 第 336 到 357 行 |
| 满了排队：粘性的号最多 3 人等，其余最多 100 人等 30 秒；轮询从 100 毫秒起乘 1.5，最多 2 秒 | `config.go` 第 2608 到 2611 行；`handler/gateway_helper.go` 第 125 到 130 行 |
| 每分钟请求数：键 `rpm:{id}:{分钟}`，过期 120 秒；只给 Anthropic 订阅号用 | `internal/repository/rpm_cache.go` 第 18 到 35、72 到 89 行；`gateway_scheduling.go` 第 1431 到 1462 行 |
| 没有内存实现：缓存不在时一律放行 | `gateway_scheduling.go` 第 1193 到 1197 行 |

**设计：**

```go
// store/slots.go：并发名额，几个副本共用时要放在同一个地方
type Slots interface {
	Acquire(ctx context.Context, account, requestID string, max int, ttl time.Duration) (bool, error) // max 为 0 时直接成功
	Release(ctx context.Context, account, requestID string) error
	InUse(ctx context.Context, accounts []string) (map[string]int, error)                              // /status 用
}
```

| 实现 | 什么时候用 | 做法 |
|---|---|---|
| `store/memslots`（新） | SQLite（单进程） | 一个 map 加锁；进程退出名额全没，不用过期 |
| PostgreSQL 实现（以后，和 19.11 的两件一起做） | 多副本 | 一张表（账号、请求编号、过期时刻），一个事务里“删过期的 → 数人数 → 没满就插”；行锁锁住这个号 |

不放进 `store.Store`：理由是 SQLite 实现每个请求要写两次文件，没必要；接口分开，部署时按数据库选实现。

**名额什么时候占、什么时候放：**每次尝试，`pool.Order` 排好以后逐个 `Acquire`；这次尝试结束（流写完、失败、客户端断开）就 `Release`。名额过期时间 30 分钟（照 sub2api），只对 PostgreSQL 实现有用。

**默认值：**`limits.max_concurrency` 默认 10（用户 11-25 定）；写 0 表示不限。第十节第 8 问。

**粘性和并发：**绑定的号满了，这次用别的号，绑定不删（照 sub2api 的“粘性逃逸”，`openai_account_scheduler.go` 第 566 到 575 行）。不为绑定的号单独排队：概念少。

**每分钟请求数上限：**先不做。理由：sub2api 只给 Anthropic 订阅号用，我们现在没有这种上游。要做的话照 `rpm_cache.go`，接口同 `Slots`。

### 6.8 重试轮次

**照 CPA：**

| 做什么 | 出处 |
|---|---|
| 一轮里不断挑没试过的号，到 `max-retry-credentials` 个或挑不到为止 | `sdk/cliproxy/auth/conductor_execution.go` 第 293 到 379、902 到 1120 行（第 921 行是上限） |
| 第 r 轮只收 `request-retry` ≥ r 的号（每个号、每个 provider 能覆盖；负数表示跟全局） | `conductor_selection.go` 第 1526 到 1545 行；`types.go` 第 849 到 871 行 |
| 什么错误能进下一轮：403、408、429、500、502、503、504，或临时的传输错误；**不含** 520 到 526 | `conductor_selection.go` 第 1951 到 1971 行 |
| 进下一轮前等：能用的号里最早结束的冷却；刚因 429 失败的号至少等 10 秒；要等的比 `max-retry-interval` 长（或它 ≤ 0）就不再试 | 同文件第 1650 到 1746、1892 到 1894 行；`conductor_refresh.go` 第 41 行 |
| 等待加抖动：最多 min(等待 / 4, 2 秒) | 同文件第 1973 到 1999 行 |
| 401 先刷新令牌，同号再试一次 | `conductor_execution.go` 第 1031 到 1049 行 |
| 代码里没有默认值：不写 `request-retry`、`max-retry-interval` 时都是 0；例子配置写的是 3 和 30 | `internal/config/config.go` 第 114 到 125 行；`conductor_lifecycle.go` 第 18 到 34 行 |

**rosetta 的做法：**

1. **一轮** = 按 6.4 排好的顺序，把本轮能参加的号各试一次（最多 `max_accounts` 个）。每次失败照旧跑 ⑦ `error`，按结论冷却、换号、同号重试、回错（host.md 5.4，不变）。
2. **一轮完了**（号都试过了，或都在冷却）：
   - 最后一次失败的结论是 `return`：回错，不再来。
   - 结论是 `switch_account`，而且还有轮次（当前轮 < `rounds`）：清空本请求的排除表，进下一轮。下一轮只收 `retry_rounds`（空就跟上游、全局）≥ 新轮次的号。
   - 进下一轮前，如果候选全在冷却，等最早结束的那个；刚回 429 的号至少等 10 秒；再加最多 min(等待 / 4, 2 秒) 的抖动。要等的超过这个请求剩下的 `max_wait`（6.3 的等待总量）就不等，回最后一次真实错误（没有真实错误回 429“账号都在冷却”，现有文字）。
3. **哪些错误进下一轮由规则定**，不写死状态码：规则说 `switch_account` 的就进。CPA 那张表（403、408、429、5xx）由默认规则覆盖（6.9 的表）。理由：rule-spec 定了“这次失败怎么办”是规则的事。
4. `retry_same`（同号重试）在一轮里面，不算换号，不占轮次；它的等待也从同一个 `max_wait` 总量里扣。
5. 写过内容以后不再重试（host.md 5.5 第 2 条，不变）。
6. 客户端断开：停（不变）。

**和现在的差别：**

| 现在 | 以后 |
|---|---|
| `limits.max_attempts: 4`，总共最多发 4 次 | 没有总次数；`rounds` × 号数决定，`max_accounts` 能限每轮的号数 |
| 号都在冷却：马上回 429 | 等最早的冷却结束，最多 `max_wait`（默认 30 秒）再试 |
| `limits.max_retry_wait` | 改名 `routing.retry.max_wait`，也管轮间等待 |

**例子：**cx01、cx02 两个号，`rounds: 3`。10:00:07 cx01 回 503（规则：换号，冷却 60 秒），cx02 也回 503。第 0 轮完了。两个号都冷却到 10:01:07 前后，要等约 60 秒，超过 `max_wait: 30s`，不等，回 503。如果规则只冷却 10 秒，就等 10 秒再来第 1 轮。

**风险：**Claude Code 等一个请求最多多久，没核实；`max_wait` 加上上游本身的耗时可能让它超时重发。

### 6.9 冷却

**照 CPA 的默认值（CPA 写在代码里，我们写成默认规则）：**

| 错误 | CPA 怎么冷却 | 出处 | rosetta 的默认规则 |
|---|---|---|---|
| 408、500、502、503、504、520 到 526 | 60 秒；回复有 `Retry-After` 就用它；`transient-error-cooldown-seconds` 能改，-1 不冷却 | `conductor_cooldown.go` 第 123 到 138、1968 到 1970 行；`conductor_refresh.go` 第 42 行 | `default.transient`：冷却 60 秒（`reason: capacity`；回复有 `Retry-After` 时 `seconds` 读它，没有就用 `for: 60s`），换号 |
| 429，带 `Retry-After` | 用它，至少 10 秒 | `conductor_cooldown.go` 第 1837 到 1842 行 | `default.429-hinted`：`until` 读头，`min: 10s`，换号 |
| 429，没带 | 退避：1 秒 × 2 的 n 次方，最多 30 分钟；窗口还没过就沿用，不加级 | 同文件第 4460 到 4487 行；`conductor_refresh.go` 第 38、39 行 | `default.429-backoff`：`cooldown: {reason: rate_limited, backoff: {base: 1s, max: 30m}}`，换号（`backoff` 是新写法，见下） |
| 401 | 先刷新令牌；再失败冷却 30 分钟 | 同文件第 1574、1804 到 1810、4287 到 4318 行 | 现有的 `codex.401`（刷新后同号重试）+ `auth-broken`（8 天）；api key 上游：`default.401`，30 分钟、换号 |
| 402、403 | 30 分钟；违反服务条款的 402、403 永久停用 | 同上，第 4295 到 4309 行 | `default.403`：30 分钟（`reason: auth`），换号。不自动永久停用：停用由人用 `account set --enabled false` 做 |
| 404、模型不支持 | 12 小时，只冷却这个模型 | 同文件第 1743 到 1751、1811 到 1819 行 | `default.404`：`cooldown: {reason: model_missing, for: 12h, scope: model}`，换号 |
| `invalid_grant`、余额不足 | 30 分钟 | 同文件第 1767 到 1773 行 | `default.balance`：30 分钟，`reason: auth` |
| Cloudflare 拦截 | 退避，至少 10 秒 | 同文件第 3851 到 3864 行 | `default.cloudflare`：回复头有 `cf-mitigated`，退避（`min: 10s`），换号；日志写清原因（6.12） |

默认规则放在例子配置的 `rules/80-default-error.yaml`（新文件），写在全局层；Codex 自己的 13 条照旧在 `90-error.yaml`、上游层（`match: {upstream: codex}`）。rule-spec 5.2 第 3 条：`error` 阶段从窄到宽找，所以上游层、账号层的规则先于全局默认规则。**要按上游、按号改冷却时长，就写上游层、账号层的规则**，不加配置键。例子：cx03 的临时错误只冷却 10 秒：

```yaml
- name: cx03.transient-short
  stage: error
  match: {account: cx03}
  when: 'resp.status in [408, 500, 502, 503, 504] || (resp.status >= 520 && resp.status <= 526)'
  do:
    - cooldown: {reason: capacity, for: 10s}
    - switch_account: true
```

**`cooldown` 操作加两个写法**（已加进 rule-spec 8.4 和附录 A，11-20；`reason: model_missing` 是新加的冷却原因，`pool.Reason` 要加这一个）：

| 写法 | 意思 | 例子 |
|---|---|---|
| `backoff: {base, max}` | 没有别的时刻可用时，按“同一个号连续冷却的次数”退避：base × 2^次数，不超过 max。次数存在冷却表（`level` 列）；冷却到期后这个号下一次成功就清零。只在读到的 `level` 大于 0 时才写库清零，平常的成功请求不多写一次库 | 第 1 次 1 秒，第 2 次 2 秒……最多 30 分钟 |
| `scope: model` | 只冷却这个号的这个模型（`facts.model`），别的模型照常能挑 | cx01 对 `gpt-6.2-sol` 回 404，cx01 发别的模型照常 |

冷却表改主键：（`account`，`model`），账号级冷却的 `model` 写空串；加 `level` 列（下一版迁移）。`pool` 挑号时按（号，本次模型）查。

**冷却总开关：**`routing.cooldown`（全局）→ `upstreams[].routing.cooldown`（上游）→ 账号列 `cooling`（号），窄的说了算（照 CPA `conductor_cooldown.go` 第 58 到 75 行：号 → provider → 全局）。关掉时，规则里的 `cooldown` 只记一条 Info 日志“冷却已关，没冷却”，换号、重试照旧。用途：只有一个号时，冷却只会让请求白等。

**持久化：**已经存数据库（host.md 19.5），重启读回。CPA 默认只在内存，开 `save-cooldown-status` 才写 `.cds` 文件（`sdk/cliproxy/auth/cooldown_state.go` 第 93 到 111 行）。我们不加这个开关。

### 6.10 状态放哪，多副本怎么办

照 host.md 19.11：要在请求之间共享的状态一律经过 `store` 接口。CPA 全放进程内存（`selector.go` 第 35 到 52 行、`session_cache.go` 第 31 行、`lcp.go` 第 688 行），多个 CPA 进程各管各的，只有它的 Home 模式由中心管冷却（`conductor_cooldown.go` 第 59 到 61 行）。

| 状态 | 接口 | 单进程（SQLite） | 多副本（PostgreSQL） |
|---|---|---|---|
| 会话绑定 | `store.Store` 的 4 个方法（5.7） | SQLite 表 `session_bindings` | 同一张表，PostgreSQL 实现 |
| 前缀索引 | `store.Prefixes`（5.7） | 内存实现 `store/memprefixes` | PostgreSQL 表，一次查询带全部候选哈希 |
| 权重额度 | `store.Credits`（6.5） | 内存实现 `store/memcredits` | 一张表（池、账号、额度、预留），一个事务里锁住这个池的行、算分、写回；第十节第 7 问 |
| 并发名额 | `store.Slots`（6.7） | 内存实现 `store/memslots` | 一张表（账号、请求编号、过期时刻），一个事务里删过期的、数人数、没满就插 |
| 冷却 | `store.Store`（已有） | SQLite 表 + 内存副本 | 挑号时读共享的冷却（19.11 已列的两件之一） |
| 刷新令牌 | 执行器 | 进程内 singleflight | 锁凭据行（19.11 已列） |
| 轮流位置（上一次挑的号） | 不经过 `store` | 内存 | 各副本各记各的 |
| 用量 | `store.UsageLoader`（6.6） | 每 5 秒读一次表 | 同上 |

**轮流位置为什么不经过 `store`：**它丢了、各副本不一样，结果只是“轮得没那么整齐”，不会挑错号、不会超限。照 19.11 的说法，它属于“可以随时丢掉、重读就能恢复的副本”。权重额度不同：几个副本各算各的，比例会偏（推断：N 个副本、请求随机分到副本时，长期比例仍接近权重，短期偏差变大），所以经过接口，由部署决定用哪种实现。

**为什么内存实现可以：**单进程时“共享”就是本进程内共享；接口在，换 PostgreSQL 时只加实现，不改 `pool`、`pipeline`。SQLite 也能实现这几个接口，但每个请求要多写几次文件，没必要。`app` 按配置的 `database` 选实现：SQLite → 内存实现，PostgreSQL → PostgreSQL 实现。

**多副本要先做的（不在本文分批里）：**PostgreSQL 的 `store.Store` 实现，加上上表“多副本”一列的 5 个实现。和 19.11 的两件一起做。

### 6.11 启用、停用和改账号：放在一处

**命令：**

```
rosetta account set <配置目录> cx02 --enabled false            # 停用
rosetta account set <配置目录> cx02 --enabled true             # 启用
rosetta account set <配置目录> cx02 --priority 10                 # 数大的先挑
rosetta account set <配置目录> cx02 --weight 5
rosetta account set <配置目录> cx02 --retry-rounds 0              # 只参加第一轮；写 inherit 跟上游、全局
rosetta account set <配置目录> cx02 --cooling off                 # on | off | inherit
rosetta account set <配置目录> cx02 --max-concurrency 3
rosetta account set <配置目录> cx02 --proxy socks5://10.10.3.7:1080   # 第八节
```

一次可以写几个选项。不另设 `disable`、`enable` 两个命令：一个 `set` 管全部可改的项，概念少。第十节第 4 问。

**放在一处：**

| 新名字 | 在哪 | 意思 |
|---|---|---|
| `store.AccountUpdate` | `store/manage.go`（另一个会话已经建了这个文件，命令行和管理网页 `admin` 共用；写本文时还没提交） | `{Enabled *bool; Priority *int; Weight *int; MaxConcurrency *int; RetryRounds **int; Cooling **bool; Proxy *string}`（`**` 表示能改成“空 = 跟上游”），`nil` 表示不改 |
| `store.UpdateAccount(ctx, st, id, AccountUpdate) error` | 同上 | 检查（优先级 -1000 到 1000、权重 0 到 1,000,000、并发和轮次不小于 0、代理地址的写法）后写数据库。命令行和以后的管理网页都调它 |
| 删号、加号 | 同上 | 照那个文件已有的做法放在一起；要查执行器的固定头等配置知识的检查留在 `app` |
| `Store.SetAccount(ctx, id, AccountUpdate) error` | `store.Store`（接口方法，各实现写） | 一个事务里改 `accounts` 的列，修订号加一；`store.UpdateAccount` 检查完调它 |

**停用以后：**修订号加一，服务下一个请求重读账号表，停用的号不在 `Roster` 里，挑不到；绑定在它上面的会话下一轮改绑（5.8）。正在进行的请求不受影响。

**`rosetta account list`** 加几列：优先级、权重、并发上限、轮次、冷却开关、代理（密码打码）。

### 6.12 TLS 指纹：评估

**两家做了什么：**

| 家 | 做法 | 对哪些上游 | 为什么（出处） |
|---|---|---|---|
| sub2api | utls 手写 ClientHello，默认档案照 Claude Code（Node.js 24）抓的；强制 HTTP/1.1 | 只对 Anthropic 订阅号（OAuth），而且每个号要单独打开，默认关；OpenAI、Codex 不做 | 配置注释：模拟 Claude CLI 的握手，“避免被识别为非官方客户端”（`internal/config/config.go` 第 1504、1505 行）；代码 `internal/pkg/tlsfingerprint/dialer.go` 第 55 到 58、272 到 279 行；开关 `internal/service/account.go` 第 2480 到 2497 行 |
| sub2api | 查 ChatGPT 账号信息的客户端用 `req` 库模拟 Firefox | `chatgpt.com` 的几个管理接口（不是对话） | 提交 9eb120dd4：模拟 Chrome 时 Cloudflare 回 403 `cf-mitigated=challenge`（`internal/repository/req_client_pool.go` 第 52 到 58 行） |
| CPA | utls，一直开，没有开关 | `api.anthropic.com` 用照 Claude Code 2.1.220 抓的 ClientHello、HTTP/1.1；`chatgpt.com` 用 `HelloChrome_Auto` | `internal/runtime/executor/helps/utls_client.go` 第 469 到 477、479 到 559 行；提交 249f9691：Go 标准库的 JA3 和真 Claude Code 不一样，会被 Cloudflare 认出来 |

**评估：**

1. 我们现在的上游：
   - Codex：18.1 用 Go 标准库的 TLS 实测通过。真的 Codex 命令行是 Rust 写的，推断它的 TLS 也不是 Chrome 的样子；CPA 给 `chatgpt.com` 套 Chrome 指纹，和 `codex_cli_rs` 的 User-Agent 反而对不上（推断，没核实真 Codex 命令行的 JA3）。
   - api key 上游（Anthropic、DeepSeek）：官方开放接口，按 key 计费。两家都不给 api key 账号套指纹。
2. 所以现在做没有收益，只有代价。
3. 以后什么时候要做：接 Anthropic 订阅号（OAuth）时；或者 Codex 开始回 Cloudflare 的 403 `cf-mitigated: challenge`。

**以后要做时的做法（不在本次分批里）：**

1. 加依赖 `github.com/refraction-networking/utls`（两家都用 1.8.2）。
2. 配置 `upstreams[].tls_profile`，取值是内置档案名，例如 `claude-code-node`、`chrome`；不写就是 Go 标准库。档案放在执行器旁边（格式知识不进内核）。
3. `executor.Clients`（8.4）的缓存键加上档案名。
4. 代价：
   - 自定义 ClientHello 只能走 HTTP/1.1（两家都关了 HTTP/2），一个连接同时只跑一个请求。
   - `https` 代理（到代理那一段也是 TLS）不能套指纹，sub2api 遇到这种就退回不套（`internal/repository/http_upstream.go` 第 1473 到 1476 行）。
   - 真客户端升级后指纹会变，要跟着重新抓。

**现在先做一件小事：**例子 error 规则加一条：回复头有 `cf-mitigated` 时冷却 10 分钟、换号，并在日志里写清原因。这样真被 Cloudflare 拦了能马上看出来（规则，不改代码）。

### 6.13 测试和验收

**假服务：**

1. `pool/order.go`：
   - 优先级：数大的那层先；那层的号都占不到名额才看下一层。
   - 绑定的号在低优先级层，照样排第一。
   - 用量：到 `usage_high` 的排后；用量过期按 0% 算。
   - `round-robin`：按“上一次挑的号的下一个”，删掉一个号后不乱跳。
   - `fill-first`：一直挑第一个，冷却后挑第二个。
   - `weighted-round-robin`：权重 5、2、1 时，挑 8000 次的比例在 5:2:1 的 ±1% 以内；权重 0 的不挑；粘性请求扣额度但不改挑中的号；额度不超过 ±32 × 权重和；改权重后额度清零。算法的测试情形照 CPA `selector_weighted_pool_test.go`、`selector_weighted_affinity_test.go` 自己写。
2. `store/memcredits`、`store/memslots`：100 个 goroutine 并发，不超额、不丢预留（`go test -race`）。接口契约测试放 `store/storetest`，以后 PostgreSQL 实现跑同一套。
3. 重试轮次（`pipeline`）：
   - 两个号都回 503，规则冷却 10 秒：等约 10 秒进第 1 轮，成功。
   - 冷却 60 秒、`max_wait: 30s`：不等，回 503。
   - 规则说 `return` 的错误不进下一轮。
   - `retry_rounds: 0` 的号只在第 0 轮。
   - `max_accounts: 1`：每轮只试 1 个号。
4. 冷却：默认规则逐条有内嵌样例；`backoff` 连续 3 次是 1、2、4 秒，成功后清零；`scope: model` 只挡这个模型；`routing.cooldown: false` 和账号列 `cooling: 0` 时不冷却但照样换号。
5. 配置：还写着 `limits.max_attempts`、`limits.max_retry_wait` 时加载失败，报错写清改成什么。
6. `app` 端到端：两个号 `max_concurrency: 1`，同时发 2 个请求各落一个号，第 3 个等到前面一个结束；超过 `routing.wait` 回 429。`account set` 停用、改优先级、改权重，不重启就生效。

**真上游：**不需要。挑号、重试、冷却只在 rosetta 里。默认规则里 Codex 以外的状态码，等接上 api key 上游后看真实回复再调。

### 6.14 风险和推断

1. **推断：**用量数据来自上一次回复的头，可能晚几分钟。快满的号可能多用几次，最后靠 429 和冷却兜底。
2. **风险：**内存实现的额度、名额在多副本时不准。多副本前必须换 PostgreSQL 实现（19.11 的过渡做法是先跑 1 个副本）。
3. **风险：**优先级的方向和 sub2api 相反、和 CPA 相同。文档、命令帮助、`account list` 的表头都写清“数大的先挑”。
4. **风险：**删 `limits.max_attempts` 以后，`rounds: 3` 加 10 个号最多发 40 次。`max_accounts` 能限；默认规则里不进下一轮的错误（400 等）直接回。
5. **已改：**`backoff`、`scope: model`、`rebind` 三处已写进 rule-spec 8.4 和附录 A（11-20）。
6. **推断：**CPA 的 520 到 526 冷却但不进下一轮（`conductor_selection.go` 第 1951 到 1971 行），我们的默认规则对它们“冷却 + 换号”，所以会进下一轮。差别小，先这样。

## 七、功能 4：`count_tokens` 和 `/v1/models`

### 7.1 结论

1. `POST /v1/messages/count_tokens`：默认在本地估算（推荐用 o200k 分词表数，照 CPA），回 `{"input_tokens": N}`；上游配置写了 `count_tokens: upstream` 的（Anthropic 官方）转发给上游。第十节第 12 问。
2. `GET /v1/models`：两个入口共用这一个地址。请求带 `anthropic-version` 头、或 `User-Agent` 以 `claude-cli` 开头，回 Anthropic 格式；否则回 OpenAI 格式（照 CPA）。清单是各上游能接的模型名。

### 7.2 Claude Code 什么时候调（查官方文档）

| 接口 | Claude Code 的行为 | 出处 |
|---|---|---|
| `count_tokens` | 可选。网关没有时 Claude Code 不报错，改按字符数估上下文用量；`/context` 显示近似值 | https://code.claude.com/docs/en/llm-gateway-protocol.md 的 “Token counting” 一行 |
| `count_tokens` 回退的旧做法 | 旧版本回退时用 `claude-haiku-4-5-20251001` 发一个推理请求；每个工具定义算一次，一个 MCP 服务约 9 次 404 | https://github.com/anthropics/claude-code/issues/25857（2026-02） |
| `/v1/models` | 只有设了 `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1` 才调；启动时 `GET /v1/models?limit=1000`，3 秒超时；只读 `data[].id`、`display_name`、`description`；**只保留 `id` 里含 `claude` 或 `anthropic` 的**；失败就用缓存或内置清单 | 同上，“Model discovery” 一节 |
| 推理请求的路径 | `POST /v1/messages?beta=true` | 同上。现有路由 `POST /v1/messages` 已经接得住带查询串的请求 |

**没核实：**自动压缩、MCP 工具计数现在还用不用 `count_tokens`。文档只点名了 `/context`。

推论：

1. `count_tokens` 回 404 也能用。但旧版本会对每个工具发一次推理请求（上面的 issue），每次都花上游额度。所以要实现。
2. `/v1/models` 对 Claude Code 用处很小：它会滤掉 `gpt-6.1-sol` 这类名字。主要给 pi、Codex 命令行这类 OpenAI 入口的客户端用；接 Anthropic 官方 key 时，Claude Code 能看到真的 `claude-*` 模型。

### 7.3 现在的代码

1. `server/server.go` 只有 `POST /v1/messages` 一条入口路由，加 `/healthz`、`/status`、`/sync`。
2. 模型清单在 `catalog`：`Listed(上游, 模型)` 查有没有；各号的清单存在 `account_models` 表。
3. 模型名映射写在 ① 规则里（`examples/codex/rules/10-inbound.yaml` 的 `map-claude-models`），rosetta 不知道“客户端名 → 上游名”的反向关系。

### 7.4 照谁的做法

| 做什么 | 出处 |
|---|---|
| `count_tokens` 路由，交给选中的执行器 | CPA `internal/api/server_routes.go` 第 89 行；`sdk/api/handlers/claude/code_handlers.go` 第 106 到 138 行 |
| Claude 上游：有 api key、地址是官方时转发到 `{base}/v1/messages/count_tokens?beta=true`，请求体只留官方收的字段 | CPA `internal/runtime/executor/claude_executor_tokens.go` 第 145 到 147、158、201 到 250 行 |
| 其余：本地用 tiktoken-go 的 o200k 分词表数 | CPA `helps/claude_input_tokens.go` 第 88 到 98 行；Codex：`codex_executor_tokens.go` 第 19 到 69 行（按模型挑分词表，`gpt-5` 用 GPT5 的，默认 cl100k） |
| `/v1/models` 按请求头分两种格式 | CPA `server_routes.go` 第 641 到 646 行：`Anthropic-Version` 头不空，或 `User-Agent` 以 `claude-cli` 开头 |
| Anthropic 格式：`{data, has_more:false, first_id, last_id}` | CPA `internal/client/claude/models/models.go` 第 12 到 45 行 |
| OpenAI 格式：`{"object":"list","data":[{id, object, created, owned_by}]}` | CPA `sdk/api/handlers/openai/openai_handlers.go` 第 65 到 109 行 |
| CPA 把非 `claude-` 的名字改写成 `claude-fable-5-dd-<倒过来的名字>`，骗过 Claude Code 的过滤 | CPA `models.go` 第 47 到 55 行 |

最后一条不照：改写出来的名字客户端要原样发回，还要再写一条反向映射，概念多了。用户要让 Claude Code 选到 GPT 模型时，写 ① 规则把 `claude-*` 映射过去（现在的做法）。

sub2api（`sub2api-release-0214/backend` 下）：

| 做什么 | 出处 |
|---|---|
| Anthropic 分组：转发到 `{base_url}/v1/messages/count_tokens?beta=true`，没有 `anthropic-version` 补 `2023-06-01`；上游 404 原样回 404 | `internal/service/gateway_count_tokens.go` 第 466 到 490、585、586、335 到 342 行 |
| DeepSeek、Kimi、智谱这类 api key 账号：本地用 tiktoken 估，不发上游 | `internal/service/openai_gateway_count_tokens.go` 第 267 到 288 行 |
| Codex 订阅号：先试 `{base}/responses/input_tokens`，回 401、403、404 时本地估 | 同文件第 343 到 346、500 到 561 行 |
| `/v1/models` 的格式按分组的平台定，不按客户端；清单是分组里各号 `model_mapping` 的键的并集，没有就用内置默认清单 | `internal/handler/gateway_handler.go` 第 1148 到 1219 行；`internal/service/gateway_service.go` 第 1403 到 1500 行 |

不照 sub2api 去试 Codex 的 `input_tokens` 地址：这个地址订阅号能不能用，sub2api 自己也准备了失败后的退路；我们直接本地估，少一次网络请求。

### 7.5 设计：count_tokens

```
POST /v1/messages/count_tokens   入口格式 claude，key 鉴权同 /v1/messages
```

1. 跑 ① `inbound`（模型映射要生效），`Peek` 读模型名，按模型找上游。
2. 上游配置 `count_tokens: upstream`（只有执行器格式是 `claude` 时能写，加载时查）：直接转发到 `{base_url}/v1/messages/count_tokens`。执行器的请求加一个字段：

   | 新名字 | 意思 |
   |---|---|
   | `executor.Request.Op` | 发哪种请求：`""`（对话，默认）、`count_tokens`。执行器按它定路径；不认识的返回错误 |

   失败不换号、不重试、不进 ⑦：回 Anthropic 格式的错误。理由：数 token 不花额度，失败了 Claude Code 自己会回退。
3. 不写或写 `count_tokens: local`：本地估算。DeepSeek 的 Anthropic 地址文档里没有这个接口，所以按默认本地估（照 sub2api 对 DeepSeek 的做法）。
   - `DecodeRequest` 成中间格式，数系统提示、消息文字、工具名和描述和 schema、工具参数、工具结果的 token。图片按每张 1600 个 token 估（推断，照 Anthropic 文档“约 1600 token”的上限，没核实）。
   - 分词表用 o200k（`github.com/pkoukk/tiktoken-go` 加离线词表 `tiktoken-go-loader`，词表编进程序，启动时不下载）。
   - 估算放在新包 `codec/tokens`（纯函数，不认识厂商；输入是中间格式）。
4. 不进 ⑤⑥⑦，不记用量，记一行请求记录（`requests` 表），`account` 为空。
5. 不跑 ②③④：只有转发时跑 ④（要写令牌头，规则可能要改头）。

### 7.6 设计：`/v1/models`

```
GET /v1/models   要 key；两个入口共用
```

1. 判断格式：有 `anthropic-version` 头，或 `User-Agent` 以 `claude-cli` 开头 → Anthropic 格式；否则 OpenAI 格式。这是格式知识，放在格式包：

   | 新名字 | 在哪 | 意思 |
   |---|---|---|
   | `codec.Entry.ModelList(models []ModelInfo) []byte` | `codec/codec.go` | 按本格式写模型清单 |
   | `codec.Entry.WantsModels(h http.Header) bool` | 同上 | 这个请求是不是本格式的客户端发的。`server` 按路由表的顺序问，第一个说是的写；都不是用最后一个（OpenAI） |
   | `ModelInfo{ID, Upstream string; Created time.Time}` | `codec` | 一个模型 |

2. 清单 = 每个上游能接的模型名，去重，按名字排序：
   - `models: auto` 的上游：`catalog` 里各号清单的并集（含 `hide` 的）。
   - `models` 写通配列表的上游：只列不带通配符的名字。例子：`["gpt-5*", "gpt-6.1-sol"]` 只列 `gpt-6.1-sol`。
3. Anthropic 格式写 `{"data":[{"type":"model","id":…,"display_name":…,"created_at":…}],"has_more":false,"first_id":…,"last_id":…}`；`display_name` 等于 `id`，`created_at` 是上次拉清单的时刻。分页参数（`limit`、`after_id`）读了也只回一页：我们的清单不过几十个。
4. OpenAI 格式写 `{"object":"list","data":[{"id":…,"object":"model","created":…,"owned_by":"rosetta"}]}`。
5. 不跑任何阶段。理由：不发上游，只读本地清单。

### 7.7 和别的功能的关系

- 依赖直接转发（第三节）的 `Peek` 和执行器的 `claude` 格式。
- `/v1/models` 的 OpenAI 格式给 OpenAI 入口（第九节）的客户端用。
- `anthropic`、`compatible` 执行器的 `Models`（3.5）让 Anthropic、DeepSeek 的清单也进 `catalog`（已做）。

### 7.8 测试和验收

**假服务：**

1. `count_tokens`：上游是假 Anthropic（`testsupport/fakeapi`）时，假服务收到请求，客户端收到 `{"input_tokens":…}` 原样；上游是假 Codex 时不发请求，回本地估算的数。
2. 估算：60 个抓包（`testdata/private/cap/`，没有就跳过）估出的数，和 CPA `CountClaudeInputTokens` 同一个分词表的结果比，差不超过 1%（推断两边算法一样，差在图片和工具的算法）。
3. `/v1/models`：带 `anthropic-version` 回 Anthropic 格式，带 `User-Agent: claude-cli/…` 也是；不带回 OpenAI 格式；`models: auto` 的清单还空时回空列表。

**真上游：**

| 步骤 | 向哪发 | 要用户给什么 |
|---|---|---|
| Claude Code 跑 `/context`，看 rosetta 日志有没有 `count_tokens` 请求 | 只到 rosetta | 用户本机跑一次 |
| 设 `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1` 启动 Claude Code，看它请求 `/v1/models` | 只到 rosetta | 同上 |
| 接 Anthropic 官方 key 时转发 `count_tokens` | `https://api.anthropic.com/v1/messages/count_tokens` | Anthropic key（可选） |
| pi 用 `/v1/models`（如果 pi 会调，没核实） | 只到 rosetta | — |

### 7.9 风险和推断

1. **推断：**本地估算和 Codex 真实计数接近（o200k 是 GPT 系列的分词表，Codex 模型用哪个分词表，没核实）。
2. **风险：**tiktoken 离线词表约 3 MB，程序变大（没核实具体大小）。备选见第十节第 12 问。
3. 新配置键 `upstreams[].count_tokens`（`local` 默认、`upstream`）。不用“先试转发、404 再估”：那样每次多一次网络请求，失败路径也难测。

## 八、功能 5：每个号单独设代理

### 8.1 结论

账号表加一列 `proxy`，存代理地址，例如 `socks5://user:pw@10.10.3.7:1080`。这个号的全部请求都走它：发对话、刷新令牌、拉模型清单。支持 `http`、`https`、`socks5`、`socks5h`，Go 标准库就支持，不加依赖。

### 8.2 现在的代码

1. `core.Account` 只有 `ID`、`Upstream`、`Headers`。
2. `executor/codex` 的 `Options.Client` 一个执行器只有一个 `*http.Client`，发对话、刷新令牌、拉清单都用它。
3. 没有改账号的命令：要改只能删号再加号（host.md 19.10 第 1 条）。Codex 号删了再加有风险：refresh token 只能用一次，旧的 JSON 文件里的值可能已经作废。

### 8.3 照谁的做法

| 做什么 | 出处 |
|---|---|
| sub2api：代理是单独一张表（协议、主机、端口、用户名、密码），账号用 `proxy_id` 指过去 | `internal/service/proxy.go` 第 16 到 50 行；`ent/schema/account.go` 第 91 到 96 行 |
| sub2api：HTTP 客户端按代理地址缓存，代理变了就重建 | `internal/repository/http_upstream.go` 第 803 到 807、1020 到 1034 行 |
| sub2api：`socks5` 一律升级成 `socks5h`（代理那边解析域名） | `internal/pkg/proxyutil/dialer.go` 第 55 到 80 行；`proxyurl.Parse` 第 8 行 |
| sub2api：刷新 OpenAI 令牌走同一个代理 | `internal/service/openai_oauth_service.go` 第 347 到 353 行 |
| sub2api：拉模型清单走同一个代理 | `internal/service/upstream_models.go` 第 1406 到 1410 行 |
| CPA：账号的 `proxy_url`；优先级：单个请求覆盖 → 账号 → 全局配置；`direct`、`none` 表示不走代理 | `sdk/cliproxy/auth/types.go` 第 85、86 行；`internal/runtime/executor/helps/proxy_helpers.go` 第 36 到 53 行；`sdk/proxyutil/proxy.go` 第 42 到 73 行 |
| CPA：刷新令牌用账号的代理 | `internal/runtime/executor/codex_executor_auth.go` 第 340 行 |
| Go 标准库：`http.Transport.Proxy` 支持 `http`、`https`、`socks5`、`socks5h`，`socks5` 当作 `socks5h` | Go 1.26 `src/net/http/transport.go` 第 119 到 122 行 |

不照 sub2api 单建代理表。理由：我们一个号一个代理，单建表多一个概念；几个号共用一个代理时，地址写几遍就行。

### 8.4 设计

**存哪：**`accounts` 表加一列 `proxy TEXT NOT NULL DEFAULT ''`（下一版迁移）。地址里可能带用户名和密码，所以这一列和令牌一样由 `store` 用主密钥加密存（plan-web-v2.md 7.2）。空串表示不走代理（再按进程的 `HTTPS_PROXY` 环境变量，Go 默认行为）。`core.Account`、`store.Account` 加 `Proxy string`。改代理会让修订号加一，服务下一个请求就用新的（19.4 的机制）。

**命令：**

```
rosetta account add <配置目录> cx03 --upstream codex --credentials cx03.json --proxy socks5://u:p@10.10.3.7:1080
rosetta account set <配置目录> cx03 --proxy http://10.10.3.8:3128      # 改代理
rosetta account set <配置目录> cx03 --proxy ""                         # 不走代理
```

`rosetta account set` 是新命令，第六节的启用、停用、优先级也放在它下面，操作函数放在一处（6.11）。按号改请求头、改报文不在本文，见 docs/plan-rewrite-scope.md。

**检查（加号、改代理时）：**

1. 能解析成网址；协议是 `http`、`https`、`socks5`、`socks5h` 之一；有主机和端口。
2. 不连代理试通。理由：命令行所在的机器不一定能连到代理；连不通在请求时按网络错处理。

**显示：**`rosetta account list` 加一列“代理”，密码打码：`socks5://u:***@10.10.3.7:1080`。`/status` 不显示代理。

**执行器怎么用：**

1. 新文件 `executor/client.go`（通用，不认识厂商）：

   | 新名字 | 意思 |
   |---|---|
   | `executor.Clients` | 按代理地址缓存 `*http.Client`；`For(proxy string) (*http.Client, error)` |

   缓存只在内存里，丢了能重建，合 19.11 的规矩。每个 `*http.Client` 的 Transport 参数（每个主机的空闲连接数、空闲超时等）用连接池那一批定的配置和默认值（docs/plan-order.md 第 0 波的“连接池”），不在这里另定。
2. `executor/openai`、`executor/anthropic`、`executor/compatible` 的发对话、刷新令牌、拉清单都按 `acct.Proxy` 取客户端。
3. 查最新版本号（GitHub）不属于哪个号，用默认客户端。
4. 测试注入的 `Options.Client` 仍然有效：给了就不按代理建（测试里另有代理的专门测试）。

**连代理失败算什么：**`kind: net`。刷新令牌时连代理失败属于“请求肯定没发出去”（host.md 第七节第 4 条已经写了“连接或连代理没建起来”），不写 `state`，不拦。

### 8.5 和别的功能的关系

- 第六节的 `rosetta account set` 和这里共用。
- `anthropic`、`compatible` 执行器（3.5）同样按账号代理发请求。
- TLS 指纹（6.12）如果做，客户端缓存的键要加上指纹档案。

### 8.6 测试和验收

**假服务：**

1. 新写 `testsupport/fakeproxy`：一个 HTTP CONNECT 代理和一个最小的 SOCKS5 代理（只支持“不认证”和“用户名密码”两种），记下经过它的连接数。
2. `executor/codex`：账号带代理时，对话、刷新、拉清单三种请求都经过假代理；不带代理的号不经过。
3. 代理地址写错：`account add` 报错，带原因；代理连不上：请求回 502 `kind: net`，刷新时 `state` 不变。
4. `account set --proxy` 以后不重启，下一个请求就走新代理。

**真上游：**用户给一个代理地址，一个 Codex 号挂上它跑一轮，在代理那边看到连接。只发到 Codex 的两个地址（`chatgpt.com`、`auth.openai.com`）。

### 8.7 风险和推断

1. 代理地址（含密码）和令牌一样经 `store` 用主密钥加密存（plan-web-v2.md 7.2）。sub2api 不加密（`ent/schema/account.go` 第 74 到 81 行的凭据列同样不加密），这一点不照它。
2. **推断：**`https` 代理（到代理的连接本身是 TLS）在 Go 里要求代理的证书可信。自签证书的代理要另配，本步不做。

## 九、功能 6：OpenAI 入口

### 9.1 结论

1. 不新建格式包：把 `codec/codex` 改名 `codec/responses`，格式名 `codex` 改成 `responses`，再加“当入口用”的那一半（第十节第 1 问）。
2. 路由：`POST /v1/responses` → 入口格式 `responses`。
3. 接 Codex、DeepSeek：直接转发（第三节）。Codex 的线上要求在 `executor/codex` 里做；DeepSeek 的差别写成规则。
4. 以后接 Antigravity、Anthropic 官方 key：走转换路，要入口那一半的 `DecodeRequest` 和 `EncodeStream`，放在最后一批。
5. 带 `previous_response_id` 的请求回 400（设计稿 9.7 已定的做法）。

### 9.2 Codex 上游格式和标准 Responses 格式的差别

逐项对照（CPA 在 `cpa-src/CLIProxyAPI` 下，sub2api 在 `sub2api-release-0214/backend` 下）：

| 项目 | 标准 Responses（pi 发的） | Codex 后端要的 | 出处 |
|---|---|---|---|
| `store` | 可以 `true` | 必须 `false` | CPA `codex_openai-responses_request.go` 第 31 到 35 行；sub2api `openai_codex_transform.go` 第 212 到 217 行 |
| `stream` | 可以 `false` | 必须 `true` | 同上；sub2api 第 218 到 221 行 |
| `include` | 随意 | 要有 `reasoning.encrypted_content` | CPA 同文件第 36、126 到 153 行；sub2api 第 232 到 236 行 |
| `max_output_tokens`、`temperature`、`top_p` | 收 | sub2api 删；CPA 删后两个、留 `max_output_tokens` | sub2api 第 154 到 172、224 到 230 行；CPA 第 37 到 46 行 |
| `user`、`metadata`、`truncation`、`prompt_cache_retention`、`safety_identifier`、`stream_options`、`context_management`、`prompt_cache_options` | 收 | 删 | 同上；CPA 第 66 到 71 行，`codex_executor_execute.go` 第 161 到 165 行 |
| `previous_response_id` | 收 | `store: false` 下接不上，删 | CPA `codex_executor_execute.go` 第 161 到 165 行；sub2api `openai_gateway_forward.go` 第 636 到 639 行 |
| `service_tier` | 收 | 只收几个值，别的删 | CPA 第 47 到 64 行；sub2api `openai_gateway_forward.go` 第 650 到 683 行 |
| `input` 里 `role: system` | 收 | 改成 `developer` | CPA 第 74 行；sub2api `openai_codex_transform.go` 第 1323 到 1371 行 |
| `web_search_preview` 工具 | 收（旧写法） | 改成 `web_search` | CPA 第 75、382 到 386 行 |
| `function_call.arguments` 是空串 | — | 改成 `"{}"` | CPA 第 76 行 |
| 推理输入项的 `id` | 收 | `store: false` 时带 `rs_` 编号回 404，删 | sub2api `openai_codex_transform.go` 第 1644 到 1659 行 |
| 输入项编号 | 随意 | 最长 64 个字符 | sub2api 同文件第 102 到 134、1706 到 1723 行 |
| `instructions` | 可以没有 | CPA 没有就写空串；sub2api 没有就补 Codex 的默认指令 | CPA `codex_executor_request.go` 第 679 到 688 行；sub2api `openai_codex_transform.go` 第 308 到 310 行 |
| `prompt_cache_key` | 客户端的 | 换成按 key 和号隔离的值 | 设计稿 5.9 W4（sub2api `openai_gateway_forward.go` 第 1475 到 1505 行） |

**结论：**上表全是“Codex 后端收什么”，不是格式的差别。字段名、输入项、流事件都相同。所以一个格式包就够，Codex 的要求放进 `executor/codex`。

**现在的 `codec/codex` 也写 `store: false`、`include` 这些（`request.go` 第 52 行）。**改名以后照旧写：DeepSeek 文档说 `store`、`include` 大多是“静默忽略”，写了不出错（https://api-docs.deepseek.com/guides/responses_api）。不为 DeepSeek 拆开。

### 9.3 现在的代码

1. `codec/codex` 只有上游那一半：`EncodeRequest`、`DecodeStream`、`ParseError`。
2. `app.Routes` 只有 `POST /v1/messages`。
3. 格式名 `codex` 出现在：`core.FormatCodex`、`Ext[codex]`、签名前缀 `rs1.codex.`、`app`、例子配置。非测试代码里 `FormatCodex` 用了 8 处。

### 9.4 设计：直接转发接 Codex

**入口格式包（`codec/responses`）要先有的：**

| 方法 | 做什么 |
|---|---|
| `Peek` | 读 `model`、`stream`、会话候选；见到 `previous_response_id` 回错误“rosetta 不支持 previous_response_id，请发完整对话” |
| `SessionOrder` | `header.session_id`（也认 `session-id`）、`header.conversation_id`、`header.x-session-affinity`（也认 `x-session-id`、`x-opencode-session`）、`body.prompt_cache_key`。照 sub2api `openai_gateway_scheduling.go` 第 31 到 39、147 到 184 行 |
| `EncodeStream` 里的 `Fail`、`StreamError` | 写 OpenAI 格式的错误体 `{"error":{"message","type","code"}}`；流里写 `response.failed` 事件。rosetta 自己产生的错误（key 不对、没有账号）要用 |
| `StripThinking` | 删 `reasoning` 输入项（5.6） |

**执行器（`executor/codex`）在 `Direct` 为真时改请求体（新文件 `executor/codex/wire.go`）：**

1. `store: false`、`stream: true`。
2. `include` 没有 `reasoning.encrypted_content` 就加上。
3. 删 9.2 表里“删”的那些顶层字段。
4. `prompt_cache_key` 换成上游会话值（空就删）。
5. `input` 里 `role: system` 改 `developer`；推理项删 `id`；`function_call.arguments` 空串改 `"{}"`；`web_search_preview` 改 `web_search`。
6. 每一项都只在需要时改，改了记进那条 Debug 日志（3.4“丢弃清单”一段）。

孤立的工具输出、编号超长这两项（9.2 表里 W10、W11）先不做：pi 发的请求里推断不会有，抓包后再定（9.7）。

**客户端 `stream: false`：**Codex 只收流式。转换那一半（9.6）做好以前回 400“上游 codex 只支持流式”；之后走转换路，由入口格式包把流拼成一条回复（照 CPA `patchCodexCompletedOutput`：按 `output_item.done` 的 `output_index` 拼 `output`，设计稿 9.4）。

### 9.5 设计：直接转发接 DeepSeek

`examples/deepseek/`：一个能跑的配置，上游 `executor: compatible, format: responses, base_url: https://api.deepseek.com`。差别都写成 ④ 规则：

| DeepSeek 的要求（https://api-docs.deepseek.com/guides/responses_api） | 规则 |
|---|---|
| `include`、`store`、`previous_response_id`、`metadata`、`prompt_cache_key`、`truncation`、`stream_options` 不收（多数静默忽略） | 不写规则。静默忽略的不用删；`previous_response_id` 入口已经拒了 |
| 推理输入项不支持 `encrypted_content`、`summary` | 删 `input[?type=="reasoning"]` 的 `encrypted_content`。推断：同一个 pi 会话先用 Codex 再换 DeepSeek 时才会有；不删会不会 400，没核实 |
| 最后一条是 assistant 时回 400 | 不写规则：文档里没写这一条（没核实），pi 正常对话最后一条是用户或工具结果 |
| `web_search` 只有 `deepseek-v4-pro` 支持，`deepseek-flash` 上被忽略 | 不写规则；要搜索的请求用 ① 规则换模型（4.6） |
| 自定义工具（`type: custom`）只认 `apply_patch`，别的回 400 | 不写规则：pi 发的是函数工具（推断，9.7 抓包核实） |

模型清单：`GET https://api.deepseek.com/models`，`compatible` 执行器的 `Models`（3.5）。

### 9.6 设计：转换那一半（以后接 Antigravity、Anthropic）

`codec/responses` 加 `DecodeRequest` 和 `EncodeStream`：

| 方向 | Responses | 中间格式 |
|---|---|---|
| 请求 | `instructions`、开头的 `system`/`developer` 消息 | `System` |
| 请求 | `message`（`input_text`、`input_image`、`output_text`） | `Message` 的文字、图片块 |
| 请求 | `reasoning` 项（`encrypted_content`、`summary`） | 思考块，`Ext[responses]` |
| 请求 | `function_call`、`function_call_output` | `tool_use`、`tool_result` |
| 请求 | `tools` 的 `function`、`web_search`、`custom` | `ToolFunction`、`ToolWebSearch`、`ToolOpaque` |
| 请求 | `reasoning.effort` | `Thinking`（设计稿 9.6 的表反过来） |
| 回复 | `response.created` … `response.completed` | 中间格式事件反过来写；别家的签名（例如 Antigravity 的思考签名）打成 `rs1.` 包放进 `reasoning.encrypted_content` |

Antigravity 那边的计划写 `codec/antigravity`；这一半只管 Responses ↔ 中间格式。两边以中间格式为界，不互相等。

### 9.7 测试和验收

**假服务：**

1. `codec/responses`：`Peek` 读模型名和会话候选；`previous_response_id` 回错；错误体的样子。
2. `executor/codex` 的 `wire.go`：合成的 pi 请求（带 `store: true`、`temperature`、`system` 角色、带 `id` 的推理项）改完的结果逐项查；没有要改的请求一个字节都不变。
3. 端到端：合成的 pi 请求 → 假 Codex，假服务收到的请求体满足 9.2 的表；客户端收到的 SSE 和假服务发的逐字节相同。
4. 转换那一半：往返测试（Responses → 中间格式 → Responses 语义相同）。

**抓 pi 实际发什么（验收第 1 步，先做）：**

1. pi 的 `~/.pi/agent/models.json` 加一个自定义 provider：`baseUrl` 指 `http://127.0.0.1:3000/v1`，`api: openai-responses`，`apiKey` 写 rosetta 的 key（写法见 pi 文档 `packages/coding-agent/docs/models.md`）。
2. rosetta 开抓样本，存到 `testdata/private/pi/`，不提交。
3. 跑三轮：纯文字、一次工具调用、开思考。
4. 核对这几条（读 pi 源码 `packages/ai/src/api/openai-responses.ts` 的推断，要抓包核实）：
   - 每次发 `stream: true`、`store: false`。
   - 开缓存时发 `prompt_cache_key`（会话编号，截到 64 个字符）。
   - 开思考时发 `reasoning: {effort, summary: "auto"}`、`include: ["reasoning.encrypted_content"]`。
   - 系统提示放在 `input` 里，模型支持推理时是 `developer` 角色。
   - 普通 Responses 接口不发 `previous_response_id`。
   - 请求头有 `session-id`、`x-client-request-id`。

**真上游：**

| 步骤 | 向哪发 | 要用户给什么 |
|---|---|---|
| pi → rosetta → Codex，三轮 | `https://chatgpt.com/backend-api/codex/responses` | Codex 号（已有）；用户本机装好 pi |
| Codex 命令行 → rosetta → Codex 一轮（看 Codex 命令行自己发什么头） | 同上 | 用户本机的 Codex 命令行，指向 rosetta |
| pi → rosetta → DeepSeek，三轮 | `https://api.deepseek.com/responses` | DeepSeek key |

### 9.8 风险和推断

1. **风险：**改名 `codex` → `responses` 以后，客户端历史里的 `rs1.codex.` 签名拆出来放进 `Ext[codex]`，新代码只认 `Ext[responses]`，这些思考块会被丢掉（记丢弃清单），只影响升级那一刻正在进行的会话的一轮。不加兼容旧名的代码（照“不加兼容旧路”）。
2. **推断：**Codex 命令行指向 rosetta 时会带它自己的 `Originator`、`Version` 等头。这些头默认不转（不写规则就不转），发出去的是 rosetta 的默认身份。要不要转，抓包后再定。
3. **推断：**Codex 后端收 `max_output_tokens`（CPA 留着它，sub2api 删）。两家做法不同，没核实。先照 sub2api 删。

## 十、总表、分批、要用户定的问题

### 10.1 总表

行数是推断，含测试，按现有同类代码的大小估（例如 `codec/codex` 的请求生成加流解析约 2500 行，`executor/codex` 约 1300 行）。

| 功能 | 改哪些包 | 预计改动 | 依赖 | 能不能和 Antigravity 并行 |
|---|---|---|---|---|
| 格式改名 `codex` → `responses` | `core`、`codec/codex` → `codec/responses`、`app`、`examples`、`docs` | 400 行（机械改名） | 无 | **要错开**：碰 `core` 和 `Ext` 的键名。建议最先做 |
| 1 同格式直接转发 | `codec`（`Peek`）、`codec/claude`（`Peek`、上游那一半的流解析、`StripThinking`）、`executor`（`Request.Body`、`Direct`、`Op`）、`pipeline`、`app` | 1500 行 | 无 | 能。`codec/codec.go`、`executor/executor.go` 的接口改动要先合 |
| 1 api key 号的执行器 | `executor/anthropic`、`executor/compatible`（新）、`app`、`config`、`cmd/rosetta`、`testsupport/fakeapi`（新） | 1100 行 | 直接转发 | 能 |
| 2 工具表：还原表合一 | `codec/responses`（缩短接 `tool.rename` 的表） | 150 行 | rule-spec 第 9 批（`tool.rename`、`reject`） | 能 |
| 2 联网搜索 | `codec/ir`、`codec/claude`、`codec/responses`、`testsupport/claudesse`、`app` 的测试 | 1200 行 | 无 | 能。`codec/ir` 加搜索块，Antigravity 的 `googleSearch` 也用，先合 |
| 3 粘性会话：绑定、取法顺序、子代理、`rebind_on` | `store`、`store/sqlite`、`store/storetest`、`pool`、`pipeline`、`config`、`codec/claude`（候选、`ParentSession`） | 1000 行 | 直接转发（`Peek`）、账号列 | 能 |
| 3 粘性会话：前缀匹配、首条消息哈希 | `pipeline`（新 `sessionmatch.go`）、`store`（`Prefixes`）、`store/memprefixes`（新） | 900 行 | 上一行 | 能 |
| 挑号：账号列、`account set`、启用停用、优先级、权重 | `store`、`store/sqlite`、`store/manage.go`、`cmd/rosetta` | 600 行 | 无 | 能 |
| 挑号：挑号方式（含加权额度）、按用量平衡 | `pool`（新 `order.go`）、`store`（`Credits`、`UsageLoader`）、`store/memcredits`（新）、`config` | 1200 行 | 账号列 | 能 |
| 挑号：并发上限 | `store`（`Slots`）、`store/memslots`（新）、`pool`、`pipeline`、`config`、`server`（`/status`） | 700 行 | 挑号方式 | 能 |
| 重试轮次 | `pipeline`、`config` | 500 行 | 挑号方式 | 能 |
| 冷却：默认规则、`backoff`、`scope: model`、三级开关 | `pipeline`（`cooldown` 操作）、`pool`、`store/sqlite`（冷却表改主键）、`config`、例子规则 | 700 行 | rule-spec 第 3 批（`match`、层） | 能 |
| TLS 指纹 | 不做（6.12） | 0 行 | — | — |
| 4 `count_tokens` | `server`、`pipeline`、`codec/tokens`（新）、`executor/anthropic`、`config` | 700 行 | 直接转发、api key 号的执行器 | 能 |
| 4 `/v1/models` | `server`、`codec`、`codec/claude`、`codec/responses`、`catalog` | 300 行 | 无 | 能 |
| 4 拆 `Syncer`、api key 拉清单、额度头进用量表 | `executor`、`executor/openai`、`executor/anthropic`、`catalog`、`store`、`store/sqlite` | 600 行 | api key 号的执行器 | 能；Antigravity 执行器按拆开后的接口写 |
| 5 账号代理 | `core`、`store`、`store/sqlite`、`executor`（新 `client.go`）、`executor/openai`、`executor/anthropic`、`executor/compatible`、`app`、`cmd/rosetta`、`testsupport/fakeproxy`（新） | 700 行 | `account set` | 能；Antigravity 执行器用 `executor.Clients` |
| 6 OpenAI 入口：直接转发 | `codec/responses`（`Peek`、错误、会话候选、`StripThinking`）、`executor/codex`（新 `wire.go`）、`app`、`examples/deepseek`（新） | 1300 行 | 直接转发、改名 | 能 |
| 6 OpenAI 入口：转换那一半 | `codec/responses`（`DecodeRequest`、`EncodeStream`） | 1600 行 | 上一行 | 能 |
| **合计** | | **约 15150 行** | | |

和上一版比：工具表从 700 行减到 150 行（改成规则，主体在 rule-spec 第 9 批）；粘性会话和挑号从 2400 行加到 5600 行（学 CPA 的挑号方式、子代理、前缀匹配、重试轮次、冷却）。

**本文要的数据库改动（放进一版还是几版，按实现顺序定）：**

| 表 | 改什么 |
|---|---|
| `accounts` | 加 `priority`、`weight`、`max_concurrency`、`retry_rounds`、`cooling`、`proxy` |
| `session_bindings` | 新表（5.7） |
| `cooldowns` | 主键改成（`account`，`model`），加 `level`（6.9） |
| `usage` | 加 `name`，主键改成（`account`，`name`）（3.7） |

迁移版本号按实现顺序依次编，本文不写死：第 2 版是管理网页第二版第 1 批（`users`、`user_sessions`、`keys.user`），之后谁先做谁用下一版；迁移提交后冻结，后续改动新加一版（docs/plan-order.md）。本文第 4、5、8、11、12 批各自用当时的下一版，不往别人已提交的版本里加。

**新的配置键：**顶层 `routing`（6.3 的全部键）、`upstreams[].routing`；`upstreams[].format`、`count_tokens`（3.5；`auth`、`models_url` 不做）。**删掉的：**`limits.max_attempts`、`limits.max_retry_wait`。

**rule-spec 加的宿主操作写法（11-20 已加）：**`rebind`（5.8）；`cooldown` 的 `backoff`、`scope`（6.9）。

### 10.2 建议的分批

每批单独提交、单独验收；每批都跑 `scripts/check.sh` 全部检查，厂商名检查不放宽。验收只用假服务；每节“真上游”那张表在对应的批做完、用户批准后再做。

| 批 | 内容 | 验收 |
|---|---|---|
| 1 | 格式改名 `codex` → `responses` | 全部现有测试照过；60 个抓包生成的上游请求逐字节不变（`TestSameAsBefore`） |
| 2 | 直接转发 + `anthropic`、`compatible` 执行器 + `testsupport/fakeapi` + 凭据 JSON 的 `api_key`（不做 `--api-key-env`） | 3.10 的假服务测试；`TestOverhead` 直接转发组的数字 |
| 3 | OpenAI 入口直接转发：Codex 线上要求、DeepSeek 例子 | 9.7 的假服务测试；然后用户抓 pi 的包 |
| 4 | 账号列（下一版迁移）、`account set`、启用停用、优先级、权重 | 6.13 第 6 条的 `account set` 部分 |
| 5 | 粘性会话：绑定、取法顺序（5.4）、子代理、`rebind_on`、`rebind` 操作 | 5.11 第 1、2、5、6 条 |
| 6 | 挑号方式（`round-robin` 按身份、`fill-first`、`weighted-round-robin` + `store.Credits`）、按用量平衡 | 6.13 第 1 条 |
| 7 | 并发上限（`store.Slots` 内存实现） | 6.13 第 2 条、第 6 条的并发部分 |
| 8 | 重试轮次、冷却（默认规则、`backoff`、`scope: model`、三级开关）、删 `limits.max_attempts` | 6.13 第 3、4、5 条 |
| 9 | 工具表还原表合一（在 rule-spec 第 9 批之后） | 4.8 第 2 条 |
| 10 | 联网搜索（删 `ErrWebSearch`） | 4.8 第 1、3、4 条；然后用户抓一次 WebSearch 子请求 |
| 11 | `count_tokens`、`/v1/models`、拆 `Syncer`、api key 拉清单、额度头进用量表 | 7.8 |
| 12 | 账号代理 | 8.6 |
| 13 | OpenAI 入口转换那一半 | 9.7 第 4 条 |
| 14 | 粘性会话：前缀匹配、首条消息哈希 | 5.11 第 3、4 条 |

和上一版的变化：

1. 原来的“粘性会话”“挑号的其余几件”两批拆成第 4 到 8 批：账号列 → 粘性 → 挑号方式 → 并发 → 重试和冷却。
2. 前缀匹配、首条消息哈希单独放最后（第 14 批）：Claude Code、pi 都带会话头，用得上的客户端少（第十节第 14 问）。
3. 工具表那批变小，排在 rule-spec 第 9 批之后。
4. 第 8 批的冷却默认规则用 `match`（层），所以排在 rule-spec 第 3 批之后。

批 1 最先做：它碰的文件最多，越晚做，和别的批（含 Antigravity）冲突越多。批 4 在批 5 之前：粘性要看“号停用了就改绑”和优先级。

### 10.3 要用户定的问题

一次只定一个。按做的先后排，前面的先定。

**第 1 问：格式名 `codex` 改成 `responses` 吗？**

- 推荐：改。包 `codec/codex` 改名 `codec/responses`，`core.FormatCodex` 改 `core.FormatResponses`。理由：Codex、DeepSeek、OpenAI 入口用的是同一种格式（9.2 的结论），叫 `codex` 会让人以为 DeepSeek 用的是 Codex 的东西。
- 备选：不改名，DeepSeek 的 `format` 也写 `codex`。代价：名字和意思不符；以后接 OpenAI 官方 key 也叫 `codex`。
- 改名的代价：升级那一刻正在进行的会话丢一轮推理内容（9.8 第 1 条）。

可以吗？

**第 2 问：直接转发时 ② `request`、③ `upstream` 不跑，可以吗？**

- 推荐：不跑。理由：这两个阶段改的是中间格式，直接转发没有中间格式；① 和 ④ 能做同样的事。
- 备选：在客户端原始请求体上跑 ②③。代价：同一个阶段名，规则看到的报文一会儿是中间格式、一会儿是客户端格式，规则要按 `facts.direct` 分开写。
- 另请知悉：设计稿 8.3 第 4 条原定“同格式也解析再生成”，本文按这次的要求改成真的原样转发。

可以吗？

**第 3 问：优先级“数大的先挑”还是“数小的先挑”？（新）**

- 推荐：照 CPA，数大的先挑，默认 0（`config.example.yaml` 第 649 行）。理由：这次要学的是 CPA 的路由；“优先级高 = 数大”也更直白。
- 备选：照 sub2api，数小的先挑，默认 50。代价：和 CPA 的配置、文档反着，迁过来的人容易写反。

可以吗？

**第 4 问：改账号用一个命令 `rosetta account set` 吗？**

- 推荐：一个 `set`，选项 `--enabled`、`--priority`、`--weight`、`--max-concurrency`、`--retry-rounds`、`--cooling`、`--proxy`（6.11）。理由：概念少；管理网页（`admin` 包）调同一个 `store.UpdateAccount`。
- 备选：另设 `rosetta account disable`、`enable` 两个短命令，其余用 `set`。代价：多两个命令，做的事和 `set --enabled` 重复。

可以吗？

**第 5 问：粘性会话默认开吗？改绑用哪一档？（改过）**

- 推荐：默认开（CPA 默认关）；`rebind_on: quota`（CPA 默认 `any`）。理由：Claude Code、pi 都带会话头，开了就能用上前缀缓存；`quota` 档临时错误不改绑，回原来的号能接着用它的缓存（sub2api 也是这样，5.3）。
- 备选甲：`rebind_on: any`，和 CPA 默认一样。代价：一次 503 就改绑，原来那个号的缓存白费；好处是推理内容不会因为回到原来的号而丢一轮。
- 备选乙：默认关，和 CPA 一样。代价：两个号以上时缓存基本不命中（host.md 6.2）。

可以吗？

**第 6 问：按用量平衡怎么做？（改过）**

- 推荐：只做一条：同一层里任一窗口用量到 90% 的排到后面；已绑定的会话不因用量高而改绑（6.6）。理由：CPA 没有，sub2api 的默认关着；这一条最简单，又能让快满的号少用。
- 备选：不做，照 CPA。代价：快满的号照样被轮到，用完才靠 429 和冷却换开。

可以吗？

**第 7 问：多副本时，加权轮流的额度放共享的数据库，还是各副本各算？（新）**

- 推荐：经过 `store.Credits` 接口；单进程用内存实现；多副本时用 PostgreSQL 实现，一个事务里算分和扣额度（6.10）。理由：遵守 host.md 19.11；比例准。
- 备选：多副本时也用内存实现，各副本各算（CPA 的做法，“Credits are process-local”）。代价：比例只是大致对（推断副本多时短期偏差变大）；好处是每个请求少一次数据库事务。

可以吗？

**第 8 问：每个号的并发上限默认多少？每分钟请求数上限做不做？**

- 推荐：并发默认 0（不限），要限的号用 `account set --max-concurrency` 设；每分钟请求数上限先不做（6.7）。理由：现在只有 Codex 订阅号和 api key，没见过因为并发被上游拒的情况。
- 备选：并发默认 3（sub2api 的默认值）。代价：Claude Code 起几个子代理同时跑时，单个号会排队或分到别的号。

可以吗？

**第 9 问：用 CPA 的“重试轮次”替掉 `limits.max_attempts`，号都在冷却时等一会儿再试，可以吗？（新）**

- 推荐：替掉。`routing.retry.rounds: 3`、`max_accounts: 0`、`max_wait: 30s`；号都在冷却时等最早的冷却结束，最多 30 秒（6.8）。理由：照 CPA；短冷却（例如 10 秒）时等一下比马上回 429 好。
- 备选：保留 `max_attempts`，不加轮次。代价：号都在冷却时马上回错，客户端自己重试；好处是现有行为不变、概念少一个。

可以吗？

**第 10 问：TLS 指纹现在不做，可以吗？**

- 推荐：不做；默认规则里加一条：回复头有 `cf-mitigated` 时退避冷却、换号、写清原因（6.9、6.12）。理由：Codex 用 Go 标准库实测能用；api key 上游两家都不套指纹；做了要强制 HTTP/1.1，还要跟着真客户端升级重抓指纹。
- 备选：照 CPA 给 `chatgpt.com` 套 Chrome 指纹。代价：加 utls 依赖、走 HTTP/1.1；推断和 `codex_cli_rs` 的 User-Agent 对不上，可能更显眼（没核实）。

可以吗？

**第 11 问：联网搜索的结果块放在文字后面，补上引用里的网址，可以吗？**

- 推荐：结果块推迟到文字后面出，出之前把 `url_citation` 里的网址补进去（4.6 第 3 条）。理由：Codex 的来源可能只出现在引用里，不补的话 Claude Code 看不到来源网址（推断）。
- 备选：照 CPA，结果块在前，只用 `action.sources`，不补。代价：来源可能不全；好处是顺序和 Claude 官方一样。

可以吗？

**第 12 问：`count_tokens` 在本地怎么估？**

- 推荐：用 o200k 分词表数（tiktoken-go，词表编进程序），照 CPA 和 sub2api。理由：Codex 用的是 GPT 系列的分词，数出来接近真实。
- 备选甲：按字符数除以 4 估。代价：中文偏差大（推断偏差 30% 以上）；好处是不加依赖。
- 备选乙：回 404，让 Claude Code 自己估。代价：旧版 Claude Code 会对每个工具发一个推理请求，花上游额度（7.2）。

可以吗？

**第 13 问：Anthropic api key 的额度头要不要进用量表？**

- 推荐：要。`usage` 表加 `name` 列，存 4 类额度（3.7）。理由：`/status`、`rosetta account list` 能看到每个 key 还剩多少；按用量平衡也能用上。
- 备选：不记，照 sub2api。代价：看不到 Anthropic key 的余量；用量平衡对这类号不起作用。

可以吗？

**第 14 问：前缀匹配和首条消息哈希放最后一批做，可以吗？（新）**

- 推荐：设计照 CPA 写全（5.5），实现放第 14 批。理由：Claude Code、pi 都带会话头，这两种兜底现在用不上；约 900 行。
- 备选：和粘性会话同一批做。代价：第 5 批大一倍，要多测前缀和压缩的情形；好处是没有会话头的客户端一开始就能粘。

可以吗？
