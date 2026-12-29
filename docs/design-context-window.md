# 上下文超限错误处理和参考用例迁移计划（2026-12-23，修订二）

## 一、截图问题：我们也有，且有多个直达路径

截图：Codex CLI 收到 `502 API Error: Your input exceeds the context window of this model...`，客户端把它当服务端临时问题。

上下文超限是确定性客户端错误：统一成 HTTP 400、`invalid_request_error`、`code: context_length_exceeded`，保留上游 message；不重试、不换号、不冷却、不刷新、不摘除。普通 413 请求体过大仍按 413；普通 502 仍按原规则。

本地代码核对的路径：

1. `sdk/format/responses/up_errors.go`：SSE `error` / `response.failed` 由 `failureStatus` 推状态码，目前只认过载和限流，`context_length_exceeded` 一律 502；`parseErr` 只解对象，字符串 `errObj` 得不到消息；`response.failed` 在 `response.error` 为空或 `null` 时不回退读顶层 `error`。
2. `sdk/format/responses/up_errfields.go` 和 `up_errors.go`：有两套错误字段提取。`ErrorFields` 只认 `error` 对象和 `detail.code`，读不到字符串 `error`（Grok `[input_too_large]`）、顶层 `code/message`、`response.error`、`body.error` 和非 JSON 纯文本。
3. **直通主路径（截图实际路径）**：
   - `sdk/format/responses/upstream.go` 的 `RawReader` 和 `conv/codex/raw.go` 的 `rawReader` 不经过 `ParseError`。
   - HTTP 非 2xx：直接透传原状态和原 Body（`convert.RawFailure(e)` 或 `Failure{Status,Body}`），502 原样给 Codex CLI。
   - SSE `error` / `response.failed`：`Feed` 先把原帧放进 `out.Raw`，再算出 Failure；未输出内容时 `Failure.Body` 是包好的原错误体，已输出内容时上游原失败帧已经写进 `Step.Raw`。即使改了 `failureStatus`，客户端仍会收到原 502 或不带 `code` 的错误体，甚至泄漏 `response.failed` 里的 instructions/output/usage。
   - 整包回复（HTTP 200，`{"object":"response","status":"failed",...}`）由 `Watcher.wholeEvents` 识别失败，也在 `RawReader.Feed` 里先写原帧。
4. WebSocket：`conv/codex/ws.go` 的 `wrappedError` 只在有 `error` 对象时保留它，顶层 `code/type/message` 会丢；WS 握手、预热失败、正式回复失败都走 `main.Classify`/`Feed`；`lostPrev` 和 `Finish` 可能把信号改回 `RetrySame`/`RetryOther`。WS 回退 HTTP 不能用于上下文超限。
5. 调度：`conv/codex/classify.go` 对 502 包着的上下文超限只按状态码查表（`retry_other` 换号），`429`/`401` 等规则还会先命中；`sdk/format/responses/upstream.go` 的通用 `Signal` 同理，转换器配了 502 换号规则也会换号重试。

参考行为：
- CPA：`codexStatusErrorClassification`、`codexTerminalStreamContextLengthErr` 识别 code 和文字，流失败用 400；`TestNewCodexStatusErrClassifiesKnownCodexFailures`、`TestCodexExecutorExecuteSurfacesTerminalStreamError`、`TestCodexTerminalStreamContextLengthErr*`、`billing_config_error` 反例。
- sub2api：`isOpenAIContextWindowError` 只扫描错误字段（非 JSON 才扫全文），`shouldFailoverOpenAIUpstreamResponse` 对上下文超限不 failover；`response.failed` 带顶层/嵌套 error、已输出后失败、`thinking disabled 覆盖 output_config.effort`；它的非流式仍保留 502 是截图问题的来源，我们不复刻 502。

## 二、修复方案

### 1. 语义判断（`sdk/format/openai`）

增加纯函数 `IsContextLengthError(code, errType, message string) bool`，大小写不敏感：

- `code`/`errType` 强信号：`context_length_exceeded`、`context_too_large`、`context_window_exceeded`。
- `message` 明确短语：`context_length_exceeded`、`context_too_large`、`context_window_exceeded`、`maximum context length`、`max context length`、`prompt is too long`。
- `message` 组合：
  - 含 `context window` / `context length` / `context limit`，并且含 `exceed` / `too long` / `too large` / `too many tokens` / `too big`；
  - 含 `token limit` 和 `context`，并且含上面的超限词；
  - 含 `[input_too_large]` 或 `input_too_large`，并且还要有 `prompt` / `context` / `token` 这类上下文词和超限词（不能把图片/文件过大等普通 `input_too_large` 当上下文超限）。
- 不命中：`too many tokens` 单独出现；`context canceled`；`context deadline exceeded`；`too many tokens per minute`；`billing_config_error` 配“documentation mentions too many tokens”这类文字；`echo` 等非错误字段里出现的上下文文字（由第 2 节保证只取错误字段，非 JSON 纯文本才扫全文）。
- 优先级：明确上下文 code 可覆盖外层 HTTP 状态（包括 401/429/502/503）；明确的鉴权、停用、账单、额度错误码（如 `invalid_api_key`、`account_deactivated`、`billing_config_error`、`insufficient_quota`、`usage_limit_reached` 等）不因描述性文字被当上下文超限；普通包装（`upstream_error`、`server_error`）仍按明确的窗口超限文字识别。较弱的描述性短语（例如只说 “maximum context length is configured”）没有超限动作时不算。`conv/codex/classify.go` 的封号/停用账号判断保持在它之前，且 Codex Raw/转换 Reader 判成封号/停用时统一用 ParseErrorNoContext 生成错误体（不改写 400、不带完整事件附带字段），SSE/WS 已输出后失败也只写标准错误事件。

### 2. 统一错误字段提取（`sdk/format/responses`）

把 `up_errors.go` 的 `errorFields` 和 `up_errfields.go` 的 `ErrorFields` 合成一套结构化提取，供 `ParseError`、`Signal`、`Decoder.fail`、`RawReader`、Codex `classify`/`rawReader` 复用：

- 支持：`error.{code,type,message}` 对象、字符串 `error`、字符串 `detail`、`detail.code`、`response.error.{code,type,message}`、顶层 `code/type/message`、`body.error`（CPA 终端事件包装）、非 JSON 纯文本（截到 500 字节）；合法 JSON 数组/字符串只留展示用的原文，不参与上下文判断。
- 只从这些错误字段取文字；**合法 JSON 绝不扫描任意字段**（防 `echo` 误报）。非 JSON 才扫描整个 body。
- `ErrorFields` 保留现有字段（Code/Type/Message/Detail/ResetsAt/ResetsIn）；新增的字符串/顶层字段填到相同字段，现有按对象取值的调用保持兼容；`ErrorFields` 的 Message 为空时才用字符串 error/detail 等兜底？明确优先级：对象 error.message > 字符串 error > detail 字符串 > 顶层 message；code 同理 error.code > 顶层 code，type 同理。

增加 `ContextLengthError(status int, body []byte) (ir.ErrorInfo, bool)` 和 `IsContextLengthField(ErrorField)`：
- 用统一提取 + `openai.IsContextLengthError(e.Code,e.Type,e.Message)`，另外 `e.Detail`（`detail.code`）也参与判断。
- 命中返回 `ir.ErrorInfo{Status:400, Type:ir.ErrInvalidRequest, Code:"context_length_exceeded", Message:原 message（空时用 context_length_exceeded）}`。
- 其它情况返回 `false`，调用方保持原有逻辑。

### 3. `ir.ErrorInfo` 增加可选 `Code string`

- `ir.ErrorInfo` 加 `Code string`（可选，零值不影响任何现有格式）；错误种类 `Type` 仍用 `ir.ErrInvalidRequest` 等内部枚举；`convert.Failure.Code` 仍写 `string(info.Type)`，`Detail=info`，不改核心接口。
- `sdk/format/responses/clienterr.go`：`clientErrOf` 在有 `e.Code` 时用 `e.Code` 覆盖表里的 `code`（其它字段不变）；`ErrorBody` 输出该 code。`appendFailedError` 只在 `e.Code != ""` 时额外写 `"type":c.typ`，保持 `{"code","type","message"}`；没有 Code 的错误形状不变，避免全量改 golden。
- `sdk/format/chat/errors.go`：`ErrorBody` 同样优先写 `e.Code`（两行，不改 Chat 其它行为）；Chat 上游错误规范化不在本轮扩功能范围。

### 4. Responses 流/整包错误解析（`sdk/format/responses`）

- `failureStatus` 增加：识别到上下文超限返回 400；过载 503、限流 429、其余 502 不变。
- `Decoder.failEvent(full, legacyErr)`：用完整事件体做统一提取和上下文判断（保留 response.error/顶层 error/body.error/字符串 error 与外层 code 的组合），命中时 Body 记从完整事件统一提取出的标准错误字段（含 detail.code，不带 instructions/output/usage 等附带内容），供后续分类和规范化；非命中保留旧错误对象形状给客户端。Decoder 状态码保留推断的原始值，最终上下文错误由 ParseError/Reader 归一成 400。`response.failed` 按 `response.error → 顶层 error → body.error → 顶层字段` 回退，空对象、空串、null 都不算有效错误。Decoder 的 Body 是协议层中间体，最终客户端错误体由 `ParseError`/Reader/客户端 writer 生成，不声称 Decoder.Body 已经是规范化错误体。
- `ParseError` 命中上下文超限时返回规范化的 400 + `Code`，其它错误保持原状态/类型；`Signal` 在任何错误表/头/状态码规则之前调用 `ContextLengthError`，命中直接 `convert.Signal{Then: convert.Return, Reason: "context-too-large"}`，不冷却、不刷新、不摘除。

### 5. 直通读者（`responses.RawReader`、`conv/codex/raw.go`）

核心不改编排顺序；例外留在 Reader 和 writer：

- `Classify`（HTTP 非 2xx、WS 握手/包装错误）：先查 `ContextLengthError(e.Status, e.Body)`。命中返回 `convert.Verdict{Signal: Return, Failure: info.Failure()}`（`Failure.Body` 为空、`Detail` 是规范化 ErrorInfo，状态 400）；其它错误继续 `convert.RawFailure(e)` / 原状态原文。
- `Feed` / `Emit`（SSE `error`、`response.failed`、整包 `failed`）：
  - 先喂 `Watch.Feed`，检查 `Watch.Failure()`；命中上下文超限时，**不把当前原始事件/整包体追加到 `out.Raw`、不放进 `out.Events`**，清空本次可能的事件输出，设置规范化的 `out.Failure`（`Body` 为空、Detail ErrorInfo）和 `Signal=Return`，已在未提交状态时由核心回 400 JSON；已提交（之前已有内容）时由 `write`/`StreamError` 写一个规范化失败事件。禁止原失败帧和规范化事件重复输出。
  - 非上下文失败保持原行为：原帧照写、Failure 带原/包好的 Body。
  - `RawReader.Feed` 当前先 append `out.Raw` 再 `Watch.Feed`，改成先判断；`rawReader.Feed` 同理。`Emit`/`rawReader.emit` 中的失败分支也走同一判断。
  - 整包 200 `status: failed` 的上下文超限走同一路径（通用 `responses.RawReader` 非流式直通）；Codex 官方路径固定按 SSE/WS 解析，不解析整包 JSON，验收覆盖 HTTP 非 2xx、SSE 终端错误和 WS 错误。
  - 已输出后失败：只保留之前已写内容，再写一个精简的 `response.failed`（`output:[]`，不含原请求 instructions、上游失败帧里的 output/usage/原文）；转换路径 `replyEncoder.StreamError` 生成的错误事件也要保证不带原请求内容。`ErrorEvent` 已写空 output；`replyEncoder.StreamError` 保留之前输出项是否必要？为满足不泄漏原指令/失败帧数据，上下文超限的已提交失败统一用精简错误事件（不带之前输出项也可以；设计定为上下文超限走精简版，其它错误不变）。
- `conv/codex/ws.go`：
  - `wrappedError` 保留 `error` 对象；没有对象时把顶层 `code/type/message` 组成 `{"error":{...}}`；`error` 是字符串时写成 `{"error":"..."}`。
  - 握手失败、包装错误、预热失败、正式回复失败都走上面的归一化；`lostPrev` 和 WS→HTTP fallback 在命中上下文超限时不得覆盖 `Return`（`Finish` 只在 `Failure==nil` 时设 fallback，`lostPrev` 加上下文判断）。
  - WS `status:502` + 顶层 `code:context_length_exceeded`、WS 预热失败、正式已输出后失败都要覆盖测试。

### 6. 调度分类（`conv/codex/classify.go`）

在封号/停用账号判断之后、429/`classifyOrdered`/错误表之前，先调用统一提取 + `IsContextLengthError`；命中直接 `Return`，`Reason` 保持 `"codex.context-too-large"`，不冷却、不刷新、不摘除、不换号。`disable`、普通 401/429/过载/502 行为不变。

## 三、参考用例迁移范围

从 CPA/sub2api 拿能覆盖我们场景的用例，按场景改写，不照搬代码：

1. 上下文判断表（`sdk/format/openai` 或 responses 测试）：
   - code/type：`context_length_exceeded`、`context_too_large`、`context_window_exceeded`；
   - message：`Your input exceeds the context window...`、`maximum context length exceeded`、`prompt is too long: 210000 tokens > 200000 maximum`、`context token limit exceeded`、Grok `[input_too_large]` + prompt/context/token 文字；
   - 反例：`context canceled`、`context deadline exceeded`、`too many tokens per minute`、`billing_config_error` 的 too many tokens、普通 413、合法 JSON 的 `echo` 带 `context_length_exceeded maximum context length` 不当上下文超限。
2. 统一提取测试：`error` 对象/字符串、`detail` 字符串/对象、顶层 `code/message`、`response.error`、`body.error`、非 JSON 纯文本、空/null/HTML 502。
3. `sdk/format/responses` 流和整包失败：
   - SSE `error`（对象/顶层 code+message）、`response.failed`（`response.error`、`response.error:null` + 顶层 error、字符串 errObj）、`response.failed` 已输出后失败（单个精简事件、无原帧/instructions）；
   - 整包 200 `status:failed` + context_length_exceeded；
   - `ParseError` 和 `Signal`：context 归一化 400/code；普通 413/502/HTML 不变；配了 502 retry_other 的通用 `Signal` 遇 context 不换号。
4. Codex 分类和 raw/WS 路径：
   - `codex.classify`：502/429/401/413 包着的 context 都 Return（封号优先保留），reason `codex.context-too-large`；普通 401/429/过载不变；`billing_config_error` 不误判；
   - `responses.RawReader` 和 `codex.rawReader`：HTTP 502 context → 400 规范化 body、无 Retry/换号；SSE/WS 输出前 → 400；输出后 → 单个精简 `response.failed`，不泄漏原始失败帧；整包 200 failed → 400；非 context 保持原样；
   - WS：包装错误（对象/顶层字段）、握手、预热、正式已输出后；不触发 `MarkWSFallback`、`lostPrev` 重试。
5. `app` 层端到端（新增独立场景，不改旧 `stream-failed` 夹具之外的语义）：
   - 两个号的 Codex 订阅号，Responses 流式直通遇到 HTTP 502 / WS status 502 上下文超限 → 客户端 400 `invalid_request_error` + code `context_length_exceeded`，上游只收到 1 次主请求，第二号不用、无刷新/摘除；
   - Claude 入口（转换）流失败 → 400；Responses 非流式直通整包 failed → 400；
   - 通用 DeepSeek Responses 配 502 retry_other，遇上下文超限不换号、返 400；
   - 普通 502 仍换号/重试；普通 413 仍 413；
   - sub2api 的 `thinking: disabled` + `output_config.effort: high` → 不写 reasoning/include（Batch B 现有规则，只补测试）。
6. 不迁：模型名/温度剥离、模型目录/上下文窗口元数据、namespace/custom/tool_search/server tool、Responses→Claude 专用修复、Chat 转换功能扩展。

## 四、预期改动的 golden 和验收

- `test/compare1a/testdata/golden/parse_errors.json.gz`：`body04`（context_length_exceeded）在非 400 状态改成 400（15 个组合），其余不变。
- `test/compare1a/testdata/golden/signals.json.gz`：`body04` 的 10 个组合（401/header0-6 原先 `codex.401`，429/header1-3 原先窗口摘除）改为 `Return` + `codex.context-too-large`，其余不变。
- `test/compare1a/testdata/golden/streams.json.gz`：`synth19`（上下文超限）4 个回复 502 → 400，Responses 回复核对 code/type/error body 形状。
- `app/testdata/golden1b/codex-e2e.json`：`stream-failed` 第一个 Claude 回复 502 → 400；旧夹具仍保留，新增独立上下文失败端到端用例（避免原三个请求共用一条假回复造成的假覆盖）。
- 全量测试（sdk 和根模块 skip `TestUseCardCodex`）、`scripts/check-layers.sh`、`git diff --check` 通过。

## 五、不改的东西

- 不改核心接口、Batch A/B 的 `Input`/`Head.Raw`/`Once`/五方法、错误表配置格式。
- 不新增 profile/provider 判断；不把 Grok 或 CPA 专属逻辑写进通用包。
- 不扩 Chat 转换功能（只让 `chat.ErrorBody` 消费可选 Code）；不迁模型相关规则或 Responses→Claude 的大批专用修复。
