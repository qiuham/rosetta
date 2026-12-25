# 插件 SDK（rosetta/sdk）

写于 2026-11-27（北京时间），分支 `v4-sdk`；v4-devkit 加了 `sdk/devhost`、`sdk/format/chat`、`cred.Parse`。名字都是暂定。
怎么写一个插件、调试、打包、上传，见 `docs/plugin-dev.md`。

插件只导入 SDK。SDK 是单独的 Go 模块 `rosetta/sdk`（目录 `sdk/`，有自己的 `go.mod`），不依赖框架主体。
框架（主模块 `rosetta`）用 `replace rosetta/sdk => ./sdk` 引用它。

例子：写一个新插件 `conv/foo`，`import "rosetta/sdk/plugin"`、`"rosetta/sdk/llm/ir"`、`"rosetta/sdk/opt"` 就够了；
不导入 `rosetta/core`、`rosetta/store`。

## 一、包一览

| 包 | 管什么 | 例子 |
|---|---|---|
| `sdk/plugin` | 插件和核心之间的协议：转换器要实现的接口（客户端那一侧 `Client`，上游那一侧 `Upstream`）、交换的值、发请求的小工具。只导入标准库 | `plugin.Client`、`plugin.Upstream`、`plugin.OutRequest`、`plugin.Signal`、`plugin.SendHTTP` |
| `sdk/cred` | 执行器那一半：执行器要实现的接口、它看到的号、它能读写的凭据、刷新回复的分类；凭据 JSON 的读法 | `cred.Executor`、`cred.Account`、`cred.Store`、`cred.Tokens`、`cred.Parse` |
| `sdk/opt` | 选项的声明、三层加载、校验、生成 JSON Schema；公共选项 `opt.Base`（请求头、TLS 档案） | `opt.Load`、`opt.Of[T]` |
| `sdk/llm` | 大模型的通用选项：上游插件的 `llm.Common`，客户端插件的 `llm.ClientCommon`（地址、密钥位置、模型列表地址）；格式名、请求类别、额度和重置卡、错误预设 | `llm.Common`、`llm.ClientCommon`、`llm.ClassQuotaQuery` |
| `sdk/llm/ir` | 中间格式：请求、事件 | `ir.Request`、`ir.Event` |
| `sdk/llm/reg` | 转换器和插件的登记约定（convgen 按它生成登记表）：上游插件登记 `reg.Upstream`，客户端插件登记 `reg.Client`，一个插件只登记一种 | `reg.Upstream`、`reg.Client`、`reg.Plugin` |
| `sdk/llm/session`、`toolname`、`schema` | 会话值、工具名缩短、工具参数 schema 基础整理（Common Chat/Responses 写法，不删合法约束；Codex 专属清理在 `conv/codex`） | `toolname.ShortToolNames`、`schema.FunctionParameters` |
| `sdk/format/claude`、`sdk/format/responses`、`sdk/format/chat` | 三种格式的固定方法（`Codec.DecodeRequest`/`EncodeRequest`/`PassRequest`/`DecodeStream`/`EncodeStream`）和编解码：客户端转换器（`Client`，带模型列表 `ModelList` 等可选接口），和上游方向的编码、解码、错误体、格式通用的上游转换器（`Upstream`，选项 `Options`，插件的选项结构嵌它再加自己的项；v5-deepseek 从 `conv/anthropic`、`conv/codex`、`conv/chat` 搬来）。插件 openai 照官方 Codex 组装时用 responses 的导出编码器（`responses.Encoder`） | `claude.Client`、`chat.Upstream`、`(claude.Codec{}).DecodeStream` |
| `sdk/format/openai` | Responses、Chat 两种格式共用的 OpenAI 写法（模型列表、工具错误前缀） | `openai.ModelList`、`openai.ErrorPrefix` |
| `sdk/devhost` | 调试宿主（v4-devkit，名字暂定）：不要框架主体，把一个转换器接到本机端口上调试；`Prepare` 只生成上游请求不发 | `devhost.Main(reg.OfUpstream(echo.Chat))` |
| `sdk/errtab` | 错误表：状态码 + 错误码 → 信号预设 | `errtab.Table` |
| `sdk/sse`、`jsonv`、`jsonw`、`zstd` | SSE 分帧和写出、JSON 只读树和写出器、zstd 编码 | `sse.Framer` |
| `sdk/netguard` | 拨上游连接的唯一入口，兼“测试只准连本机”的保护（v4-guard，名字暂定）：测试程序里或 `ROSETTA_TEST_LOOPBACK_ONLY=1` 时只准连回环地址、不查 DNS；`sdk/plugin` 导入它，所以每个插件的测试都受保护（`scripts/check-netguard.sh` 逐包查） | `netguard.Dial`、`netguard.NewTransport()` |
| `sdk/testkit` | 测试工具：线上报文的解析和对照官方抓包、TLS 握手样本、假 TLS 上游、读回复 | `testkit.Compare`、`testkit.NewTLSServer` |
| `sdk/testkit/perfcap` | 性能和分配次数的测试工具 | `perfcap.Shapes` |

## 二、插件要实现的接口

### 2.1 转换器（`sdk/plugin`）

| 接口 | 谁实现 | 做什么 |
|---|---|---|
| `Upstream[M, E]` | 上游转换器 | `Build` 生成上游请求和这次尝试的读者；要中间值调懒解析 `Input.Request()`，要原文只用 `Input.Raw`；可选 `Once` 表示只试一次 |
| `UpstreamReader[E]` | `Build` 交出的读者 | `ReadHead`、`Feed`、`Finish` 读回复；`Classify` 把错误回复翻成信号 |
| `Client[M, E]`、`ClientWriter[E]` | 客户端转换器（客户端插件登记） | 读客户端请求、写客户端回复（`sdk/format/*` 已有三个：`claude.Client`、`responses.Client`、`chat.Client`） |
| `Operator`（可选） | 客户端转换器 | 按路径说是哪种操作，例 Claude 的 `…/count_tokens` 是数 token |
| `ModelLister`（可选） | 客户端转换器 | 把模型清单写成本客户端的写法（`ModelList`），认请求是不是本客户端发的（`Match`） |

大模型插件里 `M`、`E` 是 `ir.Request`、`ir.Event`。
转换器的方法是同步的纯函数：不读时钟、不做 IO、不开协程。

- `Input.Raw` 是客户端原文；`Input.Request()` 按需懒解析中间值（一个请求最多一次）。按原文直通或局部改写时使用 `Raw`；需要协议转换或基于 IR 重新组装时调用 `Request()`（同格式也可以重新组装，例如 Codex）。
- 回复类型由读者在 `ReadHead` 返回的 `Head.Raw` 决定：`true` 只写 `Step.Raw`，`false` 只写 `Step.Events`；混用是转换器错误。
- 可选 `Once` 接口：某些操作只试一次，不重试、不换号、不刷凭据、不摘除（例 Claude `count_tokens`）。
- 格式包的固定方法是 `Codec.DecodeRequest` / `EncodeRequest` / `PassRequest` / `DecodeStream` / `EncodeStream`。

**2026-12-23 起 SDK 导出收回（Batch B，与 Batch A 一起记升级说明）。** `responses.NormalizeSchema`、`responses.Encoder.DropUnsent`、`responses.Encoder.Effort` 是 Codex 订阅后端专属逻辑，已迁入 `conv/codex` 私有实现，SDK 不再导出。通用 `sdk/format/responses` 只做协议映射：`instructions` 为空不写；`max_tokens` 写 `max_output_tokens`；`temperature`/`top_p` 有值写；`stop` 记丢弃；没给思考配置不写 `reasoning`，`off`/非正 budget/未知模式不写并记丢弃，`max` 和未知档位落到 `high` 并记改写；写 `store:false`；写出 reasoning 时 `include` 合并 `reasoning.encrypted_content`；工具 `strict` 显式值保留、缺省写 `false`；`parallel_tool_calls` 和 `tool_choice` 客户端给了才写；推理输入项不写 `id`；原生 `web_search` 定义原样写回，非原生报 `ErrWebSearch`。`responses`/`chat` 上游同格式非流式直通不再发 `Accept: text/event-stream`。Codex 官方组装保持原有默认 effort、`max→xhigh`、schema 清理、`strict:false`、推理项写 `id` 等行为。

**继承再改写（标准写法，用户 11-30 定）。** Go 没有类继承，用嵌入：插件的转换器嵌 SDK 里同一种格式的转换器，自动有它的全部方法；
哪里和标准格式不同，就写一个同名方法改写那一个，别的照用。例：

```go
type Client struct{ claude.Client } // 读请求、模型列表、数 token 的判断都用 SDK 的
func (c Client) Writer(ins plugin.Inspect) plugin.ClientWriter[ir.Event] { ... } // 只改写回复的写法
```

完全照标准格式的不用嵌，直接登记 SDK 的（例：内置的三个客户端插件、DeepSeek 上游插件）。
Anthropic、Codex、Antigravity 三个上游插件还是自己从头写、调 SDK 的工具函数，以后单独改成这个写法。

### 2.2 选项（`sdk/opt`、`sdk/llm`）

每个转换器的选项是一个 Go 结构，嵌公共选项：

1. `opt.Base`：所有转换器都有。请求头 `headers`、TLS 档案 `tls`。
2. `llm.Common`：大模型转换器都有。模型白名单、模型映射、系统提示、默认参数、客户端版本号、错误表。

嵌了就自动有这些选项，网页表单按 JSON Schema 自动生成，不用另写网页。
例子：`codex.Options` 嵌 `opt.Base` 和 `llm.Common`，网页上就有“模型映射”这一栏。

### 2.3 登记（`sdk/llm/reg`）

插件包里写导出的 `reg.Upstream[O]`（上游插件）或 `reg.Client[O]`（客户端插件）和 `reg.Plugin` 字面量。`go run ./cmd/convgen` 扫 `conv/*` 生成 `app/registry_gen.go`。
不用 `init()` 注册。

### 2.4 执行器（`sdk/cred`）

| 接口 | 必须 | 做什么 |
|---|---|---|
| `Executor` | 是 | `Credential` 取凭据槽的值；`RefreshVersion` 强制刷新；`Check` 不发请求查凭据能不能用 |
| `ModelLister` | 否 | 拉号能用的模型清单 |
| `Login` | 否 | 网页上 OAuth 登录加号：`AuthURL`、`Redeem` |

执行器的方法都收 `cred.Account`（只读的值），和这个号自己的 `*http.Client`（框架给，按号分连接池）。

## 三、框架注入给插件的东西

执行器的 `Options` 里有几项必须由框架给。插件不自己建。

| 字段 | 类型 | 框架里谁实现 | 例子 |
|---|---|---|---|
| `Creds` | `cred.Store`（或插件扩展它的接口） | `rosetta/store.Store` | 读号 `cx01` 的令牌、写新令牌 |
| `NewTokens` | `cred.NewTokens` | `executor/oauth.Maker(st, now)` | 插件交 `cred.TokenRules{Exchange, ExpiresAt, Skew, Plan}`，拿回 `cred.Tokens` |
| `Fetch` | `cred.Fetcher`（只有 google） | `core.Fetcher` | 刷新令牌按 TLS 档案握手 |
| `Settings` | `func(cred.Account) *<转换器的选项结构>`（openai、anthropic、google） | `app/settings.go` 的 `accountSettings`：按号编号在网关快照里找回整个号，三层合出选项 | 号 `cx01` 的令牌地址、client_id、提前刷新（`refresh_skew`）；登录时号是空的，用插件设置 |

`cred.Tokens` 是令牌管家：读凭据、看状态、快过期时刷新、同一个号同时只刷一次、刷新租约、失败后拦住。
这些规矩归框架（`executor/oauth`）。插件只写“怎么用 refresh token 换新令牌”（`cred.Exchange`，收号 `cred.Account`，按它的选项取地址）
和提前刷新多久（`TokenRules.Skew`，也按号算）。刷新成功后框架调 `TokenRules.Plan` 认订阅套餐（可选，按号合并后的选项 `plans`），认出的记进库；
登录时 `Redeem` 返回的 `Redeemed.Plan` 也是显示名，框架同样记进库。

`cred.Store` 只有两个方法：`Credential`（读）、`SaveTokens`（按 `Version` 比较后写，冲突返回 `cred.ErrConflict`）。
有的插件多要一列，就在自己包里扩展这个接口。例子：google 的 `Store` 多一个 `SaveProjectID`；anthropic 的多一个 `SaveClientIdentity`。

## 四、插件能用的工具

| 工具 | 包 | 用途 |
|---|---|---|
| `SendHTTP`、`ErrNotSent` | `sdk/plugin` | 发请求；分清“肯定没发出去”和“结果未知” |
| `Reply`、`HTTPError`、`ErrReusable`、`ErrUnknown`、`WaitError`、`ErrorCode`、`IsPermanent` | `sdk/cred` | 刷新回复分类：要重新登录、要人工看、还能再用 |
| `VersionOf` | `sdk/cred` | 凭据的版本号：access token 的 sha256 前 8 字节 |
| `APIKey`、`NoRefresh` | `sdk/cred` | api key 号取 key；api key 号不刷新 |
| `GetJSON`、`MergeHeaders`、`FillVersion`、`Base` | `sdk/cred` | 拉 JSON、叠请求头、填 `{version}`、号的地址 |
| `opt.Of[T]` | `sdk/opt` | 从 `Attempt.Opts` 取出自己的选项结构 |
| `testkit.ParseWire`、`Compare`、`LoadAllow` | `sdk/testkit` | 第四关：线上报文和官方抓包逐项比 |

## 五、边界规则

`scripts/check-layers.sh` 检查，`scripts/check.sh` 调它。违反就失败。

1. SDK 模块只许导入标准库、SDK 自己、第三方白名单（`go.yaml.in/yaml/v3`、`santhosh-tekuri/jsonschema`、`klauspost/compress`、`golang.org/x/text`）。
2. `sdk/go.mod` 不许 `require rosetta`。
3. `sdk/plugin` 只许导入标准库。
4. 插件包直接导入的 rosetta 包只许是 `rosetta/sdk/...`。插件包是：`conv/{anthropic,codex,antigravity,deepseek}`、`executor/{anthropic,openai,google,deepseek}`。
5. 暂时允许 3 对：`executor/anthropic → conv/anthropic`、`executor/google → conv/antigravity`、`executor/openai → conv/codex`（v4-options 起执行器读转换器的选项结构）。执行器和转换器合成一个插件包以后删掉。
6. `conv/*` 另有标准库白名单（设计稿 9.2），不许第三方包。
7. `conv/` 下多了包，要先加进脚本的插件清单。

例子：在 `conv/codex` 里 `import "rosetta/store"`，检查报“插件 rosetta/conv/codex 导入了 rosetta/store（插件只许导入 SDK：rosetta/sdk/...）”。

测试文件现在不查。插件的测试还用框架的 `core/coretest`（经真核心发请求）和 `testsupport/*`（假上游）。

## 六、框架这边

| 框架包 | 和 SDK 的关系 |
|---|---|
| `core` | 导入 `sdk/plugin`，用类型别名引用协议类型（`core.Header = plugin.Header` 等，见 `core/plugin.go`） |
| `core/coretest` | 经真核心跑转换器的测试工具（`Attempt`、`Official`、`SendProfile`），原来在 `sdk/testkit` |
| `store` | `store.Credential` 等是 `cred.Stored` 等的别名；`store.Store` 满足 `cred.Store` |
| `account` | `account.Auth` 是 `cred.Auth` 的别名；`Account.View()` 抄出 `cred.Account` |
| `executor` | 只剩连接池配置（`Transport`、`NewClient`） |
| `executor/oauth` | 令牌管家 `Tokens`（实现 `cred.Tokens`）、`Maker`、`Why`（给人看的刷新失败原因） |
