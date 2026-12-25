# SDK 统一转换入口设计（2026-12-23）

## 目标

- SDK 格式包提供固定的协议方法：解析请求、生成请求、同格式直通/形状转写、解析回复流、生成客户端回复。
- 直通是**单条报文/单次回复**的方法结果，不是插件或核心的全局开关；恒等时 SDK 返回原字节，不额外解析、不建 IR。
- 核心只调度，不按入口/上游格式是否相同决定直通，不知道 provider、目标 harness 或字段策略。
- 插件负责协议名、目标 harness 形状、provider 选项和旁路请求；**标准协议报文**由 SDK 固定方法处理；官方 harness 专属组装（`anthropic-sub`、`codex`、`antigravity`）留在插件侧，调用 SDK 组件、原始 JSON 树和公共工具算法。
- SDK 后续继续提供协议无关的工具转换能力；平台/业务假设不放进 `core` 或通用格式包。

本轮先做 **Batch A：SDK/核心接口收口，行为等价**；再单独做 **Batch B：通用 Responses 的 Codex 假设搬迁（有意改变报文）**。两批分别验收、分别外审，避免回归来源混在一起。当前用户优先级：CLI coding；CC→key 只保留 Responses 目标；Chat 只迁移现有接口，不扩新能力。

## 一、SDK 格式包固定方法

以下方法都放在各格式的 `Codec` 上；选项类型各格式自己定义（字段名随格式），不再保留同名的旧包级函数/旧签名。仓库内调用方、模板、文档一起迁移；删除旧导出的破坏性变化写进升级说明。

```go
func (Codec) DecodeRequest(body jsonv.Body, h plugin.Header) (*ir.Request, error)

func (Codec) PassRequest(raw []byte, opts PassOptions) ([]byte, ir.Dropped, error)

func (Codec) EncodeRequest(r *ir.Request, opts EncodeOptions) ([]byte, ir.Dropped, error)

func (Codec) DecodeStream(r *ir.Request) *Decoder

func (Codec) EncodeStream(ins plugin.Inspect) plugin.ClientWriter[ir.Event]
```

契约：
- `DecodeRequest`：只做协议解析；错误是客户端 400。`DecodeStream` 是纯协议解码器（`Feed`/`Finish`/`Failure`），不负责头、错误分类、计量或直通选择；这些由格式包的 `UpstreamReader` 包装完成。
- `EncodeRequest`：IR → 报文；只允许修改本次尝试副本的 `r.ToolNames`（反向映射），回复解码器必须用同一副本；返回丢弃清单供调用方/测试使用，核心不解释。
- `PassRequest`：单条请求的同格式直通/局部转写。默认恒等：返回原字节（不复制、不再解析 JSON、不调用 Decode/Encode）；有配置改动时尽量复用 Inspect 已解析的树。`PassOptions` 至少含 `ModelMap`（传给 `llm.Common.MapModel` 的等价实现）；未来的局部 JSON 补丁也走这里。
- `EncodeStream`：按 `Inspect` 生成客户端回复写者；保留 `Head`/`Write`/`WriteRaw`/`Fail`/`StreamError`/`Finish` 语义。
- 选项分层（不能静默忽略）：
  - L0 可无 IR 生效：`model_map`、局部字段补丁等。`PassRequest` 处理；未配置时恒等快路径。
  - L1 需要 IR 的选项：`system_prompt`、`strip_thinking`、`max_tool_name`、`reasoning_passback` 等。请求命中这些选项时，插件必须走 `Request()` + `ir.Prepare`/变换 + `EncodeRequest`，或由该格式的 `PassRequest` 显式实现等价改写；做不到的 profile 在选项校验或 Build 明确报错，不能静默跳过。工具名缩短若要改请求，必须同时在回复侧维护原名反向映射；不能只在 `PassRequest` 改工具名后原样回包。
  - **Batch A 不改选项适用矩阵**：L0/L1 描述实现能力，不因存在默认选项值（如 Chat 默认 `max_tool_name=64`、`reasoning_passback=tool_calls`）就迫使同格式请求走 IR；保留各 profile 当前哪些选项生效、哪些不生效的行为。原先未生效选项的修正另列行为批次。
- 旧导出处理：`claude.EncodeRequest` 包级函数、`chat.Codec.EncodeRequest(r, maxName)` 等旧签名直接升级为上面统一方法；仓库内全部调用方和 `devkit/template` 同步替换，不保留双入口。

## 二、插件接口和核心

### 1. 去掉 RawRequest / RawReply

```go
type Upstream[M, E any] interface {
    Format() string
    Build(in Input[M], a *Attempt) (*OutRequest, UpstreamReader[E], error)
}

// 可选接口：一次尝试、不换号、不刷新、不摘除的操作（如 Claude count_tokens）。
type Once interface {
    Once(op, entryFormat string) bool
}
```

`BeforeAttempt`/凭据失败前查询一次 Once。契约按严格语义：该操作不进行 `RetrySame`、`RetryOther`、凭据刷新重试，也不因这次失败摘除节点；保留原始失败和正常计量。业务层 `Server.Send` 的单次发送语义不混入 Once。`coretest` 的包装器必须转发 `Once`。

### 2. Input 懒解析

```go
type Input[M any] struct {
    Raw *Req
    // 内部持有请求级共享的懒解析状态；Build 按值传递，状态不存在 Input 值上。
}

func NewInput[M any](raw *Req, decode func() (*M, error)) Input[M]
func MidInput[M any](raw *Req, mid *M) Input[M] // 测试、devhost、旁路预置 IR

func (in Input[M]) Request() (*M, error)
```

规则：
- 正常请求：`Request()` 调 `Client.Decode`，一个客户端请求的所有尝试合计最多解码一次；成功结果和解码错误都缓存。返回的 IR/Raw 只读，每次尝试自己克隆修改。
- `core.side` 的 `Server.Send`：构造 `MidInput`，`Raw` 只可能带头、`Body` 为空，`sideEntry.Decode` 不会被调用；`Request()` 直接返回预置 IR。`Raw` 非 nil 不代表有可用客户端原文。
- 是否走原文路径看目标 profile/操作/`Attempt.ClientFormat` 和正常客户端请求，不看“当前缓存有没有 IR”；上一节点跨格式转过，下一节点仍可原文直通。
- `Build` 已在外层 guard 内；懒解码闭包不得再调用 `enter/leave`（guard 不可重入）。测试看门狗覆盖 Build 内首次 `Request()`。
- 行为变化：Inspect 错误仍在选号前返回；需要 IR 的 Decode 错误在 Build 内发生，立即 400、不重试、不换号、不发送本次主请求。取凭据、并发名额和 `BeforeAttempt` 可能先于 Decode 执行（`BeforeAttempt` 可能触发旁路探测），这些时序/优先级变化作为已知差异验收，不承诺 Decode 错前完全无出网。
- `coretest` 包装器在首次解码前后做只读校验；全仓 79 处 `Input{...}` 字面量改用构造方法；`devhost` 同步。

### 3. 回复模式：`Head.Raw` 按回复决定

不在 `Step` 上猜，也不留全局开关。`plugin.Head` 增加：

```go
type Head struct {
    Framer Framer
    Meter  []Meter
    Keep   []string
    Raw    bool // 这次回复原样写 Raw 帧；由本次回复的 reader/ReadHead 决定
}
```

- `ReadHead` 在拿到状态码和回复头时返回 `Raw`；标准 SDK 方法/读者的选择（同格式回复直通用 raw reader，跨格式用转换 reader；Codex 流式入口用 raw reader）就是这次回复的结果，不是转换器全局选项。
- 核心统一处理状态：
  1. 每次 attempt 直接固定 `r.raw = head.Raw`；`Step.Header`、`Meter`、`Session`、`Send`、`Done`、`Failure` 无论有没有载荷都正常处理，不因没有 Raw/Events 丢头或判空。Codex WS 的 `codex.rate_limits` 头在首帧前到达时按 `Head.Raw` 保留。
  2. `Step.Raw` 与 `Step.Events` 是待交付载荷，**互斥**：`Head.Raw==true` 时只允许 `Step.Raw`，`Head.Raw==false` 时只允许 `Step.Events`。同一回复混用、或出现另一类非空载荷，是转换器契约错误（500/StreamError），不静默优先一方。
  3. 所有内置 RawReader（`sdk/format/{claude,chat,responses}.RawReader`、`conv/codex/raw.go`，含 `Finish`）同步迁移：内部仍可解码/观察、算 Flush/Meter/错误，但不得把观察事件放入 `Step.Events`。
  4. `Flush:true` 只表示允许写缓存，不等于提交；首次实际写 Raw 前才调用 `ClientWriter.Head`，首次写 Events 走 `Write`；`Head.Keep` 白名单和 `WithoutHop` 保持不变。旁路请求可以没有 Raw/Events，只交 Meter/Flush 并成功。
  5. 重试时丢弃上次未提交的载荷、暂存头、类型和写者状态；不复用上一 attempt 的回复类型。
- 保留 `ClientWriter.WriteRaw`：客户端 writer 的 `Head`（修流式 Content-Type）、`WriteRaw` 零重编、`Finish`/`StreamError` 需要知道是否已直通，不能删。
- 请求与回复配套由插件在 Build 时决定（例如 Codex 是否缩短工具名取决于回复读者选择），核心只按 `Head.Raw` 写。

### 4. 核心调度

核心流程：Inspect → 选号/凭据/Attempt → Build（懒 Input）→ 发送 → Reader（ReadHead 定 Raw）→ 按 Step 载荷写 → Finish。核心不比较入口/上游格式、不引用格式包或插件业务、不知道 provider。

## 三、插件 / SDK 边界和工具能力

- `sdk/llm`（全协议无关）：`ir`（`PairTools`、工具可见性等）、`toolname`（缩短/反向表）、`schema`（基础 schema 规范化、缓存、capability 型变换如根联合摊平），不写平台名。
- `sdk/format/openai`（OpenAI 协议族共用）：`ErrorPrefix`/`MarkError` 等 Chat、Responses 共用语义；Claude 原生有 `is_error`、Antigravity 有自己的写法，不放这里。
- `sdk/format/{claude,chat,responses}`：本格式的工具字段、角色/消息约束、结果媒体布局、并行事件表示、`reasoning_passback`、Chat 结果媒体提升等单格式策略；本轮 Chat 只迁移接口不扩能力。
- 插件/profile：工具白名单/上限、schema 特殊限制、额外工具、provider 策略。
- 核心：完全不理解工具语义。
- `is_error` 转文本前缀、媒体提升、思考回传、并行工具流的 wire 组织属于格式/协议族层，不塞进 IR 公共层；出现第二个真实复用再下沉。

## 四、迁移清单、批次和验收

### Batch A：纯结构重构，行为等价

- SDK：补齐三个格式的固定方法；旧签名升级；`PassRequest` 恒等和 L0/L1 选项规则；`DecodeStream`/`EncodeStream` 边界。
- 核心/插件：删 `plugin.Mode` 及 `core.Mode`/`devhost.Prepared.Mode`；`Once` 独立；`Input` 懒解析 + 构造方法；`Head.Raw`；统一 `reading` 状态；`core.side` 预置 IR；guard 非重入。
- 迁移所有上游：`conv/anthropic`（Sub/Key、count_tokens、quota）、`conv/codex`（WS/HTTP/TUI、raw reader）、`conv/antigravity`、`sdk/format/*` canonical upstream、`conv/deepseek` 测试；`sdk/devhost`；`core/coretest`（转发 Once、只读校验、懒解析）；`devkit/template`（`conv.go.tmpl`、`plugin_test.go.tmpl`）；`app/registry_test.go` 生成源码字符串；`app/drain_ws_test.go`；`test/compare1a`（Mode 调用）；`test/compare1b` 输入构造；`docs/sdk.md`、`docs/plugin-dev.md`。
- 验收：全仓编译和现有 golden/e2e/线上字节行为不变；生成插件模板编译；动态注册测试；懒解析/守卫/Once/除错用例见下表。

### Batch B：Codex 假设搬迁和协议修正（单独验收）

- `sdk/format/responses` 里的 Codex 订阅假设迁到 `conv/codex` 或显式选项：`NormalizeSchema` 的 Codex 清理、默认 `reasoning.effort=medium`、采样/输出上限不写（映射 `max_tokens→max_output_tokens`、`temperature`、`top_p`；`stop` 按协议/provider 能力映射或记不支持）、固定 `instructions/store/include/prompt_cache_key`、`strict:false`/推理 id 省略/`web_search` 开关策略。
- `Accept: text/event-stream` 按**实际出网是否流式**决定：客户端非流式但跨格式仍需向上游请求流式时仍要发；同格式非流式直通不发。
- 保留 `conv/codex/official.go` 自己的行为（含共享 `NormalizeSchema`/`DropUnsent`/`Effort` 调用）。
- Chat 不做新特性；只保持接口迁移。
- 验收：通用 Responses 跨格式参数正确；未开思考不注入 reasoning；不删合法 schema；Codex 官方路径原行为不变；负向和对比测试。

### 验收用例（Batch A 必须覆盖）

| 场景 | 要求 |
|---|---|
| 同格式恒等 | 除 Inspect 已有解析外，不额外解析、不 Decode、不复制请求体；返回原字节 |
| 跨格式重试 | 一个客户端请求所有尝试合计 Decode 一次；各尝试 IR 修改互不污染 |
| 跨格式失败后换同格式 | 已缓存 IR 不让下一次原文路径变成 IR 路径 |
| 懒解析失败 | 400、不发本次主请求、不换号；记录凭据失败/BeforeAttempt 时序差异 |
| Raw/Events 混用 | 未提交 → 500 converter error 不重试；已提交 → StreamError；core 与 devhost 一致 |
| RawReader Finish | 只内部观察，不输出 IR 事件；Flush/Meter 不断 |
| WS Header/Meter 早到 | 按 Head.Raw 保留；首帧前头不丢；预热不输出 |
| 首帧无内容断流 | 未提交可回退；已提交不重放 |
| 仅 Meter + Flush 旁路 | 成功，不判空回复 |
| count_tokens | 凭据失败、429、空回复都不换号、不刷新、不摘除 |
| Codex 流式同格式 | 官方请求重新组装、工具名一致、回复 Raw |
| Codex 非流式 | 上游流式、客户端整包、计量/错误不变 |
| devhost vs core | HTTP 输入输出、头、失败一致 |
| 模板/比较测试 | 生成插件能编译；迁移后断言能力不降 |

### 已知破坏性变化

- `plugin.Mode`/`RawRequest`/`RawReply` 删除，`Input` 字段改为懒解析构造方法；外部插件需要更新和重编译。
- `Codec.EncodeRequest` 等旧导出签名统一升级；同步改文档、模板和仓库调用方。
- 懒解析使“凭据失败”和“IR 解码错误”的优先级发生变化；Inspect 错误仍在选号前。
