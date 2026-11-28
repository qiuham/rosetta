# rosetta 宿主层：入口、转换、账号、发送

写于 2026-11-20（北京时间），整合步改于同日，第二轮审查后改于同日（处理记录见 [review-step2.md](review-step2.md)）。本文是第 2 步（宿主层）的约定。内核的约定在 [kernel.md](kernel.md)，本文不重复。后面各步按本文写代码；要改约定，先改本文。

设计稿是 `gateway-design/skeleton-v1.md`（不在仓库里）（下面简称“设计稿”）。设计稿和已实现的内核冲突时，以内核为准，差异记在第十二节。

## 一、结论

1. 本步的目标：Claude Code 发 `POST /v1/messages` 给 rosetta，rosetta 转成 responses 格式发给 Codex 订阅号，完成一轮工具调用。
2. 宿主层分 9 个包，全部在仓库根下，不在 `internal/` 下。理由：`internal/` 是内核，里面不许出现格式名和厂商名（kernel.md 十一节第 2 条）。
3. 请求在 rosetta 里有三种样子：
   - 客户端原始请求：`inbound` 阶段改它。
   - 中间格式（IR，intermediate representation，中间表示）：`request`、`upstream` 阶段改它。改的时候把它写成 JSON，改完读回来。
   - 上游原始请求：`outbound` 阶段改它。
4. 7 个阶段都用内核的 `chain.Snapshot.Run`。宿主只负责按顺序调用、准备报文和事实（facts）。
5. `error` 阶段的结论用 4 个宿主操作表示：`cooldown`、`switch_account`、`retry_same`、`return`。它们登记进内核的操作注册表，不改内核。
6. 宿主配置（监听地址、数据库、上游）写在 `rosetta.yaml` 的顶层，和规则一起热加载。为此内核加了一个小口子 `chain.HostConfig`（第十三节）。账号、凭据、客户端 key 不在配置里，在数据库里（第十九节，2026-11-19 改）。
7. Codex 回来的推理内容打包成 `rs1.responses.<base64>`，放进一个思考块的签名里交给 Claude Code。下一轮带回来时拆包，还原成 codex 的推理输入项（第八节）。
8. 本步不做：`/v1/responses` 入口、Antigravity、用户组、用量、粘性会话、存储、网页搜索转换。带网页搜索工具的请求回 400（9.2）。存储和用量记录后来在第十九节做了。

## 二、词表

kernel.md 第二节的词照用。本文新加的词：

| 叫法 | 意思 | 例子 |
|---|---|---|
| 宿主 | 内核以外的全部代码：格式包、执行器、账号池、pipeline、server | `pipeline` 调 `Snapshot.Run("outbound", …)` |
| 入口格式 | 客户端发来的格式 | Claude Code 发 claude 格式 |
| 上游格式 | 发给上游的格式 | 发给 Codex 的是 responses 格式 |
| claude 格式 | Anthropic Messages 格式（`POST /v1/messages`） | `{"model":…,"messages":[…]}` |
| responses 格式 | OpenAI Responses 格式，Codex 后端吃的就是它 | `{"model":…,"input":[…]}` |
| 中间格式（IR） | rosetta 内部统一的请求和流事件结构，代码在 `codec/ir` | “一条 user 消息，里面一个文字块” |
| 格式包 | 一种格式的转换代码，纯函数 | `codec/claude` |
| 执行器 | 一家上游的发送代码：地址、令牌、请求头 | `executor/openai` |
| 账号 | 配置里的一个上游账号，代码名 `core.Account` | `cx01` |
| 上游 | 配置 `upstreams` 里的一项：一个执行器加它接的模型 | `{name: codex, executor: openai, models: ["gpt-5*"]}` |
| 尝试 | 向上游发一次请求。一个请求可能有几次尝试（重试、换号） | 第 1 次用 cx01 回 429，第 2 次用 cx02 |
| 附加信息（Ext） | 中间格式里按格式名存的原始 JSON，放只有那种格式懂的字段 | Claude 块的 `cache_control` |
| 丢弃清单（Dropped） | 生成上游请求时去掉或改写的内容，逐条列出 | “thinking.signature：签名来自别家格式，删除” |
| 会话键 | 一次对话的编号，见第六节 | 32 个十六进制字符 |
| 上游会话值 | 会话键加账号名算的哈希，写进 codex 的 `prompt_cache_key` 和 `Session_id` 头 | 32 个十六进制字符 |
| 决定操作 | `error` 阶段的 4 个操作，不改报文，只给出“怎么办” | `switch_account` |

本文按用户 11-19 的叫法用“账号”，不用设计稿的“号”（待定问题第 19 条的推荐）。

## 三、包和依赖方向

```mermaid
graph TD
  cmd[cmd/rosetta] --> app
  app --> server
  app --> pipeline
  app --> claude[codec/claude]
  app --> cxc[codec/responses]
  app --> cxe[executor/openai]
  app --> config
  server --> pipeline
  server --> pool
  pipeline --> codec
  pipeline --> executor
  pipeline --> pool
  pipeline --> config
  claude --> codec
  cxc --> codec
  codec --> ir[codec/ir]
  cxe --> executor
  executor --> core
  ir --> core
  pool --> core
  config --> core
  config --> kernel["internal/chain（内核）"]
  pipeline --> kernel
  ir --> doc["internal/doc（内核）"]
  executor --> doc
  fake[testsupport/fakecodex]
```

| 包 | 层（设计稿 1.2） | 负责什么 |
|---|---|---|
| `core` | 共用小类型 | 格式名 `Format`、账号 `Account` |
| `codec/ir` | 格式模块 | 中间格式的类型；JSON 读写；深复制；`rs1` 签名打包 |
| `codec` | 格式模块 | 格式包的接口：`Entry`（当入口）、`Upstream`（当上游）、`Out`、`StreamDecoder`、`StreamEncoder` |
| `codec/claude` | 格式模块 | claude 格式，本步只当入口 |
| `codec/responses` | 格式模块 | responses 格式，本步只当上游 |
| `executor` | 适配器 | 执行器接口、`Result`、`AuthError` |
| `executor/openai` | 适配器 | Codex 订阅号：地址、请求头、令牌刷新、从回复头读用量 |
| `store` | 端口 | 运行时数据的存取接口和类型；账号和 key 的内存副本（`RosterLoader`）；异步写请求记录和用量（`Recorder`）（第十九节） |
| `store/sqlite` | 适配器 | `store.Store` 的 SQLite 实现 |
| `store/storetest` | 测试用 | 接口契约测试，每个实现都跑 |
| `pool` | 场景服务 | 内存账号池：轮流挑账号、冷却 |
| `config` | 共用 | `rosetta.yaml` 里宿主的那部分 |
| `pipeline` | 调度 | 一个请求的完整流程；`error` 阶段的 4 个决定操作 |
| `server` | 适配器 | HTTP 路由、key 鉴权、读请求体、`/healthz`、`/status` |
| `app` | 组装根 | 建全部对象、连起来；给内核的选项 |
| `cmd/rosetta` | 命令行 | `serve`、`rules check`、`rules test` |
| `testsupport/fakecodex` | 测试用 | 假 Codex 服务（httptest） |

规矩：

1. **内核不 import 宿主。**`internal/*` 不 import 任何根下的包。
2. **格式名、厂商名只出现在这些地方：**`codec/*`、`executor/*`、`core`（格式名常量）、`app`（组装）、`examples/`、`testsupport/`、测试文件、`docs/`。
   - `pipeline`、`pool`、`config`、`server` 里不出现，注释也不出现。
   - 检查：`grep -rniE "claude|codex|gemini|anthropic|openai" internal cmd pipeline pool config server | grep -v _test` 应该没有输出。
3. **格式包不 import 执行器、pool、pipeline。**执行器不 import 格式包。`pool` 不 import 格式包和执行器。
4. **格式包是纯函数**：不碰时钟、网络、文件、全局状态。唯一的 IO 是 `StreamEncoder` 往 `codec.Out` 写。
   例外只有一个：`codec/responses` 整理工具 schema 的结果按原始字节缓存（17.5）。缓存只省时间，不改结果：同样的输入，有没有缓存，输出都一样。
5. **只有 `executor/*` 发网络请求、经 `store` 接口读写凭据。**只有 `server` 监听端口。只有 `app` 开 goroutine 跑热加载监听；`store.Recorder` 自己开一个写数据库的 goroutine。
7. **只有 `store/*` 碰数据库。**别的包只用 `store.Store` 接口（或更窄的接口，例如 `codex.CredStore`、`pool.CooldownStore`）；只有 `app` 和 `cmd/rosetta` 的测试知道实现是 SQLite。
6. `cmd/rosetta` 只 import `app` 和内核，所以命令行里也不出现格式名。

## 四、中间格式（IR）

**先说结论：**类型照设计稿 4.4 和第九节，少了网页搜索相关的部分（本步不做），多了 JSON 读写和 `UpstreamSession`。代码在 `codec/ir/ir.go`、`event.go`。

### 4.1 请求

```go
type Request struct {
	Model         string
	System        []Block          // 系统提示，一段一个 text 块
	Messages      []Message
	Tools         []Tool
	ToolChoice    ToolChoice       // {Mode: auto|any|none|tool, Name}
	ParallelTools *bool            // nil 表示客户端没写
	OutputFormat  json.RawMessage  // 结构化输出的 JSON schema
	Thinking      Thinking         // {Mode: ""|off|budget|adaptive, Budget, Effort}
	MaxTokens     int              // 0 表示客户端没写
	Sampling      Sampling         // {Temperature *float64, TopP *float64, Stop []string}
	Stream        bool
	SessionCands    map[string]string // 入口格式包读出的会话标识候选，带名字
	SessionID       string            // pipeline 按配置顺序取的原始会话标识
	UpstreamSession string            // 每次尝试由 pipeline 填，见第六节
	Account         string            // 每次尝试由 pipeline 填账号名；格式包只用来给签名打账号标记（第八节），不写进上游请求
	ToolNames     map[string]string  // 发给上游的工具名 → 客户端原名
	Ext           Ext
}
type Message struct { Role Role; Blocks []Block; Ext Ext }         // Role：user、assistant、system
type Block struct {
	Kind       BlockKind   // text、thinking、image、document、tool_use、tool_result、opaque
	Text       Str         // text、thinking（thinking 可以为空）；Str 见 17.3
	Phase      string      // 只对 text：""，或 codex 的 phase（commentary、final_answer）
	Media      *Media      // {MediaType, Data Str, URL, FileID}，后三个三选一
	ToolUse    *ToolUse    // {ID, Name, Input json.RawMessage}
	ToolResult *ToolResult // {ToolUseID, Content []Block, IsError}
	Ext        Ext
}
type Tool struct { Kind ToolKind; Name string; Description Str; Schema json.RawMessage; Ext Ext } // Kind：function、web_search、opaque
type Ext map[core.Format]ExtData
type ExtData struct { Known, Unknown map[string]json.RawMessage; Shape map[string]string; Model string }
type Dropped []Drop
type Drop struct { Path, Action, What, Reason string; Routine bool } // Action：delete、rewrite；Routine：按设计每次都丢，日志只记 Debug
type Failure struct { Status int; Body []byte }                     // 流里失败；Body 是 {"error":{...}}
type ErrorInfo struct { Status int; Type ErrType; Message string }  // 交给入口格式包写错误体

func Marshal(r *Request) ([]byte, error)    // 写成 JSON，给规则阶段当报文体；不转义 < > &
func Unmarshal(b []byte) (*Request, error)  // 读回；不认识的键报错
func (r *Request) Clone() *Request          // 深复制；字符串和 RawMessage 共享
```

约定：

1. **`json.RawMessage` 和 `Str` 当不可变用。**要改就换一个新值。`Clone` 共享它们，所以原地改会改到别的尝试。大块内容引用客户端请求的原始字节，见 17.3。
2. **字段名用中间格式自己的名字**（设计稿 9.1 第 5 条）。JSON 的键名就是 Go 结构的 `json` 标签，例如 `messages[*].blocks[*].text`。
3. **错误种类**（`ErrType`）：`invalid_request`、`authentication`、`permission`、`not_found`、`request_too_large`、`rate_limit`、`overloaded`、`timeout`、`api_error`。入口格式包按它写自己的错误体。例子：Codex 的 429 交给 Claude Code 时，写成 `rate_limit_error`。

### 4.2 流事件

照 Claude 的“块开始 / 增量 / 结束”结构（设计稿 9.4）。

```go
type Event struct {
	Kind    EventKind    // message_start、block_start、block_delta、block_stop、message_delta、message_stop、error、ping、raw
	Index   int          // 中间格式自己的块序号，按块开始的顺序从 0 数
	Message *MessageInfo // message_start：{ID, Model}
	Block   *Block       // block_start
	Delta   Delta        // block_delta：{Text, Thinking, ArgsJSON, Ext}，一次只有一个字段有值
	Stop    StopReason   // message_delta：end_turn、tool_use、max_tokens、stop_sequence、pause_turn、refusal、context_exceeded、other
	StopSeq string
	Usage   *Usage       // {Input, CacheRead, CacheWrite, Output, Reasoning}
	Err     *ErrorInfo   // error
	Raw     *doc.Event   // 上游原事件（response_raw 改过的）
}
func HasContent(evs []Event) bool // 有没有 block_start
```

约定：

1. **同一时刻只开一个块**，块序号连续、不重复用。Codex 的几个工具调用交错到达时，解析器先排队，当前块结束后再补发（设计稿 9.4“交错的工具调用”）。
2. **签名走增量。**Codex 的推理项结束时（`output_item.done`，`reasoning`），解析器先发一个 `block_delta`，`Delta.Ext[responses].Known` 里放 `encrypted_content` 和 `id`，`Model` 填上；再发 `block_stop`。
3. **原事件。**`Raw` 只在入口格式和上游格式相同时用（同格式透传）。本步两边格式不同，入口格式包忽略 `Raw`，只带原事件的 `raw` 事件直接跳过。
4. **用量取最后一次。**`Usage` 是“到这一刻为止”的值，pipeline 取最后一次，不累加。

## 五、一次请求的时序

### 5.1 时序

```mermaid
sequenceDiagram
  participant C as Claude Code
  participant S as server
  participant P as pipeline
  participant K as 内核 Snapshot.Run
  participant E as codec/claude
  participant U as codec/responses
  participant X as executor/openai
  participant Up as Codex
  C->>S: POST /v1/messages
  S->>S: 取快照、key 鉴权、读请求体
  S->>P: Serve(Inbound{快照, 入口格式, key 名, 客户端原件})
  P->>K: ① inbound（客户端原件的副本）
  P->>E: DecodeRequest → IR
  P->>P: 定模型、上游、会话键
  P->>K: ② request（IR 写成 JSON）
  loop 每次尝试
    P->>P: 挑账号；从 ② 的结果 Clone
    P->>K: ③ upstream（IR 写成 JSON）
    P->>U: EncodeRequest → codex 请求体
    P->>X: Build → 带令牌的 doc.Request
    P->>K: ④ outbound
    P->>X: Send
    X->>Up: POST /responses
    Up-->>X: 回复
    alt 2xx
      loop 每个上游事件
        P->>K: ⑤ response_raw
        P->>U: Feed → IR 事件
        P->>E: Write → claude 事件
        E->>P: Out.Event
        P->>K: ⑥ client_out
        P->>C: 写出并 flush
      end
    else 失败
      P->>K: ⑤ response_raw（整个回复体算一个事件）
      P->>K: ⑦ error → 决定
      P->>P: 冷却 / 换号 / 重试 / 回错
    end
  end
```

`Serve` 的步骤（`pipeline/pipeline.go`）：

1. 复制客户端原件，跑 ① `inbound`。原件不改，留给日志和抓样本。
2. 入口格式包 `DecodeRequest`。出错回 400，错误文字给客户端看。
3. 按配置 `session_id` 的顺序从 `SessionCands` 取 `SessionID`，算会话键（第六节）。
4. 按 IR 的 `Model` 找上游（`config.Route`）。找不到回 400：“没有上游接模型 X”。模型名映射用 ① 的 `json.set model` 规则做，不写死在代码里。
5. 跑 ② `request`。
6. 尝试循环（5.5）。每次尝试：
   1. `pool.Pick` 挑账号。
   2. 从 ② 的结果 `Clone`，填 `UpstreamSession` 和 `Account`。之前的 `retry_same` 带了修正（`fixes`）时，在副本上做修正。
   3. 跑 ③ `upstream`。
   4. 上游格式包 `EncodeRequest`。出错回 400，不重试。丢弃清单记日志：按设计每次都丢的（`Drop.Routine`，例如 `max_tokens`）只记 Debug；其余同一个 `What` 每分钟最多 1 条 Warn。
   5. 执行器 `Build`。返回 `*AuthError` 时算一次失败，`kind` 是 `auth`。
   6. 跑 ④ `outbound`。
   7. 执行器 `Send`。
   8. 2xx：逐个事件跑 ⑤、解析、编码、⑥、写出。第一个内容块到了才开始写（设计稿 5.4），之前的事件先攒着。
   9. 失败：跑 ⑤（非 2xx 时整个回复体算一个事件）、⑦，按决定处理。
7. 入口格式包 `Close`。
8. 记一行 Info“请求结束”：模型、最后一次的账号、发了几次、回给客户端的状态码、耗时（毫秒）。

**每次尝试都从 ② 的结果重新跑 ③④**，不在上一次尝试改过的东西上接着改（设计稿 1.3 照学第 1 条，kernel.md 第七节规矩 1）。

### 5.2 每个阶段的报文和事实

| 阶段 | Flow 里有什么 | 改了什么会生效 |
|---|---|---|
| ① `inbound` | `Request`：客户端请求（方法、URL、头、claude 格式的体） | 全部。后面解析用改过的 |
| ② `request` | `Request`：方法、URL、头是 ① 改过的客户端请求；**体是 IR 的 JSON** | 只有体。改头、URL 不生效（记一条 Warn） |
| ③ `upstream` | 同 ②，体是这次尝试的 IR 副本 | 只有体 |
| ④ `outbound` | `Request`：执行器 `Build` 出来的请求（URL、全部头含令牌、responses 格式的体） | 全部。改了什么发出去就是什么 |
| ⑤ `response_raw` | `Request`：④ 发出的请求；`Response`：上游状态码和头；`Event`：上游的一个事件。非 2xx 时没有 `Event`，`Response.Body` 是回复体 | 事件全部；回复头只在第一个事件时能改 |
| ⑥ `client_out` | `Request`：① 改过的客户端请求；`Response`：写给客户端的状态码和头；`Event`：入口格式包写出的一个事件（非流式时是整个回复体，事件名为空） | 事件全部；回复头只在第一个事件时能改 |
| ⑦ `error` | `Request`：④ 发出的请求；`Response`：上游状态码、头、⑤ 改过的回复体。没拿到回复时状态码是 0 | 不改报文，只看决定（5.4） |

`facts` 的键（`pipeline/facts.go`）：

| 键 | 意思 | 从哪个阶段起有 | 例子 |
|---|---|---|---|
| `entry` | 入口格式名 | 全部 | `"claude"` |
| `key` | 客户端 key 名 | 全部 | `"ann-laptop"` |
| `stream` | 客户端要不要流式 | ② | `true` |
| `model` | IR 里的模型名（① 改过的） | ② | `"gpt-5.5"` |
| `upstream` | 上游名 | ② | `"codex"` |
| `direct` | 这个请求走同格式直接转发（5.6）；直接转发时 ②③ 不跑，④ 起才看得到 | ② | `false` |
| `account` | 账号名 | ③ | `"cx01"` |
| `attempt` | 第几次尝试，从 1 数 | ③ | `2` |
| `switched` | 本请求换过账号没有 | ③ | `true` |
| `kind` | 没拿到正常回复时的失败种类 | ⑦ | `"stream_failed"` |

`kind` 的值：`net`（网络错）、`auth`（令牌作废或刷新结果未知，要重新登录或人工看）、`credentials`（凭据读不了：数据库里没有、数据库读不了）、`empty_stream`（流里没有内容块就结束）、`incomplete_stream`（没见到结束事件）、`idle_timeout`（两个事件之间等太久）、`stream_failed`（200 但流里来了失败事件）。上游回了非 2xx 时 `kind` 为空，看 `resp.status`。

没有真实上游错误可回时，pipeline 按 `kind` 回这些错误（整合步定，第二轮审查改）。客户端只看到原因的种类和请求编号；账号名、网络错原文只写进日志“上游尝试失败”那一行的 `detail`。用请求编号在日志里找这一行。

| `kind` | 状态码 | 错误种类 | 文字 |
|---|---|---|---|
| `net` | 502 | `api_error` | 连不上上游（详情看 rosetta 日志，请求编号 X） |
| `auth` | 503 | `api_error` | 上游账号的令牌不可用，要重新登录或人工处理（详情看 rosetta 日志，请求编号 X） |
| `credentials` | 503 | `api_error` | 上游账号的凭据读不了（详情看 rosetta 日志，请求编号 X） |
| `idle_timeout` | 504 | `timeout` | 上游太久没回（发出到第一个内容块超过 `first_byte_timeout`，或两个事件之间超过 `idle_timeout`） |
| `incomplete_stream` | 502 | `api_error` | 上游的流没结束就断了 |
| `empty_stream` | 502 | `api_error` | 上游没回任何内容 |

`stream_failed` 是真实上游错误：状态码是上游格式包推断的（例如 `server_is_overloaded` 推断成 503），错误体是 `Failure.Body`。

① 的 `facts` 只有 `entry`、`key`：这时还没解析请求。① 要读模型名，用 `get("model")`。

### 5.3 中间格式阶段怎么跑

内核只认 `doc.Flow`（kernel.md 4.1）。所以 ②③ 这样跑：

1. 阶段没有规则（`Has` 为假）就跳过，不写 JSON。
2. `ir.Marshal` 写成 JSON，放进 `Flow.Request.Body`。
3. `Snapshot.Run`。
4. 报文体的指针没变就不读回。变了就 `ir.Unmarshal`。读回出错（例如规则把 `messages` 改成了字符串）：丢掉这个阶段的全部改动，记 Error 日志，按没跑过处理。

分类规则在 ②③ 看到的是 IR 的 JSON。系统提示在 `system[*].text`，消息文字在 `messages[*].blocks[*].text`。例子：删触发句的分类规则写 `path: 'system[*].text'`，在 ① 和 ② 都能用；写消息的要分开写（claude 格式是 `messages[*].content[*].text`）。

代价（整合步实测，`pipeline` 的 `BenchmarkIRRoundTrip`，本机 Intel Core 7 230H）：1.06 MB 的中间格式转一圈约 40 毫秒。其中 `ir.Marshal` 约 9 毫秒，`doc.ParseBody` 约 6 毫秒，`ir.Unmarshal` 约 15 毫秒。

- 这超过了设计步定的 5 毫秒上限。设计步的推断（10 到 20 毫秒）偏低。
- 只在 ②③ 有规则时才付。`examples/codex` 在 ②③ 没有规则，不付。
- 第 3 步改成 JSON 视图：只读回规则改过的部分（17.6）。

### 5.4 error 阶段：4 个决定操作

**先说结论：**`error` 阶段是 `mode: first`（kernel.md 4.7），第一条命中的规则给出结论。结论用 4 个宿主操作写，登记在 `pipeline.Register`。

| 操作 | 写法 | 意思 |
|---|---|---|
| `cooldown` | `{reason, until, seconds, for, min, max}` | 冷却这个账号。`until`（Unix 秒）、`seconds`、`for`（时长）按这个先后取第一个有值的；再按 `min`、`max` 截；最后不超过 8 天 |
| `switch_account` | `true` | 换一个账号再试 |
| `retry_same` | `{times, wait, wait_header, refresh, fixes}` | 同一个账号再试，最多 `times` 次（按规则名计数）。`wait_header` 从回复头读等待时间（秒数或 HTTP 日期，例如 `Retry-After: Wed, 19 Nov 2026 10:00:07 GMT`），有值时优先于 `wait`。`refresh: true` 先强制刷新令牌。`fixes` 是重试前对中间格式做的修正，现在只有 `strip_thinking`（删掉全部思考块）；从这次重试起本请求的每次尝试都做 |
| `return` | `true` | 把这次的错误回给客户端 |

`until`、`seconds` 是模板（kernel.md 4.5 约定 1），能写 `${get("error.resets_at")}`。值为空或不是数字时看下一个。

实现：操作不改报文，只记一条改动，`Change.Op` 是操作名，`Change.What` 是结论的 JSON。`pipeline` 从 `Result.Hits[0].Changes` 取回，拼成 `pipeline.Decision`。所以 `rosetta rules test` 能直接看到结论。

例子在 `examples/codex/rules/90-error.yaml`（格式知识只在 `examples/` 里）。13 条规则，照设计稿 5.5 的 Codex 规则表，按这个顺序（`mode: first`，第一条命中的说了算）：

| 规则 | 什么时候命中 | 怎么办 |
|---|---|---|
| `codex.429-usage-limit` | 429，`error.type` 或 `error.code` 是 `usage_limit_reached` | 冷却到 `resets_at`；没有就 `resets_in_seconds` 秒；都没有 1 小时。换号 |
| `codex.429-window-secondary` | 429，头 `x-codex-secondary-used-percent` ≥ 100 | 冷却 `x-codex-secondary-reset-after-seconds` 秒（没有就 1 小时，至少 1 分钟）。换号 |
| `codex.429-window-primary` | 429，头 `x-codex-primary-used-percent` ≥ 100 | 同上，读 primary 的头 |
| `codex.429-transient` | 429，错误码是 `rate_limit_exceeded`、`rate_limit_error`、`turn_rate_limit_exceeded`、`model_at_capacity`，或文字含 `model is at capacity` | 不冷却。按 `Retry-After` 等（没有就 1 秒，最多 `max_retry_wait`），同一个账号再试 1 次 |
| `codex.overloaded` | 503，或错误码 `server_is_overloaded`、错误类型 `service_unavailable_error` | 换号，不冷却 |
| `codex.server-retry` | 错误类型或错误码是 `server_error`，文字含 `you can retry your request`（不分大小写） | 等 1 秒，同一个账号再试 1 次 |
| `codex.401` | 401 | 强制刷新令牌，同一个账号再试 1 次 |
| `codex.400-encrypted-content` | 400，错误码 `invalid_encrypted_content`，或文字含它或 `could not be verified` | 删掉全部思考块（`fixes: [strip_thinking]`），同一个账号再试 1 次 |
| `codex.context-too-large` | 413，或错误码 `context_length_exceeded`、`context_too_large` | 回错 |
| `codex.prev-not-found` | 错误码 `previous_response_not_found` | 回错 |
| `codex.400-policy` | 400，错误码 `cyber_policy`、`invalid_prompt`、`content_policy_violation` | 回错 |
| `credentials-unreadable` | `facts.kind == "credentials"` | 冷却 10 分钟，换号 |
| `auth-broken` | `facts.kind == "auth"` | 冷却 8 天，换号 |

两条 `auth` 原因的冷却都能提前撤：下一个请求挑号时，账号池先问执行器这个账号的凭据现在能不能用（`pool.SetProbe` 接 `Executor.Check`），能用就撤掉冷却。所以人工重新加号（`rosetta account del`、`account add`）以后不用重启。

别的 429（不在上面几种里）没有规则管，按 `return` 回给客户端。规则写法举例：

```yaml
  - name: codex.429-transient
    stage: error
    when: >-
      facts.upstream == "codex" && resp.status == 429 &&
      (get("error.code") in ["rate_limit_exceeded", "rate_limit_error", "turn_rate_limit_exceeded", "model_at_capacity"] ||
       get("error.type") in ["rate_limit_exceeded", "rate_limit_error", "turn_rate_limit_exceeded", "model_at_capacity"] ||
       (get("error.message") ?? "") contains "model is at capacity")
    do:
      - retry_same: {times: 1, wait: 1s, wait_header: Retry-After}
```

读头里的数字时先判空：`resp.header["x"] != "" && float(resp.header["x"]) >= 100`。没有这个头时值是空串，直接 `float("")` 会报错，规则就不生效。

### 5.5 重试和换号规则

1. **没有规则命中**：按 `return` 处理。
2. **已经写出内容**（`WroteContent()` 为真）：不再重试，入口格式包在流里写错误事件（`StreamError`），结束。
3. **`retry_same`**：同一条规则在本请求里用满 `times` 次后，按 `return`。等待不超过 `limits.max_retry_wait`（默认 30 秒）。`refresh` 失败按 `kind: auth` 再走一次 ⑦。
4. **`switch_account`**：本账号进本请求的排除表，换一个。
5. **`cooldown`**：交给 `pool.Cool`。同一个账号只延长不缩短，上限 8 天（待定问题第 11 条的推荐）。冷却和 `switch_account` 可以同时写。
6. **挑不到账号时**（`pool.Pick` 失败）：
   - `ErrAllExcluded`（账号都在本请求里失败过）：回最后一次真实的上游错误（待定问题第 8 条的推荐）。例子：只有 cx01，它回了 503，就把这个 503 回给客户端。
   - `*AllCoolingError`（都在冷却）：本请求还没有真实错误时，回 429，信息写“账号都在冷却，最早 X 恢复”。有真实错误时回真实错误。
   - `ErrNoAccount`（这个上游没配账号）：回 503，信息写“上游 X 没有账号”。
7. **尝试次数上限**：`limits.max_attempts`（默认 4 次）。到了按 `return`。
8. **回错误**：真实上游错误用上游格式包的 `ParseError` 取出 `ErrorInfo`，状态码照上游的，交给入口格式包 `Fail`。
9. **客户端断开**：`ctx` 取消，上游请求跟着取消，不再写，不再重试。
10. **刷新令牌失败不盲目重试**（第七节）：凭据标成 `relogin` 或 `needs_human` 以后，`Build` 直接返回 `*AuthError`，不再发刷新请求。
11. **超时计时**：发出到第一个内容块不超过 `first_byte_timeout`，两个事件之间不超过 `idle_timeout`。每个事件处理完（`feed` 之后）才重新计时：这个事件开了第一个内容块的话，接下来按 `idle_timeout` 计时，不按 `first_byte_timeout` 剩下的那一点计时。
12. **什么算“写过内容”**：开了一个块就算（`ir.HasContent`）。responses 格式包等推理有了摘要增量或 `output_item.done` 才开思考块，只有 `output_item.added` 不算。所以推理刚开始时流里失败，还能换号重试。

### 5.6 同格式直接转发（2026-11-20）

**先说结论：**上游执行器吃的格式（`Executor.Format()`）和入口格式相同时，不经过中间格式：客户端请求体（① 改过的）原样交给执行器，上游的每个事件（⑤ 改过的）原样写给客户端（⑥ 照跑）。例子：Claude Code 发 claude 格式，上游是 Anthropic 官方 key。计划见 plan-features.md 3.4。

1. **先读后定。**入口格式包的 `Peek` 只读模型名、流式、会话标识候选（和 `DecodeRequest` 用同一个函数），pipeline 按模型找上游；执行器的格式等于入口格式就走直接转发，否则 `DecodeRequest` 走转换路（以前的做法）。
2. **② `request`、③ `upstream` 不跑**：没有中间格式可改。要改请求写 ①（每个请求一次）或 ④（每次尝试一次）。一条 ②③ 规则按 `when` 里写死的 `facts.entry`、`facts.upstream`、`facts.direct` 算，挑中的请求全部走直接转发时，加载（含 `rosetta rules check`）报错，例如“rules/20.yaml:3 规则 strip-tools：上游 anth 走直接转发，② request、③ upstream 不跑；改写到 ① inbound 或 ④ outbound”。只有一部分走直接转发（例如不限上游的规则）时不报错。`when` 里的写法只认 `facts.X == "值"`、`facts.X in [...]`、单写 `facts.direct`，用 `&&` 连起来的；别的写法当作能挑中任何请求（`config.checkDirect`）。
3. **回复只用来看。**入口格式包的 `WatchStream` 认上游事件，产出的中间格式事件只给 pipeline 看：开没开内容块、结束没有、失败没有；原事件挂在 `Raw` 上，`pipeline.rawEncoder` 原样写出。认不出的事件也原样写出。
4. **先攒后写照旧**（5.5 第 12 条）：流式时攒到第一个内容块再写，换号时丢掉；非流式（上游回的不是 `text/event-stream`）整个报文体算一个事件，攒到最后写。回复头是上游的，去掉逐跳的头和 `Content-Length`、`Content-Encoding`。
5. **错误：**上游的错误回复（状态码、头、⑤ 改过的报文体）原样回，不经 `ParseError`。流里的错误事件还没写内容时，按推断的状态码（例如 `overloaded_error` 是 529）回它的原文；写过内容时它已经随流写出了。rosetta 自己产生的错误（没有账号、连不上、流断了）用入口格式包写：没写内容时用 `Fail`，写过以后用 `ErrorEvent`。
6. **不做的：**直接转发没有丢弃清单；`retry_same` 的 `fixes`（例如 `strip_thinking`）不生效，记一条 Warn。

## 六、会话标识

### 6.1 三步

1. 入口格式包在 `DecodeRequest` 里读出全部候选，带名字，放进 `SessionCands`。
2. pipeline 按配置 `session_id.<入口格式>` 的顺序，取第一个有值的，放进 `SessionID`。
3. pipeline 算会话键：`sha256(key 名 + ":" + 入口格式 + ":" + SessionID)` 的前 32 个十六进制字符。`SessionID` 为空时会话键也为空。

### 6.2 上游会话值

每次尝试，pipeline 算 `UpstreamSession = sha256(会话键 + ":" + 账号名)` 的前 32 个十六进制字符（会话键为空时它也为空），填进这次的 IR 副本，也交给 `executor.Request`。

- `codec/responses` 把它写进 `prompt_cache_key`。
- `executor/openai` 把它写进 `Session_id` 头。
- 为空时两处都不写。

和账号一起算，是为了不同账号的缓存不串（照 sub2api `openai_gateway_forward.go` 第 1475 到 1505 行）。

代价：本步没有粘性会话，挑号是轮流的。两个账号时，同一个会话的相邻两轮会落到不同的账号上，`prompt_cache_key` 每轮都不同，上游的前缀缓存不命中。只有一个账号时没有这个问题。粘性会话留给后面的步骤（待办）。

### 6.3 claude 格式的候选和默认顺序

| 候选名 | 从哪读 |
|---|---|
| `metadata.user_id.session_id` | 请求体 `metadata.user_id` 是 JSON 字符串，解析后取 `session_id`。老版写法 `user_…_session_<编号>` 也读（实现步加的） |
| `header.x-claude-code-session-id` | 请求头 `X-Claude-Code-Session-Id` |
| `header.x-session-affinity` | 请求头 `x-session-affinity` |

配置不写 `session_id.claude` 时就按上表的顺序（`Entry.SessionOrder()`）。配置里写了格式包不认识的候选名，本步不报错，取不到值而已（设计稿 9.7 要求加载失败，实现步可以补：组装根在加载后核对）。设计稿 9.7 的兜底 `hash`（按内容算）本步不做：60 个抓包都带前两个候选。

## 七、账号凭据

**先说结论：**凭据存在数据库的 `credentials` 表里，一个账号一行（第十九节，2026-11-19 起；以前是每个账号一个 JSON 文件）。加号时用 `rosetta account add … --credentials <JSON 文件或 ->` 导入（`-` 是从标准输入读），JSON 的格式还是下面这个。OAuth 号（openai、anthropic）经 `executor/oauth` 读写它，api key 号经 `executor.APIKey` 只读，从不打印令牌和 key（第二十一节）。

api key 号只写一项：`{"api_key": "sk-…"}`，存进 `access_token` 列，凭据类型记 `apikey`。写了 `api_key` 再写别的字段就报错。

```json
{
  "access_token": "eyJ…",
  "refresh_token": "rt_…",
  "id_token": "eyJ…",
  "account_id": "",
  "expires_at": "2026-11-21T10:00:00Z",
  "state": "ok"
}
```

| 字段 | 必填 | 意思 |
|---|---|---|
| `access_token` | 是 | 发请求用的令牌 |
| `refresh_token` | 是 | 刷新用；推断只能用一次（设计稿 5.9） |
| `id_token` | 否 | JWT（用点分成三段的令牌，中间一段是 JSON）；`account_id` 为空时从它的 `chatgpt_account_id` 读 |
| `account_id` | 否 | 写进 `Chatgpt-Account-Id` 头 |
| `expires_at` | 否 | 过期时刻；为空时从 `access_token` 的 `exp` 读 |
| `state` | 否 | 空或 `ok`：能用。`relogin`：要重新登录。`needs_human`：要人工看 |

导入（`rosetta account add`）：

1. **报错写清路径和原因，不带文件内容。**例子：“凭据文件 secrets/cx02.json 第 3 行不是合法的 JSON”“凭据文件 secrets/cx02.json 缺 refresh_token”。
2. **按执行器补齐**（openai 号用 `openai.FillCredential`）：`expires_at` 空时取 `access_token` 的 `exp`，`account_id` 空时取 `id_token` 的 `chatgpt_account_id`，`state` 空时写 `ok`。所以 `rosetta account list` 能显示过期时刻。
3. 导入以后 JSON 文件就用不到了；rosetta 刷新令牌后改写的是数据库。

读（`Executor` 每次 `Build`、`Check` 都读一次，主键查询，事先准备好语句，约 5 微秒）：

1. **读不了和令牌作废分开。**数据库里没有这个号的凭据、数据库读不了，原因是 `missing`，pipeline 的 `kind` 是 `credentials`，例子规则冷却 10 分钟。令牌作废、刷新结果未知的 `kind` 是 `auth`，冷却 8 天。两种冷却在凭据好了以后都会被提前撤掉（5.4）。
2. **启动时和 `rosetta rules check` 先查一遍。**`rules check` 查不过就打印原因、返回 1；`serve` 记 Error 日志，照常起（别的账号还能用）。还查账号的上游在不在配置的 `upstreams` 里。

规矩：

1. **离过期不到 3 分钟就刷新**（照 sub2api）。openai 号刷新地址 `POST https://auth.openai.com/oauth/token`，表单 `grant_type=refresh_token`、`client_id`、`refresh_token`、`scope=openid profile email`。anthropic 号见 21.2。下面 2 到 5 条两家共用（`executor/oauth`）。
2. **同一个账号同时只发一次刷新**（singleflight），客户端断开也不打断，30 秒超时。强制刷新（上游回 401 后的 `retry_same: {refresh: true}`）碰上正在进行的“快过期刷新”时，先等它结束，再发一次：快过期刷新看令牌已经够新就不发请求，强制刷新不能跟着跳过。
3. **新的 refresh token 先在一个事务里写进数据库，成功后才把令牌交给请求用。**写失败算刷新失败。
4. **刷新失败按设计稿 5.5 注意 1 处理，不盲目重试：**
   - 回 `refresh_token_reused`、`refresh_token_expired`、`refresh_token_invalidated`、`invalid_grant`、`token_revoked`、`invalid_client`，或 401：`state` 写 `relogin`。
   - **请求肯定没发出去**（DNS 查不到、连接被拒、TLS 握手失败、代理拒绝 CONNECT）：不写 `state`，稍后再刷（见下面“稍后再刷”）。理由：服务器没见过这个 refresh token，下次还能用（`oauth.ErrReusable`）。怎么认：用 httptrace，拿到连接或写了请求头以前失败才算没发出去（照 CPA `internal/auth/codex/refresh_journal.go` 第 339 到 386 行）。
   - **Google 的结果未知**（发出后超时、读回复中断、5xx、429、200 但缺 access_token）：也稍后再刷。理由：Google 不轮换 refresh token（推断，依据写在 `executor/google/refresh.go` 的 `reusable`）。用户 11-25 定。
   - **稍后再刷**：到下次刷新的时刻以前，同一个 refresh token 不再发刷新请求；旧令牌没过期就先用旧令牌，过期了这个号摘除到那个时刻（`core.Later`）。下次刷新的时刻：上游给了（anthropic 的 429 带 `Retry-After`）就用它，没给就 5 分钟后（`oauth.RetryLater`），旧令牌先过期就提前到过期时刻。不封顶次数。照 CPA `sdk/cliproxy/auth/conductor_refresh.go` 第 32 行、第 1921 到 1934 行。
   - **anthropic 号的刷新接口回 429**：同上不写 `state`，另外按 `Retry-After` 等一会儿再刷（21.2，照 CPA）。openai 号的 429 还按下一条处理（CPA 的 Codex 刷新不区分 429）。
   - 其余失败（Google 见上）一律算“结果未知”（服务器可能已作废旧值），`state` 写 `needs_human`。包括：发出后的超时和网络错（例如连接被重置）、5xx、别的 4xx（例如 429）、2xx 但回复里缺新的 access token 或 refresh token。照 CPA `internal/auth/codex/openai_auth.go` 第 261 到 289 行：这些都当作不能自动重试。（实现步改：设计步原写“缺新 refresh token 时 state 不变”，那样下一个请求会拿可能已作废的旧值再刷一次。）
   - 内存里也拦一层：记下失败时 refresh token 的 sha256。`state` 写数据库也失败时（例如磁盘满），靠它拦住。数据库里换了新的 refresh token（人工重新登录后重新加号）就自动放开；重启进程也放开。
   - 之后 `Build`、`Refresh` 直接返回 `*AuthError`，不再发刷新请求。error 规则把账号冷却 8 天（5.4 例子 `auth-broken`）。人工重新登录、`rosetta account del` 再 `account add` 以后，下一个请求挑号时账号池查过凭据就撤掉冷却，不用重启。
5. **强制刷新看令牌换没换过。**上游回 401 时，pipeline 把发出的那次请求交给 `Refresh`。执行器比较那次请求的 `Authorization` 和凭据里的令牌：已经不同（别的请求刚刷新过），就不发刷新请求。例子：10 个并发请求都拿旧令牌回 401，刷新做完以后才到的 401 不会再刷一次。
6. **数据库不进热加载的哈希。**刷新会改凭据，不能因此重编规则。
6a. **主动刷新（v2-refresh，11-26）。**没请求的号也要在令牌过期前刷：
   - 后台每 5 秒看一遍当前快照里的号（照 CPA `conductor_refresh.go` 第 29 行），离过期不到执行器的提前量（`Skew`）就刷，最多同时 16 个。停用的号不在快照里，不刷；`state` 不是 `ok` 的号不刷。用的是请求里同一份刷新代码（规矩 2 到 5、租约），所以交班时新旧进程只发一次。
   - 提前量照官方客户端：anthropic 5 分钟（Claude Code 2.1.332 的 `isOAuthTokenExpired`：`now+300000>=expiresAt`）；google 10 秒（agy 带 golang.org/x/oauth2，库默认 `defaultExpiryDelta` 10 秒，推断 agy 没改）；openai 照旧 3 分钟（sub2api）：codex 是 Rust 二进制，样本里没有刷新请求，官方的时机没核实。
   - 管理员能手动刷新（`POST /admin/api/accounts/{id}/refresh`、批量 `action: refresh`）：不看过期时刻马上刷；稍后再刷约好的时刻没到时也不刷。
   - 每次真的发了刷新请求，结果记进凭据的两列（`refreshed_at`、`refresh_error`，`store.RefreshResult`）：原因是分类后的中文（`oauth.Why`，例“授权已撤销”“连不上刷新地址”）。新令牌写进库（`SaveTokens` 写 `ok`）时清掉原因。下次刷新的时刻不存，现算（`oauth.Tokens.Next`）。
7. 本步只用假服务。不读 `~/.codex/auth.json` 等真实凭据。

## 八、rs1 签名

**先说结论：**用户批准了待定问题第 1 条的推荐。Codex 的推理内容打包进 Claude 思考块的 `signature`，Claude Code 下一轮原样带回，rosetta 拆包还原。

写给客户端（`codec/claude` 的 `EncodeStream`）：

1. Codex 的推理项变成一个 thinking 块。`thinking` 是摘要文字，没有摘要就是空串。
2. 签名增量（`Delta.Ext[responses]`）到了，写一个 `signature_delta`，值是 `ir.PackSig(codex, SigPack{Ext: {encrypted_content, id, acct}, Model: 模型})`。`acct` 是账号标记：`sha256("rosetta-acct:" + 账号名)` 的前 16 个十六进制字符，不写账号名原文（第二轮审查加的）。
3. 值的样子：`rs1.responses.<base64url(JSON)>`，base64 用 URL 字母表、不补 `=`。

```
rs1.responses.eyJleHQiOnsiZW5jcnlwdGVkX2NvbnRlbnQiOiJnQUFBIiwiaWQiOiJyc18xIn0sIm1vZGVsIjoiZ3B0LTUifQ
解开是 {"ext":{"encrypted_content":"gAAA","id":"rs_1"},"model":"gpt-5"}
```

读请求（`codec/claude` 的 `DecodeRequest`）：

1. thinking 块的 `signature` 以 `rs1.` 开头：`ir.UnpackSig` 拆包，放进这个块的 `Ext[responses].Known`，`Model` 填上。
2. 不以 `rs1.` 开头（例如真的 Claude 签名）：留在 `Ext[claude].Known["signature"]`。
3. 以 `rs1.` 开头但拆不开：回 400，信息写“思考块签名坏了”。理由：这是 rosetta 自己写的值，坏了说明客户端改了它，悄悄丢会让上游答非所问。
4. `redacted_thinking` 块：`data` 放进 `Ext[claude].Known["data"]`，种类仍是 thinking。

生成上游请求（`codec/responses` 的 `EncodeRequest`）：

1. thinking 块有 `Ext[responses]`：还原成 `{"type":"reasoning","summary":[…],"encrypted_content":…}` 输入项。**不写 `id`**（实现步改）：sub2api 注明 `store=false` 时带 `rs_` 编号会回 404。`summary` 由 `Text` 写成 `[{"type":"summary_text","text":…}]`，`Text` 为空时写 `[]`。
2. thinking 块没有 `Ext[responses]`（例如真 Claude 签名、`redacted_thinking`）：整块不发，记进丢弃清单，`What` 写 `thinking.signature`，`Reason` 写“签名来自别家格式”。
3. 设计稿 9.3 说签名的 `Model` 和本次模型不同时也丢。本步照做：`Ext[responses].Model` 和 `r.Model` 不同就丢，`Reason` 写“签名来自另一个模型”。
4. 签名里的账号标记和这次的账号（`r.Account`）不同时也丢，`Reason` 写“签名来自另一个账号”。理由：推断加密推理内容按账号绑定（设计稿 5.5），换号后原样带回会让上游回 400 `invalid_encrypted_content`。本步挑号是轮流的，两个账号时相邻两轮常常换号。签名里没有账号标记（旧版写的）时不比，靠 error 规则 `codex.400-encrypted-content` 兜底：删掉思考块，同一个账号再试 1 次。

**中间解说（commentary）的 `phase` 也靠签名带回。**responses 格式包给 commentary 文字块的 `Ext[responses].Known` 放 `phase`。`codec/claude` 写完这个文字块后补一个只有签名的思考块（`dir=prev`，`kind=text`）。客户端下一轮带回时挂回文字块，responses 格式包按它把这段文字单独写成一条带 `phase: commentary` 的 assistant 消息，不和最终回答混在一起。代价：客户端多看到一个文字为空的思考块。

**最终回答（`phase: final_answer`）不补。**真上游给最终回答也标 phase（2026-11-19 实测，见 18.1）。以前只要有 phase 就放进 `Ext`，每个回答后面都多一个空思考块；`claude -p` 把最后一块当结果，结果成了空字符串。现在只有 phase 不是 `final_answer` 时才放进 `Ext`。最终回答的 `Block.Phase` 照旧记 `final_answer`；下一轮发回上游时不带 phase。

`SigPack` 的 `dir`、`kind` 两个字段是给“只有签名的块”用的（设计稿 9.3）。实现步用上了：别家签名挂在文字块或工具调用块上时，`codec/claude` 在那个块后面补一个只有签名的思考块（`dir=prev`），读请求时再挂回相邻的块。第二轮审查后，commentary 的 `phase` 走这条路径（见上）。

**没核实（推断）：**Claude Code 会不会原样带回文字为空的思考块（设计稿 9.10 第 3 条）。实现步用 60 个抓包看有没有空思考块；上线前用真实 Claude Code 跑一轮确认。

## 九、responses 格式转换要点

### 9.1 请求体

`codec/responses` 的 `EncodeRequest` 照设计稿 9.2 的字段表，固定这几项：

| 字段 | 值 | 出处 |
|---|---|---|
| `store` | `false` | 设计稿 5.9 W1 |
| `stream` | `true` | W2 |
| `include` | `["reasoning.encrypted_content"]` | W3 |
| `prompt_cache_key` | `r.UpstreamSession`；为空就不写 | W4、第六节 |
| `instructions` | `System` 里的文字块，用 `\n\n` 连起来 | 任务要求 |
| `parallel_tool_calls` | `ParallelTools`，nil 时写 `true` | CPA `codex_claude_request.go` 第 591 行 |
| `reasoning.effort` | 按设计稿 9.6 换算 | — |

`instructions` 有一处和 CPA 不同：CPA 把系统提示写成开头的 `developer` 消息，`instructions` 留空。Codex 后端收不收任意的 `instructions`，没核实（设计稿 5.9“没核实的”第 2 条）。实现步两种都写进测试，默认按任务要求用 `instructions`。

设计稿 5.9 的 W5 到 W11（删多余字段、改 `system` 角色等）是给同格式透传用的。本步上游请求全是 `codec/responses` 生成的，不会出现那些字段，执行器不做 `wireBody`。以后接 `/v1/responses` 入口时再加。

`tool_result` 的 `is_error`：responses 格式没有这个字段。为真时在第一段文字前加 `Error: `（没有文字就补一段 `Error:`），丢弃清单记一条改写（第二轮审查改；以前只记丢弃，模型看不出工具失败了）。例子：内容 `exit 1` 发出去是 `Error: exit 1`。

### 9.2 网页搜索

**本步不转换。**`codec/responses` 的 `EncodeRequest` 遇到 `Kind == web_search` 的工具，返回错误。pipeline 回客户端 400，信息写“rosetta 还不支持网页搜索工具（web_search）”。

理由：Claude Code 的 WebSearch 是一个普通的客户端工具；它另发一个只带服务端 `web_search_*` 工具的请求去搜索。只把这个工具删掉（记 Dropped），模型会不搜就编答案。回 400，用户能看到原因。

### 9.3 工具名

1. 超过 64 个字符的工具名缩短（照 CPA `codex_claude_request.go` 第 690、786 行的做法），“短名 → 原名”写进 `r.ToolNames`。
2. 历史消息里的 `tool_use` 用同一张表换成短名。
3. `DecodeStream` 读 `r.ToolNames` 换回原名。客户端看到的永远是原名。
4. 同一个请求里缩短后撞名时，加编号区分。缩短必须确定：同样的工具表，每次得到同样的短名（缓存才能命中）。

### 9.4 流

照设计稿 9.4“responses 格式的流 → 中间格式事件”那张表。本步要处理的事件：`response.created`、`response.output_item.added`、`response.output_item.done`、`response.content_part.added`、`response.content_part.done`、`response.output_text.delta`、`response.reasoning_summary_text.delta`、`response.reasoning_summary_part.added`、`response.function_call_arguments.delta`、`response.function_call_arguments.done`、`response.completed`、`response.incomplete`、`response.failed`、`error`。其余只带原事件。

`response.failed` 和 `error` 在还没写内容时由 `Failure()` 报出。状态码推断：`server_is_overloaded`、`service_unavailable_error` → 503；`rate_limit_exceeded` → 429；其余 → 502（照设计稿 4.3）。

**事件名和字段来自 CPA、sub2api 源码，没用真实抓包核对（推断）。**假服务也按源码合成。

## 十、各包的签名

函数体在第 2 步的设计步里是 `todo`。已经实现的标“已实现”。

### 10.1 core（已实现）

```go
type Format string
const FormatClaude Format = "claude"; FormatResponses Format = "codex"
type Account struct { ID, Upstream, Credentials string } // Credentials 是绝对路径
```

### 10.2 codec

```go
type Entry interface {
	Format() core.Format
	DecodeRequest(body doc.Body, h http.Header) (*ir.Request, error) // body 已解析，不再解析一遍（17.3）；error = 客户端的错，回 400
	SessionOrder() []string                                       // 会话标识候选名的默认顺序
	EncodeStream(out Out, stream bool) StreamEncoder
}
type Upstream interface {
	Format() core.Format
	EncodeRequest(r *ir.Request) (body []byte, dropped ir.Dropped, err error) // 只改 r.ToolNames
	DecodeStream(r *ir.Request) StreamDecoder
	ParseError(status int, h http.Header, body []byte) ir.ErrorInfo
}
type Out interface { Head(status int, h http.Header); Event(ev *doc.Event) }
type StreamDecoder interface {
	Feed(ev *doc.Event) ([]ir.Event, error)
	Finish() (evs []ir.Event, complete bool)
	Failure() *ir.Failure
}
type StreamEncoder interface {
	Write(evs ...ir.Event); WroteContent() bool; Reset()
	Fail(e ir.ErrorInfo); StreamError(e ir.ErrorInfo)
	Rewrites() map[string]int; Close() error
}
```

### 10.3 codec/claude

```go
type Codec struct{}                       // 实现 codec.Entry
func ErrorBody(e ir.ErrorInfo) []byte     // {"type":"error","error":{"type":"rate_limit_error","message":"…"}}
func (Codec) EncodeRequest(r *ir.Request) ([]byte, ir.Dropped, error) // 实现步加的：给往返测试用，以后接 claude 上游也用
```

错误种类到 claude 错误类型：`invalid_request` → `invalid_request_error`，`authentication` → `authentication_error`，`permission` → `permission_error`，`not_found` → `not_found_error`，`request_too_large` → `request_too_large`，`rate_limit` → `rate_limit_error`，`overloaded` → `overloaded_error`，`timeout`、`api_error` → `api_error`。

非流式（`stream: false`）：上游仍然流式，`EncodeStream` 攒事件，`Close` 时拼成一条 Messages 回复，`Out.Event` 写一次（事件名为空）。

### 10.4 codec/responses

```go
const MaxToolName = 64
type Codec struct{ SystemAsDeveloper bool } // 实现 codec.Upstream；SystemAsDeveloper 为真时照 CPA 把系统提示写成开头的 developer 消息
var ErrWebSearch = errors.New("rosetta 还不支持网页搜索工具（web_search）") // EncodeRequest 遇到网页搜索工具时返回
```

### 10.5 executor

```go
type Executor interface {
	Format() core.Format
	Build(ctx context.Context, acct core.Account, req Request) (*doc.Request, error)
	Send(ctx context.Context, acct core.Account, req *doc.Request) (*Result, error)
	Refresh(ctx context.Context, acct core.Account, sent *doc.Request) error // sent：回 401 的那次请求；令牌已经换过就不刷新
	Check(acct core.Account) error                                          // 第二轮审查加的：不发请求，查凭据能不能用
}
type UsageReader interface { Usage(h http.Header) []store.UsageWindow } // 可选：从上游回复头读用量（第十九节）
type Request struct { Body []byte; Model, RequestID, UpstreamSession string; Headers HeaderLayers } // HeaderLayers 见 18.3
type ModelLister interface { Models(ctx, acct, client, headers HeaderLayers) ([]ModelEntry, error) } // 可选：拉模型清单（18.6；11-25 删了 VersionSource 和 version 参数）
type Result struct { Status int; Header http.Header; Body io.ReadCloser }
type AuthReason string // relogin、needs_human、missing
type AuthError struct { Account string; Reason AuthReason; Err error }
func IsAuth(err error) (*AuthError, bool)
```

### 10.6 executor/openai

```go
const DefaultBaseURL = "https://chatgpt.com/backend-api/codex" // POST {BaseURL}/responses
const DefaultTokenURL = "https://auth.openai.com/oauth/token"
const DefaultClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
const DefaultSkew = 3 * time.Minute
const DefaultVersion = "0.171.0" // 18.2
var DefaultProfile = map[string]string{"User-Agent": "codex_cli_rs/{version} (…)", "Originator": "codex_cli_rs", "Version": "{version}"}
type Options struct { BaseURL, TokenURL, VersionURL, ClientID string; Skew time.Duration; Client *http.Client; Creds oauth.Store; Now func() time.Time; Profile map[string]string; Version func() string }
func New(opt Options) *Executor // opt.Creds 必须给；令牌的读、刷、拦用 executor/oauth（第二十一节）
func FillCredential(c store.Credential) store.Credential // 导入时补齐过期时刻、账号编号、state（第七节）
func (*Executor) Usage(h http.Header) []store.UsageWindow // 实现 executor.UsageReader（第十九节）
```

`Build` 写的头，按这个顺序（后写的覆盖先写的）：

1. 身份档案：`DefaultProfile`。默认身份照 sub2api 的规范身份，是待定问题第 14 条的推荐，用户还没定。
2. `req.Headers`（配置 `upstreams[].headers` 等，完整的层见 18.3）：覆盖档案；值为空串表示不发这个头。
3. 固定头：`Content-Type: application/json`、`Accept: text/event-stream`、`Authorization: Bearer <令牌>`、`Chatgpt-Account-Id`、`Session_id`（= `UpstreamSession`，空就不写）。

不转发客户端的 `User-Agent`（设计稿 5.9）。设计稿 4.5 的 6 步请求头流水线（透传白名单、头顺序）本步不做：Codex 走 HTTP/2，头顺序推断不生效。

`Options.Profile`（实现步加的）：身份档案，nil 时用 `DefaultProfile`。组装根以后可以从配置读；刷新请求也用它的 `User-Agent`、`Originator`。

**请求头对照**（实现步逐项查源码；只读源码，没发过真实请求）。sub2api 一栏看的是 Claude 消息桥（`/v1/messages` 转 Codex），CPA 一栏看的是普通 Codex 请求。

| 头 | rosetta 发什么 | sub2api | CPA | 备注 |
|---|---|---|---|---|
| 地址 | `POST {BaseURL}/responses`，默认 `https://chatgpt.com/backend-api/codex/responses` | 同（`openai_gateway_service.go` 第 31 行） | 同 | |
| `Content-Type` | `application/json` | 同（`openai_gateway_forward.go` 第 1515 行） | 同（`codex_executor_request.go` 第 517 行） | |
| `Accept` | `text/event-stream` | 同（`openai_gateway_forward.go` 第 1473 行） | 流式同（第 560 到 564 行） | |
| `Authorization` | `Bearer <access_token>` | 同 | 同（第 518 行） | |
| `Chatgpt-Account-Id` | 凭据 `account_id`；空时取 `id_token` 的 `chatgpt_account_id`；都没有就不发 | 同（`openai_chatgpt_headers.go` 第 12 行） | 取凭据的 `account_id`（第 573 到 578 行） | |
| `Session_id` | 上游会话值（32 个十六进制字符）；空就不发 | `session_id`，值是会话哈希转成的 UUID 格式（`openai_gateway_messages.go` 第 384 到 390 行） | `Session-Id`（连字符），值是缓存编号（第 231 行） | **差异，没核实**：上游认不认 32 位十六进制、认哪种写法。HTTP/2 头名都转小写，`Session_id` 发出去是 `session_id` |
| `Conversation_id` | 不发 | 消息桥不发：客户端没带就删掉（`openai_gateway_messages.go` 第 403 到 405 行） | 不发 | |
| `User-Agent` | 档案：`codex_cli_rs/{version} (Ubuntu 22.4.0; x86_64) xterm-256color`（`{version}` 见 18.2；以前写死 0.146.0） | 同（规范身份，`openai_gateway_service.go` 第 40 到 44、64 行） | `codex-tui/0.154.0 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.154.0)`（第 32 行） | 用户还没定用哪个（待定第 14 条）；配置 `headers` 能改 |
| `Originator` | 档案：`codex_cli_rs` | 同（`openai_codex_identity.go` 第 225 到 238 行） | `codex-tui`（第 33、571 行） | 同上 |
| `Version` | 档案：`{version}`（以前写死 0.146.0） | 同 | 不发默认值，只转发客户端的（第 548 行） | |
| `OpenAI-Beta` | 不发 | 消息桥补 `responses=experimental`（`openai_codex_identity.go` 第 193 行；注释说缺了回 404，issue #3901） | 不发 | **没核实**。上游回 404 时先在配置 `headers` 里加这一项试 |
| `X-Codex-Beta-Features` | 不发 | OAuth 号补 `remote_compaction_v2`（`openai_compact_body_signal.go` 第 144 到 160 行） | 只转发客户端的 | 本步不做远程压缩 |
| `X-Codex-Routing-Hint` | 不发 | 按请求体的模型补（`openai_routing_hint.go` 第 74 行） | `model=<模型名>`（第 606 行起） | 没核实上游要不要 |
| `Connection` | 不写（Go 默认长连接） | 不写 | `Keep-Alive`（第 565 行） | HTTP/2 不用这个头 |
| `Accept-Encoding` | 不写（Go 自动加 `gzip` 并解压） | 不写 | `gzip, deflate, br, zstd`，请求体可能 zstd 压缩（第 224 到 229 行） | |
| 客户端的头 | 默认一个都不转发；配置 `pass_headers` 写了的原样转（18.3） | 白名单转发 | 转发几个 Codex 专用头 | 客户端是 Claude Code，没有 Codex 专用头 |

刷新请求的头：`Content-Type: application/x-www-form-urlencoded`、`Accept: application/json`（CPA `openai_auth.go` 第 245、246 行），加档案的 `User-Agent`、`Originator`（sub2api `repository/openai_oauth_service.go` 第 99 到 103 行）。不发 `Version`：sub2api 注释说真实 Codex 在凭据接口不发它（`openai_codex_identity.go` 第 87 到 96 行）。

### 10.7 pool

```go
const MaxCooldown = 8 * 24 * time.Hour
type Reason string // window_exhausted、rate_limited、auth、capacity、manual
type Cooldown struct { Account string; Until time.Time; Reason Reason; Rule string }
func New(now func() time.Time) *Pool
func (p *Pool) Persist(ctx context.Context, st CooldownStore, log *slog.Logger) error // 第十九节：读回没到期的冷却，以后每次冷却写进 st
func (p *Pool) Pick(accts []core.Account, exclude map[string]bool) (core.Account, error)
func (p *Pool) Cool(c Cooldown)
func (p *Pool) Active() []Cooldown
func (p *Pool) SetProbe(f func(core.Account) bool) // 第二轮审查加的：auth 原因的冷却，挑号时先问它，能用就撤
var ErrNoAccount, ErrAllExcluded error
type AllCoolingError struct { Until time.Time; Reason Reason }
```

`Pick` 按上游轮流挑（round-robin），跳过排除的、在冷却的。账号表不存在 `pool` 里，每次从数据库读进内存的那份（`store.Roster`）传进来，所以加号不用重启。

实现步加的（给 pipeline 的 `cooldown` 操作用，不含厂商知识）：

```go
type Spec struct { Until, Seconds string; For, Min, Max time.Duration } // until、seconds 是模板求值后的字符串
func (p *Pool) Until(s Spec) (time.Time, bool) // 算冷却到哪个时刻；false 表示不冷却
func (p *Pool) Now() time.Time                 // 账号池的时钟，测试能换
func ParseReason(s string) (Reason, bool)      // 检查规则里写的冷却原因
```

冷却规则：

1. `Until` 的取值顺序：`until` → `seconds` → `for`，取第一个有效的。
   - `until`：Unix 秒（整数或小数）或 RFC 3339 时刻，必须晚于现在。
   - `seconds`：大于 0 的数。
   - `for`：大于 0 的时长。
2. 再按 `min`、`max` 截，最后不超过 8 天。
3. 例子：Codex 回 429，`resets_at` 是 5 小时后，`resets_in_seconds` 是 18000。规则写 `until: '${get("error.resets_at")}'`，冷却正好到 `resets_at`。`resets_at` 缺失或已过去，就用 `resets_in_seconds`；也缺失，就用 `for: 1h`。
4. `Cool`：同一个账号只延长不缩短；时刻不晚于现在的不生效；超过 8 天截到 8 天。
5. `Pick`：没被排除的账号一个都没有时回 `ErrAllExcluded`；有没被排除的、但全在冷却时回 `*AllCoolingError`（带最早恢复的时刻和原因）。冷却到点的记录在 `Pick`、`Active` 里顺手删掉。

### 10.8 config（解析已实现）

```go
type Config struct { Listen, Database string; Upstreams []Upstream; SessionID map[core.Format][]string; Limits Limits } // 第十九节去掉 Keys、Accounts，加 Database
type Upstream struct { Name, Executor string; Models Models; BaseURL, TokenURL, VersionURL string; Headers map[string]string; … } // 全部键见 18.4
type Limits struct { MaxAttempts int; MaxBodyBytes int64; FirstByteTimeout, IdleTimeout, MaxRetryWait time.Duration }
var Defaults Limits
var Keys []string                        // 宿主占用的顶层键
func Host() *chain.HostConfig            // 已实现
func Of(s *chain.Snapshot) *Config       // 已实现
func Parse(dir string, nodes map[string]*yaml.Node) (*Config, error) // 已实现
func (c *Config) Route(model string, listed Listed) (*Upstream, bool) // models: auto 的上游查模型清单（18.4）
// 第十九节：KeyBySHA256、AccountsOf 搬到 store.Roster
```

### 10.9 pipeline

```go
type Deps struct {
	Entries   map[core.Format]codec.Entry
	Upstreams map[core.Format]codec.Upstream
	Executors map[string]executor.Executor // 按上游名
	Pool      *pool.Pool
	Listed    config.Listed   // 18.6
	Recorder  *store.Recorder // 第十九节：请求记录和用量；nil 时不记
	Log       *slog.Logger
	Now       func() time.Time
	NewID     func() string
}
func New(d Deps) *Pipeline
type Inbound struct { Snap *chain.Snapshot; Roster *store.Roster; Entry core.Format; Key string; Client *doc.Request }
func (p *Pipeline) Serve(ctx context.Context, in Inbound, w http.ResponseWriter)
func (p *Pipeline) Reject(w http.ResponseWriter, snap *chain.Snapshot, entry core.Format, e ir.ErrorInfo)

// error 阶段
const OpCooldown, OpSwitchAccount, OpRetrySame, OpReturn = "cooldown", "switch_account", "retry_same", "return"
type Then string // return、switch_account、retry_same
type Decision struct { Rule string; Then Then; Cool bool; CoolUntil time.Time; CoolReason pool.Reason
	Times int; Wait time.Duration; WaitHeader string; Refresh bool; Fixes []string }
func Register(r *ops.Registry) error
const FixStripThinking = "strip_thinking"
var Fixes map[string]string // 认识的修正名 → 说明
```

决定操作的写法检查在加载时做（`rules check` 能查出来）：`cooldown` 的 `reason` 必须是 `pool.ParseReason` 认识的；`until`、`seconds`、`for` 至少写一个；`for`、`min`、`max` 是大于 0 的时长。`retry_same` 的 `times` 默认 1；`fixes` 只能写 `Fixes` 里的名字。`switch_account`、`return` 只能写 `true`。

一条规则里写了几个做法时，按 `return` > `retry_same` > `switch_account` 取一个；`cooldown` 和它们可以同时有。

`retry_same` 带 `refresh: true` 时，刷新失败不发请求，直接拿“`kind: auth` 的失败”再跑一次 ⑦（5.5 第 3 条）。

`Out` 的实现（`pipeline/out.go`）：先跑 ⑥ `client_out`，再写到连接上，每个事件 flush 一次。回复头攒到第一个事件才写，所以第一个事件的 ⑥ 规则还能改头。回复的 `Content-Type` 是 `text/event-stream` 时用 `doc.EncodeEvent` 写 SSE；否则只写事件的报文体（非流式回复、错误体）。pipeline 不看格式名，只看这个头。

### 10.10 server

```go
type Route struct { Pattern string; Entry core.Format } // 例：{"POST /v1/messages", claude}
type Deps struct { Loader *chain.Loader; Rosters *store.RosterLoader; Store store.Store; Pipeline *pipeline.Pipeline; Pool *pool.Pool; Catalog *catalog.Catalog; Routes []Route; Log *slog.Logger }
func New(d Deps) *Server // 第十九节改成 Deps
func (s *Server) Handler() http.Handler
```

1. key 从 `x-api-key` 或 `Authorization: Bearer` 读。两个都有时用 `x-api-key`。
2. 请求体超过 `limits.max_body_bytes` 回 413（`request_too_large`）。
3. SSE 每个事件 flush 一次（`http.Flusher`）。
4. 客户端断开：用 `r.Context()`，pipeline 跟着取消上游请求。
5. 鉴权以后，从客户端请求的副本里删掉 `X-Api-Key`、`Authorization`。所以规则、日志都看不到客户端的 key（整合步加的）。
6. 数据库里一个 key 都没有时，全部请求回 401。key 按数据库里的 sha256 查（第十九节）。
7. `GET /healthz`：不鉴权，200，只回 `{"ok":true,"version":3}`。`ok` 是最近一次加载配置成功。
8. `GET /status`（第二轮审查加的）：要 key（和 `/v1/messages` 一样），否则回 401。正文例子：`{"version":3,"last_error":"","cooldowns":[{"account":"cx01","until":"2026-11-28 02:17:30","left":"191h59m30s","reason":"window_exhausted","rule":"codex.429-usage-limit"}]}`。`until` 是北京时间。理由：账号名、冷却原因、加载错误（可能带本机路径）不该谁都能看。第十八节加了 `upstreams`（版本号和模型清单状态）和 `POST /sync`（18.7）。

### 10.11 app、cmd/rosetta

```go
func ChainOptions(obs chain.Observer) chain.Options // 内置操作 + script + 4 个决定操作 + 宿主配置段
var Routes = []server.Route{{Pattern: "POST /v1/messages", Entry: core.FormatClaude}}
type Options struct { Log *slog.Logger; Client *http.Client; Now func() time.Time; Poll time.Duration } // 整合步加的
type Gateway struct { Loader *chain.Loader; Store store.Store; Rosters *store.RosterLoader; Pool *pool.Pool; Catalog *catalog.Catalog; Handler http.Handler; Listen string }
func (g *Gateway) CheckCredentials() []error   // 第二轮审查加的：查每个账号的凭据，serve 启动时用
func CheckCredentials(s *chain.Snapshot) []error // 同上，rules check 用
func New(dir string, o Options) (*Gateway, error) // 建好全部对象，不监听；Serve 和端到端测试都用它
func (g *Gateway) Close() error                   // 第十九节：写完请求记录和用量，关数据库
func OpenStore(cfg *config.Config) (store.Store, error) // 第十九节：打开配置 database 指的数据库
func AddAccount(ctx context.Context, st store.Store, cfg *config.Config, a store.Account, c store.Credential) error // 第十九节：account add 用
func Serve(ctx context.Context, dir string, log *slog.Logger) error
```

执行器只在 `New` 里按启动时的配置建。所以热加载时新加的上游没有执行器，请求回 503“上游 X 没有执行器”；改上游的 `executor`、`base_url`、`token_url` 都要重启。

```
rosetta serve <配置目录>
rosetta rules check <配置目录>      # 现在也查宿主配置、error 规则和数据库里每个账号的凭据
rosetta account add|list|del <配置目录> …   # 第十九节
rosetta key add|list|del <配置目录> …
rosetta rules test <配置目录> <样本> …
```

`app.Serve` 的步骤：`chain.NewLoader(dir, ChainOptions(…))` → 按配置 `upstreams` 建执行器（`executor: openai` 建 `executor/openai`，`base_url`、`token_url` 传进去）→ 建 pool、pipeline、server → `go loader.Watch(ctx)` → `http.Server` 监听 `listen`，`ctx` 取消时优雅关闭（最多等 30 秒）。

### 10.12 testsupport/fakecodex

```go
func New(t testing.TB) *Server            // URL 下有 /responses 和 /oauth/token
func (s *Server) Push(r ...Reply)         // 排 /responses 的回复，按顺序用完；排空了回 500
func (s *Server) PushToken(r ...Reply)    // 排 /oauth/token 的回复
func (s *Server) Requests() []Recorded    // 收到的全部请求
type Reply struct { Status int; Header http.Header; Body string; Events []Event; Hang bool }
type Event struct { Name, Data string }
type Recorded struct { Path string; Header http.Header; Body []byte }
func Text(id, text string) Reply
func Reasoning(id, summary, encrypted, text string) Reply
func ToolCall(id, callID, name, args string) Reply
func UsageLimit(status int, resetsAt time.Time, inSeconds int) Reply
func Unauthorized() Reply
func Overloaded(inStream bool) Reply
func Token(access, refresh, accountID string, expiresIn time.Duration) Reply
func TokenReused() Reply
// 实现步加的：
const Model = "gpt-5.5"
func Stream(respID string, items ...Item) Reply // 一条完整的流，输出项按顺序
func ReasoningItem(id, summary, encrypted string) Item; func MessageItem(id, text string) Item
func CommentaryItem(id, text string) Item; func CallItem(id, callID, name, args string) Item
func Failed(respID, code, message string) Reply; func ErrorEvent(respID, code, message string) Reply
func Incomplete(respID, text, reason string) Reply; func ServerError() Reply
func FakeIDToken(accountID string) string
func (s *Server) Canceled() int // Hang 的回复等到客户端断开的次数
// 第二轮审查加的：
func InvalidEncryptedContent() Reply   // 400 invalid_encrypted_content
func RateLimited(retryAfter string) Reply // 429 rate_limit_exceeded，带 Retry-After
```

## 十一、配置格式

**11-26 改了：**上游去掉了，`upstreams` 换成 `plugin_settings`，号记用哪个插件。本节和上游有关的说法以第二十五节为准。

`rosetta.yaml` 新加 5 个顶层键（第十九节去掉 `keys`、`accounts`，加 `database`）。内核的 `script_ms`、`rules`、`classify`、`stages` 照旧。

```yaml
listen: 127.0.0.1:3000          # 只在启动时读
database: data/rosetta.db       # 数据库文件，相对配置目录；只在启动时读（第十九节）
plugin_settings:                 # 插件设置（第 2 层，11-26 起，第二十五节）：按插件名写
  codex:
    models: ["gpt-5*"]                  # 模型白名单；不写就按每个号的模型清单接
    # base_url: http://127.0.0.1:41234   # 号没写地址时用；测试指向假服务
    # token_url: http://127.0.0.1:41234/oauth/token   # 只在启动时读
    # headers: [{name: Originator, value: codex_cli_rs}]   # 插件的选项，见 18.3
session_id:                      # 不写就用格式包的默认顺序（6.3）
  claude: [metadata.user_id.session_id, header.x-claude-code-session-id]
limits:                          # 都可以不写，默认值见下
  max_attempts: 4
  max_body_bytes: 33554432       # 32 MB
  first_byte_timeout: 120s
  idle_timeout: 120s
  max_retry_wait: 30s
transport:                       # 连上游的连接池参数：每个号（节点）各一个池，对话请求和替这个号发的刷新、取资料、开通、拉清单都用它。
                                 # 都可以不写，默认值照 sub2api；只在启动时读
  max_idle_conns: 2560           # 全部主机加起来的空闲连接
  max_idle_conns_per_host: 120   # 每个主机的空闲连接（Go 默认只有 2）
  max_conns_per_host: 1024       # 每个主机的连接上限，含正在用的
  idle_conn_timeout: 90s
```

模型名映射写在规则里，不写死。例子（`examples/codex/rules/10-inbound.yaml`）：

```yaml
rules:
  - name: map-sonnet-to-gpt
    stage: inbound
    when: 'glob(get("model"), "claude-sonnet-*")'
    do:
      - json.set: {path: model, value: gpt-5.5}
```

热加载：`plugin_settings`（`token_url` 除外）、`limits` 改了就生效。`listen`、`database`、`token_url`、`transport` 改了要重启。账号和 key 不走热加载，走数据库的修订号（第十九节）。解析失败（不认识的键、名字重复、还写着 `keys` 或 `accounts`）整个配置不生效，旧快照继续用。改坏以后又改回和当前生效的一样，`last_error` 清空，日志记一行“配置已恢复”（kernel.md 4.7）。

配置的报错用 `rosetta.yaml` 的真实行号，不出现 Go 的类型名。例子：

```
rosetta.yaml 第 9 行：不再写 upstreams：上游去掉了（11-26），每个号记用哪个插件，一个号一份完整配置。改法：① 先跑 rosetta migrate <配置目录>：…
rosetta.yaml 第 12 行：不再写 accounts：号存在数据库里，用 rosetta account add <配置目录> <名字> --plugin <插件> --credentials <JSON 文件> 加
rosetta.yaml 第 31 行：limits 里的值 three 写法不对，要写整数
```

以前的占位 key 检查（对外监听时不许用 `change-me`）随 `keys` 一起删了：key 现在由 `rosetta key add` 随机生成，没有占位 key。

## 十二、和设计稿的差异

| # | 设计稿 | 本步 | 理由 |
|---|---|---|---|
| 1 | 一个 `Codec` 接口 4 件事，加 `Registry` | 拆成 `codec.Entry`、`codec.Upstream`；不要 `Registry`，pipeline 拿两个 map | 本步每个格式包只用一半；不写用不到的方法 |
| 2 | `Upstream` 没有 `ParseError` | 加 `ParseError` | “回最后一次真实上游错误”要取出错误信息，取法是格式知识，不能放 pipeline |
| 3 | `ir.RawEvent{Format, Event, Data}` | 用内核的 `*doc.Event` | ⑤⑥ 阶段的规则本来就作用在 `doc.Event` 上，不再转一次 |
| 4 | 执行器 `Build` 返回 `*http.Request`，`outbound` 再转一次 | `Build` 返回 `*doc.Request`，`Send` 收 `*doc.Request` | ④ 直接改它，不来回转换 |
| 5 | 中间格式阶段的规则按块名直接改 IR（`rules` 包，8 种动作） | IR 写成 JSON，用内核的 `json.*`、`block.*` 改，再读回（5.3） | 内核只认 `doc.Flow`；不另写一套动作 |
| 6 | `error` 阶段的 `cooldown`、`switch_account`、`retry_same` 是规则引擎内置的 | 宿主登记的 4 个操作，结论走 `Change` 带回（5.4） | 内核不知道账号；操作注册表是内核给的扩展口子 |
| 7 | 冷却范围有 `account`、`family`、`model` | 只有账号 | 本步一家上游、没有模型表 |
| 8 | 执行器请求头 6 步流水线、指纹档案（`identity` 包） | 执行器内置默认头加配置 `headers` 覆盖（10.6） | 本步一家上游；HTTP/2 上头顺序推断不生效 |
| 9 | 执行器做 W1 到 W11（`wireBody`） | 不做；`codec/responses` 生成时就写对 | 本步没有同格式透传（9.1） |
| 10 | `core.Outcome` | pipeline 内部类型 | 只有 pipeline 用 |
| 11 | 账号有 `Weight`、`Priority`、`MaxConc`、`Proxy` | 只有 `ID`、`Upstream`、`Credentials` | 本步不做粘性、并发上限、代理 |
| 12 | 配置一个 YAML 文件，`config.Holder` 热加载 | 宿主配置是 `rosetta.yaml` 的顶层键，跟内核快照一起热加载（第十三节） | 只有一套热加载 |
| 13 | 带网页搜索工具的请求转 sub2api | 回 400（9.2） | 本步没有 sub2api 回退 |
| 14 | `instructions` 写法跟 CPA（系统提示放 `developer` 消息） | 写 `instructions`（9.1） | 任务要求；两种都进测试 |
| 15 | 会话标识有兜底 `hash` | 不做 | 60 个抓包都带会话头 |
| 16 | 宿主包在 `internal/` 外的位置没定 | 全部放仓库根下 | `internal/` 不许有格式名 |
| 17 | 会话标识候选的默认顺序写在配置里 | 格式包的 `SessionOrder()` 给默认顺序，配置能覆盖 | 不写配置也能用 |
| 18 | 推理输入项带 `id` | 不带 `id`（第八节） | sub2api 注明 `store=false` 时带 `rs_` 编号会回 404 |
| 19 | 刷新回复缺新 refresh token 时 `state` 不变 | 写 `needs_human`（第七节） | refresh token 只能用一次，旧值可能已作废 |
| 20 | 没有真实上游错误时回什么没写 | 按 `kind` 回固定的错误（5.2 的表） | 客户端要看到清楚的原因 |
| 21 | 执行器随配置热加载 | 只在启动时建，加上游要重启（10.11） | 执行器带令牌刷新状态，热换会丢 |
| 22 | 窗口用满的冷却时长由 `codex_window` 算（两个窗口里取用满的、最长的） | 两条规则各读自己窗口的 `x-codex-*-reset-after-seconds` 头，secondary 排在前面 | 规则模板读头就够，不加函数。两个窗口都满时，推断 secondary 是 7 天窗口、等得更久（没核实） |
| 23 | `codex-429-usage-limit` 和 `-usage-limit-secs` 两条 | 合成一条 | `cooldown` 本来就按 `until` → `seconds` → `for` 取第一个有效的 |
| 24 | 修正函数有 `strip_thinking`、`downgrade_tool_blocks` | 只做 `strip_thinking` | `downgrade_tool_blocks` 是 Antigravity 用的，本步没有 |
| 25 | 换号后靠 `codex-400-encrypted-content` 删思考块重试 | 签名带账号标记，生成请求时就丢掉别的账号的思考块；error 规则只兜底 | 本步没有粘性会话，轮流挑号，两个账号时相邻两轮常换号。预先丢省掉一次 400 |
| 26 | `/status` 显示冷却和“要重新登录” | `/healthz` 只回是否健康和版本；`/status` 要 key 才给冷却明细 | 账号名、加载错误里的本机路径不该谁都能看 |
| 27 | 令牌不可用一律冷却 8 天 | 加 `credentials` 种类（文件读不了）冷却 10 分钟；两种冷却在凭据改好后都提前撤 | 写错一个路径不该让用户等 8 天或重启 |
| 28 | 刷新“结果未知”包括网络错 | 请求肯定没发出（DNS、连接没建起来）不算，不写 `state` | 设计稿原文是“发出去了，但超时或网络错”；没发出去时服务器没见过这个 refresh token |
| 29 | `features-v1.md` 8.5 建议加 5xx、408、403、404 的通用规则 | 不加 | 没规则命中时本来就回错；要不要换号、冷却，等见过真实回复再定 |
| 30 | `tool_result.is_error` 没说怎么写 | 输出前加 `Error: `，丢弃清单记改写 | responses 格式没有这个字段；只记丢弃，模型看不出工具失败了 |

## 十三、内核改动

本步给内核加了一样东西：`chain.HostConfig`。

```go
type HostConfig struct {
	Keys  []string                                                  // 宿主占用的 rosetta.yaml 顶层键
	Parse func(dir string, nodes map[string]*yaml.Node) (any, error) // 出错整个配置不生效
}
// chain.Options 加 Host *HostConfig；chain.Snapshot 加 Host any
```

第二轮审查又改了一处：`Loader.Reload` 在“改坏以后又改回当前生效的内容”时清空 `LastError` 并通知一次，`Status` 加 `Recovered`（kernel.md 第八节第 6 条）。没有格式名。

`HostConfig` 的约定：

1. 内核读 `rosetta.yaml` 时，把 `Keys` 列的顶层键摘出来交给 `Parse`，其余键照旧严格检查。
2. `Parse` 的结果放进 `Snapshot.Host`。宿主用 `config.Of(snap)` 取。
3. 没给 `Host` 时，这些键仍算“不认识的键”，加载失败（行为和以前一样）。
4. 内核不知道这些键的意思，没有格式名。测试：`internal/chain/host_test.go`。
5. kernel.md 4.7 已补上。

## 十四、后面并行步骤的约定

### 14.1 文件归属

每一步只改自己的文件，只 `git add` 自己的文件，只跑自己包的测试（`go test ./codec/claude/...` 这样）。

| 步骤 | 拥有的文件 | 只读依赖 |
|---|---|---|
| 格式 claude | `codec/claude/**` | `codec`、`codec/ir`、`core`、`internal/doc` |
| 格式 codex | `codec/responses/**` | 同上 |
| 执行器 | `executor/openai/**`、`executor/executor.go` 的实现细节（不改签名） | `core`、`internal/doc` |
| 假服务 | `testsupport/fakecodex/**` | 无 |
| 账号池和配置 | `pool/**`、`config/**`（`KeyBySHA256`、`Route`、`AccountsOf`） | `core`、`internal/chain` |
| pipeline | `pipeline/**` | 上面全部的接口 |
| server 和组装 | `server/**`、`app/**`、`cmd/rosetta/main.go` 的 `serve` 部分、`examples/codex/**` | 全部 |

规矩：

1. **签名不改。**本文第十节和代码里的公开签名是并行步骤之间的约定。要改，先改本文第十节，再通知其他步骤。
2. **`codec/ir`、`codec/codec.go`、`core`、`executor/executor.go` 的公开类型只在本设计步改。**并行步骤发现缺东西，在自己的报告里写清，由合并步统一改。
3. **删掉 `todo`。**实现步把自己包里的 `errTodo`、`panic("todo…")` 全部删掉，跳过的测试改成真测试。
4. **内核不动。**`internal/**` 只有合并步能改，改了要改 kernel.md。

### 14.2 测试和样本

1. **提交进仓库的样本全部合成。**放在各包的 `testdata/`：
   - `codec/claude/testdata/`：Claude Code 请求（纯文字、工具调用、带 `rs1` 签名的思考块、带真 Claude 签名的思考块、带 `web_search` 工具、`stream: false`）。
   - `codec/responses/testdata/`：codex 流（文字、推理加摘要、推理无摘要、工具调用、两个工具调用交错、`response.failed`、`response.incomplete`）。
   - 文字内容自己写，不从真实抓包里抄对话。
2. **真实抓包只在 `testdata/private/`**（`.gitignore` 里），例如 `testdata/private/cap/` 的 60 个 Claude Code 请求。测试读它时，文件不存在就 `t.Skip`。
3. **不连真实上游。**全部测试用 `testsupport/fakecodex`。不读 `~/.codex/auth.json`、`~/.config/qts/account.toml`、`~/.config/mdl/token`。测试用的凭据文件在 `t.TempDir()` 里现写，令牌是假值（例如 `test-access-1`）。
4. **测试和日志里不打印令牌。**断言令牌头时比较值，失败信息里写 `***`。
5. **端到端测试**（pipeline 步）：`fakecodex` + 真的 `codec/claude`、`codec/responses`、`executor/openai`、`pool`，跑完一轮工具调用：
   - 第 1 轮：用户问话 → 上游回推理 + 工具调用 → 客户端收到带 `rs1.responses.` 签名的思考块和 `tool_use`（原工具名）。
   - 第 2 轮：客户端带回思考块和 `tool_result` → 假服务收到的 `input` 里有原样的 `reasoning`（`encrypted_content`、`id`）和 `function_call_output` → 上游回文字。
   - 再加：429 `usage_limit_reached` 换号并冷却到 `resets_at`；只有一个账号时回真实的 429；401 刷新后重试；刷新回 `refresh_token_reused` 后不再刷新；客户端断开取消上游请求。

### 14.3 检查

1. 每次提交前跑 `scripts/check.sh`，全部检查都过（第 3 步起是五项，第 5 项是分配次数闸门）。`gofmt` 现在查 `go list ./...` 的全部目录。
2. 不加 `//nolint`，不放宽 `.golangci.yml`。
3. 厂商名检查：`grep -rniE "claude|codex|gemini|anthropic|openai" internal cmd pipeline pool config server | grep -v _test` 没有输出。
4. 提交信息中文，结尾一行 `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`。不加远端，不推送。

## 十五、整合结果（第 2 步收尾）

**先说结论：**pipeline、server、`app`、`rosetta serve` 都实现了。端到端测试用 `examples/codex/rules` 的原文件，跑在假 Codex 服务上，全部通过。全部测试没连真实上游，没读真实凭据。

### 15.1 整合时改的地方

1. `config` 的 `KeyBySHA256`、`Route`、`AccountsOf` 还是 todo，整合步补上了。`KeyBySHA256` 每个 key 都用固定时间比一遍。
2. `pipeline` 的 4 个决定操作、`Serve`、`Reject`、`Out` 都实现了（10.9）。
3. `server` 鉴权后删掉客户端的 key 头（10.10 第 5 条）。
4. `app` 加了 `New`、`Options`、`Gateway`、`Routes`（10.11）。
5. `codec/responses` 的流解析器不发 `EvError` 事件。pipeline 每喂一个事件、流结束时都查 `Failure()`。
6. 各包的接口没有对不上的地方，`codec/ir`、`codec/codec.go`、`core`、`executor/executor.go` 没改。

### 15.2 端到端测试（`app/e2e_test.go`、`app/failure_test.go`）

| 测试 | 查什么 |
|---|---|
| `TestToolCallRoundTrip` | 第 1 轮：上游回推理 + 工具调用，客户端收到 SSE：思考块（摘要文字，签名以 `rs1.responses.` 开头）和 `tool_use`（原工具名 `Read`），停止原因 `tool_use`。上游请求的模型是映射后的 `gpt-5.5`，`instructions` 是系统提示，`prompt_cache_key` 和 `Session_id` 头相同。第 2 轮：客户端带回思考块和 `tool_result`，上游收到的推理项和第 1 轮回的相同（只少 `id`），后面是原样的 `function_call` 和 `function_call_output`；两轮的 `prompt_cache_key` 相同 |
| `TestNonStreamAndIRStage` | `stream: false` 回一条 JSON；`request` 阶段的规则改中间格式的系统提示，上游收到改过的 `instructions` |
| `TestUsageLimitSwitchesAccount` | 429 `usage_limit_reached`：cx01 冷却到 `resets_at`（规则 `codex.429-usage-limit`），换 cx02 成功；`/status` 列出冷却 |
| `TestSingleAccountReturnsRealError` | 只有一个账号：回上游真实的 429 和错误文字，上游只收到 1 个请求 |
| `TestUnauthorizedRefreshesAndRetries` | 401：强制刷新 1 次，用新令牌重试同一个账号；凭据文件换成新令牌 |
| `TestRefreshReusedStopsRefreshing` | 刷新回 `refresh_token_reused`：凭据 `state` 写 `relogin`，回真实的 401，账号冷却 8 天；下一个请求回 429“账号都在冷却”，不再发刷新请求 |
| `TestClientDisconnectCancelsUpstream` | 客户端读到第一个文字增量后断开，假服务 3 秒内看到上游请求被取消 |
| `TestWebSearchRejected` | 带网页搜索工具：回 400，文字里有 `web_search`，不发上游 |
| `TestStreamFailedSwitches` | 200 以后流里来了 `server_is_overloaded`：还没写内容，换号重试 |
| `TestIncompleteStream` | 流没结束就断了：回 502 |
| `TestErrorAfterContent` | 写过内容以后流断了：不重试，流里最后一个事件是 `error` |
| `TestFirstByteTimeout` | 第一个内容块迟迟不来：200 毫秒后取消上游请求，回 504 |
| `TestStageRules` | `outbound` 加的头发到上游；`response_raw` 改的事件到客户端；`client_out` 改的回复头生效 |

另有：`pipeline` 的 `TestDecide`、`TestDecideOpErrors`（决定操作的结论和加载时报错），`server` 的 key 鉴权、413、`/healthz` 和 `/status`，`app` 的 `Serve` 优雅退出和 `examples/codex` 能加载。

### 15.3 用法

```
go build -o rosetta ./cmd/rosetta
./rosetta rules check examples/codex     # 查配置、规则、内嵌样例、凭据文件
./rosetta serve examples/codex           # 监听 rosetta.yaml 的 listen，Ctrl+C 或 SIGTERM 优雅退出
```

准备 key、凭据文件、模型名映射见 `examples/codex/README.md`。Claude Code 这边设 `ANTHROPIC_BASE_URL=http://127.0.0.1:3000` 和 `ANTHROPIC_API_KEY`。

### 15.4 没做、没核实的

1. **中间格式阶段太慢**：1 MB 约 40 毫秒（5.3），超过 5 毫秒的上限。待办。
2. **没用真实上游跑过。**事件格式、`Session_id` 写法、要不要 `OpenAI-Beta` 头，都没核实（10.6）。上线前要用一个真实账号跑一轮。
3. **Claude Code 会不会原样带回文字为空的思考块**，没核实（第八节）。
4. 默认身份（待定问题第 14 条）用户还没定。
5. 冷却只在内存里，重启就清空。令牌不可用（`auth` 原因）的冷却在凭据改好后自动撤；别的冷却没有手动撤的接口。
6. 没有粘性会话：两个账号时同一个会话的相邻两轮常落到不同账号，上游前缀缓存不命中（6.2）。


## 十六、验收（第 2 步）

**先说结论：**第 1 到 5 条通过；第 6 条只报数字，没定上限。数字见 16.3。第 7 条（真 Codex、真 Claude Code）本步不做，要用户做的事写在 16.4。第二轮审查后重跑过，结果是下面的数字。

测试在 `test/accept/`，走 server → pipeline → 执行器 → 假 Codex 服务，规则用 `examples/codex/rules` 的原文件。客户端收到的 SSE 用 `testsupport/claudesse` 严格检查。`claudesse` 不用 rosetta 自己的 SSE 解析和 claude 格式包，按 Anthropic 文档的流程独立查：事件顺序、块序号、增量种类和块种类配不配、多出来的字段、思考块有没有签名、工具参数拼起来是不是 JSON 对象、`stop_reason` 和有没有 `tool_use` 块配不配。

用真实抓包的测试读 `testdata/private/cap/`，没有这个目录就跳过。

### 16.1 结果

| 条 | 测试 | 结果 |
|---|---|---|
| 1 | `TestCaptures`、`TestLongToolName` | 通过：60 个抓包、10 个会话、120 个上游请求 |
| 1 补 | `TestAlternatingAccounts`、`TestEncryptedContentStripRetry` | 通过（第二轮审查加的） |
| 2 | `TestUsageLimitSwitch`、`TestSingleAccountRealError`、`TestTransient429RetriesSame` | 通过 |
| 3 | `TestRetryReconverts` | 通过 |
| 4 | `TestSevenStages` | 通过：7 个阶段的规则全部命中 |
| 5 | `scripts/check.sh` | 四项全过 |
| 6 | `TestOverhead` | 只报数字，见 16.3 |

第 1 条每个抓包查这些：

1. 上游请求的 `model`、`store=false`、`stream=true`、`include`。
2. `instructions` 等于系统提示的文字块用 `\n\n` 连起来，计费头那块已经删掉。
3. `input` 的条数。
4. `tools` 的个数、名字、顺序、`function`。
5. `prompt_cache_key` 是 32 个十六进制字符，等于 `Session_id` 头；同会话相同、不同会话不同。
6. 上游回思考 + 文字 + 工具调用，客户端收到合法的 SSE。
7. 第 2 轮 `input` 是第 1 轮的原样加 4 项：推理项（和上游回的相同，只少 `id`）、assistant 文字、`function_call`、`function_call_output`。

第 1 条的补充：

1. `TestLongToolName`：抓包里工具名最长 36 个字符，走不到缩短。合成请求补：93 个字符的名字，上游收到 `mcp__fetch_everything_now`，客户端看到原名，下一轮历史里的 `tool_use` 发上游时还是短名。
2. `TestAlternatingAccounts`：两个账号轮流。第 1 轮 cx01，第 2 轮 cx02 不带 cx01 的推理项，第 3 轮 cx01 只带第 1 轮的推理项。
3. `TestEncryptedContentStripRetry`：签名没有账号标记、上游回 400 `invalid_encrypted_content`：删掉推理项，同一个账号再试 1 次成功，不冷却。

第 2 条：`resets_at`、`resets_in_seconds` 两种写法都冷却到点，换 cx02 成功，下一个请求不再挑 cx01。只有一个账号时回 429 `rate_limit_error`，文字是上游的原文，上游只收到 1 个请求。临时限流（`rate_limit_exceeded`）不冷却，同一个账号再试 1 次。

第 3 条：规则在 `testdata/retry/`，`request`、`upstream`、`outbound` 各加一句。第 1 次 401（刷新后同号重试），第 2 次 429（换号），第 3 次成功。3 次发出的 `instructions` 里每句都只出现 1 次。

第 4 条：规则在 `testdata/stages/`，7 个阶段各一条，`when` 都用 facts。一次请求（cx01 回 429 → 换 cx02 成功）里 7 条全部命中，没有规则出错。证据是内核的命中通知，和每条规则改出来的效果。命中顺序：`inbound/accept.inbound`、`inbound/map-claude-models`、`inbound/drop-billing-header`、`request/accept.request`、`error/accept.error`、`upstream/accept.upstream`、`outbound/accept.outbound`、`client_out/accept.client`、`response_raw/accept.raw` 两次。`client_out` 排在 `response_raw` 前面：第一个内容块开始时写出 `message_start`，之后才来文字增量。

`rosetta rules test` 也能看到 facts 怎么决定命中。例子：

```
rosetta rules test test/accept/testdata/stages test/accept/testdata/stages/ir-sample.json \
  --facts entry=claude,key=tester,upstream=codex,model=gpt-5.5,stream=true,account=cx02,attempt=2,switched=true \
  --stages inbound,request,upstream,outbound
```

这样 4 条都命中；把 facts 换成 `account=cx01,attempt=1` 后，`upstream`、`outbound` 两条都不命中。

### 16.2 看到但没改的

1. 抓包里 `thinking.display` 是 `omitted` 时，客户端仍收到摘要文字。真 Claude 这时回空的思考文字。客户端能正常处理，不影响下一轮。
2. 抓包的第 2 条消息是 `role: system`。responses 格式包把它改成 user 消息，记进丢弃清单（第九节）。
3. `message_start` 里的 `model` 是上游的模型名（例如 `gpt-5.5`），不是客户端请求的 `claude-sonnet-4-5`。真 Claude 不会这样回。
4. 请求里没开 thinking，客户端也会收到思考块（Codex 照样推理，签名要靠思考块带回）。真 Claude 不会这样回。
5. commentary 文字后面多一个文字为空的思考块（第八节）。

第 3 到 5 条 Claude Code 会不会显示异常，没核实，列进 16.4 要核实的事。

### 16.3 性能

做法：客户端用 `httptest.ResponseRecorder` 直接调 Handler；执行器的 HTTP 客户端换成内存里的假传输，直接回排好的 SSE（思考 + 文字 + 工具调用）。rosetta 自己花的时间 = Handler 总耗时 − 假传输自己花的时间。每个抓包先预热 1 遍，再跑 N 遍取中位数。报 60 个中位数的中位数和最大值。抓包请求体中位数 93832 字节。

| 配置 | N | 中位数 | 最大值 |
|---|---|---|---|
| `examples/codex` 规则（`inbound` 2 条、`error` 13 条） | 10 | 2.76 毫秒 | 4.03 毫秒 |
| 另加 `request`、`upstream`、`outbound` 各一条 | 10 | 4.44 毫秒 | 6.38 毫秒 |

第二轮审查后重测（2026-11-20 北京时间），本机 Intel Core 7 230H，16 核，平均负载约 5 到 8。第一轮的数字（负载 15 到 20 时测）是 3.27 毫秒、4.90 毫秒和 5.18 毫秒、13.60 毫秒。数字有噪声，两轮之间的差别不说明改快了。命令：`ROSETTA_PERF_PASSES=10 go test ./test/accept/ -run Overhead -v -count=1`。

CPU 采样（第一轮，两种配置合在一起）：`codec/claude` 的 `DecodeRequest` 约占 40%，其中工具定义约一半；`codec/responses` 的 `EncodeRequest` 约占 23%，其中 `normalizeSchema` 约一半；中间格式阶段（`runIR`）约占 20%。三处都是 `encoding/json` 的解析、校验、序列化。

和设计稿比：设计稿推断“1 MB 请求解析加生成在 5 毫秒以内”（没核实）。按 94 KB 约 3 毫秒线性推，1 MB 约 30 到 45 毫秒，慢 6 倍以上（推断，没测 1 MB）。要提速就得改两个格式包的解码和编码，例如工具定义不展开、原样带到上游。本步没改，记成待办。

### 16.4 第 7 条：连真 Codex 和真 Claude Code（本步不做）

要用户提供或决定：

1. **一个 Codex 订阅号的凭据文件**，放在 `examples/codex/secrets/cx01.json`，权限 0600，格式见第七节。用户自己填；rosetta 和 Claude 都不读 `~/.codex/auth.json`。字段对照见下表。
2. **注意 refresh token 只能用一次（推断）。**rosetta 刷新以后，别处（例如 Codex 命令行）手里的旧值就作废了。推荐用一个只给 rosetta 用的号，或者跑的时候不开 Codex 命令行。
3. **批准向 `chatgpt.com` 和 `auth.openai.com` 发请求。**
4. **定默认身份**（待定问题第 14 条：`Originator`、`User-Agent` 用哪个）。版本号不用再定：默认身份里写 `{version}`，由 rosetta 同步 Codex 命令行的最新版本号（第十八节）。2026-11-19 实测版本号决定能用哪些模型：带 0.146.0 时 `gpt-6.1-sol` 回 400 `model_not_found`，带 0.171.0 就通（18.1）。
5. **一个客户端 key**：把它的 sha256 写进 `rosetta.yaml` 的 `keys`。

凭据文件的字段从哪里来（推断：按 Codex 命令行 `auth.json` 的常见写法，没核实，填之前对一下自己的文件）：

| rosetta 凭据文件 | Codex 命令行 `auth.json` | 说明 |
|---|---|---|
| `access_token` | `tokens.access_token` | 必填 |
| `refresh_token` | `tokens.refresh_token` | 必填 |
| `id_token` | `tokens.id_token` | 可选；`account_id` 为空时从它读 |
| `account_id` | `tokens.account_id` | 可选 |
| `expires_at` | 没有，不填 | rosetta 从 `access_token` 的 `exp` 读 |
| `state` | 没有，不填或写 `ok` | |

用 `jq` 转（用户自己跑，rosetta 不读这个文件）：

```
jq '{access_token: .tokens.access_token, refresh_token: .tokens.refresh_token,
     id_token: .tokens.id_token, account_id: .tokens.account_id}' ~/.codex/auth.json \
  > examples/codex/secrets/cx01.json
chmod 600 examples/codex/secrets/cx01.json
```

步骤：

1. `go build -o rosetta ./cmd/rosetta`。
2. `./rosetta rules check examples/codex`。最后一段要没有“凭据查不过”。
3. `./rosetta serve examples/codex`。启动日志里不能有“凭据不能用”。
4. 用 curl 发一个流式请求，看能回文字：

   ```
   curl -sN http://127.0.0.1:3000/v1/messages \
     -H "x-api-key: $KEY" -H 'content-type: application/json' \
     -d '{"model":"claude-sonnet-4-5","max_tokens":1000,"stream":true,
          "messages":[{"role":"user","content":"用一句话介绍你自己"}]}'
   ```

5. `ANTHROPIC_BASE_URL=http://127.0.0.1:3000 ANTHROPIC_API_KEY=<key> claude`，让它读一个文件，再追问一句。

失败时看哪里：

1. 客户端的错误文字带请求编号。在 rosetta 日志里搜这个编号，看“上游尝试失败”那一行的 `status`、`kind`、`rule`、`detail`。
2. 每个请求结束有一行“请求结束”：账号、发了几次、状态码、耗时。
3. `curl -s -H "x-api-key: $KEY" http://127.0.0.1:3000/status`：看 `cooldowns`（哪个账号在冷却、到什么时候、哪条规则定的）和 `last_error`（配置加载错误）。
4. `/healthz` 只说配置是不是好的，不需要 key。

要核实的：

1. codex 流的事件名和字段和假服务一样（9.4）。
2. 上游收不收 `Session_id` 头的写法、要不要 `OpenAI-Beta` 头（10.6）。
3. 上游收不收 `instructions` 里任意的系统提示（9.1）。
4. 第 2 轮 Claude Code 原样带回思考块（含文字为空的），上游接受不带 `id` 的推理项（第八节）。
5. 429 的真实格式里有 `resets_at` 或 `resets_in_seconds`（要等额度用完才能看到，可以不急）。
6. Claude Code 看到 `message_start` 的 `model` 是 `gpt-5.5`、没开 thinking 也有思考块、文字为空的思考块时，显示正不正常（16.2 第 3 到 5 条）。
7. 加密推理内容是不是按账号绑定（第八节第 4 条的前提）。要两个号才能测。

核实时最好把真实的 codex 流存进 `testdata/private/`，拿它对一遍假服务的事件。现在没有存流的开关，要加（推断用一条 `response_raw` 规则或一个调试开关）。

## 十七、性能设计（第 3 步）

写于 2026-11-20（北京时间）。用户 11-19 指出：两个格式包用 `encoding/json` 逐层拆 JSON，比 CPA 还慢。本节是改法的约定，两个并行实现者照它写。

**先说结论：**

1. 格式包改用内核的 `internal/doc` 解析器。请求体只解析一次（server 已经解析过，格式包直接读那棵树）。
2. 中间格式里的大块内容引用客户端请求的原始字节。文字、图片数据用新类型 `ir.Str`；工具 schema、工具参数、附加信息的值是原文切出来的 `json.RawMessage`。
3. 生成 JSON 直接往字节切片里追加，不用 reflect 编码。原文的字符串直接复制带转义的字节，不解码再转义。
4. 工具 schema 不需要整理的原样搬；需要整理的，结果按原始字节缓存。
5. `request`、`upstream` 阶段不再做“中间格式 → JSON 字节 → 中间格式”的整个往返。读回时，规则没改的部分直接用原来的。

### 17.1 改前的数字（复现）

做法：60 个抓包（`testdata/private/cap/`），每个跑 10 遍取最快，再取 60 个最快值的中位数和最大值。命令：`ROSETTA_PERF=1 go test ./codec/ -run Speed -v`、`scripts/bench-cpa.sh`。本机 Intel Core 7 230H，16 核。

| 项目 | 用户 11-19 测的 | 本步复现（负载 11 到 27） |
|---|---|---|
| CPA `ConvertClaudeRequestToCodex` | 中位数 0.97 毫秒，最大 2.19 毫秒 | 中位数 1.42 毫秒，最大 2.41 毫秒 |
| rosetta claude 解码 | 1.60 毫秒 | 中位数 2.16 到 2.68 毫秒 |
| rosetta codex 生成 | 0.85 毫秒 | 中位数 1.19 到 1.59 毫秒 |
| rosetta 请求转换（解码 + 生成） | 约 2.45 毫秒 | 中位数 3.63 到 4.71 毫秒，最大 7.08 到 12.47 毫秒 |
| rosetta 1 MB 合成请求的转换 | 没测 | 83 到 138 毫秒 |
| 整条链路 rosetta 自己花的（`TestOverhead`，10 遍取中位数） | 2.76 毫秒（16.3） | 7.33 到 11.71 毫秒 |
| 内核 `doc.Parse` 1 MB（只校验） | 约 1.2 毫秒 | 0.80 毫秒（1308 MB/s） |

负载高，绝对数字偏大。比例和用户测的一致：rosetta 的请求转换是 CPA 的 2.5 到 3.3 倍。

CPU 采样（本步复现）：`claude.DecodeRequest` 占 52%，`codex.EncodeRequest` 占 32%。其中 `encoding/json.checkValid` 占 23%（每层 `Unmarshal` 都重扫子树），`decodeTools` 占 21%，`normalizeSchema` 占 11%，分配内存约 11%。

原型：只用 `doc.Parse` 解析、走到第 5 层、把内容复制到输出，60 个抓包中位数 0.10 毫秒，每个约 300 到 500 次分配（负载 27 时测）。所以 0.3 毫秒的目标做得到。

### 17.2 目标（验收要实测）

| 项目 | 目标 |
|---|---|
| 60 个抓包的请求转换（claude 解码 + codex 生成） | 中位数 ≤ 0.3 毫秒 |
| 整条链路 rosetta 自己花的（`TestOverhead` 口径） | 中位数 ≤ 0.6 毫秒 |
| 1 MB 合成请求的转换（`perfcap.Synthetic`） | ≤ 5 毫秒 |
| 流式回复（codex SSE → 中间格式 → claude SSE） | 报每个事件的耗时和分配次数；明显的浪费要改 |

功能不能退：第 2 步的全部测试照样通过。改前改后 60 个抓包生成的上游请求体逐字节对比（17.8）。

### 17.3 中间格式引用原始字节

**`ir.Str`（`codec/ir/str.go`，本步已实现）：**

```go
type Str struct{ /* *doc.Node */ }
func S(s string) Str               // 新写的文字
func StrOf(n *doc.Node) Str        // 引用 doc 树上的字符串节点；nil 或不是字符串得零值
func (s Str) String() string       // 解码后的文字；没有转义的不复制，有转义的解码一次缓存在节点上
func (s Str) IsEmpty() bool        // 不解码；IsZero 同它（omitzero 用）
func (s Str) Equal(t Str) bool     // 比文字
func (s Str) Node() *doc.Node      // 给 JSON 视图用
func (s Str) AppendJSON(dst []byte) []byte  // 带引号；原文的直接复制原始字节
func (s Str) AppendInner(dst []byte) []byte // 不带引号的转义内容；几段拼成一个 JSON 字符串用
// MarshalJSON、UnmarshalJSON：给 encoding/json 用（测试、ir.Marshal），热路径不用
```

改了类型的字段：

| 字段 | 以前 | 现在 |
|---|---|---|
| `Block.Text` | `string` | `Str` |
| `Media.Data` | `string` | `Str` |
| `Tool.Description` | `string` | `Str` |

没改类型、但要引用原文的字段（解码时直接放 `node.Raw()`，不复制）：`Tool.Schema`、`ToolUse.Input`、`Request.OutputFormat`、`ExtData.Known`、`ExtData.Unknown` 的值。

不改的：`Delta.Text` 等流事件字段还是 `string`（片段小）；名字、编号、模型名、`MediaType`、`URL`、`FileID` 还是 `string`（短）。

`codec.Entry.DecodeRequest` 的参数从 `[]byte` 改成 `doc.Body`：server 读请求时已经 `doc.ParseBody`，`inbound` 规则改的也是这棵树。格式包直接读它，不再解析一遍，也不再 `Bytes()` 复制一遍。体不是 JSON 时 `Body.Raw` 有值，格式包照以前的文字报错。

规矩：

1. **不可变。**`Str`、`json.RawMessage` 都不能原地改；要改就换一个新值。`Clone` 共享它们。
2. **比较用 `Equal` 或 `String()`，不用 `==`。**`==` 比的是指针。`reflect.DeepEqual` 比中间格式也不可靠（同样的文字，一个引用原文、一个新写的，结构不同）：测试改成比 `ir.Marshal` 的结果或比字段的 `String()`。
3. **字节归树所有。**`doc.Parse(b)` 之后 `b` 不能再改（kernel.md 4.1）。中间格式引用它，所以请求处理完之前它一直活着。
4. **拼字符串用 `AppendInner`。**例子：`instructions` 是几段系统提示用 `\n\n` 连起来：`"` + 第 1 段 `AppendInner` + `\n\n` + 第 2 段 `AppendInner` + `"`。`is_error` 的 `Error: ` 前缀同理。
5. **只照搬干净的原文（性能审查后加）。**`AppendJSON`、`AppendInner` 先用内核的 `CleanRaw` 查原文：有坏的 UTF-8、落单的代理对转义（例如 `\ud83d` 后面没有 `\udcXX`）时，退回“解码再转义”，不合法的地方换成 U+FFFD。这和改前 `encoding/json` 的结果一样。例子：system 是 `"sys \ud83d end"`，发给上游的 `instructions` 是 `"sys � end"`，不是原样的 `\ud83d`。理由：工具输出截断时常把 emoji 切成半个代理对，推断严格的上游解析器（例如 Rust 的 serde_json）会拒绝整条请求，而历史消息每轮都会再发（没核实）。
6. **`json.RawMessage` 的值必须是合法 JSON（性能审查后写明）。**规则阶段的视图用 `doc.Lazy` 包它们，规则第一次读到里面时才解析，不合法会 panic。来源只能是：校验过的树上切出的 `Raw()`、`Encode` 的结果、`encoding/json` 解出或写出的值。约定写在 `codec/ir/ir.go` 开头。

内核加了一个通用函数 `doc.AppendEscaped`（`AppendQuoted` 去掉引号），kernel.md 4.1 已补。没有格式知识。

### 17.4 claude 解码（实现者甲）

1. 从 `body.JSON` 开始，用 `Get`、`Len`、`Key`、`Index`、`Kind` 读。不用 `encoding/json`。
2. 字符串内容（`text`、`thinking`、工具 `description`、图片 `data`）用 `ir.StrOf(node)`，不调 `Str()`。
3. 原样搬的值（`input_schema`、`input`、`output_config.format.schema`、进 `Ext` 的字段）用 `node.Raw()`。
4. 只有要判断的才解码：`model`、`role`、`type`、编号、工具名、数字、布尔、签名。
5. 重复键：读一个键用 `Get`（取最后一个，和 `encoding/json` 一样）。把剩下的键分进 `Ext` 时按顺序写 map，后面的覆盖前面的，结果也是最后一个。
6. 报错文字照旧（测试里查的那几条）。语法错误由 server 的 `ParseBody` 发现，这时 `Body.Raw` 有值，回“请求体 不是合法的 JSON”。
7. `rs1` 签名拆包（`ir.UnpackSig`）不在这一步改：只有带签名的思考块才走，而且不大。

### 17.5 codex 生成（实现者乙）

1. **直接拼字节。**请求体写进一个 `[]byte`，预留容量按输入估（例如各块原始字节长度之和加 1 KB）。字符串用 `doc.AppendQuoted`，`Str` 用 `AppendJSON`、`AppendInner`。删掉 `object`、`marshal` 这类 reflect 编码。
2. **键顺序和以前一样**（`request.go` 开头的注释）。`Ext[responses]` 放回的字段写在最后，照旧按键名排序。
3. **工具 schema：**
   - 先做便宜的检查：`doc.Parse` 只看顶层（有 `type`；`type` 是 `object` 时有 `properties`），再用 `bytes.Contains` 查有没有 `"$schema"`、`"$id"`。都不用改就原样搬原始字节。
   - 要改的，按原始字节查缓存。键：`hash/maphash` 的 64 位哈希（固定种子）；命中后再用 `bytes.Equal` 比一遍原文，防止哈希撞了。值：整理好的字节，不可变。
   - 缓存有上限：最多 1024 条、原文加结果合计 8 MB。满了整个清空（简单、够用）。用 `sync.Mutex` 保护，并发安全。
   - 整理可以用 `doc` 的改写（`DelKey`、`SetKey`），保留客户端的键顺序。以前是 map 排序后的顺序，这是允许的字节差异（17.8）。
4. **推理内容：**`Ext[responses].Known["encrypted_content"]` 已经是 JSON 字符串原文，直接复制，不 `Unmarshal` 再写。
5. **工具参数：**`function_call.arguments` 是“参数 JSON 写成字符串”：`doc.AppendQuoted(dst, 原始字节)`，原始字节为空或 `null` 时写 `"{}"`（照旧）。
6. **丢弃清单照旧**，路径字符串只在真要记一条时才拼。
7. **实现和第 3 条的差别（实现者乙改的，合并步保留）：**不先 `doc.Parse` 做便宜检查，所有 schema 先按原始字节查缓存，“不用改”也记进缓存。理由：`doc.Parse` 要校验整段原文，不便宜。命中时只花一次哈希和一次 `bytes.Equal`。结果和第 3 条相同。
8. **性能审查后改的两处：**
   - **整理结果是规范的紧凑写法。**缓存没命中时，整理完再用内核的 `AppendCompact` 写：去掉空白，重复键只留最后一个，坏的 UTF-8、落单的代理对换成 U+FFFD。这和改前 `encoding/json` 的结果语义相同。原文本来就规范、又不用改的（`IsCompact`），还是原样搬、不复制。命中缓存时不多花时间。例子：`{"x":{"type":"string"},"x":{"type":"number"}}` 发出 `{"x":{"type":"number"}}`；带缩进的 schema 发出紧凑写法。
   - **缓存分新旧两代，不再满了整个清空。**每代最多 512 条、原文加结果合计 4 MB。新的一代满了，丢掉旧的一代，新的变旧的。旧的一代里命中的条目搬回新的一代。所以有 1024 条以上不同 schema 时，常用的条目一直留着。

### 17.6 规则阶段的 JSON 视图（实现者甲）

现在 `runIR` 要做 `ir.Marshal`（reflect 编码）→ `doc.ParseBody` → 规则 → `ir.Unmarshal`（`encoding/json`）。改成：

```go
// codec/ir/json.go
type View struct{ Root *doc.Node /* 和生成它的 *Request */ }
func NewView(r *Request) (*View, error)            // 设计稿：AppendJSON 写字节再 doc.Parse；合并步改成直接搭树（第 7 条）
func (v *View) Read(n *doc.Node) (*Request, error) // 读回规则改过的树；不认识的键报错
func AppendJSON(dst []byte, r *Request) []byte     // 手写的追加，键名和顺序同现在的 json 标签
```

1. **键名不变。**JSON 的键和现在 `ir.go` 的 `json` 标签一样，规则里的路径（例如 `system[*].text`）不用改。
2. **没改就不读。**`n == v.Root` 时直接返回原来的 `*Request`（现在 `runIR` 已经这样做）。
3. **只读改了的部分。**顶层每个键、`system`、`messages`、`tools` 的每个元素：节点指针和 `v.Root` 里对应的节点相同，就用原来的值；不同才解析。数组按指针对应（用 map 从旧节点指针找下标），规则插入、删除元素也不会让后面的全部重解析。
4. 读出的字符串用 `StrOf`，读出的 JSON 值用 `node.Raw()`；新写的节点 `Raw()` 为 nil 时用 `node.Encode(nil)`。
5. `pipeline/out.go` 的 `runIR` 改用 `NewView`、`Read`，不再 `Body.Bytes()`。
6. `ir.Marshal`、`ir.Unmarshal` 改成调用新函数（签名不变），给测试和 `rules test` 用。
7. **合并步改了 `NewView` 的做法：不写字节、不解析。**直接用节点搭树：文字放 `Str` 引用的节点，schema、参数、附加信息的值用内核的 `doc.Lazy` 包原文，规则读到时才解析。树写出的字节和 `AppendJSON` 相同（`TestViewSameAsAppendJSON`、`TestViewOnCaptures` 检查）。一个抓包上“视图 + 改一段 system + 读回”从 0.04 毫秒降到 0.01 毫秒。

### 17.7 流式回复方向

1. **codex 解析（乙）：**`Feed` 现在 `json.Unmarshal(ev.Data.Bytes(), &w)`。`ev.Data.JSON` 已经是解析好的树，改成直接读树，只取要用的字段。
2. **claude 编码（甲）：**`raw()` 每个值新建一个 `json.Encoder`。改成 `doc.AppendQuoted` 直接拼。
3. 两边各写一个基准测试，报每个事件的耗时和分配次数（17.8）。

### 17.8 性能闸门和对比

| 闸门 | 文件 | 谁写 | 跑法 |
|---|---|---|---|
| 解码分配次数上限：60 个抓包，每个 `testing.AllocsPerRun` | `codec/claude/perf_test.go` | 甲 | 普通测试，`check.sh` 跑 |
| 生成分配次数上限 | `codec/responses/perf_test.go` | 乙 | 同上 |
| 解码、生成、流事件的基准测试 | 同上两个文件 | 甲、乙 | `go test -bench` |
| 请求转换速度、1 MB 合成请求 | `codec/perf_test.go` 的 `TestConvertSpeed` | 本步已写 | `ROSETTA_PERF=1` |
| 改前改后对比 | `codec/perf_test.go` 的 `TestSameAsBefore` | 本步已写 | 普通测试；`before/` 不在时跳过 |
| 和 CPA 对比 | `scripts/bench-cpa.sh` | 本步已写 | 手动跑 |
| 整条链路 | `test/accept` 的 `TestOverhead` | 已有 | `ROSETTA_PERF_PASSES=10` |
| 请求转换（解码 + 生成）的分配次数上限 | `codec/perf_test.go` 的 `TestConvertAllocs` | 合并步 | 普通测试 |

**分配次数闸门怎么跑（合并步定）：**名字以 `Allocs` 结尾的测试在 `-race` 下跳过（`perfcap.Race`），因为 `-race` 下分配次数不准。`scripts/check.sh` 第 5 项不带 `-race` 再跑一遍：`go test -count=1 -run 'Allocs$' ./...`。

分配次数的上限：实现完先量，上限取量到的最大值加 20%，写进测试的常量，注释写量的日期。分配次数不受负载影响，所以能放进 `check.sh`。

**性能审查后改的量法（2026-11-20）：**

1. **每个抓包各比各的。**上限 = 1.2 ×（base + perKB × 抓包的 KB 数）。base、perKB 是 60 个抓包（47 到 92 KB）量到的分配次数对大小的直线拟合，偏差不到 1%。所以一个小抓包的分配次数涨几倍也会报出来，不像以前只看最多的一个。`perfcap.CheckCaptureAllocs` 实现。
2. **4 种合成形状各定一个上限**（`perfcap.Shapes`）：只有一句话的小请求、30 个工具加一轮对话、256 KB 长对话、1 MB 长对话。提交在仓库里，CI 也跑。按抓包定的上限只在本机有 `testdata/private/cap` 时才跑。
3. **缓存是冷的也量。**`codec/responses` 的 `TestColdConvertAllocs` 每遍先清空 schema 缓存（`export_test.go` 的 `ResetSchemaCache`），量解析、解码、生成合计的分配次数。
4. **内核的 `TestPipelineAllocs` 也在 `-race` 下跳过**（内核不引用宿主的 `perfcap`，自己用 build tag 判断），上限按现在的 19670 次重定为 23600。

**改前改后对比：**`testdata/private/before/` 存了改前 60 个抓包生成的上游请求体（`<名字>.json`）和丢弃清单（`<名字>.drops.json`）。固定值：模型 `gpt-5.5`、会话值 `0123456789abcdef0123456789abcdef`、账号 `cx01`。`TestSameAsBefore` 逐字节比；字节不同但 JSON 语义相同（对象不管键顺序，数字比原文）只记日志；语义不同就失败。丢弃清单要语义相同。

允许的字节差异（实现者遇到别的差异，要在报告里逐条解释）。下面每一条都只是写法不同，JSON 语义相同：

1. 工具 schema 的键顺序：以前是 map 排序后写，现在保留客户端的顺序。空白、重复键不算允许的差异：发出的 schema 都是紧凑写法、没有重复键（17.5 第 8 条）。
2. 字符串的转义写法：以前 `encoding/json` 把 U+2028、U+2029 写成 `\u2028`、`\u2029`；现在干净的原文照搬，客户端写的 `\/`、`\u00e9`、成对的 `\ud83d\ude00` 也照搬。
3. 新写的字符串用 `doc.AppendQuoted`：不转义 U+2028、U+2029。
4. 替换字符的写法：坏的 UTF-8 字节，以前写成 U+FFFD 这个字本身（3 个字节），现在写成转义 `\ufffd`；落单的代理对，两边都写成 U+FFFD 这个字本身。

不允许的差异（性能审查找出、已改）：坏的 UTF-8、落单的代理对原样发给上游；schema 的重复键、空白原样发给上游。

**严格比较（性能审查后改）：**`TestSameAsBefore` 不再用 `encoding/json` 比：它会把坏的 UTF-8、落单的代理对换成 U+FFFD，重复键只留最后一个，上面这些差异就看不出来。现在用测试里自己写的解析器：字符串按原始字节解码（坏的字节、落单的代理都原样留着），对象的同名键都留着，数字按原文比。`TestStrictSameJSON` 检查它认得出这几种差异。

**边界请求（性能审查后加）：**`codec/edge_test.go` 造 31 个合成的边界请求，存在 `testdata/edge/req/`；改前提交 `278b02d` 生成的上游请求体存在 `testdata/edge/before/`。两者都提交进仓库，`TestSameAsBefore` 总是跑。盖住 60 个抓包里没有的情况：落单的代理对（system、文字、工具描述、schema、工具结果、工具参数）、坏的 UTF-8（同上 6 处）、成对的代理转义、`\u` 转义和 U+2028、schema 的重复键、带缩进的请求、嵌套 200 层和 500 层的 schema、300 个工具、很长的转义串、350 KB 的工具结果、220 KB 的图片、空的和没有 tools、空字符串、不是对象的 schema。

### 17.9 并行步骤的约定

| 步骤 | 拥有的文件 | 只读依赖 |
|---|---|---|
| 实现者甲（claude 侧） | `codec/claude/**`、`codec/ir/json.go`（和它的测试 `codec/ir/json_test.go`）、`pipeline/out.go` 的 `runIR` | `codec/ir` 的其余文件、`codec/codec.go`、`internal/doc`、`testsupport/perfcap` |
| 实现者乙（codex 侧） | `codec/responses/**` | 同上 |
| 本设计步（已做完） | `codec/ir/ir.go`、`str.go`、`clone.go`、`event.go`、`sig.go`，`codec/codec.go`，`internal/doc` 的 `AppendEscaped`，`testsupport/perfcap`，`codec/perf_test.go`，`scripts/bench-cpa.sh`，本节 | — |
| 合并步 | `test/accept`、`codec/perf_test.go` 的分配闸门、本节的结果 | 全部 |

规矩：

1. **`codec/ir` 的公开类型不再改。**缺东西写进报告，由合并步统一改。甲只加 `json.go` 里的新函数。
2. **只跑自己包的测试**：甲跑 `go test ./codec/claude/... ./codec/ir/... ./pipeline/...`；乙跑 `go test ./codec/responses/...`。两边都可以跑 `go test ./codec/ -run SameAsBefore` 看对比（只读）。
3. **只 `git add` 自己的文件。**提交前 `scripts/check.sh` 全过；另一边没做完导致别的包失败时，在报告里写清是哪个包。
4. **内核不动。**还要给 `internal/doc` 加通用能力的，写进报告，由合并步加。
5. 报告里写：改后的数字（同 17.1 的口径，带平均负载）、分配次数和定的上限、`TestSameAsBefore` 的结果和字节差异的解释。

### 17.10 验收结果（合并步，2026-11-20）

**结论：三项目标都达到。**请求转换中位数 0.07 到 0.08 毫秒（目标 0.3 毫秒），是 CPA 的十分之一。整条链路中位数 0.28 到 0.45 毫秒（目标 0.6 毫秒）。1 MB 合成请求的转换 2.5 到 4.0 毫秒（目标 5 毫秒）。60 个抓包的上游请求体和改前语义相同；字节差异只有工具 `parameters` 的键顺序一类。

本机负载高，绝对数字随负载变。下面的数字都写了当时的平均负载（`uptime` 第一项，1 分钟平均）。

**1. 目标三项**

命令：`ROSETTA_PERF=1 go test ./codec/ -run TestConvertSpeed -v`、`ROSETTA_PERF_PASSES=10 go test ./test/accept/ -run TestOverhead -v`。连跑 5 次，平均负载 13.5 到 14.3。

| 项目 | 目标 | 改前（17.1） | 改后（5 次的范围） | 结果 |
|---|---|---|---|---|
| 请求转换，60 个抓包的中位数 | ≤ 0.3 毫秒 | 3.63 到 4.71 毫秒 | 0.07 到 0.08 毫秒 | 通过 |
| 请求转换，60 个抓包的最大值 | 没定 | 7.08 到 12.47 毫秒 | 0.15 到 0.23 毫秒 | — |
| 1 MB 合成请求的转换 | ≤ 5 毫秒 | 83 到 138 毫秒 | 3.11 到 3.96 毫秒 | 通过 |
| 整条链路，只有 inbound、error 规则，中位数 | ≤ 0.6 毫秒 | 7.33 到 11.71 毫秒 | 0.34 到 0.45 毫秒 | 通过 |
| 同上，最大值 | 没定 | 没量 | 0.80 到 1.34 毫秒 | — |
| 整条链路，再加 request、upstream、outbound 各一条，中位数 | 没定 | 没量 | 0.55 到 0.73 毫秒 | 见下 |

- 负载 7 到 9 时：整条链路（只有 inbound、error）中位数 0.28 到 0.33 毫秒；加三条规则的 0.45 毫秒。
- 加三条规则那一行多出的时间里，约 0.1 毫秒是测试规则本身：outbound 规则用正则 `$` 在 `instructions` 末尾加字，Go 的正则要从每个位置试一遍，`instructions` 有几 KB 到几十 KB。这是用户规则的开销，不是转换的开销。
- `TestOverhead` 的目标口径是第一行（第 2 步验收第 6 条用的也是它）。

**2. 和 CPA 对比**（`scripts/bench-cpa.sh`，连跑 3 次，平均负载 8.0 到 8.2）

| 谁 | 中位数（毫秒） | 最大（毫秒） |
|---|---|---|
| CPA `ConvertClaudeRequestToCodex` | 0.77 到 0.80 | 1.09 到 2.18 |
| rosetta 解析 + claude 解码 + codex 生成 | 0.06 到 0.07 | 0.08 到 0.14 |

跑完 CPA 仓库 `git status` 没有改动，临时文件已删。

**3. 流式回复方向**（平均负载约 8）

| 项目 | 改前 | 改后 |
|---|---|---|
| codex 流解析，每个事件，含内核解析 data（`BenchmarkDecodeStream/ParseAndFeed`） | 6.4 到 7.8 微秒 | 2.1 微秒 |
| 其中只解析 data（`ParseOnly`） | — | 0.82 微秒 |
| codex 流解析，每个事件的分配（新树，不含 `doc.Parse`） | 17 次 | 9.5 次 |
| claude 流式编码，每个事件（`BenchmarkStream`） | 3121 纳秒 | 366 纳秒 |
| claude 流式编码，每个事件的分配 | 6.17 次（实现者甲，`-race` 下） | 3.15 次 |
| claude 非流式编码，每个事件 | 1033 纳秒 | 126 纳秒，0.38 次分配 |

按事件种类（`ROSETTA_PERF=1 go test ./codec/responses/ -run StreamSpeed -v`，不含内核解析 data）：增量事件 0.5 到 0.7 微秒、5 到 8 次分配；`output_item.added`、`output_item.done` 约 1 微秒、12 次分配；`response.completed` 3.8 微秒、53 次分配（它带整份回复，一条流只有 1 个）。

**4. 合并步额外改的**

1. **内核 `doc` 扫一层一次分配**（两个实现者都提了）：先把子节点位置记在栈上，再一次分配全部子节点和两个切片。`Parse` 的根节点和容器表一次分配，小的 JSON 不单独分配容器表。抓包 req100 解析加解码从 537 次分配降到 246 次；1 MB 合成请求从 41228 次降到 27910 次。
2. **内核加 `ParseTrusted`、`ParseBodyTrusted`、`Lazy`**（kernel.md 4.1 第 9、10 条）。用在三处自己写出的字节上：执行器建上游请求（`executor/openai`）、claude 编码出的事件、规则阶段的视图。
3. **规则阶段的视图直接搭树**（17.6 第 7 条）。
4. **`ir.Marshal` 按估计的大小预先分配**，不再从 0 字节反复扩容。

**5. 分配次数闸门**（不带 `-race` 量，上限是量到的最大值加 20%）

| 测试 | 量到的 | 上限 |
|---|---|---|
| `codec` `TestConvertAllocs`：抓包请求转换，最多的一个（req100） | 262 次 | 315 次 |
| 同上：1 MB 合成请求 | 27912 次 | 33495 次 |
| `codec/claude` `TestDecodeAllocs`：抓包解析加解码（req100） | 246 次 | 295 次 |
| 同上：1 MB 合成请求 | 27910 次 | 33492 次 |
| `codec/claude` `TestStreamAllocs`：流式 / 非流式，平均每个事件 | 3.15 / 0.38 次 | 3.8 / 0.46 次 |
| `codec/responses` `TestEncodeAllocs`：codex 生成（req42，缓存已热） | 22 次 | 27 次 |
| `codec/responses` `TestSyntheticEncodeAllocs`：1 MB 合成请求 | 2 次 | 3 次 |
| `codec/responses` `TestStreamAllocs`：解析器自己 / 新树，平均每个事件 | 2.11 / 9.52 次 | 2.6 / 11.4 次 |

验证闸门会生效：在 `codec/claude/fields.go` 的 `take` 里故意每次多分配一次，`scripts/check.sh` 退出码 1，第 5 项报 `TestConvertAllocs`（req100 415 次，上限 315）和 `TestDecodeAllocs`（399 次，上限 295）失败。改回后全过。

**6. 改前改后的上游请求体**（`TestSameAsBefore`）

- 60 个抓包：JSON 语义全部相同，丢弃清单全部相同；逐字节相同的 0 个。
- 差异只有一类：工具的 `parameters` 键顺序不同，共 1260 处，键排序后全部相同。原因是以前转成 map 再按键名排序写，现在保留客户端的顺序（17.8 允许的第 1 条）。
- 核对方法：把两边每个工具的 `parameters` 换成同一个占位符，其余字节 60 个全部逐字节相同。所以 `instructions`、`input`、`reasoning`、`tool_choice` 等的转义写法都没变。

### 17.11 性能审查后的修改（2026-11-20，北京时间 04:00 前后）

审查有两份：代码审查 7 条、对抗验证 10 条。逐条处理见 [review-perf.md](review-perf.md)。

**先说结论：**

1. 修好了一处功能退化：坏的 UTF-8、落单的代理对转义以前原样发给上游，现在和改前一样换成 U+FFFD。schema 的重复键、空白也和改前一样去掉。
2. 代价是热路径慢了约 0.02 到 0.03 毫秒：每段照搬的文字要先查一遍干不干净（一个抓包约 15 微秒）。三项目标仍然达到。
3. 闸门收紧：每个抓包各比各的分配次数，加了 4 种合成形状和“缓存是冷的”一项，内核管线的上限从 32000 降到 23600。

**数字**（本机 Intel Core 7 230H，16 核；平均负载是 `uptime` 的 1 分钟值）

| 项目 | 目标 | 第 3 步以前（17.1） | 审查前（同机同时段对比，负载 6 到 8） | 审查后（负载 7 到 11） |
|---|---|---|---|---|
| 请求转换，60 个抓包，缓存已热，中位数 | ≤ 0.3 毫秒 | 3.63 到 4.71 毫秒 | 0.06 到 0.08 毫秒 | 0.09 到 0.12 毫秒 |
| 同上，最大值 | 没定 | 7.08 到 12.47 毫秒 | 0.10 到 0.17 毫秒 | 0.11 到 0.34 毫秒 |
| 请求转换，缓存是冷的（每遍先清空 schema 缓存），中位数 | 没定 | 没量 | 0.15 到 0.17 毫秒 | 0.21 到 0.24 毫秒（负载 10.8 时一次 0.32） |
| 同上，最大值 | 没定 | 没量 | 0.27 到 0.30 毫秒 | 0.30 到 0.53 毫秒 |
| 1 MB 合成请求的转换，缓存已热 | ≤ 5 毫秒 | 83 到 138 毫秒 | 2.48 到 3.03 毫秒 | 2.58 到 3.30 毫秒 |
| 1 MB 合成请求的转换，缓存是冷的 | 没定 | 没量 | 没量 | 3.04 到 3.44 毫秒（负载 10.8 时一次 6.91） |
| 整条链路，只有 inbound、error 规则，中位数（`TestOverhead`，改用抓包原文） | ≤ 0.6 毫秒 | 7.33 到 11.71 毫秒 | 0.30 到 0.49 毫秒 | 0.31 到 0.39 毫秒 |
| 同上，最大值 | 没定 | 没量 | 0.65 到 1.19 毫秒 | 0.61 到 0.76 毫秒 |
| 整条链路，再加 request、upstream、outbound 各一条，中位数 | 没定 | 没量 | 0.44 到 0.49 毫秒 | 0.49 到 0.61 毫秒 |
| CPA `ConvertClaudeRequestToCodex`，中位数（`scripts/bench-cpa.sh`） | — | 1.42 毫秒 | 0.89 毫秒 | 0.74 到 0.85 毫秒 |

- “审查前”一列：把审查前的提交 `3b4628f` 导出到临时目录，和改后的代码交替跑，同一时段、同样的负载。
- 整条链路的数和 17.10 不能直接比：`TestOverhead` 以前用 `encoding/json` 把抓包重写一遍（键排序、`<>&` 转义），现在只改 `model`，其余字节照抓包原文（审查意见第 9 条）。
- 热路径慢的原因：`ir.Str` 照搬原文前要查干不干净（17.3 第 5 条）。CPU 采样里这一步占 codex 生成的约三分之一。`Parse` 时顺便查会让 1 MB 中文多的请求解析慢 2.5 倍，所以没放进 `Parse`（kernel.md 4.1 第 11 条）。
- 冷缓存慢的原因：缓存没命中时多做 `IsCompact` 或 `AppendCompact`（查空白、查重复键、查干不干净）。只在第一次见到一个 schema 时花。

**流式回复**（没改代码，只重跑；基准测试各跑 5 次，负载 9.7 到 10.9）

| 项目 | 17.10 | 这次 |
|---|---|---|
| codex 流解析，每个事件，含解析 data（`ParseAndFeed`） | 2.1 微秒 | 1.9 到 3.7 微秒 |
| 其中只解析 data（`ParseOnly`） | 0.82 微秒 | 0.58 到 0.86 微秒 |
| claude 流式编码，每个事件（`BenchmarkStream`） | 366 纳秒 | 378 到 444 纳秒（另有一次 1839 纳秒，负载波动） |
| claude 非流式编码，每个事件 | 126 纳秒 | 125 到 145 纳秒 |

**分配次数闸门**（不带 `-race` 量）

| 测试 | 量到的 | 上限 |
|---|---|---|
| `codec` `TestConvertAllocs`，抓包 | 197 到 262 次 | 每个抓包 1.2 ×（134 + 1.39 × KB）；最紧的 req42 用了 84% |
| 同上，合成形状 small / tools / 256 KB / 1 MB | 30 / 183 / 6139 / 27912 次 | 36 / 220 / 7367 / 33495 次 |
| `codec/claude` `TestDecodeAllocs`，抓包 | 178 到 246 次 | 每个抓包 1.2 ×（106 + 1.53 × KB） |
| 同上，合成形状 | 28 / 181 / 6137 / 27910 次 | 34 / 218 / 7365 / 33492 次 |
| `codec/responses` `TestEncodeAllocs`，抓包（缓存已热，和大小无关） | 最多 22 次 | 27 次 |
| 同上，合成形状 | 都是 2 次 | 都是 3 次 |
| `codec/responses` `TestColdConvertAllocs`，抓包 | 639 到 1284 次 | 每个抓包 1.2 ×（−30 + 14.32 × KB） |
| 同上，合成形状 | 32 / 240 / 6196 / 27969 次 | 39 / 288 / 7436 / 33563 次 |
| `internal/chain` `TestPipelineAllocs` | 19670 次 | 23600 次 |

验证闸门会生效：在 `codec/claude/fields.go` 的 `take` 里故意每次多分配一次，`TestConvertAllocs` 的 4 种形状和抓包全部报超（例如 req100 415 次，上限 314）。改回后全过。只在 `decodeContent` 里每次多分配一次（每条消息多 1 次，约多 10%）时不报：这在 20% 的余量里。

**改前改后的上游请求体**（`TestSameAsBefore`，严格比较）

- 60 个抓包加 31 个边界请求，共 91 个：严格比较语义全部相同，丢弃清单全部相同；逐字节相同的 9 个。
- 边界请求的字节差异只有 17.8 允许的 4 类：schema 的键顺序、`\/` 照搬、U+2028 不转义、坏的 UTF-8 换成转义写法 `\ufffd`（改前是 U+FFFD 这个字本身）。
- 验证比较认得出退化：把 `ir.Str` 改回不查干不干净，8 个边界请求报语义不同（坏的 UTF-8 和落单的代理对那几个）。

## 十八、客户端版本号、模型清单和请求头的层（2026-11-19）

**先说结论：**上游按请求头里的客户端版本号决定能用哪些模型。默认请求头里的版本号写成 `{version}`，发请求时换成当前生效的版本号。

**2026-11-25 改了（用户批，分支 `step3-manual-sync`）：后台不再定时同步版本号和模型清单。**下面 18.2、18.4 到 18.7 按改后的写；18.10 留着当来源记录。

- 版本号：不再查最新版本号。生效的版本号就是这个上游 oauth 号的转换器照的版本：转换器选项的 `client_version`（第 1 层 `official.yaml`，上游 `options` 能盖）。发对话和执行器自己发的请求（刷新令牌、拉模型清单、取资料、开通）用同一个。
- 官方客户端升级：人手动跑 `rosetta official check`（名字暂定）看，要升就重录样本、跑第四关、改 `official.yaml`（18.11）。
- 模型清单：还没有清单的号（新加的、以前没拉成的，重启后也算）rosetta 自动拉一次；有清单的号不定时重拉，只在 `rosetta sync`、`POST /sync`、管理网页“立即同步”时拉（18.5）。
- 删掉的配置键：`sync`、`sync_every`、`version`、`version_url`。旧配置里还写着时加载失败，报“不认识的键”，删掉这几行就行。

### 18.1 实测事实

用真 Codex 订阅号测过（2026-11-19）：

1. 请求头 `Version`、`User-Agent` 带 0.146.0 时，`gpt-6.1-sol` 回 400：`{"error":{"type":"invalid_request_error","code":"model_not_found","message":"The 'gpt-6.1-sol' model is not supported when using Codex with a ChatGPT account."}}`。带 0.171.0 就通。
2. 最新版本号：`GET https://api.github.com/repos/openai/codex/releases/latest`，`tag_name` 是 `rust-v0.171.0`。
3. 模型清单：`GET https://chatgpt.com/backend-api/codex/models?client_version=<版本号>`，带和发对话一样的身份头和令牌头。回 `{"models":[{"slug","visibility","priority","minimal_client_version",…很多别的字段}]}`。`visibility` 有 `list` 和 `hide`，`hide` 的（例如 `codex-auto-review`）也能调用。

清单里可以列出的模型（`visibility: list`）按版本号不同：

| 请求带的版本号 | 可以列出的模型 |
|---|---|
| 0.171.0 | gpt-6.2-sol、gpt-6.2-astra、gpt-6.1-terra、gpt-6.1-sol、gpt-6-astra、gpt-6-sol、gpt-6-luna、gpt-5.6-sol、gpt-5.6-terra、gpt-5.6-luna，共 10 个 |
| 0.146.0 | gpt-5.6-sol、gpt-5.6-terra、gpt-5.6-luna，共 3 个（只剩最低版本不高于 0.146.0 的） |

真上游的回复流和假服务的 3 处差别（假服务已照改，见 18.9）：

1. message 项带 `phase`：最终回答 `final_answer`，中间解说 `commentary`。
2. `output_text.done` 之前多一个 `response.metadata` 事件，内容是审核结果。rosetta 不认识它，跳过。
3. 回复头有额度头：`x-codex-primary-used-percent`、`x-codex-primary-reset-at`、`x-codex-plan-type` 等。第十九节起读用量的三项（`used-percent`、`window-minutes`、`reset-at`）。

第 1 条引出一个 bug，已修：最终回答后面多一个空思考块，`claude -p` 的结果成了空字符串（第八节）。

### 18.2 版本号

- 执行器的默认身份里，版本号写成 `{version}`。Codex 的例子：
  - `User-Agent: codex_cli_rs/{version} (Ubuntu 22.4.0; x86_64) xterm-256color`
  - `Originator: codex_cli_rs`
  - `Version: {version}`
- 生效的版本号（11-25 起）：上游 oauth 号的转换器选项的 `client_version`。例子：Codex 是 `conv/codex/official.yaml` 的 0.172.0；上游写 `options: {client_version: 0.180.0}` 就用 0.180.0。`app.clientVersion` 算，交给执行器的 `Options.Version`。
- 执行器单独用（测试）、没给 `Options.Version` 时用执行器的 `DefaultVersion`。
- 以前的做法（11-25 删掉）：配置 `version` > 同步到的 > 数据库里的 > 代码默认值，后三个只升不降；后台按 `sync_every` 查 GitHub 最新正式版。查 GitHub 的约定（只认 `rust-v` 开头的正式版，`latest` 不行扫 `?per_page=30`）挪到了 `rosetta official check`（`official.LatestRelease`）。
- 刷新令牌的请求也换 `{version}`，但只用默认身份的 `User-Agent`、`Originator`，不受配置的头影响（和以前一样）。

### 18.3 请求头的层

**11-26 改了：**上游那一层的 `headers`、`replace_headers`、`pass_headers` 现在只是插件的选项（写在 `plugin_settings.<插件>` 下或号的设置里），没有上游层；拉模型清单只叠执行器的默认身份和号的 `--header`（`executor.MergeHeaders`，`HeaderLayers` 删了）。

后写的盖前面的：

| 层 | 来源 | 能写 `{version}` | 说明 |
|---|---|---|---|
| ① | 执行器的默认身份（`DefaultProfile`） | 是 | `upstreams[].replace_headers: true` 时没有这层 |
| ② | 客户端请求里按 `upstreams[].pass_headers` 挑出的头 | 否，原值照转 | 名字通配，不分大小写。默认一个都不转。客户端的 `x-api-key`、`Authorization` 在 server 已经删了，转不过来 |
| ③ | `upstreams[].headers` | 是 | 值为空串表示不发这个头 |
| ④ | 账号的头：`rosetta account add --header`（第十九节以前是 `accounts[].headers`） | 是 | 只给这个号；值为空串表示不发；写了固定头，加号就报错 |
| ⑤ | 执行器的固定头 | — | Codex：`Authorization`、`Chatgpt-Account-Id`、`Content-Type`、`Accept`、`Session_id`。配置盖不掉：①到④里写了这些名字，加载配置就报错（带行号） |
| ⑥ | outbound 规则 | — | 什么都能改，包括固定头 |

- ①到④在执行器共用的 `executor.HeaderLayers.Merge` 里叠，以后的执行器不用各写一份。⑤由各执行器写，它的名单是 `openai.FixedHeaders`，组装根交给配置检查（`config.Host(fixed)`）。
- `pass_headers` 的通配匹配到固定头，也报错。例子：`pass_headers: ["session_*"]` 报“不能写 session_*：Session_id 由执行器写”。
- 拉模型清单用同一套层，只是没有②。
- YAML 的花括号写法（`{…}`）里，带 `{version}` 的值要加引号，例如 `headers: {User-Agent: "mine/{version}"}`。

用 outbound 规则整套换掉身份头的例子（`Authorization` 等固定头也能这样改，但改坏了上游会拒）：

```yaml
rules:
  - name: my-identity
    stage: outbound
    when: 'facts.upstream == "codex"'
    do:
      - header.set:
          User-Agent: "codex-tui/0.171.0 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.171.0)"
          Originator: codex-tui
          Version: 0.171.0
```

注意：规则里没有 `{version}` 替换，版本号要写死；升级要自己改。所以只换版本号以外的头时，优先用③④。

### 18.4 配置

**11-26 改了：**`models` 挪到插件的选项（`plugin_settings.<插件>.models` 或号的设置），意思变成模型白名单；`auto` 去掉，不写就是按号的清单接。路由按号挑，不再按上游的书写顺序（第二十五节）。下面是 11-25 的写法，留作记录。

`upstreams[]` 新增的键（`sync`、`version`、`sync_every`、`version_url` 11-25 删掉了）：

| 键 | 取值 | 默认 | 什么时候读 |
|---|---|---|---|
| `models` | 通配列表（原来的写法），或标量 `auto` | 无 | 热加载 |
| `replace_headers` | `true`、`false` | `false` | 热加载 |
| `pass_headers` | 名字通配列表 | 空 | 热加载 |

账号的 `headers`：第十九节起是 `rosetta account add --header 名字=值`。

- `models: auto`：按模型清单接模型，清单是各账号清单的并集，含 `hide` 的。清单还空时，这个上游不接任何模型，客户端收到 400：“没有上游接模型 gpt-6.1-sol；上游 codex 的模型清单还没拉到（号的清单会自动拉；也能执行 rosetta sync <配置目录>）”。
- `models` 写通配列表、清单已经拉到、而要发的模型不在清单里：照常发，写一条 Warn（带请求编号、模型名、上游名）。
- 上游按书写顺序匹配：`auto` 的上游清单里没有这个模型时，接着看后面的上游。
- 例子：

  ```yaml
  upstreams:
    - name: codex
      executor: openai
      models: auto
  ```

### 18.5 什么时候拉模型清单（11-25 改）

- **自动补拉**：`rosetta serve` 里每秒看一次每个上游当前的号。还没有清单的号（从没拉成过：新加的、以前没拉成的）拉一次。
  - 号从命令行加（`rosetta account add`）、管理网页加，都是数据库里多一个号，1 到 2 秒内开始拉。
  - 重启后，数据库里只有错误、没有清单的号马上补拉；有清单的号不拉。
  - 号还没进快照（刚加，最多等 1 秒）时这一轮跳过，不算失败。
  - 拉失败退避：第 1 次失败等 2 分钟，之后每次翻倍，最多 30 分钟（2、4、8、16、30 分钟）。照 CPA 拉 Antigravity 清单失败的普通退避（`sdk/cliproxy/antigravity_models.go` 第 27、28 行，第 78 到 112 行）；CPA 在窗口里再随机取后一半，我们直接等满窗口。值是 `catalog` 包的常量 `retryFirst`、`retryMax`（每家执行器一样，不进配置）。退避只在内存里，重启清空。
  - 照 CPA 加号后自动拉 Antigravity 清单（`sdk/cliproxy/service_models.go` 第 138 行起）；不做 CPA 的每 3 小时重拉。
- **手动**：`POST /sync`、`rosetta sync`（18.7）、管理网页“立即同步”：全部号都拉，不管退避。
- 一次拉：用号自己的令牌和客户端，走执行器原有的取令牌路径（快过期先刷新），带生效的版本号（18.2）。写数据库（`account_models` 表，第十九节）。只在服务进程里做。`rosetta sync` 只调 `/sync`，不读凭据。
- 某个号拉失败不影响别的号，保留它上次的清单，记下错误。
- 同一个上游同一时刻只拉一处：自动补拉和手动不重叠，后来的等前一次做完。
- 每次拉清单的上限是 30 秒（照 sub2api）。

### 18.6 接口和包

`executor` 包（通用，不认识厂商）：

```go
const VersionPlaceholder = "{version}"
type ModelLister interface { // 执行器可选实现；11-25 删了 VersionSource 和 version 参数：要版本号的执行器用自己的 Options.Version
	Models(ctx context.Context, acct core.Account, client *http.Client, headers HeaderLayers) ([]ModelEntry, error)
}
type ModelEntry struct { Slug, Visibility string; Priority int; MinVersion string }
type HeaderLayers struct { Replace bool; Pass http.Header; Upstream map[string]string }
func (l HeaderLayers) Merge(profile, account map[string]string, version string) http.Header
func FillVersion(v, version string) string
```

`Models` 比建议的签名多一个 `headers`：配置的③④层也要用在拉清单的请求上，和发对话一致。

四个执行器都实现 `ModelLister`。openai、anthropic、google 的 `Options` 有 `Version func() string`（当前生效的版本号；nil 或空串时用 `DefaultVersion`）。`LatestRelease`、`ValidVersion`、`CompareVersions` 11-25 挪到 `official` 包。

`catalog` 包：调度、存取、状态。不认识任何格式和厂商。

```go
func New(st store.Store, cfg func() *config.Config, accounts func(upstream string) []account.Account, client Client, log *slog.Logger, now func() time.Time) *Catalog
func (c *Catalog) Add(ctx context.Context, name string, s executor.ModelLister) // 启动时登记，先读数据库
func (c *Catalog) Listed(name, model string) (has, known bool)    // 交给 pipeline（config.Listed）
func (c *Catalog) Run(ctx context.Context)                        // 自动补拉（18.5），Gateway.Run 里起
func (c *Catalog) Sync(ctx context.Context, name string) ([]Report, error) // 手动触发；name 空表示全部
func (c *Catalog) Reports(withModels bool) []Report               // /status、/sync 用
```


### 18.7 存在哪、`/sync`、`/status`、`rosetta sync`

**存在哪**：第十九节起存在数据库里（以前是 `<配置目录>/cache/<上游名>.json`，已删，不读旧文件）。`upstream_versions`（11-25 起不读不写，表先留着，好让切回旧版时数据库还能用）。`account_models` 一个号一行：清单（JSON）、拉成功的时刻、最近的错误。

- 启动时先读。读不了或写坏了只写 Warn，当作没有。
- 写数据库不会让配置重新加载（测试 `TestModelsAutoAndManualSync` 查了这一点）。

**`POST /sync`**：要 key，和 `/status` 一样鉴权。`?plugin=名字` 只同步这个插件的号（11-26 前是 `?upstream=`）；名字不存在或执行器不能同步时回 404。同步完回：

```json
{"plugins":[{"plugin":"openai","models":12,
  "accounts":[{"account":"cx01","count":12,"fetched_at":"2026-11-19 22:05:32",
    "models":[{"slug":"gpt-6.2-sol","visibility":"list","priority":1,"min_version":"0.166.0"}, …]}]}]}
```

- 11-25 去掉了 `sync`、`version`、`source`、`checked_at`、`error`（版本号的字段）。
- 时刻都是北京时间。

**`/status`**：多一个 `plugins`（11-26 前叫 `upstreams`），字段同上，但每个号不带 `models` 清单本身，只有 `count`。

**`rosetta sync <配置目录>`**：从配置读 `listen`（主机名为空或是 `0.0.0.0` 时连 127.0.0.1），客户端 key 从环境变量 `ROSETTA_KEY` 读，调 `POST /sync`，打印每个插件、每个号的清单（模型名、visibility、priority、最低版本）。rosetta 要先在跑。

### 18.8 限制

1. ~~挑账号不看账号的清单~~ 11-26 起按号自己的清单挑（第二十五节），这条不再是限制。
2. 不自动选映射到哪个模型：`rules/10-inbound.yaml` 的映射还是手写。
3. 不做 Antigravity、Anthropic 的实现（来源记在 18.10）。
4. 回复头的额度头（`x-codex-*`）第十九节起读了，存进数据库，`/status` 和 `rosetta account list` 能看；挑号还不看它。

### 18.9 假 Codex（`testsupport/fakecodex`）照真上游改的地方

1. `MessageItem` 带 `phase: final_answer`，`CommentaryItem` 带 `phase: commentary`。
2. message 项在 `output_text.done` 之前发一个合成的 `response.metadata`（只有外层的样子）。
3. `Stream` 的回复带几个合成的 `x-codex-*` 额度头（`UsageHeaders`）。
4. `GET …/models?client_version=`：按 `minimal_client_version` 过滤一份可配置的合成清单（`DefaultModels`、`SetModels`）。名字和最低版本照 18.1 的实测，别的字段都没有。
5. `/responses` 收到的模型在清单里、最低版本高于请求头 `Version` 时，回 18.1 那个 400 `model_not_found`。
6. 假 GitHub 11-25 删了（`official` 包的测试自己起假的发布源）。

### 18.10 三家的来源（供以后用）

| 家 | 最新版本号 | 模型清单 | 默认头 | 核实 |
|---|---|---|---|---|
| Codex | GitHub `openai/codex` 的 `rust-v` 正式版 | `GET {base}/models?client_version=` | `User-Agent: codex_cli_rs/{version} (…)`、`Originator`、`Version` | 已实测，已实现 |
| Antigravity | `https://antigravity-hub-auto-updater-974169037036.us-central1.run.app/manifest/latest-arm64-mac.yml`（照 CPA `internal/misc/antigravity_version.go`） | `v1internal:fetchAvailableModels`（照 sub2api） | `User-Agent: antigravity/hub/{version} (…)`、`X-Goog-Api-Client: gl-node/22.21.1` | 版本号实测 2.33.0；模型清单没实测 |
| Anthropic（Claude Code） | GitHub `anthropics/claude-code` 最新正式版 | `GET /v1/models` | 没定 | 版本号实测 v2.1.329；模型清单没实测 |

注意（11-25）：Antigravity 那一行的 manifest 是 Antigravity 桌面版（2.x）的，不是 agy 命令行（1.x）的；`rosetta official check` 不用它。

### 18.11 `rosetta official check`（11-25 加，名字暂定）

手动查官方客户端的最新版，只报告，不改东西。不带任何号的令牌，不要配置目录，不要服务在跑。代码在 `official` 包，命令在 `cmd/rosetta/official.go`。

| 上游 | rosetta 照的 | 官方最新从哪查 | 本机 |
|---|---|---|---|
| Claude Code | `anthropic-sub` 的 `client_version` | npm `@anthropic-ai/claude-code` 的 `latest`（`GET https://registry.npmjs.org/@anthropic-ai/claude-code/latest`） | `claude --version` |
| Codex | `codex` 的 `client_version` | GitHub `openai/codex` 的 `rust-v` 正式版（同以前的查法） | `codex --version` |
| agy | `antigravity` 的 `client_version` | 没有来源（agy 程序里有自动更新的地址，路径没核实，不用） | `agy --version` |

状态：一样；落后：要重录样本（本机也比官方旧时提醒先升级本机）；比官方最新还新：核对 `official.yaml`；查不到官方最新版时写“不知道”，本机比照的新时提一句。

## 十九、数据库：账号、key 和运行时数据（2026-11-19）

**先说结论：**账号、凭据、客户端 key 从 `rosetta.yaml` 搬进数据库；冷却、版本号和模型清单、用量、请求记录也存进去。先用 SQLite（纯 Go 驱动 `modernc.org/sqlite`，不用 cgo），以后换 PostgreSQL 只加一个实现。配置只多一个键 `database`。

### 19.1 包和接口

| 包 | 内容 |
|---|---|
| `store` | 存取接口 `Store`（端口）和它用的类型；`Roster`、`RosterLoader`：账号和 key 读进内存的一份；`Recorder`：异步写请求记录和用量 |
| `store/sqlite` | `Store` 的 SQLite 实现（适配器）：`Open(ctx, path) (*DB, error)` |
| `store/storetest` | 接口契约测试 `Run(t, open)`：只依赖接口。SQLite 跑它；以后 PostgreSQL 跑同一套 |

```go
type Store interface {
	Revision(ctx) (int64, error)                       // 账号和 key 的修订号
	AddAccount(ctx, Account, Credential) error         // 一个事务；编号已有回 ErrExists
	DeleteAccount(ctx, id) error                       // 连同凭据、冷却、清单、用量；没有回 ErrNotFound
	Accounts(ctx) ([]Account, error)                   // 按加入的先后
	Credential(ctx, account) (Credential, error)
	SaveCredential(ctx, account, Credential) error     // 一个事务
	AddKey(ctx, Key) error; DeleteKey(ctx, name) error; Keys(ctx) ([]Key, error)
	SaveCooldown(ctx, Cooldown) error; Cooldowns(ctx, now) ([]Cooldown, error)
	SaveUpstreamVersion(ctx, UpstreamVersion) error; UpstreamVersion(ctx, upstream) (UpstreamVersion, error)
	SaveAccountModels(ctx, AccountModels) error; AccountModels(ctx, upstream) ([]AccountModels, error)
	SaveUsage(ctx, []Usage) error; Usage(ctx) ([]Usage, error)
	AddRequests(ctx, []RequestRecord) error; Requests(ctx, limit) ([]RequestRecord, error)
	Close() error
}
var ErrNotFound, ErrExists error
```

用接口的地方都只要自己用到的那几个方法：`codex.CredStore`（读写凭据）、`pool.CooldownStore`（存冷却）。`catalog`、`server`、`app` 用整个 `Store`。

执行器加一个可选接口 `executor.UsageReader`：`Usage(h http.Header) []store.UsageWindow`。回复头的格式是上游自己的，所以由执行器解析；`pipeline` 每次拿到上游回复（不管状态码）后调它，交给 `Recorder`。

### 19.2 表

时刻都存 `BIGINT` 的 unix 毫秒，0 表示不知道；布尔存 `INTEGER`（0、1）；JSON 存 `TEXT`。改写用 `INSERT … ON CONFLICT … DO UPDATE`。这些写法 PostgreSQL 也能用。

| 表 | 主键 | 列 | 说明 |
|---|---|---|---|
| `schema_migrations` | `version` | `applied_at` | 表结构的版本 |
| `revision` | `id`（只有 1） | `n` | 账号和 key 的修订号 |
| `accounts` | `id` | `upstream`、`headers`（JSON 对象）、`enabled`、`created_at` | `enabled` 为 0 的号不挑 |
| `credentials` | `account` → `accounts` | `access_token`、`refresh_token`、`id_token`、`account_id`、`expires_at`、`state`、`updated_at` | `state`：`ok`、`relogin`、`needs_human` |
| `cooldowns` | `account` → `accounts` | `until_at`、`reason`、`rule` | 一个号一行，新的盖旧的 |
| `upstream_versions` | `upstream` | `version`、`checked_at`、`error` | 取代以前的 `cache/<上游>.json` 的版本号部分 |
| `account_models` | `account` → `accounts` | `models`（JSON）、`fetched_at`、`error` | 取代缓存文件的清单部分 |
| `usage` | (`account` → `accounts`, `scope`, `window_minutes`) | `used_percent`、`reset_at`、`seen_at` | 每个号每个窗口只留 `seen_at` 最晚的一行；`scope` 是这个窗口管哪些模型（空是整个号，第 15 版加） |
| `requests` | 没有（索引 `requests_at`） | `at`、`request_id`、`key_name`、`model`、`account`、`attempts`、`status`、`duration_ms` | 不存请求和回复的内容；客户端断开时 `status` 是 0 |
| `keys` | `name` | `sha256`（唯一，64 个十六进制字符）、`created_at` | 只存 sha256 |

- 带 “→ `accounts`” 的列是外键，`ON DELETE CASCADE`：删号时一起删。`requests` 不连外键，删号以后记录还在。
- 表结构用迁移：`store/sqlite/migrate.go` 的 `migrations` 按序执行，每个版本一个事务，只往后加。数据库的版本比程序认识的新时，打开就报错。

### 19.3 同一个文件被几个进程打开

`rosetta serve` 在跑时用命令行加号，两个进程同时打开同一个文件。做法：

1. 开 WAL（写在文件里）：读不挡写，写不挡读。
2. `busy_timeout` 5 秒：别的进程在写时等它，不马上失败。
3. 写事务一开始就拿写锁（`_txlock=immediate`），避免两个事务都先读后写、互相等死。
4. 两个进程同时**第一次**打开一个新文件时，切 WAL、建表要的锁不走 `busy_timeout`，会直接回 `SQLITE_BUSY`。所以打开时这一步遇到 `SQLITE_BUSY` 就隔 20 毫秒重试，最多 5 秒（`retryBusy`）。测试 `TestTwoHandlesSameFile` 两个句柄同时打开、同时写，连跑 20 次都过。
5. 文件权限 0600，目录 0700。WAL、shm 文件跟着数据库文件的权限建。外键要每个连接打开（`foreign_keys(1)`）。

### 19.4 服务怎么看到命令行的改动

1. 加号、删号、加 key、删 key 都在同一个事务里把 `revision.n` 加一。改凭据、冷却、用量不加。
2. `server` 每个请求开头调一次 `RosterLoader.Current`：查一次修订号（事先准备好的语句，实测约 3.5 微秒、12 次分配）。没变就用内存里那份；变了才重读 `accounts`、`keys` 两张表。一个请求从头到尾用同一份 `Roster`（`pipeline.Inbound.Roster`）。
3. 查数据库出错时继续用上一份，记一条 Warn；同样的错误只记一次。
4. 凭据不进 `Roster`：执行器每次 `Build`、`Check` 按账号编号读一次（事先准备好的语句，实测约 5 微秒、33 次分配）。所以本进程刷新令牌后马上读到新的。
5. 例子：服务在跑，`rosetta account add examples/codex cx02 …` 返回以后，下一个请求就可能挑到 cx02（测试 `TestAccountAddedWhileRunning`）；`rosetta key del` 以后，下一个请求用这个 key 就回 401（`TestKeysChangeWhileRunning`）。

### 19.5 刷新令牌、冷却

- 刷新：新的 refresh token 先 `SaveCredential`（一个事务）写进数据库，成功后才交给请求用；写失败算刷新失败（`needs_human`）。`state`、内存拦截、singleflight 都照第七节，只是存储从文件换成数据库。`FileStore`、文件权限检查、按修改时刻缓存都删了。
- 冷却：`pool.Persist` 在启动时读回没到期的冷却；以后每次生效的冷却（只延长不缩短，所以不是每次 `Cool` 都写）同步写进数据库。写失败只记 Warn，内存里照样冷却。挑号时查过凭据提前撤掉的冷却（5.4），数据库里也撤掉：写一条到期时刻是现在的记录，读回时就被滤掉。

### 19.6 用量

- Codex 的回复头：`x-codex-primary-used-percent`、`x-codex-primary-window-minutes`、`x-codex-primary-reset-at`（unix 秒），`x-codex-secondary-*` 同样三项。实测 `window-minutes` 是 10080 时是每周窗口；pro 号的 secondary 窗口长度是 0，表示没有这个窗口，不记。
- `codexexec.(*Executor).Usage` 解析：百分比或窗口长度缺、写不成数、窗口长度不大于 0 的窗口跳过；`reset-at` 缺了当作不知道。按规范写法的头名直接取，没有用量头时不分配，有时分配 1 次（闸门 `TestUsageAllocs`）。
- 存的时候按窗口长度分：`window_minutes` 300 是 5 小时，10080 是每周。同一个号同一个窗口只留最新的一行。
- 看：`/status` 多一个 `usage` 列表，例子 `{"account":"cx01","window_minutes":10080,"used_percent":12,"reset_at":"2026-11-20 08:53:20","seen_at":"…"}`（时刻是北京时间）；`rosetta account list` 的“5 小时用量”“每周用量”两列。

### 19.7 请求记录和用量的写法（`store.Recorder`）

1. 写入不拖慢请求：`pipeline` 只往一个带缓冲的队列里放（4096 项，`RecorderBuffer`），不阻塞。
2. 一个后台 goroutine 取出队列里已有的，最多 256 项一批，一个事务写完。
3. 队列满了就丢，记下丢了几条；下一批写完时记一条 Warn：“记录队列满了，丢了几条请求记录或用量”，带 `dropped` 数。
4. `Gateway.Close`（`serve` 退出时）先写完队列里剩下的，再关数据库。

### 19.8 命令

都带 `<配置目录>`，放在子命令后的第一个位置，和 `serve`、`rules check` 一样。命令先编译配置目录、读 `database`，再打开数据库（没有就建）。

```
rosetta account add <配置目录> <名字> --plugin <插件> --credentials <JSON 文件> [--header 名字=值 ...]
        [--note 备注] [--proxy 代理] [--base-url 地址] [--format claude|responses|chat] [--priority 数] [--options 文件]
rosetta account set <配置目录> <名字> [--enabled true|false] [--max-concurrency 数] [号的设置，同 add]
rosetta account list <配置目录>
rosetta account del <配置目录> <名字>
rosetta migrate <配置目录>
rosetta key add <配置目录> <名字>
rosetta key list <配置目录>
rosetta key del <配置目录> <名字>
```

- `account add`：JSON 文件格式见第七节。插件要在程序里（11-26 起，第二十五节）；`--header` 里不能有执行器的固定头（18.3）；编号、名字要用字母或数字开头，只能有字母、数字、`_ . -`。账号加进去是启用的。
- `account list`：名字、插件、认证方式、优先级、启用、凭据状态、过期时刻、冷却到何时（带原因）、5 小时用量、每周用量。时刻都是北京时间。不打印令牌。
- `account del`：连同凭据、冷却、模型清单、用量一起删。
- `key add`：生成一个随机 key（`rk-` 加 32 个随机字节的 base64url），只打印这一次；数据库只存 sha256。
- `key list`：名字和加入时刻，不打印 sha256。
- `rules check`：还查凭据，从数据库读，不发请求；还查账号的上游在不在配置里。配置没写 `database` 时不查凭据，打印一行说明。
- 配置里还写着 `keys` 或 `accounts`：加载失败，报错带行号、写清改用哪个命令。不读旧的写法，也不读旧的 `cache/` 目录。

### 19.9 测试

- `store/sqlite`：契约测试（`storetest.Run`，9 项）、文件权限和 WAL、两个句柄同时打开同时写。
- `app`：端到端测试全部改用临时目录里的 SQLite；新加用量和请求记录入库、服务在跑时加号、冷却重启后读回、令牌作废后删号再加号不用重启。
- `server`：/status 的用量、服务在跑时加 key 删 key。
- `cmd/rosetta`：`account`、`key` 命令；`rules check` 查数据库里的凭据；`rosetta sync` 的测试改成先用 `key add`、`account add` 加 key 和账号。
- `test/accept`：同样改用临时 SQLite。

### 19.10 限制

1. 没有改启用、改请求头、换凭据的命令：要换凭据就删号再加号（冷却、清单、用量跟着删掉）。`enabled` 列现在只有加号时写 1。
2. `requests` 表只增不删，没有清理；要清理以后再加。
3. 挑号不看用量。
4. 一个数据库只给一个 `rosetta serve` 用：两个服务同时刷新同一个号的令牌，会互相作废（内存里的 singleflight 只管本进程）。
5. 版本号表没存“来源”：数据库里的版本号一定是以前同步到的，读回来时来源记 `database`。
6. 删号时内存里的冷却还在，直到到期或挑号时查过凭据；不影响别的号。
7. 不做：PostgreSQL 实现、按号过滤模型。管理网页后来在第二十节做了。

### 19.11 以后多副本：规矩和要改的两件

**规矩（11-20 定）：要在几个请求之间共享的状态，一律经过 `store` 接口，不在内存里私自存一份。**以后的粘性会话、并发上限都照这条做。内存里只能放可以随时丢掉、重读就能恢复的副本，例如 `store.Roster`。

多副本必须先换 PostgreSQL（SQLite 只能单机）。到时候要改的只有两件，都在执行器、账号池、存储这三块里：

| 东西 | 现在 | 多副本时 |
|---|---|---|
| 刷新令牌 | 进程内 singleflight | 锁住这个号的凭据行 → 再看令牌换没换过 → 没换才刷 → 写回，一个事务里做完 |
| 冷却 | 内存一份，写库，只在启动时读回 | 挑号时读共享的冷却，否则别的副本会多碰一次 429 |

其余（账号和 key、请求记录、用量、配置文件热加载、版本号和清单同步）不用改。上面两件用 PostgreSQL 的行锁和表就能做，不需要 Redis；量大了再考虑。过渡做法：k8s 上先跑 1 个副本接 PostgreSQL。

## 二十、管理网页、用户和管理员登录（2026-11-20）

**先说结论：**rosetta 在 `/admin/` 提供管理网页，`/admin/api/` 是它的 JSON 接口。管理员用用户名加密码登录，会话放在 cookie 里。
key 只用来发模型请求，每个 key 属于一个用户。网页能看总览、账号、请求记录、上游和模型、用户、key、规则；
能导入账号、删号、建改删用户、改密码、建删 key、改 key 的主人、立即同步。
不做：账号的启用停用、优先级、并发上限、网页改规则、网页登录加号（OAuth）、计费、组（plan-web-v2.md 第 2 批）。
设计和取舍见 docs/plan-web-v2.md 第四、六、十一节。

### 20.1 用户和 key

- 用户是 key 的主人，存在 `users` 表。带管理员标记（`admin = 1`）的用户能登录管理网页；别的用户不能登录，只是 key 的主人。
- 一个用户有多个 key；key 必须属于一个用户（`keys.user_name`，删用户时连 key 一起删）。
- 停用一个用户：他的全部 key 回 401“用户 bob 已停用”（模型请求、`/status`、`/sync` 都是）；他也不能登录网页。
- 表结构第 2 版：建 `users`、`user_sessions`，重建 `keys` 加 `user_name`。以前就有的 key 归到用户 `unassigned`（只在有 key 时建它），
  `rosetta key list` 和网页上标“待分配”，用 `rosetta key set <配置目录> <名字> --user <用户>` 分给各人。
- 列名写 `user_name`，不写 `user`：`user` 在 PostgreSQL 里是保留字。
- 改用户、改 key 的主人都让修订号加一，服务下一个请求就看到（19.4）。改密码、登录不加。

### 20.2 管理员登录

| 项 | 做法 |
|---|---|
| 密码 | bcrypt，cost 12；不能为空，不限最短（用户 11-25 定），最长 72 个字节。只有管理员有 |
| 会话 | 32 个随机字节做令牌，放在 cookie `rosetta_session` 里；库里（`user_sessions`）只存它的 sha256 |
| cookie | `HttpOnly`、`SameSite=Strict`、`Path=/admin/`；请求是 TLS 或带 `X-Forwarded-Proto: https` 时加 `Secure` |
| 有效期 | 固定 7 天，不续期 |
| 输错 | 同一个用户名连续错 5 次锁 15 分钟，锁着时回 429，写出锁到何时（北京时间） |
| 看不出名字有没有 | 名字不存在、不是管理员、已停用时，也拿密码和一个假哈希（同样的 cost）比一次，回同样的 401“用户名或密码不对” |
| 踢掉会话 | 改密码、停用、去掉管理员标记、删用户时，删掉他的全部会话 |
| 解锁 | 改密码顺手清锁，不另加命令 |
| 跨站 | 写请求（POST、PUT、PATCH、DELETE）带了 `Origin` 时，它的主机要和请求的主机相同，否则回 403 |
| 第一个管理员 | 只能用命令建：`rosetta user add <配置目录> <名字> --admin`。库里没有管理员时，登录页显示这条命令 |

最后一个管理员也能删：恢复办法就是命令行 `user add --admin`。

### 20.3 命令

```
rosetta user add <配置目录> <名字> [--admin] [--note 说明]      # --admin 要输两次密码
rosetta user set <配置目录> <名字> [--admin true|false] [--enabled true|false] [--note 说明]
rosetta user passwd <配置目录> <名字>     # 只对管理员：改密码、清锁、踢掉他的会话
rosetta user list <配置目录>              # 名字、管理员、启用、key 数、锁到何时、没过期的网页会话数、备注
rosetta user del <配置目录> <名字>        # 连同他的 key 和会话
rosetta key add <配置目录> <名字> --user <用户>
rosetta key set <配置目录> <名字> --user <用户>
```

- 密码在终端里不回显地输两次，两次要一样；不是终端（例如管道）时从标准输入读一行。没有 `--password` 参数：参数会留在 shell 历史里。
- `user set --admin true` 把普通用户设成管理员时要输密码；`--admin false` 清掉他的密码。

### 20.4 接口

除了 `setup`、`login`、`logout`，全部要登录（会话 cookie）：没登录、会话不对或过期回 401。不认 key。出错时正文是 `{"error": "…"}`。
时刻一律是带 `+08:00` 的 RFC 3339（北京时间），不知道的写 `null`。不返回任何令牌、sha256、密码哈希。

| 接口 | 做什么 |
|---|---|
| `GET /admin/api/setup` | 不用登录。`{"has_admin": 库里有没有启用的管理员}`，登录页用它决定显示登录框还是建管理员的命令 |
| `POST /admin/api/login` | `{"name", "password"}`；成功 204 和 `Set-Cookie` |
| `POST /admin/api/logout` | 删掉这个会话，回一个过期的 cookie；没登录也回 204 |
| `GET /admin/api/whoami` | `{"name": 当前管理员}` |
| `PUT /admin/api/me/password` | 改自己的密码：`{"old_password", "password"}`。旧密码不对回 403，并和登录一样记一次失败（连续错 5 次锁 15 分钟，锁着回 429）；新密码不合格回 400。改完踢掉自己的全部会话（含这一个），回 204 和过期的 cookie（照 sub2api 改密码让全部令牌失效） |
| `GET /admin/api/overview` | 号数、启用数、冷却中的号数；今天（北京时间 0 点起）的请求数和失败数；最近 24 小时按小时的请求数和失败数（24 段） |
| `GET /admin/api/accounts` | 每个号：名字、插件（迁移前的号为空，`legacy` 是原来的上游名）、认证方式、备注、代理、地址（号自己写的）、格式、优先级、号的设置（文本）、请求头、启用、停用原因、凭据状态、邮箱、过期时刻、冷却（到何时、原因、规则）、每个窗口的用量、模型数、并发上限（11-26 起；插件列表改用 `GET /admin/api/plugins`） |
| `POST /admin/api/accounts` | 导入号：`{"id", "plugin", "credentials": "<凭据 JSON 原文>", "note"?, "proxy"?, "base_url"?, "format"?, "priority"?, "options"?, "headers"?}`（api key 号写 `{"api_key": "…"}`），检查同 `rosetta account add`；成功 201 |
| `PATCH /admin/api/accounts/{id}` | 改号，同 `rosetta account set`：`{"enabled"?, "max_concurrency"?, "note"?, "proxy"?, "base_url"?, "format"?, "priority"?, "options"?, "headers"?}`；写 `plugin`、`auth` 回 400（建号后不能改）；`enabled: true` 一起撤冷却、清停用原因；成功 204 |
| `DELETE /admin/api/accounts/{id}` | 删号，同 `rosetta account del`；成功 204 |
| `POST /admin/api/accounts/batch` | 批量：`{"ids": [...], "action": "enable" \| "disable" \| "delete"}`，和 PATCH、DELETE 同一组函数；一个号一个号地做，回 200 和每个号的结果 `{"results": [{"id", "ok", "error"?}]}`，没有的号只让它自己失败；action 不对、ids 为空回 400（照 sub2api 的 BatchDelete） |
| `POST /admin/api/accounts/import/preview` | 批量导入的预览（11-26 v2-import，暂定）：`{"plugin"?, "sources": [{"name", "data": "<base64>"}], "names"?: {行的 key: 名字}, "skip"?: [行的 key]}`。认 rosetta 凭据（插件用 `plugin`）、CPA 认证文件（`type` claude/codex/antigravity → anthropic/openai/google）、sub2api 导出（平台 + 类型认插件；API key 号 → anthropic 或 compatible），JSON 文件、zip、贴的 JSON 都行；回每行 `{"key", "format", "plugin", "auth", "name", "email", "action": "add" \| "update" \| "skip" \| "fail", "account", "reason"?, "carried", "dropped", "renamed"}`，不写库 |
| `POST /admin/api/accounts/import` | 批量导入：正文同预览，再认一遍再写库（预览看到什么就写什么）；新号同 `rosetta account add` 的检查，已有的号（同重复登录的规矩）只换令牌；回同预览的行，写库失败的行改成 `fail` |
| `GET /admin/api/accounts/{id}/models` | 一个号上次拉到的模型清单 `{"account", "fetched_at", "error", "models"}`：只读已存的，不去上游拉（要拉用 `POST /admin/api/sync`）；没有这个号回 404 |
| `POST /admin/api/accounts/{id}/probe` | 在这个号上发一次额度探测（只有 Claude 订阅号），回状态码和读到的用量窗口（做法见“请求类别和额度探测”那一条） |
| `GET /admin/api/requests` | 请求记录，时间倒序。参数：`from`、`to`（RFC 3339，左闭右开）、`key`、`account`、`model`、`status`、`limit`（默认 50，最多 200）、`cursor`（上一页的 `next_cursor`）；11-26 起多一个 `plugin`，每条记录的 `upstream` 改叫 `plugin` |
| `GET /admin/api/plugins` | 11-26 起替换 `GET /admin/api/upstreams`。每个插件：名字、显示名、一句说明、收哪些认证方式、号上要选的格式、默认地址、转换器、插件设置（`base_url`、`count_tokens`、选项）、可用模型数；每个号的完整模型清单 |
| `POST /admin/api/sync` | 马上同步，同 `POST /sync`；`?plugin=名字` 只同步一个插件的号；回同 `GET /admin/api/plugins` |
| `GET /admin/api/users` | 用户列表：名字、管理员、启用、备注、key 数、没过期的会话数、锁到何时、改密码时刻、加入时刻 |
| `POST /admin/api/users` | 新建用户，同 `user add`：`{"name", "admin", "note", "password"}`（管理员才给密码）；成功 201 |
| `PATCH /admin/api/users/{name}` | 改用户，同 `user set`：`{"admin"?, "enabled"?, "note"?, "password"?}`，只改写了的字段；成功 204 |
| `PUT /admin/api/users/{name}/password` | 改管理员的密码，同 `user passwd`：`{"password"}`；成功 204 |
| `DELETE /admin/api/users/{name}` | 删用户，同 `user del`；成功 204 |
| `GET /admin/api/keys` | key 列表：名字、用户、加入时刻 |
| `POST /admin/api/keys` | 新建 key：`{"name", "user"}`；回 201 和明文，只这一次 |
| `PATCH /admin/api/keys/{name}` | 改归另一个用户：`{"user"}`；成功 204 |
| `DELETE /admin/api/keys/{name}` | 删 key；成功 204 |
| `GET /admin/api/rules` | 当前生效的配置版本、hash、加载时刻、最近一次加载错误、加载和失败次数、每个阶段的规则名（同 `rosetta rules check`）、读了哪些文件 |

失败的定义：状态码不在 200 到 299 之间，含客户端断开的 0。

凭据放在字符串里，不放 JSON 对象：这样写错时服务端能和命令行一样说出第几行，例如“第 3 行不是合法的 JSON”。

### 20.5 命令行和网页共用的函数

接口不另写逻辑，和命令行调同一组函数：

| 函数 | 在哪 | 谁调 |
|---|---|---|
| `app.AddAccount` | app | `account add`、导入账号（组装根把它传给 `admin.Deps.AddAccount`） |
| `cred.Parse`（v4-devkit 从 store.ParseCredential 搬进 SDK） | sdk/cred | `account add` 读文件后、导入账号 |
| `store.CheckName` | store | `app.AddAccount`、`store.CreateKey`、`store.CreateUser` |
| `store.CreateKey` | store | `key add`、新建 key |
| `store.CreateUser`、`store.UpdateUser`、`store.ChangePassword`、`store.HashPassword` | store | `user add/set/passwd`、用户页 |
| `store.AccountStatuses` | store | `account list`、账号页、总览 |
| `chain.Snapshot.RuleNames` | 内核 | `rules check`、规则页 |
| `store.Store.Requests`、`RequestStats` | store | 请求记录页、总览 |

### 20.6 网页

- 源码在 `web/`：React 19、Vite、TypeScript、Tailwind 4、shadcn（`base-nova`）、TanStack Table、recharts、sonner、next-themes，
  写法照 `~/traceboard`。布局是 shadcn 的 `dashboard-01`。地址用 hash（`#users`）。
- 登录页照 CPA：宽屏左边一大片动态点阵和欢迎语 `Welcome to Rosetta.`，右边登录框，右上角产品名和深浅色切换；
  窄屏（≤ 768 像素）点阵收成顶上的横幅。点阵照搬 CPA 管理面板的 `dotMatrixField.ts`、`DotMatrixHero.tsx`（MIT 许可，
  文件头带许可证原文），在 `web/src/components/login/`。
- 网页自己不存任何凭证：会话 cookie 是 `HttpOnly`，脚本读不到。收到 401 回登录页。
- 左下角显示当前管理员，菜单里有“改密码”“登出”。改自己的密码以后要重新登录。
- 用户页：表格（名字和备注、角色、状态、key 数、网页会话数、加入时刻）；新建、编辑（管理员、启用、备注；设成管理员时输密码）、
  改密码、删除（写出会连带删几个 key）；点 key 数从右边滑出他的 key，能直接新建、删除。
- key 页：多一列“用户”，待分配的标出来；新建时先选用户；能改归另一个用户。
- 时刻都按北京时间显示（`Asia/Shanghai`），和看网页的电脑在哪个时区无关。
- 用量条照 sub2api 的账号列表：窗口名、条、百分比、多久后重置；75% 起黄，90% 起红。
- 没有数据时显示空状态，不放假数据，没有演示模式。

### 20.7 构建产物不提交

- `npm run build` 把产物写到 `admin/dist/app/`，`go:embed` 嵌进程序。`admin/dist/app/` 不进 git，`admin/dist/README.md` 进 git（`go:embed` 要这个目录里至少有一个文件）。
- 理由：产物大约 5.7 MB（大半是中文字体），每次改网页都会改一堆带 hash 的文件名，提交进去 diff 没法看；产物也能从源码随时重建。
- 代价：只 `go build` 不构建网页时，程序里没有网页，`/admin/` 回 503 和一页说明，让人执行 `scripts/build.sh`。接口不受影响。
- `scripts/build.sh`：依赖没装时 `npm ci`，再 `npm run build`，再 `go build`。
- `scripts/check.sh` 第 6 项：`npm run lint`（oxlint，警告也算失败）和 `npm run build`（`tsc -b && vite build`）。

### 20.8 测试

- `admin`：没登录、会话不对、只带 key 都回 401；cookie 的属性；三种登录失败回同一句话；名字存在和不存在的用时相近；
  错 5 次锁、锁到期能登；会话 7 天到期；改密码、停用、去掉管理员标记踢掉会话；跨站写请求 403；没有管理员时的 `setup`；
  用户的建改删、停用以后他的 key 回 401；key 的建、改归、删；总览、账号、请求记录、立即同步（假 Codex）、规则、网页文件。
  测试里把 bcrypt 的 cost 调到最低（`store.PasswordCost`），不然 `-race` 下太慢。
- `store/storetest`：用户、改用户踢会话、删用户连 key、输错上锁、会话；key 要有主人、改归。`store/sqlite`：第 1 版的库升级后 key 归 `unassigned`；空库不建它。
- `server`：停用用户的 key 回 401。`cmd/rosetta`：`user` 各命令和错误、`key set --user`、`key list` 标待分配。
- 截图：本地起 rosetta（临时配置目录、临时 SQLite，测试数据直接写库，上游地址指向不通的本机端口，不连真上游），
  Playwright 用用户名和密码登录。

### 20.9 限制

1. 请求记录按 key、账号、模型、状态码只能精确匹配，不能模糊搜；还不能按用户筛（`requests` 表加用户列在第 4 批）。
2. 总览每 30 秒刷新一次，不是推送。
3. 有人可以故意输错 5 次，让某个管理员 15 分钟登不上；真被这样搞了，用命令行 `user passwd` 立刻解锁。
4. 没有操作记录（第 5 批）。

## 二十一、按厂商分的执行器：anthropic、compatible（2026-11-20）

**先说结论：**执行器按厂商分：`openai`、`anthropic`、`compatible`（以后加 `google`）。每个号带凭据类型 `oauth` 或 `apikey`（`accounts.auth`），执行器按它选鉴权头和默认身份。OAuth 令牌的读、刷、拦三件事搬进 `executor/oauth`，openai、anthropic 共用。全部只对假服务测过，没向真上游发过请求。

### 21.1 包和配置

**11-26 改了：**执行器不再写在配置里，由插件决定（插件名和执行器名相同：anthropic、openai、google、compatible）；兼容接口的地址和格式写在号上。下面的表是 11-20 的写法，新写法见第二十五节。

| 执行器（`upstreams[].executor`） | 包 | 吃的格式 | 接的号 | 客户端版本号 |
|---|---|---|---|---|
| `openai` | `executor/openai` | `responses` | `oauth`（Codex 订阅） | Codex 命令行，查 GitHub `openai/codex` 的 `rust-v` 正式版 |
| `anthropic` | `executor/anthropic` | `claude` | `oauth`（Claude Pro、Max 订阅）、`apikey`（官方 key） | Claude Code，查 GitHub `anthropics/claude-code` 的 `v` 正式版；只用在 oauth 号的 `User-Agent` |
| `compatible` | `executor/compatible` | `claude` 或 `responses`，配置 `format` 选 | `apikey` | 没有 |

公用部分：

| 名字 | 在哪 | 做什么 |
|---|---|---|
| `oauth.Tokens`（`Token`、`Usable`、`Refresh`） | `executor/oauth` | 第七节的规矩 1 到 5：快过期刷新、同一个号只刷一次、强制刷新看令牌换没换、失败写 state 并在内存拦住 |
| `oauth.Exchange` | 同上 | 各家自己写的“用 refresh token 换新令牌”；openai 发表单，anthropic 发 JSON |
| `oauth.Reply`、`oauth.HTTPError`、`oauth.ErrorCode`、`oauth.ErrReusable`、`oauth.ErrUnknown`、`oauth.WaitError`、`oauth.RetryLater` | 同上 | 读刷新请求的结果（发请求用 `core.SendHTTP` 或 `core.Fetcher`，没发出去的错误包着 `core.ErrNotSent`）并分出 relogin、needs_human（结果未知包着 `ErrUnknown`）、refresh token 还能再用（没发出去、上游叫等、Google 不轮换）；还能再用时稍后再刷 |
| `executor.APIKey`、`executor.NoRefresh` | `executor/apikey.go` | api key 号读 key；Refresh 一律回 relogin |
| `executor.Send`、`executor.GetJSON` | `executor/http.go` | 发 Build 交回的请求；拉 JSON（版本号、模型清单） |
| `executor.LatestRelease` | `executor/release.go` | 查 GitHub 最新正式版（照 sub2api 两个版本同步服务） |
| `executor.ModelLister` | `executor/sync.go` | 拉模型清单（11-25 删了 `VersionSource`：不再查版本号） |

配置新加 `upstreams[].format`：执行器能吃几种格式时必填（`compatible`），写错加载就报错，例如“upstreams：ds 的执行器 compatible 要写 format（claude 或 responses）”。上游格式等于入口格式就直接转发（5.6）。

```yaml
# 11-26 起的写法：插件 anthropic 同时收订阅号（oauth）和官方 key（apikey）；兼容接口一个 key 一个号，地址和格式写在号上
plugin_settings:
  compatible:
    models: ["deepseek-*"]
```

加号：凭据 JSON 写 `{"api_key": "…"}` 是 apikey 号，写 `access_token`、`refresh_token` 是 oauth 号（第七节）。key 不走命令行参数：

```
rosetta account add <配置目录> ds01 --plugin compatible --format claude --base-url https://api.deepseek.com/anthropic --credentials secrets/ds01.json
rosetta account add <配置目录> ds02 --plugin compatible --format responses --base-url https://api.deepseek.com --credentials - < secrets/ds02.json   # 从标准输入读
```

### 21.2 anthropic 执行器：逐项对照

sub2api 的路径省掉 `sub2api-release-0214/backend/`，CPA 的省掉 `CLIProxyAPI/`。只读源码，没发过真实请求。

| 项 | rosetta | sub2api | CPA |
|---|---|---|---|
| 地址 | `POST {base_url}/v1/messages?beta=true`，两种号一样 | 同（`internal/service/gateway_service.go` 第 36 行） | 同（`internal/runtime/executor/claude_executor_stream.go` 第 39 行） |
| apikey 号鉴权 | `x-api-key` | 默认同（`anthropic_apikey_auth.go`） | 同 |
| oauth 号鉴权 | `Authorization: Bearer <access_token>` | 同（`gateway_upstream_request.go` 第 168 到 170 行） | 同 |
| oauth 号的 `anthropic-beta` | 客户端原件的值加上 `oauth-2025-04-20`（合并，不覆盖）：没有就插在 `claude-code-20250219` 后面，没有它时放第一个（21.3） | 同（`gateway_upstream_request.go` 第 395 行 `getBetaHeader`） | 同（`claude_executor_request.go` 第 740 行 `withClaudeOAuthCredentialBetas`）；另外按请求样子补 `extended-cache-ttl-2025-04-11`，我们照 sub2api 不补（21.3 第 5 条） |
| oauth 号的默认身份（客户端没发的才用，21.3） | `User-Agent: claude-cli/{version} (external, cli)`、`X-App: cli`、`Anthropic-Dangerous-Direct-Browser-Access: true`、`X-Stainless-Lang: js`、`-Runtime: node`、`-Retry-Count: 0`、`-Timeout: 600`、`anthropic-version: 2023-06-01`、`anthropic-beta: claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,fine-grained-tool-streaming-2025-05-14` | `pkg/claude/constants.go` 第 53、115 到 136 行；客户端没发时才补（`gateway_upstream_request.go` 第 497 到 512 行） | `claude_executor_request.go` 第 1524 到 1532 行 |
| 两家不一致、我们不写的 | `X-Stainless-Package-Version`、`-OS`、`-Arch`、`-Runtime-Version` | 0.94.0、Linux、arm64、v24.3.0 | 0.128.0、MacOS、arm64、v26.12.1 |
| 默认版本号 | `2.1.321` | `2.1.258`（`pkg/claude/constants.go` 第 90 行） | `2.1.321`，注释说 2026-11-09 实测（`helps/claude_device_profile.go` 第 23 行） |
| 版本号同步 | GitHub `anthropics/claude-code`，`v` 开头、不是草稿和预发布；latest 不行扫最近 30 个 | `claude_code_version_sync_service.go` 第 19、25、155 到 215 行 | 不同步 |
| 刷新地址 | `POST https://platform.claude.com/v1/oauth/token` | 同（`pkg/oauth/oauth.go` 第 23 行） | 同（`internal/auth/claude/anthropic_auth.go` 第 28 行） |
| `client_id` | `9d1c250a-e61b-44d9-88ed-5944d1962f5e` | 同（第 19 行） | 同（第 33 行） |
| 刷新请求体 | JSON：`grant_type=refresh_token`、`refresh_token`、`client_id`、`scope=user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload` | JSON，没有 `scope`（`repository/claude_oauth_service.go` 第 236 到 240 行） | JSON，有 `scope`（第 551 到 556 行） |
| 刷新请求头 | `Accept: application/json, text/plain, */*`、`Content-Type: application/json`、`User-Agent: axios/1.15.2` | 同，`axios/1.13.6`（第 245 到 248 行） | 同，`axios/1.15.2`（第 228 到 238 行） |
| 回复没给新 refresh_token | 沿用旧的 | 同（`oauth_refresh_api.go` 第 460 到 462 行只在有值时覆盖） | 同（第 604 到 606 行） |
| refresh token 能不能重复用 | 当作只能用一次，照 openai 的严格做法：发出后结果未知就 needs_human（429 例外，见下一行） | 有并发竞争恢复：`invalid_grant` 时重读数据库看是不是别人刚刷过（`oauth_refresh_api.go` 第 265 行）——说明它也当作只能用一次 | 注释明说“Anthropic may have consumed the single-use refresh token”，网络错不重试（第 122 到 132 行） |
| 刷新回 429 | 照 CPA（用户 11-20 定）：refresh token 没用掉，不写 state；按 `Retry-After`（秒数或 HTTP 日期，再看 `Retry-After-Ms`，都没有 5 秒）等，夹在 5 秒到 5 分钟；等的时间内同一个 refresh token 不再发刷新请求，旧令牌没过期先用旧的，过期了这次算网络错（`oauth.WaitError`） | 不区分 | 按 `Retry-After` 拦一会儿，不算作废（第 582 到 588 行；等多久见第 41、42、92 到 120 行） |
| 离过期多久刷新 | 3 分钟 | 3 分钟（`claude_token_provider.go` 第 12 行） | — |
| 模型清单 | `GET {base_url}/v1/models?limit=1000` 翻页，头和发对话一样 | oauth 号 Bearer + 默认头（`upstream_models.go` 第 1093 到 1148 行） | — |

**请求体和系统提示：**入口是 Claude Code、走直接转发，请求体一字不改。上游对 OAuth 令牌要求请求像 Claude Code 发的（推断，依据：sub2api 认上游的报错“only authorized for use with claude code … cannot be used for other api requests”，`gateway_service.go` 第 395 到 402 行 `isClaudeCodeCredentialScopeError`）。两家对**真 Claude Code 客户端**都不改请求体（sub2api `gateway_forward.go` 第 190 到 213 行的注释：改了会破坏缓存）；只对别的客户端改：把系统提示第一段换成 `You are Claude Code, Anthropic's official CLI for Claude.`，再补计费头等（sub2api `gateway_claude_oauth_body.go`，CPA `claude_executor_cloaking.go` 第 805 行起）。我们现在只有 Claude Code 这一个 claude 格式的入口，所以不做；以后接别的客户端（例如 OpenAI 入口转 Anthropic），写 ① inbound 规则补这一段，不进代码。

**401、429 的样子**（来自官方文档和两家源码，没抓过真包）：

- 错误体都是 `{"type":"error","error":{"type":…,"message":…}}`。401 的 `type` 是 `authentication_error`。
- oauth 号的令牌过期回 401，例子规则 `retry_same: {times: 1, refresh: true}`：强制刷新后同一个号再发一次。
- 429 的 `type` 是 `rate_limit_error`。订阅号带 `anthropic-ratelimit-unified-reset`（Unix 秒），sub2api 按它冷却（`ratelimit_service.go` 第 1316 行）；没有这个头时 sub2api 只冷却几秒（第 1347 到 1358 行）。额度头进用量表待用户定（plan-features.md 3.7），本批不读。

### 21.3 转 Claude Code 的头和例子规则

**先说结论（11-20 改）：**客户端原件里 Claude Code 的头（`anthropic-*`、`x-stainless-*`、`x-claude-code-*`、`User-Agent` 等）由执行器照转，两种号一样；oauth 号在代码里把 `oauth-2025-04-20` 合并进 `anthropic-beta`。不用写规则，oauth 号和 apikey 号能放在同一个上游。④ outbound 规则仍能再改。原则（用户 11-20 定）：这类上游业务逻辑照 sub2api 和 CPA，写清出处，两家一致就照做，不一致选更合理的并说明。

1. **转哪些头**（`anthropic.Forwarded`），两种号都转，取两家的并集：

   | 头 | sub2api 白名单（`gateway_service.go` 第 429 到 451 行；api key 号和不伪装的 oauth 号都用，`gateway_upstream_request.go` 第 182 到 191 行） | CPA（`claude_executor_request.go` 第 1133 到 1148 行按前缀；第 1565 到 1590 行子代理、环境头；第 1517 到 1532 行 `identityHeader`） | rosetta |
   |---|---|---|---|
   | `anthropic-*`（version、beta、dangerous-direct-browser-access） | 有这 3 个 | 前缀全转 | 前缀全转 |
   | `x-stainless-*` | 列了 10 个 | 前缀全转 | 前缀全转 |
   | `x-claude-code-*`、`x-claude-remote-*` | 只有 `x-claude-code-session-id` | 前缀全转（认出是真 Claude Code 时） | 前缀全转（入口就是 Claude Code） |
   | `user-agent`、`x-app`、`x-client-request-id` | 有 | 有 | 转 |
   | `x-client-app`、`x-anthropic-additional-protection` | 没有 | 有 | 转 |
   | `accept-language`、`sec-fetch-mode` | 有 | 没有 | 转 |
   | `accept`、`accept-encoding`、`content-type` | 有 | 有（前两个） | **不转**：`Accept`、`Content-Type` 是我们的固定头；`Accept-Encoding` 交给 Go 的连接协商，转了客户端的值 Go 就不再替我们解压回复 |

   并集的理由：入口就是 Claude Code，它发的都是真头；少转一个，上游看到的就不像 Claude Code。客户端的鉴权头（`x-api-key`、`authorization`）和别的头一律不转。
2. **放第几层：**第②层。盖过默认身份；配置的 `headers`、账号的头写了同名的，配置说了算（`HeaderLayers.Configured`）。原件取的是客户端原样的头（`HeaderLayers.Origin`，pipeline 每次尝试填 `c.in.Client.Header`）；拉模型清单没有客户端，用默认身份。
3. **怎么合并 oauth 值：**合并，不覆盖。客户端的值原样保留，没有 `oauth-2025-04-20` 就插在 `claude-code-20250219` 后面，没有它时放第一个，已有的不重复（sub2api `getBetaHeader` 第 395 行；CPA `withClaudeOAuthCredentialBetas` 第 740 行）。例子：`claude-code-20250219,interleaved-thinking-2025-05-14` → `claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14`。
4. **apikey 号不补 oauth 值**，客户端的 beta 原样转（sub2api 默认的去除名单是空的，`pkg/claude/constants.go` 第 50 行 `DroppedBetas`）。
5. **不补 `extended-cache-ttl-2025-04-11`：**两家不一致。sub2api 对真 Claude Code 客户端只补 oauth 值（`gateway_upstream_request.go` 第 590 到 608 行 `computeFinalAnthropicBeta`）；CPA 补，但要先按请求的样子认出子代理、探测、辅助请求，这些不补（`claude_executor_request.go` 第 1289 到 1298 行）。选 sub2api：不靠猜请求的样子，客户端自己要这个 beta 时会自己带上，我们照转。（11-24 改：anthropic-sub 照官方 Claude Code 组装以后，请求体有缓存标记就补这个 beta，并给没写 ttl 的标记补 `"ttl":"1h"`：官方订阅登录的样本都这样，用 key 登录的 Claude Code 不写；见 `conv/anthropic/official.yaml` 的 `first_party_betas`。）
6. **oauth 号不固定每个号的“设备指纹”：**两家不一致。sub2api 默认给每个 oauth 号存一份指纹（`User-Agent`、`x-stainless-*`），第一次见到的客户端的值存下来，以后都用它盖掉客户端的（`identity_service.go` 第 174 行 `GetOrCreateFingerprint`、第 328 行 `ApplyFingerprint`；`gateway_upstream_request.go` 第 88 到 103、194 到 197 行；同一处还按指纹改写请求体的 `metadata.user_id`，我们也不做）。CPA 的同类功能（`StabilizeDeviceProfile`）默认关，默认用客户端自己的值（`helps/claude_device_profile.go` 第 107 到 112 行，`claude_executor_request.go` 第 1636 到 1650 行）。选 CPA 的默认：不加每个号的状态和升级规则；以后要固定再单独做。
7. 拉模型清单没有客户端，用默认身份（`OAuthProfile`，`User-Agent` 里是转换器照的版本号，18.2）。
8. **请求类别和额度探测（11-24 用户定）：**请求类别（`llm.Class*`：main、subagent、title、quota_probe、followup、summary，名字暂定）是应用层的概念：入口转换器只读出几样（`llm.View`），`llm.Classify` 认类别，放进 `core.Inspect.Class`，核心原样交给上游转换器（`core.Attempt.Class`），anthropic-sub 按类别照官方组装（请求类别头、beta、换模型）。核心、sdk 只转交字符串（`scripts/check-layers.sh` 查）。额度探测改成手动（11-24 用户定：用户的客户端平时一直开着，官方只在客户端启动时发一次，网关按会话自动发反而比官方多）：管理接口 `POST /admin/api/accounts/{id}/probe`（要登录）让应用层（`app/probe.go`）造一个中间格式的额度探测（类别 quota_probe），用 `core.Server.Send` 在这个号上走同一条转换器和核心发出去；报文照官方的额度探测（模型 `quota_model`，beta `quota_betas`，头照交互式 Claude Code），回复不给任何客户端；回复头 `anthropic-ratelimit-unified-5h/7d-*` 交成计量记进号的用量（普通请求的回复头也记），接口返回状态码和读到的 5 小时、7 天用量。上游的错误按转换器的信号处理这个号（例：429 摘除）。客户端自己发来的额度探测照旧按类别组装转发。应用层记每个号最近一次额度探测的时刻（手动的、客户端自己发来的都算；`Gateway.LastProbe`，探测接口的 `last_probe_at`；只在内存里，换进程不迁移），给以后“X 小时内没探测过就在下一次对话前补一次”的规则用（另做）。sub2api、CPA 没有这种做法（sub2api 另调 `/api/oauth/usage`，CPA 只读普通回复的头）。
9. **用 key 登录的 Claude Code（11-24 用户定补）：**它比订阅登录的少三个工具（交互式 Artifact、SendFeedback、ShareOnboardingGuide；`claude -p` 只有 ShareOnboardingGuide）和第一条用户消息开头的 userEmail 块。anthropic-sub 照官方样本补上，邮箱用上游号自己的（profile 存下的、导入凭据 JSON 的 `email`，或账号层 `identity` 的 `email`；都没有就不补这块）。claude.ai 连接器的工具不补。客户端调到补上的工具时回 `is_error` 的工具结果接着跑（离线验过）。工具定义和块的文字是官方提示原文，不进仓库：选项 `claude_code.subscriber_extras`（暂定名）只写资源名（第 1 层默认 `claude-code/2.1.331/subscriber-extras.json`），原文是配置目录 `resources/` 下的这个文件，用 `scripts/cc-subscriber-extras.py` 从自己录的官方样本生成。资源在加载配置时读（单个最多 256 KB，名字不许出目录），缺文件时加载就报错、报出资源名（设计稿 6.4“私有的长文本放哪”）。

例子规则只剩 error 阶段：

```yaml
rules:
  - name: claude.401
    stage: error
    when: 'facts.upstream == "claude" && resp.status == 401'
    do:
      - retry_same: {times: 1, refresh: true}   # oauth 号强制刷新后同一个号再发；apikey 号刷新回 relogin，交给后面的 auth 规则
```

### 21.4 compatible 执行器

| `format` | 发到 | 鉴权头 | 默认身份 | 模型清单 |
|---|---|---|---|---|
| `claude` | `{base_url}/v1/messages` | `x-api-key` | `anthropic-version: 2023-06-01` | `GET {base_url}/v1/models`，翻页同 Anthropic |
| `responses` | `{base_url}/responses` | `Authorization: Bearer` | 没有 | `GET {base_url}/models` |
| `chat`（11-26 加） | `{base_url}/chat/completions` | `Authorization: Bearer` | 没有 | `GET {base_url}/models` |

例子：DeepSeek 的 Anthropic 地址 `base_url: https://api.deepseek.com/anthropic`、`format: claude`，Claude Code 的请求直接转发；Responses 地址 `base_url: https://api.deepseek.com`、`format: responses`，Claude Code 的请求经中间格式转换。DeepSeek 没有 `/anthropic/v1/models`（11-29 实测回 404），三种格式都拉 `https://api.deepseek.com/models` 这一份清单（claude 格式的地址去掉结尾的 `/anthropic`）。各家要删的字段、要改的头写规则，不进代码。

### 21.5 Claude 订阅号怎么加（网页登录本批不做）

本批只做导入。凭据 JSON 照第七节写：`access_token`、`refresh_token`、`expires_at`（RFC 3339）。Claude 的令牌不是 JWT，`expires_at` 不写就不知道过期时刻：不主动刷新，等上游回 401 再刷新。

从 Claude Code 自己的登录拿令牌（推断，按 Claude Code 的凭据文件 `~/.claude/.credentials.json` 的样子，没核实各版本一样）：

1. 在一台机器上 `claude` 登录订阅号。
2. 读 `~/.claude/.credentials.json` 里的 `claudeAiOauth`：`accessToken`、`refreshToken`、`expiresAt`（毫秒时间戳）。
3. 写成 `{"access_token": …, "refresh_token": …, "expires_at": "<RFC 3339>"}`，`rosetta account add … --credentials -` 从标准输入导入。
4. **导入以后那台机器上的 Claude Code 别再用这个登录**：refresh token 只能用一次，两边谁先刷新，另一边就作废（推断，见 21.2）。

网页登录以后做（plan-web-v2.md 第 11 批那一类），步骤照两家：

1. 生成 PKCE（`code_verifier`、`code_challenge`，S256）和 `state`。
2. 打开 `https://claude.ai/oauth/authorize`（CPA 第 24 行；sub2api 用 `https://claude.com/cai/oauth/authorize`，`pkg/oauth/oauth.go` 第 22 行），带 `client_id`、`response_type=code`、`redirect_uri`、`scope`（含 `org:create_api_key`）、`code_challenge`、`state`。
3. 用户登录后，粘贴回调地址里的 `code`（只做粘贴，plan-web-v2 已定）。
4. `POST https://platform.claude.com/v1/oauth/token`，JSON：`grant_type=authorization_code`、`code`、`redirect_uri`、`client_id`、`code_verifier`、`state`（CPA 第 151 到 161 行）。回复里的令牌存进数据库。

### 21.6 测试

- `executor/anthropic`：apikey 号的头；oauth 号的头和 `anthropic-beta` 补值；快过期先刷新（请求体、头、新令牌入库）；401 后强制刷新只刷一次；`invalid_grant` 写 relogin、之后不再刷；回复缺字段；模型清单翻页；查版本号。分配次数闸门 `TestBuildAllocs`：apikey 号 10 次、oauth 号 27 次。
- `executor/compatible`：两种格式的地址、鉴权头、模型清单；配置写错。
- `app/anthropic_test.go`（经 app 组装，假服务 `testsupport/fakeapi`）：apikey 号、oauth 号直接转发，流式和非流式；请求体逐字节原样；oauth 号令牌过期 401 → 刷新 → 重发成功；DeepSeek 两种地址；同步版本号以后 `User-Agent` 用新版本号，compatible 不查版本号。
- `testsupport/fakeapi`：OAuth 令牌只能刷一次；Bearer 令牌缺 `oauth-2025-04-20` 回 401（文字照 Anthropic 的样子写，推断）。

### 21.7 没核实的

1. 真 Anthropic 对 oauth 号还查哪些头、系统提示（只读了两家源码）。
2. apikey 号带客户端发来的 OAuth 专用 beta 值会怎样（客户端用 rosetta 的 key 连进来，推断不会带）。
3. 刷新接口回 429 时 refresh token 有没有用掉（照 CPA 当作没用掉，没核实）。
4. `~/.claude/.credentials.json` 的字段名在各版本是否一样。
5. DeepSeek 的两种地址的路径（3.11）。

## 二十二、OpenAI 入口和转换的两半（2026-11-20）

**先说结论：**`POST /v1/responses` 是 OpenAI 入口，入口格式 `responses`。上游吃的格式也是 `responses` 时直接转发（5.6），否则经中间格式翻译。计划见 plan-features.md 第九节。

| 入口 → 上游 | 走哪条路 | 例子 |
|---|---|---|
| OpenAI 入口 → `openai` 执行器（Codex 号），客户端流式 | 直接转发；执行器按 Codex 的线上要求改请求体（22.2） | pi → Codex |
| OpenAI 入口 → `openai` 执行器，客户端非流式 | 转换路：Codex 只收流式（`executor.StreamOnly`），入口格式包把流拼成一个 response 对象 | `stream: false` 的脚本 |
| OpenAI 入口 → `compatible`（`format: responses`） | 直接转发，请求体一个字节不改；各家的差别写成 ④ 规则 | pi → DeepSeek |
| OpenAI 入口 → `anthropic`、`compatible`（`format: claude`） | 转换路：responses → 中间格式 → claude | pi → Anthropic 官方 key |
| OpenAI 入口 → Antigravity | 转换路（执行器在下一批） | pi → Antigravity |

### 22.1 格式包

`codec/responses` 加“当入口”的一半：

| 文件 | 做什么 |
|---|---|
| `entry.go` | `Peek`（读 `model`、`stream`、会话候选；带 `previous_response_id` 回 400）；`SessionOrder`；`WatchStream`（直接转发时看流，流式事件用 `DecodeStream` 同一套解析，非流式的整个 response 对象也认）；`ErrorEvent`（写成 `response.failed`） |
| `decode.go` | `DecodeRequest`：Responses 请求 → 中间格式，对照表在函数注释里 |
| `reply.go` | `EncodeStream`：中间格式事件 → Responses 流或整个 response 对象，做法照 sub2api `apicompat/anthropic_to_responses_response.go` |
| `clienterr.go` | 错误体 `{"error":{"message","type","param","code"}}` |

会话标识候选的先后照 sub2api `openai_gateway_scheduling.go` 第 31 到 39、147 到 184 行：`header.session_id`（也认 `session-id`）、`header.conversation_id`、`header.x-session-affinity`（也认 `x-session-id`、`x-opencode-session`）、`body.prompt_cache_key`。

要点：

1. **相邻同角色的输入项并成一条消息。**reasoning、function_call 跟着前面的 assistant 消息，function_call_output 跟着 user 消息。Anthropic 要求工具调用和结果在相邻两条消息里（sub2api `mergeConsecutiveMessages`）。
2. **开头的 system/developer 消息算系统提示**，接在 `instructions` 后面；对话中途的成为 system 角色的消息。
3. **输入项自己的 `id`、`status` 不进中间格式**：`store: false` 时上游不认这些编号（sub2api 也删）。
4. **认不出的输入项、内容部分、工具**整个放进 `Ext[responses].Known`，`Shape["opaque"]` 记是输入项（`item`）还是内容部分（`part`）。上游也是 responses 格式时原样写回（例如 Codex 命令行的 `custom_tool_call`、`apply_patch` 自定义工具）；别的格式进丢弃清单。
5. **签名：**思考块带 Codex 的密文时 `encrypted_content` 原样写回；带别家签名（Claude 的 `signature`、Antigravity 的 `thoughtSignature`）时写成 `rs1.` 包。别家签名挂在文字、工具调用块上时，那一项后面补一个只有签名的 reasoning 项（`dir: prev`），客户端下一轮带回来时挂回去（第八节，同 claude 格式的做法）。
6. **输出项编号**由回复编号和序号拼出，例如 `resp_abc` 的第 2 项文字是 `msg_abc_2`。格式包不碰随机数和时钟；上游没给回复编号和创建时刻时，pipeline 填请求编号和收到请求的时刻（`ir.MessageInfo.Created`，新加）。
7. **结束事件**：`max_tokens` 写 `response.incomplete`（原因 `max_output_tokens`），`refusal` 写 `response.incomplete`（原因 `content_filter`），别的写 `response.completed`；`response.output` 带全部输出项。流里出错写 `response.failed`：Codex 命令行这类严格的客户端只认这几个结束事件（sub2api `handler/stream_error_event.go`）。

`codec/claude` 加“当上游”的一半（`upstream.go`）：`DecodeStream` 把 Anthropic 流变成中间格式事件（签名进 `Delta.Ext[claude]`，`redacted_thinking` 的 `data` 进块的 `Ext[claude]`）；`ParseError`。`EncodeRequest` 改了 4 处：`stream` 一律写 `true`（转换路只读流）；没有 `max_tokens` 时写 32000（`claude.DefaultMaxTokens`；sub2api 写 8192，编程客户端一轮常写整个文件，照 Claude Code 自己默认的 32000）；档位 `minimal` 换成 `low`；没有参数的工具补空的 `input_schema`。结构化输出读 Responses 的整个 `text.format` 对象时只取 `schema`。

### 22.2 Codex 的线上要求（`executor/openai/wire.go`）

`executor.Request.Direct`（新）为真时，`openai` 执行器的 `Build` 调 `codexWire` 改请求体，改了哪些字段记一条 Debug 日志“线上要求改写”。每一项只在需要时改，没有要改的请求一个字节都不变。逐项和出处在 `codexWire` 的注释里：`store: false`、`stream: true`、`include` 补 `reasoning.encrypted_content`、删 Codex 不收的字段（含 `max_output_tokens`、`temperature`）、`service_tier` 只留认识的值、`prompt_cache_key` 换成上游会话值、没有 `instructions` 写空串、字符串 `input` 改成一条消息、system 角色改 developer、reasoning 项删 `id`、空的 `arguments` 写 `"{}"`、`web_search_preview` 改 `web_search`。

孤立的工具输出、输入项编号超长（设计稿 W10、W11）没做：pi 发的请求里推断不会有，抓包后再定。

### 22.3 测试

- `codec/responses`：`Peek`、`DecodeRequest`（合成的 pi 样子的请求）、错误、Responses → 中间格式 → Codex 请求、别家签名往返；`EncodeStream` 的事件顺序和 `sequence_number`、非流式、`incomplete`、错误；`WatchStream`。
- `codec/claude`：`DecodeStream`（思考加签名、文字、工具调用、`redacted_thinking`、开始时带参数的工具调用）、`ParseError`、给上游用的 `EncodeRequest`。
- `codec/antigravity`：Responses 入口的签名往返（Antigravity 流 → Responses 回复 → 下一轮请求，签名原样回到上游）。
- `executor/openai`：`codexWire` 逐项改；已经合规的请求一个字节不变。
- `app/responses_test.go`（假服务）：Codex 流式直接转发（回复逐字节相同、请求体按线上要求改）；Codex 非流式走转换；DeepSeek 直接转发（请求体逐字节相同、流式和非流式、错误原样回）；Anthropic 转换（流式、非流式、429 换成 OpenAI 错误体）；key 不对、`previous_response_id` 的错误体。
- 分配次数闸门（2026-11-20 量到的数就是上限）：

  | 闸门 | 量什么 | 次数 |
  |---|---|---|
  | `responses.TestWatchAllocs` | 直接转发时看一个增量事件 | 1 |
  | `responses.TestReplyDeltaAllocs` | 写一个 Responses 文字增量 | 3 |
  | `responses.TestDecodeAllocs` | 解码合成的 pi 请求（9 个输入项、2 个工具） | 79 |
  | `claude.TestUpstreamDeltaAllocs` | 转换路上解析一个 Anthropic 文字增量 | 1 |
  | `codec.TestResponsesToClaudeAllocs` | responses 解码 + claude 生成（5 个输入项、2 个工具） | 203（22.5 改成 29） |
  | `openai.TestWireAllocs` | Codex 线上要求：合规的请求、pi 样子的请求 | 0、18 |

  claude 生成用通用的对象表拼请求（原来只给往返测试用），没按 17.5 改成直接拼字节，所以分配多；先钉住，以后再优化（22.5 已改）。

### 22.4 没核实的

1. pi、Codex 命令行实际发什么（plan-features.md 9.7 的抓包还没做）。会话头、`prompt_cache_key`、开思考时的写法都是照源码推断的。
2. Anthropic 收不收 `output_config.effort: xhigh`（Responses 的档位原样转过去）；`thinking: adaptive` 对老模型不适用，要写规则改。
3. Codex 后端收不收 `instructions: ""`（照 CPA）。
4. CPA 源码本机已不在（临时目录被清掉），本批只照 sub2api 和文档里已记的 CPA 出处。（2026-11-20 重新拉了，提交 `f5c5681`，见 22.5。）

### 22.5 claude 生成直接拼字节（2026-11-20）

**先说结论：**`codec/claude` 的 `EncodeRequest` 改成照 17.5 直接拼字节，输出和改前逐字节相同。OpenAI 入口接 Anthropic 的请求转换，分配从 203 次降到 24 次；1 MB 合成请求从 4.3 毫秒、53577 次分配降到 1.6 到 2.0 毫秒、8514 次。顺带把内核扫一层的 4 次分配并成 1 次，所有转换路的分配次数降一半左右。

**做法：**

1. 不建有顺序的对象表（`obj`、`setPath` 已删，`jsonobj.go` 改名 `write.go`）。请求体按估计的大小一次分配，文字用 `ir.Str.AppendJSON` 照搬原文；工具 schema、工具参数、附加信息的值照搬原文。claude 侧照旧不整理 schema，所以不用缓存。
2. 附加信息 `Ext[claude]` 的规则照旧（`write.go` 的 `merge`）：在对象的 `}` 之前补；中间格式写的对象（`tool_choice`、`thinking`、`output_config`、`output_config.format`、图片的 `source`）在自己的 `}` 之前补同名开头的条目；同名以中间格式为准；点号路径建新对象；先到的为准。例子：`thinking.display` 补进中间格式写的 `thinking` 对象里。
3. 丢弃清单的路径按值传（`wpath`），只在真要记一条时才拼字符串（17.5 第 6 条）。
4. 数字写法照 `encoding/json`（`appendFloat`），不再调 `json.Marshal`。
5. 内核 `doc` 扫一层：子节点 8 个以内的层连同容器、两个切片一次分配（kernel.md 4.1 第 10 条）。代价是每层按 1、2、4、8 取整，多占约 6% 到 10% 的字节。

**行为核对：**

- 190 个请求体和丢弃清单与改前（`ec923e3`）逐字节相同：60 个抓包、31 个边界请求、4 种合成形状，各走两种中间格式（claude 解码出的，和经 responses 生成再解码出的）。这项对照用的是临时测试，没提交。
- 新加 `codec/claude` 的 `TestEncodeCases`（期望值在 `testdata/encode_cases.txt`，是改前的输出）：附加信息补进各种子对象、同名冲突、点号路径、键名转义、别家附加信息的丢弃、超过 4 层的 `tool_result` 嵌套路径。
- `TestSameAsBefore` 照旧：91 个里 9 个逐字节相同，其余严格比较语义相同（和 17.11 一样）。

**数字**（本机平均负载约 10，耗时只看量级；分配次数不受负载影响）：

| 1 MB 合成请求（解析 + 解码 + 生成，`TestEntrySpeed`） | 改前（`ec923e3`） | 改后 |
|---|---|---|
| responses → claude | 3.91 到 4.28 毫秒，53577 次分配 | 1.64 到 1.96 毫秒，8514 次 |
| responses → antigravity | 1.78 到 1.93 毫秒，17339 次 | 1.77 到 1.85 毫秒，8534 次 |
| responses → responses | 2.06 到 2.08 毫秒，17334 次 | 1.90 到 2.00 毫秒，8529 次 |
| claude → responses | 2.16 到 2.24 毫秒，27912 次 | 1.82 到 2.18 毫秒，17110 次 |
| claude → antigravity | 2.14 到 2.17 毫秒，27930 次 | 1.92 到 2.35 毫秒，17128 次 |

responses 入口的 1 MB 合成请求是 `perfcap.Synthetic` 的 claude 请求经 responses 生成得到的（`responsesSynthetic`）。

| 闸门 | 改前量到 | 改后量到 | 新上限 |
|---|---|---|---|
| `codec.TestResponsesToClaudeAllocs`，pi 样子的请求 | 203 | 24 | 29 |
| 同上，1 MB 合成请求（新加） | 53577 | 8514 | 10217 |
| `claude.TestEncodeAllocs`（新加），抓包 | 311 到 549 | 5 到 6 | 8 |
| 同上，合成形状 small / tools / 256 KB / 1 MB | 31 / 462 / 7947 / 36250 | 1 / 3 / 3 / 3 | 2 / 4 / 4 / 4 |
| `codec.TestConvertAllocs`，抓包 | 197 到 262 | 114 到 125 | 1.2 ×（108 + 0.18 × KB） |
| 同上，合成形状 | 30 / 183 / 6139 / 27912 | 22 / 73 / 3734 / 17110 | 27 / 88 / 4481 / 20532 |
| `claude.TestDecodeAllocs`，抓包 | 178 到 246 | 94 到 109 | 1.2 ×（80 + 0.32 × KB） |
| 同上，合成形状 | 28 / 181 / 6137 / 27910 | 20 / 71 / 3732 / 17108 | 24 / 86 / 4479 / 20530 |
| `responses.TestColdConvertAllocs`，抓包 | 639 到 1284 | 297 到 539 | 1.2 ×（49 + 5.34 × KB） |
| 同上，合成形状 | 32 / 240 / 6196 / 27969 | 24 / 98 / 3759 / 17135 | 29 / 118 / 4511 / 20562 |
| `antigravity.TestColdConvertAllocs`，抓包 | 1122 到 2828 | 781 到 1998 | 1.2 ×（−469 + 26.90 × KB） |
| 同上，合成形状 | 36 / 339 / 6306 / 28083 | 28 / 173 / 3845 / 17225 | 34 / 208 / 4614 / 20670 |
| 流解析每个事件（新树）：Antigravity / codex | 27.96 / 9.33 | 8.87 / 4.33 | 10.7 / 5.2 |
| `chain.TestPipelineAllocs` | 19670 | 14016 | 16820 |

`perfcap.CheckCaptureAllocs` 的日志现在报直线拟合，重定按抓包的上限时直接用。

**同一条路上还剩的分配**（1 MB，responses → claude，8514 次）：几乎全在 responses 解码，每个输入项约 5 次（`ToolUse`、`ToolResult` 结构体，块的切片，并进上一条消息时切片扩容，参数字符串解码）。这些是中间格式本身要的，没有明显的浪费，没改。claude 生成 1 到 3 次，antigravity 生成约 20 次。

**和 CPA 比**（`scripts/bench-cpa.sh`，CPA 提交 `f5c5681`，连跑 3 次，平均负载 10.5 到 11.4）：

| 谁 | 中位数（毫秒） | 最大（毫秒） |
|---|---|---|
| CPA `ConvertClaudeRequestToCodex` | 0.63 到 0.67 | 0.75 到 0.94 |
| rosetta 解析 + claude 解码 + responses 生成，缓存已热 | 0.07 | 0.10 到 0.11 |
| 同上，缓存是冷的 | 0.16 到 0.18 | 0.22 到 0.26 |

CPA 的函数签名没变。脚本改了一处：冷缓存那项的包从 `codec/codex` 改成 `codec/responses`（包改过名，以前的脚本跑不起来）。跑完 CPA 仓库 `git status` 没有改动，临时文件已删。

## 二十三、google 执行器：接 Antigravity（2026-11-20）

**先说结论：**执行器 `google`（包 `executor/google`）吃 `antigravity` 格式，号的凭据类型是 `oauth`。两个入口都经中间格式接它。计划见 plan-antigravity.md 第四到七节；上游的样子全照源码推断，没用真请求核实（下面的“没核实”）。

### 23.1 执行器

| 文件 | 做什么 | 出处 |
|---|---|---|
| `google.go` | `Build`：取令牌 → 取项目编号（没有就开通）→ 请求体的 `{` 后面补 `"project"`、`"requestId":"agent-<尝试编号>"`（只拼字节，新树用 `doc.Lazy`）→ `POST {base_url}/v1internal:streamGenerateContent?alt=sse` → 头：默认身份 `User-Agent: antigravity/hub/{version} (…)`，固定头 `Authorization`、`Content-Type`、`Accept` | plan-antigravity.md 2.2、2.4、4.1 |
| `refresh.go` | 换令牌：`POST https://oauth2.googleapis.com/token`，表单 `client_id`、`client_secret`、`grant_type`、`refresh_token`；回复没有新 refresh token 时用旧的；没有 `expires_in` 时按 1 小时 | sub2api `client.go` 第 395 到 435 行；CPA `antigravity_executor_auth.go` 第 138 到 167 行 |
| `project.go` | 开通项目：`loadCodeAssist` → 没有项目编号就用默认等级 `onboardUser`（`done: false` 时每 2 秒再问，最多 5 次）→ `SaveProjectID`。同一个号同时只开通一次，30 秒上限，客户端断开不打断。回 401 先强制刷新再开通一次；网络错、5xx、429 只算这次失败；别的 4xx 写 `needs_human` 并回 `*AuthError` | 4.3 |
| `sync.go` | `Models`：`fetchAvailableModels`，按名字排序，不记额度（11-25 删了读 manifest 的 `LatestVersion`） | 4.4 |

连上游只用 HTTP/1.1：`executor.NewHTTP1Client`（新）。`app` 的执行器表加了 `http1` 一栏，`google` 为真（2.5）。

**刷新失败**：以前照 Codex 的严格做法，结果未知写 `needs_human`。11-25 用户定放松（plan-order.md 待定问题 5）：结果未知、5xx、429 稍后再刷，见第七节规矩 4。执行器自己把这些错误改成 `oauth.ErrReusable`，`executor/oauth` 没加选项。`oauth.permanentCodes` 加了 `unauthorized_client`、`access_denied`（sub2api `antigravity_oauth_service.go` 第 261 到 275 行）。

### 23.2 存储

迁移第 4 版：`credentials` 加 `project_id`、`email` 两列。`store.Credential` 加 `ProjectID`、`Email`；凭据 JSON 能写 `project_id`、`email`。

`Store.SaveCredential` 拆成两个，互不覆盖（外审漏洞 9）：

| 方法 | 只写哪几列 |
|---|---|
| `SaveTokens` | `access_token`、`refresh_token`、`id_token`、`account_id`、`expires_at`、`state` |
| `SaveProjectID` | `project_id` |

迁移第 6 版（11-24，Claude 订阅号装成官方 Claude Code 时号自己的身份）：`credentials` 加 `device_id`（自动的设备编号，第一次用时随机生成），`accounts` 加 `identity`（账号层覆盖，JSON：`device_id`、`account_uuid`）。账号编号用已有的 `account_id`，取法照 CPA（`claude_executor_auth.go` 第 75–131 行）：已有就用（刷新回复的 `account.uuid`、导入的、账号层覆盖的）；没有时发请求前同步取 `/api/oauth/profile`，成功存账号编号、邮箱、组织（迁移第 7 版加 `organization_uuid`、`organization_name`）；回 403 或 uuid 为空时用号的稳定种子派生 UUIDv5 存下（CPA `StableClaudeCLIAccountUUID`）；别的失败这次取凭据失败。`SaveClientIdentity` 只写 `device_id`、`account_id`、`email`、`organization_*` 里非空的那几项，不加版本；`SetAccountIdentity` 改账号层覆盖，修订号加一。凭据 JSON 能写 `device_id`；导入已有 Claude Code 号时写它 `.claude.json` 的 `userID`（`device_id`）和 `oauthAccount.accountUuid`（`account_id`）。

和计划的差别：`SaveTokens` 也写 `account_id`。理由：Codex 刷新时从新的 id_token 读出账号编号，它属于令牌那一组。`oauth.Store` 跟着改用 `SaveTokens`。契约测试加一项：先开通项目、再拿旧凭据刷新，项目编号和邮箱还在。

### 23.3 例子配置（`examples/antigravity`）

用规则线第 1 到 4 批的新写法（`match`、RFC 9535 路径）。规则只放已核实的（plan-antigravity.md 5.2）：`ag.429-bare`（没有说明的 429 回错，不冷却）、`ag.401`、`credentials-unreadable`、`auth-broken`；推断的 429、503、400 规则等真上游核实后再加。`ag.strip-429-triggers` 放在 ② `request`、`match: {upstream: antigravity}`：分类规则在中间格式上照样切得出块（`test/accept` 端到端核对过）。

### 23.4 测试

- `executor/google`：`Build` 的地址、外层、请求头；没有过期时刻先刷新、Google 不回新 refresh token 时留旧的、不碰项目编号；`invalid_grant` 写 relogin；开通（`loadCodeAssist` 直接拿到、`onboardUser` 轮询、并发只开通一次、401 先刷新、503 不改 state、403 写 needs_human 且 `Check` 不过）；版本号和模型清单。
- `executor`：`NewHTTP1Client` 遇到支持 HTTP/2 的服务也只用 HTTP/1.1。
- 分配次数闸门 `google.TestBuildAllocs`：令牌能用、有项目编号时 `Build` 一次 14 次（2026-11-20 量到的数就是上限）。
- `testsupport/fakeag`（新）：假 Antigravity：对话、令牌、开通、模型清单、manifest；系统提示里有触发句时回假 429。
- `app/antigravity_test.go`：Claude Code → Antigravity 一轮工具调用（开通项目、rs1 签名、第 2 轮签名原样回去）；OpenAI 入口 → Antigravity 非流式，上游 401 后刷新重发。
- `test/accept/captures_antigravity_test.go`：60 个真实抓包用 `examples/antigravity` 的规则经假服务两轮，签名带回、同一会话 `sessionId` 不变；样例请求的两句触发句被删（去掉这条规则时假服务回 429）。60 个抓包里没有触发句，所以触发句只靠样例核对。

### 23.5 没核实的

1. 回复流的外层 `{"response":…}`、`loadCodeAssist`、`onboardUser`、`fetchAvailableModels` 的字段（plan-antigravity.md 2.3、第十节）。第 3 批开工前的 3 件只读核实（抓一条流、两种 UA 拉清单、连刷两次令牌）没做：本线不向真上游发请求。
2. hub 版 UA 2.33.0 能不能列出 gemini-4（2.4）；默认地址 daily 还是 prod 要看号的类型。
3. 开通时 `onboardUser` 的请求头照 CPA 的写法（只照文档里记的出处，CPA 源码本机已不在）。
4. Google refresh token 能不能重复用（现在照严格做法，不影响正确性，只是失败时要人工看）。
5. 凭据还是明文存：主密钥那一批（plan-order.md 2-1）没做。

## 二十四、count_tokens 和 /v1/models（2026-11-20）

**先说结论：**`POST /v1/messages/count_tokens` 默认在本地用 o200k 分词表估（外审采纳的 features#12）；上游写 `count_tokens: upstream` 时转给上游。`GET /v1/models` 两个入口共用，按请求头回 Anthropic 或 OpenAI 的写法。计划见 plan-features.md 第七节。

### 24.1 count_tokens

1. 路由 `POST /v1/messages/count_tokens`，入口格式 `claude`，`server.Route.Op` 是 `executor.OpCountTokens`（新）。key 鉴权同 `/v1/messages`。
2. pipeline（`count.go`）：跑 ① `inbound`（模型名映射要生效）→ `Peek` 读模型名 → 按模型找上游。不跑 ②③⑤⑥⑦。
3. 插件设置 `count_tokens: upstream`（11-26 前是上游的键；只有吃 claude 格式的插件能写，加载时查）：在接这个模型、吃 claude 格式的号里挑一个，执行器按 `executor.Request.Op` 发 `POST {base_url}/v1/messages/count_tokens?beta=true`（anthropic；sub2api `gateway_count_tokens.go` 第 466 到 479 行），跑 ④ `outbound`，回复原样回。失败不换号、不重试：数 token 不花额度，Claude Code 自己会回退。
4. 不写或写 `local`：解析成中间格式，`codec/tokens.Count`（新包）数系统提示、消息文字和思考文字、工具调用的名字和参数、工具结果、工具的名字说明和 schema；图片、文件每个按 1600 个 token 算（推断）。回复体由入口格式包写（`codec.TokenCounter`，claude 实现：`{"input_tokens":N}`）。
5. 记一行请求记录：本地估时账号为空。

分词库用 `github.com/tiktoken-go/tokenizer` v0.8.0（sub2api 用的同一个，词表编进程序，启动时不下载；本机模块缓存里已有，没联网）。计划写的是 `pkoukk/tiktoken-go` 加离线词表，这个库更省事，结果一样（推断）。程序变大约 8 MB（o200k 词表的源文件大小，推断编进去的大小相近）。

性能（本机）：60 个真实抓包约 2.1 万 token，数一次中位数约 5 毫秒、最大约 12 毫秒；第一次用时载入词表。分配次数闸门 `tokens.TestCountAllocs`：数一个小请求 40 次。

和 CPA 的结果差多少（plan-features.md 7.8 第 2 条要求不超过 1%）没比：CPA 源码本机已不在。

### 24.2 /v1/models

1. `codec.Entry` 加两个方法：`WantsModels(h)`（这个请求是不是本格式的客户端发的）、`ModelList(models)`（按本格式写清单）。新类型 `codec.ModelInfo{ID, Created}`。
2. server 按路由表的顺序问，第一个说是的写，都不是时用最后一个。claude：带 `anthropic-version` 头或 `User-Agent` 以 `claude-cli` 开头（CPA `server_routes.go` 第 641 到 646 行）；responses：谁都收。
3. 清单（11-26 起按号）：没写模型白名单的号取它的清单（去掉排除的），各号合在一起（含 hide 的，`catalog.Models`，新），`Created` 是最近一次拉成功的时刻；写通配列表的只列不带通配符的名字，`Created` 写零（写出来是 1970-01-01 或 0）。去重、按名字排序。
4. Anthropic 写法 `{"data":[{"type":"model","id","display_name","created_at"}],"has_more":false,"first_id","last_id"}`，分页参数不看；OpenAI 写法 `{"object":"list","data":[{"id","object":"model","created","owned_by":"rosetta"}]}`。
5. 要 key；不跑任何阶段，不发上游。不照 CPA 把非 `claude-` 的名字改写成骗过 Claude Code 过滤的名字（plan-features.md 7.4 最后一条）。

### 24.3 测试

- `codec/tokens`：几种块各算进去；60 个抓包都能数（打印 token 数和耗时）；分配次数闸门。
- `codec/models_test.go`：两种写法、空清单、`WantsModels`、`{"input_tokens":N}`。
- `config`：`count_tokens` 写错、写在不吃 claude 格式的上游上报错。
- `app/models_test.go`：本地估（不发上游、记请求记录、找不到上游回 400）；转发（地址、请求体原样、头、上游 429 原样回且不重试）；`/v1/models` 两种写法、`auto` 清单同步前后、通配列表、没带 key 回 401。

## 二十五、插件和号（11-26 概念改造）

**先说结论：**上游去掉了。只有两个概念：插件（Go 写的出站转换器）和号（数据库里一个号一份完整配置，记用哪个插件）。`rosetta.yaml` 的 `upstreams` 换成 `plugin_settings`。路由照 CPA：按模型找能接的号，按优先级分层，层内轮流。设计稿见 `rosetta-experiments/（不在仓库里）ux-redesign-draft.md` 第零节（用户 11-26 定）。

### 25.1 插件

插件是号的类型，只指 Go 源码（转换器），不装号、不配令牌。插件列表从登记表来（`llm/reg` 的 `reg.Plugin` 元数据加上 `reg.Def` 转换器，convgen 生成 `app/registry_gen.go`）：程序里编了哪些就有哪些。

| 插件 | 显示名 | 转换器 | 认证方式 | 默认地址 |
|---|---|---|---|---|
| `anthropic` | Anthropic | `anthropic-sub`（oauth）、`anthropic-key`（apikey） | oauth、apikey | `https://api.anthropic.com` |
| `openai` | OpenAI | `codex` | oauth | `https://chatgpt.com/backend-api/codex` |
| `google` | Google | `antigravity` | oauth | `https://daily-cloudcode-pa.googleapis.com` |
| `compatible` | Compatible | `compatible-chat`、`compatible-claude`、`compatible-responses`（号上选格式） | apikey | 没有；号的平台有这个格式的默认地址时用它，否则号上必填 |

**适用平台（11-26 v3-platforms，暂定名）：**每个插件在 `reg.Plugin.Platforms` 写它适用的平台（至少一个）：名称、图标（SVG）、颜色、
各格式的默认地址（可空）。平台只管网页显示和号没写地址时的默认地址。只有一个平台的插件，号上不用写平台；几个平台的（Compatible：
DeepSeek、Kimi、智谱、MiniMax、OpenRouter、其他），加号要选一个，号记在 `accounts.platform`（表结构第 17 版；已有的 compatible 号
按地址认：含 deepseek 记 deepseek，含 moonshot 记 kimi，别的记 other）。地址的先后：号写的 > 插件设置的 > 平台这个格式的默认地址 >
转换器的默认地址。批量导入按 sub2api 的平台名、地址的主机认平台，认不出记 other（`admin.GuessPlatform`）。

号用哪个转换器：插件、认证方式对得上；插件有几种格式时格式也对得上。例：插件 `anthropic` 的 apikey 号用 `anthropic-key`。

**插件改名（11-26 晚）：**`claude` → `anthropic`，`codex` → `openai`，`antigravity` → `google`。转换器名不变。
数据库表结构第 13 版把号的插件、请求记录的插件一起改过来。`rosetta.yaml` 的 `plugin_settings`、插件目录的 `state.json`、
命令行 `--plugin`、管理接口再写旧名就报错，说改成什么（旧名对照表 `config.RenamedPlugins`）。
粘性挑选的散列分组用转换器名（`core.Node.Group`），所以改名不挪会话。

### 25.2 号

号存在数据库（`accounts` 表，表结构第 11 版）。字段：

| 字段 | 说明 | 例子 |
|---|---|---|
| 名字 | 号唯一的叫法，只用字母、数字、`_ . -` | `ag01` |
| 插件、认证方式 | 建号后不能改；要换就删号重加 | `google`、`oauth` |
| 备注 | 只给人看 | 张三的 Max 号 |
| 代理 | 这个号的全部请求都走它 | `socks5://127.0.0.1:1080` |
| 地址 | 不写用插件设置的 `base_url`，再不写用插件的默认地址 | `https://api.deepseek.com/anthropic` |
| 格式 | 只有兼容接口要写：`claude`、`responses` 或 `chat` | `claude` |
| 优先级 | 数小的先用，默认 0 | `1` |
| 并发上限 | 0 表示用 `limits.max_concurrency` | `3` |
| 号的设置 | 第 3 层选项，YAML 或 JSON 文本 | `models: ["deepseek-*"]` |
| 请求头、身份覆盖 | 同以前 | `--header X-Who=cx01` |

命令：`rosetta account add <配置目录> <名字> --plugin <插件> --credentials <文件> [--note] [--proxy] [--base-url] [--format] [--priority] [--options 文件]`；`rosetta account set` 改除插件、认证方式以外的项。管理接口见 20.4（`GET /admin/api/plugins` 给插件列表和元数据）。

### 25.3 设置分 3 层（下层盖上层）

1. 插件默认值：转换器的 `official.yaml`，编在程序里。
2. 插件设置：`rosetta.yaml` 的 `plugin_settings`，按插件名写。插件的选项直接写在插件名下面；另有 3 个宿主的键：`base_url`、`token_url`（只在启动时读）、`count_tokens`。
3. 号的设置：数据库，和插件设置同一套加载（`sdk/opt`）。

错误表按行合并（`sdk/errtab`），哪一层都只写要改的行。别的选项后层盖前层：标量整个换，映射按键盖，列表整个换。

插件默认值（第 1 层）不放模型名映射（用户 11-26 定，照 CPA）：不写 `model_map` 就原名发。例：以前 antigravity 默认把 `claude-*`、`gpt-*` 换成 `gemini-4-neon-high`，现在要在插件设置或号的设置里自己写。管理网页加号时按号的模型清单推荐一份映射（`GET /admin/api/suggested-map`，见 25.7），可改可删。

```yaml
plugin_settings:
  antigravity:
    model_map: {"claude-opus-*": gemini-4-neon-high}   # 模型别名
    exclude_models: ["gemini-3.5-flash-lite"]          # 排除模型
  codex:
    models: ["gpt-*"]                                   # 模型白名单
  claude:
    count_tokens: upstream
```

加载配置时查写了插件设置的插件：设置或资源不对，整份配置不生效。没写插件设置的插件只按默认值读一次资源，缺了不算配置错（不用这个插件的人不用放它的资源）；有号用它而缺资源时，这个号先不用（日志里记 Warn），`rosetta check` 和加号时报出缺哪个资源。

执行器自己发的请求（刷新令牌、拉模型清单）用的客户端版本号、TLS 档案取第 1、2 层，不看号的设置：号的设置里改 `client_version`、`tls` 只影响这个号的对话请求。

### 25.4 路由（照 CPA）

1. 模型名 → 能接它的号：
   - 号写了模型白名单 `models`（通配）：接名字匹配的；
   - 没写：接号自己的模型清单里的名字（清单还没拉到的号不接任何模型）；
   - 模型别名 `model_map` 的键也算，前提是换名以后的模型这个号接得住；
   - 排除模型 `exclude_models`：客户端发的名字或换名以后的名字匹配就不接。
2. 按号的优先级分层，数小的先用。
3. 层内轮流（平滑加权轮转；有会话粘性时按会话挑）。这一层的号都冷却、都试过了才用下一层。

例：Claude Code 发 `claude-opus-5-5`。google 的插件设置写了别名 `claude-opus-*` → `gemini-4-neon-high`，号 `ag01`、`ag02`（优先级 1）的清单都有 `gemini-4-neon-high`；号 `cc01`（插件 anthropic，优先级 0）的清单有 `claude-opus-5-5`。先用 `cc01`；`cc01` 冷却时 `ag01`、`ag02` 轮流。

核心不认识号和插件：快照里只有一个池，节点带接哪些键（`Node.Keys`、`Node.Except`）和层（`Node.Tier`）。没有号接这个模型时回 400：“没有号接模型 …”，清单还没拉到的号会点名。冷却、换号、尝试的规矩照旧。

### 25.5 代理

号的代理用在这个号的全部请求：对话、刷新令牌、取身份、拉模型清单。网页登录换令牌时用登录表单里填的代理（重新登录不填时用号的代理）。写法：`http://`、`https://`、`socks5://`、`socks5h://` 加主机和端口；写错加号就报错。不写代理时照环境变量（`HTTPS_PROXY` 等）。

### 25.6 迁移（旧配置写了 upstreams）

1. 新程序加载旧配置会报错：“不再写 upstreams：上游去掉了……先跑 rosetta migrate <配置目录>”。数据库自己升到第 11 版：号原来的上游名挪进 `legacy_upstream`，插件先空着；没迁移的号先不用。
2. 跑 `rosetta migrate <配置目录>`。它读旧的 `upstreams`，给每个号写上插件名（执行器 `anthropic` → 插件 `anthropic`，`openai` → `openai`，`google` → `google`，`compatible` → `compatible`）：
   - 兼容接口：地址、格式写在号上；
   - 一个插件只有一个上游用时，`base_url`、`models`、`options` 放进打出来的插件设置；
   - 几个上游用同一个插件时，`base_url`、`models`、`options` 写进各自号的设置；`token_url`、`count_tokens` 几个上游写得不一样就报错，要人先改成一样。
3. 把 `rosetta.yaml` 的 `upstreams` 整段换成打出来的 `plugin_settings` 段（rosetta 不改文件，里面有注释）。旧的 `headers`、`replace_headers`、`pass_headers` 迁移不了，要手动写成插件的选项。
4. 已经迁移过的号不动，可以重复跑。请求记录的 `upstream` 列改叫 `plugin`，旧记录里还是当时的上游名。

### 25.7 推荐映射（11-26，暂定名）

插件默认值不放模型名映射（25.3）。加号时网页按号的模型清单推荐一份，预填进“高级”里的映射表，用户可改可删。只是建议，不写进任何设置。
接口：`GET /admin/api/suggested-map?plugin=<插件名>[&account=<号名>]`，回 `{"plugin","account","source","models","map"}`。

| source | 什么时候 | 怎么算 |
|---|---|---|
| models | 写了号、号拉到了清单 | `catalog.Suggest`：简称 → 最高档全名（例清单有 `claude-opus-5-5-high`、`claude-opus-5-5-low` → `claude-opus-5-5` → `claude-opus-5-5-high`；档位 `-high` > `-thinking` > `-medium` > `-low`）；清单里没有 `claude-haiku-` 而有 `claude-sonnet-` 时 `claude-haiku-*` → 最新、最高档的 sonnet；清单里已有的名字不给 |
| default | 没写号，或号还没拉到清单 | 插件登记的起点表 `reg.Plugin.StartMap`；antigravity 的照 sub2api 的 DefaultAntigravityModelMapping（只取 Claude、Gemini 里真正换名的条目） |
| none | 插件没有起点表 | 空表 |

出处：sub2api `frontend/src/composables/useModelWhitelist.ts` 第 397 到 435 行的预设映射、`backend/internal/domain/constants.go` 第 112 到 191 行。sub2api 是写死的表，这里按清单算同样的规则。

## 二十六、Chat Completions 格式（11-26）

**先说结论：**加了第三种 OpenAI 格式 `chat`（OpenAI Chat Completions）：入口 `POST /v1/chat/completions`，兼容接口号的格式 `chat`
（`POST {地址}/chat/completions`）。编解码在 `sdk/format/chat`（v4-devkit 从 `conv/chat` 搬进 SDK），上游转换器 compatible-chat 在 `conv/chat`：chat 的停止原因、用量、错误体只定义一次。全部只对假上游测过，没发过真实请求。
字段对照表见 `rosetta-experiments/（不在仓库里）step4-chat-report.md` 第一、二节。

### 26.1 入口

- 流式：块的写法照 OpenAI 文档：第一块 `delta {"role":"assistant","content":""}`，文字 `content`，思考 `reasoning_content`（DeepSeek、Kimi 的写法），
  工具调用先写 `id`、`name`、`arguments:""`，再写参数片段；结束块 `delta {}` 带 `finish_reason`；最后 `data: [DONE]`。
- 用量：客户端写了 `stream_options.include_usage: true` 时，`[DONE]` 前多写一块 `{"choices":[],"usage":{…}}`；非流式回复一律带 `usage`。
  入口把这个要求经 `core.Inspect.Reply`（11-26 新加，核心只转交）交给写者：`core.Entry.Writer` 改成收 `Inspect`。
- 错误：没写出内容时回状态码和 OpenAI 错误体 `{"error":{"message","type","param","code"}}`（和 responses 入口同一张表）；写过内容以后在流里写一块
  `data: {"error":{…}}`，不写 `[DONE]`。
- 会话标识：请求头同 responses 入口（`session_id` 等），再加 `body.prompt_cache_key`。
- 例：`curl $URL/v1/chat/completions -H "Authorization: Bearer $KEY" -d '{"model":"claude-opus-4-6","stream":true,"messages":[{"role":"user","content":"你好"}]}'`。

### 26.2 兼容接口的 chat 格式（转换器 `compatible-chat`）

- chat 入口来的请求两头直通（同 5.6 同格式直通），只按 `model_map` 换请求原文里的 `model`。
- 别的入口走中间格式：请求一律 `"stream":true,"stream_options":{"include_usage":true}`（要拿用量）；工具名超过 64 字节时缩短，回复里换回原名。
- 用量从 chat 的 `usage` 读：`prompt_tokens` − `prompt_tokens_details.cached_tokens` 是未缓存输入；DeepSeek 写了 `prompt_cache_hit_tokens`、
  `prompt_cache_miss_tokens` 时用这两个；Kimi 的顶层 `cached_tokens` 也认（推断）。chat 没有缓存写入，记 0。
- 结束：见过 `[DONE]` 算完整；没有 `[DONE]` 但见过 `finish_reason` 的，流读完也算完整（推断有的兼容接口不发 `[DONE]`）。
- 错误表默认是空的：上游的错误一律回给客户端（同另两种格式）。

### 26.3 兼容接口的别名（11-26 起直通也换名）

以前兼容接口的号同格式直通时发的是请求原文，`model_map` 能把请求路由过来，但模型名不换。现在三种格式（claude、responses、chat）直通时都换：
只改请求原文里 `model` 的值，别的字节不动（`llm.Common.MapBodyModel`）。例：号的设置 `model_map: {"claude-*": ds-v4}`，Claude Code 发
`claude-opus-4-6` → 上游收到 `"model":"ds-v4"`。插件 anthropic 的 apikey 号（`anthropic-key`）直通时还是不换，见报告的“要用户定的事”。

## 二十七、插件编号和名称；插件以外按平台（11-27）

**先说结论：**插件有了自动生成的编号和能改的名称；插件只在插件页出现，账号、请求记录、统计、可用性都按平台分。

### 27.1 三个叫法

| 叫法 | 是什么 | 谁看得到 | 例子 |
|---|---|---|---|
| 插件编号 | 装上时生成，之后不变（`p_` 加 6 位十六进制，写法暂定）。号、`plugin_settings` 的键、请求记录、统计、接口参数、`state.json` 都用它 | 插件详情页小字 | `p_3f9a2c` |
| 名称 | 网页显示的插件名，用户在插件详情页能改；默认取插件声明的显示名（`reg.Plugin.Title`）；只存在 `state.json` | 插件页 | `OpenAI`、改成 `我的 ChatGPT` |
| 插件类型 | 插件代码里声明的名字（`reg.Plugin.Name`）：只用来认出是哪个包（上传同类型的新版是升级，卸载了的随程序带的插件再安装） | 网页上不出现 | `openai` |

- 一个类型只装一个插件（用户 11-27 定的推荐做法）：上传同类型的包是升级（编号、名称不变），先问“已有 X，替换吗？”。
- 名称、描述、适用平台都能改（v4-plugin-eco，用户 11-27 定），只改 `state.json` 的 `name`、`note`、`platforms`：号、插件设置、
  请求记录都不动，不用重编（后台编译的签名只看类型、版本、卸载）。名称 1 到 32 个字，不和别的插件的名称重复（不分大小写）；
  描述最多 200 个字，空串表示用插件声明的说明；适用平台从平台目录里选，至少一个，改成和声明的一样时记空。
  接口：`PATCH /admin/api/plugins/{编号}`，正文 `{"name": "…", "note": "…", "platforms": ["…"]}`（没写的不改）；去掉的平台有账号在用时回 409。
- 平台目录（暂定名，`GET /admin/api/platforms`）：本程序全部插件声明过的平台的并集。一个平台可以有几个插件（例：Anthropic 插件
  也适用 DeepSeek）：添加账号选了平台，几个插件适用时多一步“选择插件”。号记平台和插件；号的默认地址按号的平台取
  （插件自己声明了这个平台用它的，否则用目录里的）。
- 随程序带的插件和上传的插件网页上不分：卸载随程序带的插件以后，插件页底部“可安装”列出它，`POST /admin/api/plugins/{编号}/install`
  装上（同上传，后台编译、换进程）。
- 粘性挑选的散列分组仍用转换器名（`core.Node.Group`），编号、名称都不进散列，发给上游的请求不变。

`state.json`（插件目录，`compile.plugins`，默认 `<配置目录>/plugins`）：

```json
{"plugins": {"p_3f9a2c": {"type": "openai", "name": "OpenAI", "note": "ChatGPT 账号", "platforms": ["openai", "deepseek"], "version": "preset", "removed": false}}}
```

本程序里的插件类型还没有编号的，加载配置时生成（`config.Wiring.IDs` → `app.bindIDs`）；源码目录里新出现的预置插件，读插件目录时生成。

### 27.2 迁移（11-27 以前的数据）

| 数据 | 怎么换 | 什么时候 |
|---|---|---|
| `state.json` | 键是插件类型的旧写法：键换成生成的编号，记下类型 | 读的时候，马上写回 |
| 号的插件列、请求记录的插件列 | 插件类型换成编号 | 打开数据库时（`store.MigratePlugins`，每次都跑，没有要改的就不改） |
| 号的平台 | 只有一个平台的插件（Anthropic、OpenAI、Google），号补上这个平台 | 同上 |
| 请求记录的平台（表结构第 18 版加的列） | 号还在的照号补；号删了的，只有一个平台的插件照插件补；别的留空 | 同上 |
| `rosetta.yaml` 的 `plugin_settings` 键 | 写成插件类型的改写成编号，只改键（注释、别处一字不动，同网页保存插件设置的写法），改前复制成 `rosetta.yaml.bak-<北京时间>` | `rosetta serve` 启动时 |

插件编号在插件目录里，表结构的迁移（纯 SQL）拿不到，所以数据的换法放在打开数据库时跑，表结构第 18 版只加平台列和索引。

`plugin_settings` 的键写插件类型也认（例子 `examples/*` 都这样写）：加载时对上那个类型的插件的编号；同一个插件既写类型又写编号报错。
概念比“例子里也写编号”少：编号是装上时随机生成的，例子没法写死；写类型的配置只有一种换法（启动时改写成编号）。

命令行 `--plugin` 写编号、名称（不分大小写）、插件类型都认；名称和别的插件的类型撞了算歧义，报错要写编号。
管理接口只认编号（网页只发编号）。

### 27.3 插件以外按平台（用户 11-27 定）

插件只在插件页出现；别处显示平台（`reg.Platform`：名称、图标、颜色）。号总记着平台（加号时只有一个平台的插件自动写上）。

| 接口 | 以前（按插件） | 现在（按平台） |
|---|---|---|
| `GET /admin/api/stats` | `by=plugin`、`plugin=` 过滤 | `by=platform`、`platform=` 过滤 |
| `GET /admin/api/availability` | 每行 `plugin`，`?plugin=` | 每行 `platform`，`?platform=`；行只列有账号或这段时间有请求的平台 |
| `GET /admin/api/requests` | 每行 `plugin`，`plugin=` 过滤 | 每行 `platform`，`platform=` 过滤（请求记录另存插件编号，不给网页） |
| `GET /admin/api/accounts` | `plugin` 是插件名，`platform` 只有几个平台的插件才写 | `plugin` 是插件编号，`platform` 总有 |
| 插件的接口（`/admin/api/plugins…`、`/sync?plugin=`、`suggested-map?plugin=`、`oauth/start`、加号、导入） | 插件名 | 插件编号 |

加号第 1 步“选择平台”：只有一个平台的插件一张卡，标题是平台名（Google 那张叫 Antigravity）；几个平台的插件一张卡，
标题是插件声明的分组名（`reg.Plugin.Group`，名字暂定；Compatible 写“兼容接口”），点进去再选平台。

## 二十八、插件选项一览（11-27）

用户 11-27 定：插件里的每一个“值”都做成选项，默认照官方，网页能改；只有请求的结构留在代码里。

### 28.1 怎么用

- **层**：同以前，第 1 层默认值（转换器包的 `official.yaml`，没有 `official.yaml` 的转换器在 Go 的默认值函数里）→ 插件设置
  （`rosetta.yaml` 的 `plugin_settings.<插件编号>`）→ 号的设置。
- **几个转换器共用插件设置**：插件设置里的键，每个转换器只读自己声明了的（`app/snapshot.go` 的 `pluginLayer`）。例：
  `claude_code.*`、`token_url` 只有 anthropic-sub 有，anthropic-key 不读。哪个转换器都没声明的键，加载配置时报错（`unknownKeys`）。
- **映射按键合并不改默认值**：`opt.Load` 先把默认值里的映射复制一份再往里解（以前插件设置写一次映射，转换器的默认值就被改了）。
- **执行器的值**（令牌地址、client_id、scope、刷新请求头、提前刷新、超时、拉清单路径和页数）是 oauth 号转换器选项里的字段
  （各包 `account.go` 的 `AccountAPI`，名字暂定）。执行器每次从“这个号合并后的选项”读（`app/settings.go` 的 `accountSettings`，
  按号缓存，配置或号的设置变了重算），不再在 `app/app.go` 里硬注入；改了不用重启。号的转换器没有这些值（anthropic 的 key 号）、
  或还没有号（网页登录）时，用插件 oauth 号转换器的前两层。读这些值不需要资源文件。
- **宿主的键**只剩 `base_url`、`count_tokens`；`token_url` 改成插件的选项，写法不变（`plugin_settings.<插件>.token_url`）。
- **官方原文**（jsonschema 标签 `original`，Schema 写 `x-original`）：agy 的提示词、Claude Code 订阅号补的工具和 userEmail 块。
  字段空着就用资源文件（照旧由 `scripts/agy-prompt.py`、`scripts/cc-subscriber-extras.py` 从私有样本生成；资源名字段照留，缺资源
  加载照旧报错）里的原文；写了就用写的，写法不对（占位、JSON、缺 `{email}`）加载报错。选项结构实现 `opt.Originals` 交出原文，
  `GET /admin/api/converters`、插件详情的 `converters[].originals` 带上，网页“载入原文”填进框里再改。
- **敏感值**（标签 `secret`，Schema 写 `x-secret`）：网页只显示后 4 位，点进去才显示全文、能改。现在只有 Google 的 `client_secret`。
- **删掉的**：执行器的 `DefaultTokenURL`、`DefaultClientID`、`DefaultSkew`、`DefaultVersion`、`DefaultProfile`、`OAuthProfile`
  等常量（值进了 `official.yaml`）；agy 的 `os_type`、`arch`、`build`、`auth_method`（并进 `agy.headers` 的 User-Agent 模板）；
  `agy.credit_path`（和 `load_path` 同一个地址，查套餐也读 `load_path`）；`antigravity.LoadCodeAssistBody` 常量（改成按 `agy.ide_type` 拼）。
- **没做成选项的**：租约、调度、刷新的总超时（框架行为，`executor/oauth`）；插件默认地址（插件元数据，已能用插件设置的 `base_url` 改）；
  兼容平台的地址（`reg.Platform.BaseURL`）；Codex 出错归类的兜底时长（B15，错误表的 cooldown 已能覆盖）。

### 28.2 新选项（相对 v3-ccguide `0243f82`）

“转换器”列出读这个键的转换器；同一个键几个转换器都有时值各自独立（同在插件设置里写一次，几个都读）。

| 插件 | 键 | 中文名 | 转换器 | 默认值来源 |
|---|---|---|---|---|
| Anthropic | `messages_path` | 对话路径 | anthropic-key、anthropic-sub | official.yaml |
| Anthropic | `count_tokens_path` | 计数路径 | anthropic-key、anthropic-sub | official.yaml |
| Anthropic | `default_max_tokens` | 默认输出上限 | anthropic-key、anthropic-sub | official.yaml |
| Anthropic | `api_version` | API 版本 | anthropic-key | Go 默认值 |
| Anthropic | `accept_encoding` | 压缩方式 | anthropic-key | Go 默认值 |
| Anthropic | `forward_prefixes` | 转发头前缀 | anthropic-key、anthropic-sub | official.yaml |
| Anthropic | `forward_headers` | 转发请求头 | anthropic-key、anthropic-sub | official.yaml |
| Anthropic | `reply_headers` | 回复头 | anthropic-key、anthropic-sub | official.yaml |
| Anthropic | `claude_code.extra_tools_cli` | 交互式补充工具 | anthropic-sub | 资源 subscriber_extras（空着用原文） |
| Anthropic | `claude_code.extra_tools_sdk` | -p 补充工具 | anthropic-sub | 资源 subscriber_extras（空着用原文） |
| Anthropic | `claude_code.user_email_block` | 邮箱提示块 | anthropic-sub | 资源 subscriber_extras（空着用原文） |
| Anthropic | `claude_code.user_agent` | UA 模板 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.cli_user_agent` | 交互式 UA | anthropic-sub | official.yaml |
| Anthropic | `claude_code.stainless_timeout` | 超时头 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.synth_headers` | 模拟固定头 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.count_betas` | 计数 beta | anthropic-sub | official.yaml |
| Anthropic | `claude_code.header_order` | 请求头顺序 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.request_class` | 请求类别 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.first_party_class` | 1P 请求类别 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.billing_prefix` | 计费块开头 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.cch_seed` | cch 种子 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.advisor_type` | advisor 类型 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.oauth_beta` | 授权 beta | anthropic-sub | official.yaml |
| Anthropic | `claude_code.claude_code_beta` | CC beta | anthropic-sub | official.yaml |
| Anthropic | `claude_code.cli_ua_prefix` | 识别 UA 前缀 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.usage_path` | 额度路径 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.reset_path` | 重置路径 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.card_program` | 重置卡计划 | anthropic-sub | official.yaml |
| Anthropic | `claude_code.account_accept` | 额度请求 Accept | anthropic-sub | official.yaml |
| Anthropic | `claude_code.account_accept_encoding` | 额度请求压缩 | anthropic-sub | official.yaml |
| Anthropic | `token_url` | 令牌地址 | anthropic-sub | official.yaml |
| Anthropic | `auth_url` | 授权地址 | anthropic-sub | official.yaml |
| Anthropic | `redirect_uri` | 回调地址 | anthropic-sub | official.yaml |
| Anthropic | `client_id` | Client ID | anthropic-sub | official.yaml |
| Anthropic | `auth_scope` | 授权范围 | anthropic-sub | official.yaml |
| Anthropic | `refresh_scope` | 刷新范围 | anthropic-sub | official.yaml |
| Anthropic | `refresh_headers` | 刷新请求头 | anthropic-sub | official.yaml |
| Anthropic | `refresh_skew` | 提前刷新 | anthropic-sub | official.yaml |
| Anthropic | `refresh_wait_min` | 限流最短等待 | anthropic-sub | official.yaml |
| Anthropic | `refresh_wait_max` | 限流最长等待 | anthropic-sub | official.yaml |
| Anthropic | `profile_path` | 资料路径 | anthropic-sub | official.yaml |
| Anthropic | `profile_user_agent` | 资料 UA | anthropic-sub | official.yaml |
| Anthropic | `profile_timeout` | 资料超时 | anthropic-sub | official.yaml |
| Anthropic | `api_headers` | 接口请求头 | anthropic-sub | official.yaml |
| Anthropic | `models_path` | 模型列表路径 | anthropic-sub | official.yaml |
| Anthropic | `models_pages` | 模型列表页数 | anthropic-sub | official.yaml |
| OpenAI | `ws_host` | 长连接主机 | codex | official.yaml |
| OpenAI | `user_agent` | UA 模板 | codex | official.yaml |
| OpenAI | `ws_header_order` | 长连接头顺序 | codex | official.yaml |
| OpenAI | `http_header_order` | HTTP 头顺序 | codex | official.yaml |
| OpenAI | `openai_beta` | beta 头 | codex | official.yaml |
| OpenAI | `ws_extensions` | 长连接扩展 | codex | official.yaml |
| OpenAI | `responses_lite` | 精简回复 | codex | official.yaml |
| OpenAI | `accept` | 接受类型 | codex | official.yaml |
| OpenAI | `accept_encoding` | 压缩方式 | codex | official.yaml |
| OpenAI | `responses_path` | 对话路径 | codex | official.yaml |
| OpenAI | `quota_path` | 额度路径 | codex | official.yaml |
| OpenAI | `credits_path` | 重置卡路径 | codex | official.yaml |
| OpenAI | `reasoning_context` | 思考上下文 | codex | official.yaml |
| OpenAI | `verbosity` | 详略 | codex | official.yaml |
| OpenAI | `access_programs` | 访问计划 | codex | official.yaml |
| OpenAI | `service_tiers` | 服务档位 | codex | official.yaml |
| OpenAI | `output_schema_name` | 输出格式名 | codex | official.yaml |
| OpenAI | `mcp_attribution` | MCP 归属 | codex | official.yaml |
| OpenAI | `guardian_credits` | 守护点数 | codex | official.yaml |
| OpenAI | `turn_metadata.agent_name` | 代理名 | codex | official.yaml |
| OpenAI | `turn_metadata.sandbox` | 沙箱 | codex | official.yaml |
| OpenAI | `turn_metadata.sandbox_mode` | 沙箱模式 | codex | official.yaml |
| OpenAI | `turn_metadata.auto_review_enabled` | 自动审查 | codex | official.yaml |
| OpenAI | `turn_metadata.node_repl_auto_review_required` | REPL 需审查 | codex | official.yaml |
| OpenAI | `turn_metadata.node_repl_disabled` | 关闭 REPL | codex | official.yaml |
| OpenAI | `turn_metadata.analytics_enabled` | 统计 | codex | official.yaml |
| OpenAI | `token_url` | 令牌地址 | codex | official.yaml |
| OpenAI | `auth_url` | 授权地址 | codex | official.yaml |
| OpenAI | `redirect_uri` | 回调地址 | codex | official.yaml |
| OpenAI | `client_id` | Client ID | codex | official.yaml |
| OpenAI | `auth_scope` | 授权范围 | codex | official.yaml |
| OpenAI | `refresh_scope` | 刷新范围 | codex | official.yaml |
| OpenAI | `refresh_headers` | 刷新请求头 | codex | official.yaml |
| OpenAI | `refresh_skew` | 提前刷新 | codex | official.yaml |
| OpenAI | `api_headers` | 接口请求头 | codex | official.yaml |
| OpenAI | `models_path` | 模型列表路径 | codex | official.yaml |
| Google | `agy.prompt_text.system` | 系统提示 | antigravity | 资源 agy.prompt（空着用原文） |
| Google | `agy.prompt_text.metadata` | 时间说明 | antigravity | 资源 agy.prompt（空着用原文） |
| Google | `agy.prompt_text.settings_change` | 模型切换说明 | antigravity | 资源 agy.prompt（空着用原文） |
| Google | `agy.prompt_text.system_message` | 重启消息 | antigravity | 资源 agy.prompt（空着用原文） |
| Google | `agy.prompt_text.title` | 标题提示 | antigravity | 资源 agy.prompt（空着用原文） |
| Google | `agy.prompt_text.workspace` | 默认工作目录 | antigravity | 资源 agy.prompt（空着用原文） |
| Google | `agy.prompt_text.home` | 默认主目录 | antigravity | 资源 agy.prompt（空着用原文） |
| Google | `agy.headers` | 请求头顺序 | antigravity | official.yaml |
| Google | `agy.chat_path` | 对话路径 | antigravity | official.yaml |
| Google | `agy.quota_path` | 额度路径 | antigravity | official.yaml |
| Google | `agy.body_user_agent` | 请求体标识 | antigravity | official.yaml |
| Google | `agy.request_prefix` | 请求编号前缀 | antigravity | official.yaml |
| Google | `agy.title_request_prefix` | 标题编号前缀 | antigravity | official.yaml |
| Google | `agy.client_note` | 客户端提示说明 | antigravity | official.yaml |
| Google | `agy.client_tag` | 客户端提示标签 | antigravity | official.yaml |
| Google | `agy.workspace_line` | 工作目录行 | antigravity | official.yaml |
| Google | `agy.ide_type` | IDE 类型 | antigravity | official.yaml |
| Google | `agy.max_tool_name` | 工具名上限 | antigravity | official.yaml |
| Google | `agy.dummy_signature` | 替代签名 | antigravity | official.yaml |
| Google | `agy.labels` | 固定标签 | antigravity | official.yaml |
| Google | `agy.json_style` | JSON 写法 | antigravity | official.yaml |
| Google | `token_url` | 令牌地址 | antigravity | official.yaml |
| Google | `auth_url` | 授权地址 | antigravity | official.yaml |
| Google | `redirect_uri` | 回调地址 | antigravity | official.yaml |
| Google | `userinfo_url` | 邮箱地址 | antigravity | official.yaml |
| Google | `client_id` | Client ID | antigravity | official.yaml |
| Google | `client_secret` | Client Secret（网页只显示后 4 位） | antigravity | official.yaml |
| Google | `auth_scope` | 授权范围 | antigravity | official.yaml |
| Google | `refresh_headers` | 刷新请求头 | antigravity | official.yaml |
| Google | `refresh_skew` | 提前刷新 | antigravity | official.yaml |
| Google | `token_life` | 令牌寿命 | antigravity | official.yaml |
| Google | `api_headers` | 接口请求头 | antigravity | official.yaml |
| Google | `load_path` | 项目查询路径 | antigravity | official.yaml |
| Google | `onboard_path` | 开通路径 | antigravity | official.yaml |
| Google | `onboard_user_agent` | 开通 UA 后缀 | antigravity | official.yaml |
| Google | `onboard_api_client` | 开通客户端头 | antigravity | official.yaml |
| Google | `onboard_polls` | 开通查询次数 | antigravity | official.yaml |
| Google | `onboard_wait` | 开通查询间隔 | antigravity | official.yaml |
| Google | `provision_timeout` | 开通超时 | antigravity | official.yaml |
| Google | `models_path` | 模型列表路径 | antigravity | official.yaml |
| DeepSeek | `chat_path` | Chat 路径 | deepseek-chat | Go 默认值（SDK `chat.DefaultOptions`） |
| DeepSeek | `max_tool_name` | 工具名上限 | deepseek-chat | Go 默认值（SDK `chat.DefaultOptions`） |
| DeepSeek | `messages_path` | 对话路径 | deepseek-claude | Go 默认值（SDK `claude.DefaultOptions`） |
| DeepSeek | `count_tokens_path` | 计数路径 | deepseek-claude | Go 默认值（SDK `claude.DefaultOptions`） |
| DeepSeek | `default_max_tokens` | 默认输出上限 | deepseek-claude | Go 默认值（SDK `claude.DefaultOptions`） |
| DeepSeek | `api_version` | API 版本 | deepseek-claude | Go 默认值（SDK `claude.DefaultOptions`） |
| DeepSeek | `accept_encoding` | 压缩方式 | deepseek-claude | Go 默认值（SDK `claude.DefaultOptions`） |
| DeepSeek | `responses_path` | Responses 路径 | deepseek-responses | Go 默认值（SDK `responses.DefaultOptions`） |

## 二十九、去掉“兼容接口”，加 DeepSeek 插件；平台目录预置（11-27，v5-deepseek）

**先说结论：**没有“兼容接口”（Compatible）这个插件了。插件写明适用哪几个平台，先只有一个只收 API key 的插件 `deepseek`。
平台目录是框架预置的一张表，平台只有名称、图标、颜色，默认地址、余额查询这些行为归插件。全部只对假上游测过，没发过真实请求。

### 29.1 插件 deepseek

| 转换器 | 格式 | 默认地址 | 路径、鉴权 |
|---|---|---|---|
| `deepseek-claude` | claude | `https://api.deepseek.com/anthropic` | `POST /v1/messages`，`x-api-key` |
| `deepseek-chat` | chat | `https://api.deepseek.com` | `POST /chat/completions`，`Authorization: Bearer` |
| `deepseek-responses` | responses | `https://api.deepseek.com` | `POST /responses`，`Authorization: Bearer` |

- 三个转换器都是 SDK 格式包里的通用上游（`claude.Upstream`、`chat.Upstream`、`responses.Upstream`），`conv/deepseek` 只写元数据和
  选项默认值（`official.yaml`：余额查询）。以前 compatible-claude、compatible-chat、compatible-responses 的代码搬进 SDK，发出的请求
  逐字节不变（第四关 `test/compare1b/anthropic` 的 compat-* 两组、`TestAttemptDeepSeekResponses` 照旧通过）。
- 默认地址按格式（`reg.Def.BaseURL`，同一个插件的不同格式可以不同）；号 > 插件设置 > 插件这个格式的默认地址。
- 余额查询是插件的选项 `balance`（`GET /user/balance`，`balance_infos.0.total_balance`，币种 `balance_infos.0.currency`）。
- 执行器 `executor/deepseek`（以前 executor/compatible）：凭据、按格式拉模型清单、余额。

### 29.2 平台目录

`platform.Catalog`：Anthropic、OpenAI、Antigravity、DeepSeek、Kimi、智谱、MiniMax、OpenRouter（图标沿用）。插件的
`reg.Plugin.Platforms` 写平台名；目录里没有的平台由上传的插件在 `reg.Plugin.NewPlatforms` 带来（和目录里重名时报错）。
`reg.Plugin.Group`、平台的 `BaseURL`、`Balance`、“其他”平台都删了。添加账号第 1 步列目录里全部平台，没有插件适用的灰色、写“暂无插件”。

### 29.3 迁移

启动时（`app/pluginid.go`）：state.json 里 compatible 的条目留着（认出旧编号）。挂在它上面的号，平台是 DeepSeek 的改挂 deepseek
（地址、格式、号的设置、请求头都在号上，照搬；请求记录跟着改）；别的平台的号停用，原因“暂无插件”。rosetta.yaml 的 compatible
插件设置改写成 deepseek 的，改前备份（`rosetta.yaml.bak-<北京时间>`）。重复启动不改东西。sub2api 导入的 API key 号按平台找插件，
没有就不导入（原因“暂无插件”）。

### 29.4 测试在断网的命名空间里跑

`scripts/check.sh` 的 `go test`（两个模块、`-race` 和分配闸门）经 `scripts/offline.sh` 在 `unshare -rn` 建的网络命名空间里跑：
只有本机回环，本机的真代理（例 127.0.0.1:7897）也连不到；做不到时报错退出，写明怎么装。`scripts/e2e-web.sh` 起的 rosetta
和它的命令行也在命名空间里，浏览器（Windows 的 Edge）和假上游在外面，两边经 Unix 套接字转发（`web/e2e/relay.mjs`）。

## 三十、三路合并（11-27，v5-agy1518、v5-deepseek、v5-detail 合进 v4-integ）

- 插件文档的默认地址只剩 `base_urls`（格式 → 地址；只有一种格式的插件只有一个键）。`base_url` 删了。插件详情页的地址默认值：
  `base_urls` 只有一个时用它；DeepSeek 这种几种格式的插件，插件层不填默认地址，号按自己的格式取。
- 插件声明的说明 `reg.Plugin.Note` 删了：描述是用户自己写的一句话，默认空（11-27 用户定）。state.json 里记着的描述等于以前
  随程序带的说明（例“Claude 账号授权或 API Key”）的，读 state.json 时清空、写回（`app/plugindir.go` 的 `clearOldNotes`）。
- 认证方式标签写成“OAuth”“API Key”，样子同平台标签（图标加文字）。
- 选项分组：Google 的 `agy.labels`、`agy.json_style` 放“请求体”组；SDK 格式包里通用上游的选项（`chat_path`、`messages_path` 等）、
  DeepSeek 的 `balance` 照以前 compatible-* 的分组。
