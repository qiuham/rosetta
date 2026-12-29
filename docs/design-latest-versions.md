# 最新官方客户端版本对齐方案（2026-12-23，修订三）

目标拆成三批，避免把“版本号”“形状字段”“重试状态机”混在一起：

- **Batch A（已实现，未提交）**：Codex 0.180.0 可表示报文字段对齐（不伪造无法建模的 sampling lineage）。
- **Batch B（已实现，未提交）**：Codex 0.180.0 WebSocket fallback 状态机（5 分钟临时回退、426 整会话禁用）。
- **Batch C（已实现，未提交）**：Claude Code 2.1.358 官方形状对齐（按本机隔离抓包 + 二进制核对更新）。
- **Batch D（已实现，未提交）**：Codex 0.180.0 turn-state 跨请求对齐（逻辑轮 OnceLock、WS client_metadata 携带、预热 token 进正式帧、失败 FailureState 写回）。
- **Batch E（已实现，未提交）**：Codex 0.180.0 响应排除头（`x-codex-exclude`、`x-codex-exclude-stream-fields`）对齐。
- **Batch F（已实现，未提交）**：Codex 0.180.0 `sampling_request_id` 生命周期与请求体内位置对齐。
- **Batch G（已实现，未提交，外审通过）**：Codex 0.180.0 官方 OAuth 直连报文剩余对齐（x-codex-installation-id 握手头、头顺序、predecessor_response_ids）。

已核实版本：Claude Code `2.1.358`，Codex `0.180.0`（npm latest）。

## Batch A：Codex 0.180.0 可表示报文字段

依据 `codex-rust-v0.180.0` 源码与 0.172.0 的对比（临时源码在任务 tmp `codex172`、`codex180`）：

### 1. 版本和测试版本迁移

- `conv/codex/official.yaml` 的 `client_version` 改 `0.180.0`，注释改 0.180.0 样本路径 `testdata/private/official/codex/0.180.0/`（没有样本时 `TestOfficial*` 跳过并记入跳过清单）。
- 同步 `testsupport/fakecodex`、`admin`、`app`、`conv/codex` 测试里的版本字面量和最低版本 fixture；核对模型清单 URL 的 `client_version` 行为。grep 清零仍写 `0.172` 的生产默认、测试默认、样本注释和请求头期望：`conv/codex/{official.go,conv.go,ws.go,tui.go,credits.go,quota.go,official_test.go,official-allow.yaml,tokens_test.go}`、`testsupport/fakecodex`、`app/{registry_test.go,sync_test.go}` 等；历史版本说明保留时必须标“0.172 历史样本”。
- 旧 0.172.0 样本不再作为当前验收路径；公开固定输入回归改成 0.180.0 期望，并在注释注明依据是 0.180.0 源码，不再标 `HEAD 239e9d4`。

### 2. `client_metadata` 和 turn metadata

按 0.180 源码（`responses_metadata.rs`、`client.rs`、`session/turn.rs`）：

- `client_metadata["originator"]`：HTTP 主请求、WS 主请求、预热帧都写；值用生效 originator（`h.orig`，exec 是 `codex_exec`，TUI 是 `codex-tui`），由调用方传入 `officialRequest`，不复制请求头字面量。
- `mcp_attribution`：0.180 的 Responses `client_metadata` / turn metadata 不再发这个键；结构字段、默认值和旧配置兼容一并删除，配置里再写 `mcp_attribution` 按未知键拒绝。
- `sampling_request_id`：0.180 源码表示一次逻辑 sampling 的随机 UUID（同 sampling 重试复用，新 sampling 新值），不是由会话/轮次确定性计算的值。Rosetta 当前没有 Codex 的 sampling 对象生命周期；Batch A 不伪造确定性 ID，也不发这个字段（HTTP/WS/预热都省略，作为已知缺口记录），以后单独定义逻辑 sampling 状态和重试/新轮次边界后再接入。
- `predecessor_response_ids`：只来自 pending lineage/reports，不是 `previous_response_id`；无状态网关本批不建模 lineage，省略这个字段。它和 `sampling_request_id` 都是已知能力缺口，不在 golden 里伪造为已产生；官方样本对照时列为“Rosetta 不产生、非实现错误”。
- `ws_request_header_oai_client_session`：仅 WS、Turn、路由允许 session attribution 且捕获到客户端 session 时写；CLI 默认没有，本批不实现，始终不写；测试锁住 HTTP 主请求、WS 预热、WS 正式首轮都无此键。
- 其余 wire 常量核对无变化：`ResponsesApiRequest` / `ResponseCreateWsRequest` 字段顺序、`openai_beta` (`responses_websockets=2026-02-06`)、`beta_features` (`remote_compaction_v2`)、`reasoning.context` (`all_turns`)、`access_programs`、`responses_lite`、`user_agent` 模板、`quota_path`/`credits_path`、`prompt_cache_options`/`request_country`（本批不发）。`x-codex-turn-metadata` 的核心字段沿用 0.172 形状。

### 3. 本批不做

- WS fallback 状态机（临时 5 分钟回退、426 整会话禁用、与核心 `RetrySame`/`MarkWSFallback` 的交互）→ Batch B，另补 0.180 断连/426 样本再改。
- Claude Code 2.1.358 生产配置在 Batch C 改。

## Batch B：Codex WebSocket fallback 状态机（已实现）

按 Codex 0.180.0 源码（`codex-rs/core/src/client.rs`：`WEBSOCKET_FALLBACK_COOLDOWN = Duration::from_mins(5)`、`HttpFallback::{Until,Session}`、`retry_websocket_at_request_start`、`force_http_fallback`、`try_switch_fallback_transport`、`websocket_connection`；`core/src/responses_retry.rs`；`protocol/src/error.rs`；`codex-api/src/endpoint/responses_websocket.rs`）：

1. **统一的 Codex 会话状态 codec**
   - `conv/codex` 用一个 `sessionState` JSON 结构管理 TUI 增量状态与传输 fallback 状态：`{r,n,h,a,p, http_until_ms?, ws_disabled?}`（前五项照现有 `wsState`，加 `omitempty`；`http_until_ms` 存 Unix 毫秒避免亚秒截断；`ws_disabled` 为 bool）。读取缺字段按零值、坏 JSON 按空状态（沿用 `planWS`）；写入整份编码。
   - `shapeFor(a)`：先看 `shapeOf(BaseURL)`；本应走 WebSocket 时，带 `MarkWSFallback` / `MarkWSDisable` 重试标记，或会话状态 `ws_disabled`、或 `a.Start.UnixMilli() < http_until_ms`，这次改走 HTTP（所有请求都读传输回退态；TUI 附带请求在 426/冷却期间也走 HTTP，不会自己握手再失败把主会话状态抹掉）。用 `a.Start`（同一请求各次尝试不变）而不是 `a.Now`，对齐官方只在请求开始重新评估 `retry_websocket_at_request_start`，同一请求内 HTTP 等待跨过 5 分钟也不弹回 WS；`a.Start` 等于 deadline 即恢复 WS。
   - 后续 HTTP 回退请求保留原 `http_until_ms`（不滑动延长），不设置新的冷却；只有新的 WebSocket 临时失败才写入 `now+cooldown`。`ws_disabled` 设置后清 `http_until_ms`。
   - `ownsState = !tui || mainClass(a.Class)`：只有 exec 请求和 TUI main 读写/清除会话状态；TUI 附带请求（title/quota/followup/subagent）不写 `Step.Session`/`Signal.Session`（不破坏主会话的 `wsState`），读回退态、走 HTTP 回退时保持旧状态。实现时补强：附带请求所有传输路径都置 `OutRequest.KeepSession=true`（不只 HTTP 回退，保留的是主会话已有状态、不代表附带请求能更新它），否则附带请求在 WS 上无输出断连时 `settle` 会因没有新状态而忘掉主会话状态。
   - 字段合并/清理规则：WebSocket 临时失败或握手 426 时清掉 TUI `r/n/h/a/p`（连接连续性断了，旧 `wsState` 不再用），只留 fallback 字段；HTTP 回退成功保留会话里已有的 TUI/fallback 字段（不丢字段）；WebSocket 恢复成功清 `http_until_ms`/`ws_disabled`，TUI main 写新的 `wsState`，exec 保留其它字段只清 fallback。非 TUI WebSocket 成功也显式 `Step.Session` 写回清理后的状态（只有构造时状态带过 fallback 字段且 `track==nil` 且 `ownsState` 才清，避免 TUI 附带请求误抹主请求状态）。
2. **核心的通用出口（不改 `Step.Session` 的“成功才落盘”契约）**
   - `convert.Step.Session []byte` 保持现状：仅尝试成功且读者给了值时写入；不把失败时的 `Step.Session` 落盘（防止 Anthropic/Antigravity/Codex 早期 `Feed` 写过的半成品状态被截断尝试误存）。
   - 新增 `convert.Signal.Session []byte`（可选）：转换器主动判定的失败（`Finish` 无输出断连、`Classify` 握手 426）在 `Signal` 里带完整新状态；`core.settle` 在 `res != nil && !res.canceled && res.sig.Session != nil` 时写入它（并照旧关闭借出的连接、清掉留着的连接 `forgetHeld`）。
   - 新增 `convert.OutRequest.KeepSession bool`：Codex 本该走 WS、本次改走 HTTP 时（以及 TUI 附带请求不拥有会话状态时）置真；`core.settle` 失败且没有 `Signal.Session` 时，若 `KeepSession` 为真就保留这个会话在节点上的旧状态（仍关闭借出的连接并 `forgetHeld`），否则照旧忘掉。一次覆盖 HTTP 回退遇建连失败、超时、客户端取消、非 2xx、SSE 失败、上下文超限等全部失败路径，不丢 `ws_disabled`/`http_until_ms`。
   - HTTP 回退成功由包装读者在 `Finish` 成功时把编码后的状态交 `Step.Session`（保留原截止值；`ws_disabled` 时原样回写以刷新 `core.Session` 的 1 小时空闲 TTL；`http_until_ms` 不延长截止值）。`core.settle` 成功时照旧仅在 `Step.Session != nil` 时写入，nil 保持原状态；失败时只有 `Signal.Session` 或 `KeepSession` 才保留/更新状态，否则忘掉（Anthropic/antigravity 行为不变）。
   - `core.Session` 键仍是调用方+粘性键+节点：同节点 `RetrySame` 能看到状态；`RetryOther` 换节点后状态不可见（新节点按无状态处理，可尝试自己的 WS）；426 的“整会话禁用”近似为“这个节点上的会话”。状态随 `core.Session` 默认 1 小时空闲 TTL（活跃会话成功回写会刷新 `At`；闲置、进程重启、换节点后失效），注释和测试写清。
3. **失败分类与状态转换**
   - **临时回退（5 分钟）**：WebSocket 预热 EOF/没完、或正式请求一个字没回就断了（`wsReader.Finish` 条件收紧为 `!complete && !w.flushed && !out.Flush && out.Failure == nil`；上下文超限不触发）、或服务端 Close Code 1009（核心 `wsFrames.Next` 已把任意 `*WSCloseError` 转成 `io.EOF` 交 `Finish`，无需改核心）：返回 `RetrySame Times:1 Marks:[MarkWSFallback] Reason:"codex.ws_fallback"`，`ownsState` 时 `Signal.Session` 写 `http_until_ms = now + cooldown`（清 TUI 字段）。本地 `errWSTooBig`（收到的服务端消息超过本地上限）不是官方 `WebsocketMessageTooLarge` 路径，不改核心行为。
   - **426 整会话禁用**：`wsReader.ReadHead` 记下握手状态；`wsReader.Classify`（核心只在非 101 握手时调用它）仅当 `e.Status == 426 && headStatus != 101` 时处理：先调用 `w.main.Classify(e)` 保留合法 `Failure` 和格式，再覆盖 `Signal` 为 `RetrySame Times:1 Marks:[MarkWSDisable] Reason:"codex.ws-426"`，保留 turn-state 标记，`ownsState` 时设 `Signal.Session = ws_disabled=true（清 TUI 字段、清 http_until_ms）`。覆盖错误表原有信号（即使表里配了别的信号）；HTTP POST 426 走普通 reader、WS 流内包装错误 `status:426` 走 `w.main.Classify`，都不触发握手禁用。同一次请求同号立刻改走 HTTP。
   - **重试标记透传**：HTTP 回退请求（无会话状态或复用状态）在后续同请求 `RetrySame`（如 400 strip_thinking、401 刷新）时，`reader`/`rawReader` 把当前尝试已有的 `MarkWSFallback`/`MarkWSDisable` 与 turn-state 标记一起带到新信号，避免 `c.marks` 被整体替换后弹回 WS（无 StickyKey 请求也安全）。
   - **HTTP 回退 reader**：本应走 WS 但 `shapeFor` 选 HTTP 时总是置 `OutRequest.KeepSession=true`（TUI 附带请求也置，失败不抹主会话状态）；`ownsState` 时包装原 reader：Build 解码 `a.Session`；`MarkWSDisable`/已有 `ws_disabled` → 禁用（清 until）；已有未来 `http_until_ms` 按 `a.Start` 判断仍有效 → 原样保留；否则带 `MarkWSFallback` → 设 `a.Now+cooldown`。包装读者只在 `Finish` 成功时交 `Step.Session`；失败靠 `OutRequest.KeepSession` 保留原状态。`!ownsState` 不写 `Step.Session`。HTTP POST/流内 426 不会触发禁用。
   - **明确不回退的路径**：预热里的显式错误事件（429/5xx 等）、预热缺回复编号、上下文超限、`lostPrev`（`previous_response_not_found`）保持原有分类/信号，不触发临时回退；`Finish` 仅在 `out.Failure == nil` 时补 fallback，`lostPrev` 仍是同节点再试且上下文不覆盖。WebSocket 拨号 TCP/TLS 失败、无关闭帧 TCP reset（`sendFailed`/`broken`）仍按核心 `RetryOther` 换节点；握手上限头 `x-codex-websocket-max-message-bytes` 发送前预判不做（服务端 Close 1009 已由无输出断连兜底）；`Retry-After` 延长冷却（官方 `max(5m, server deadline)`）和“stream 错误重试耗尽后改 HTTP”本批有意不做，列为已知边界。
4. **选项**：`ws_fallback_cooldown: 300`（Codex `Wire`，秒；默认照官方 5 分钟；Validate 要求 >0；直接构造未校验 Options 时 `<=0` 兜底 300）。只影响状态机，不改任何请求字节。
5. **验收测试**
   - 核心：`Feed` 提前写 `Step.Session` 后截断/报错/客户端断开不落盘；`Signal.Session` 失败写入新状态；`OutRequest.KeepSession` 失败保留旧状态；两者都关闭借出/留着的 held WS 连接（`forgetHeld`）；成功 `Step.Session` 照旧；同节点/换节点/不同调用方键隔离。
   - WS 无输出断连：首个请求 WS 失败→同号 HTTP 重试成功；客户端只看到一个成功回复；失败步 `Signal.Session` 写 `http_until_ms`；后续 HTTP 回退成功刷新 TTL 但不延长截止值；`a.Start == deadline` 精确恢复 WS；同一请求内 HTTP 等待跨过 deadline 不弹回 WS；无 StickyKey + 401 刷新/`strip_thinking` 保持 MarkWSFallback。
   - 426：WS 握手 426（错误表即使配成别的信号、`MaxAttempts=1` 时 Failure 仍非 0）→ 同号 HTTP；记 `ws_disabled`；同会话后续请求（时钟超过 5 分钟）直接 HTTP 无握手；HTTP POST 426、WS 流内包装 426 都不禁用；握手 426 后 HTTP 回退再失败（网络/非2xx/SSE/上下文超限）仍保留禁用；`reader` 和 `rawReader` 两条路径都测。
   - 临时失败后恢复 WS：<5 分钟后续请求 HTTP；之后重新握手 WS 成功，WS 成功清 `http_until_ms`（非 TUI 和 TUI main 都测）；TUI 已有 `wsState` 时 WS 断连/426 清旧 `wsState`、held 关闭，恢复时重新预热；TUI 附带请求不清主请求 `wsState`。
   - 预热与交互：预热 EOF 触发临时回退；预热显式错误/缺编号/上下文超限不触发；`lostPrev` 仍 RetrySame 且上下文超限不覆盖；`ws_fallback_cooldown` 校验。
   - 假上游 `fakecodex` WS 握手支持 426；app 端到端覆盖上述四组（含时钟推进、会话隔离）。
6. **不改**：Batch A 报文形状、错误表、上下文超限归一化、既有同号/换号策略；不改核心的 HTTP/WS 报文层。

### Batch B 实现记录（2026-12-24）

- 新增 `conv/codex/state.go`（`wsState` codec：TUI 续传字段 + `http_until_ms` / `ws_disabled`）；`conv/codex/conv.go` 实现 `shapeFor`/`httpRequest` 回退包装、`Wire.WSFallbackCooldown` 与校验；`conv/codex/ws.go` 实现 `MarkWSDisable`、握手 426 覆盖信号（保留 Failure 与 turn-state）、`wsReader.Finish` 临时回退/成功清理、`Reader`/`rawReader` 重试标记透传（`carryWSMarks`）。
- 核心 `core/attempt.go` 的 `settle` 支持 `Signal.Session`（失败写新状态）与 `OutRequest.KeepSession`（失败保留旧状态），两者仍关闭借出/留着的 held 连接；`Step.Session` 维持只在成功时落盘。
- 选项 `conv/codex/official.yaml` 加 `ws_fallback_cooldown: 300`；`Validate` 要求 >0，运行时 <=0 兜底 300。
- `testsupport/fakecodex/ws.go` 支持 WS 握手回 426；`Reply.CloseCode` 可指定无结束事件时的关闭码（测 1009）。
- `wsReader.Feed` 从 `response.metadata` 和 `codex.response.metadata` 的 headers 提取 `x-codex-turn-state`；临时回退信号和 426 信号都带上 turn-state 标记，HTTP 回退请求继续带这个头。`carryRetryMarks` 在 RetrySame 时保留本次尝试已有的全部重试标记（fallback/disable、turn-state、`strip_thinking`、`MarkRefreshed`）；新回复带的 turn-state 会盖掉旧的（`withTurnState`），`lostPrev` 也保留已有标记；`Finish`/426/`lostPrev` 统一处理。`httpFallback` 去掉恒真 `ownsState`；`ReadHead` 不重复设 turn-state；`record` 记 `recorded`，TUI 完成缺回复编号时 `Finish` 清过期 fallback。
- 最终外审（openai、agy）复核通过；`TestTUIWSFallbackE2E` 改成第 1 轮成功建 `wsState`+held、第 2 轮复用连接遇 Close 1009 回退并恢复预热；核心补客户端取消、借出 held 未复用关闭、TTL/caller 隔离；app 补 426 跨 1 小时 TTL 刷新。
- 测试：`conv/codex/fallback_test.go`（deadline/冷却不延长/426 握手与 HTTP/流内 426/预热与上下文边界/标记与 turn-state 透传/raw 路径/TUI 主副请求状态与恢复）、`core/session_signal_test.go`（Step.Session 提前写入不落盘、Signal.Session、KeepSession 各种失败路径、held 关闭）、`app/fallback_test.go`（端到端临时回退与恢复、真实 Close 1009、426 禁用与会话隔离、426 MaxAttempts=1、426 后 HTTP 再失败保留禁用、TUI 回退恢复）。
- 已知边界照方案：`Retry-After` 延长冷却、stream 错误重试耗尽后改 HTTP、`x-codex-websocket-max-message-bytes` 发送前预判本批未做；426 的禁用按节点上的会话近似（`core.Session` 键）。

## Batch D：Codex 0.180.0 turn-state 跨请求对齐（已实现）

依据：Codex 0.180.0 源码 `core/src/client.rs`（`ResponsesTurnState` / `ModelClientSession::turn_state`、`build_websocket_headers` 不传 turn_state、`build_responses_headers` 给 HTTP 请求加 `x-codex-turn-state` 头、`open_model_response` 组装 WS 请求体时把 `x-codex-turn-state` 放进 `client_metadata`）、`codex-api/src/endpoint/responses_websocket.rs`（101 握手回复头、WS `response.metadata` 的 header）、`codex-api/src/sse/responses.rs`（HTTP 回复头；HTTP SSE 事件不取 turn-state），以及官方测试 `core/tests/suite/turn_state.rs`（含 HTTP 截断后 header token 仍进下一请求）、`agent_websocket.rs`（预热响应 metadata 的 token 会进同次正式请求）、`client_websockets.rs`、`client_websockets_runtime_auth.rs`。

### 现状缺口

1. 现在 `x-codex-turn-state` 只在本请求内 `RetrySame` 的重试标记里带；跨请求（同一轮的工具跟进、WS→HTTP 回退后的下一请求、HTTP 回退后的下一请求）丢失。官方 `ModelClientSession` 每轮持有一个 `OnceLock<String>`：同一逻辑轮内第一个响应/预热给的 token 要一直回放，同轮后续响应再给新值要忽略；新一轮从空开始；换凭据 owner 也清空。
2. WS 现在把 `x-codex-turn-state` 写在握手请求头（Batch A 标注“推断，照 HTTP”）；官方 WS 握手头不带它，WS 请求体 `client_metadata["x-codex-turn-state"]` 带；而且官方预热响应里学到的 token 会写进同一连接随后发送的正式帧。
3. HTTP 响应头、WS 101 握手回复头、WS 的 `response.metadata` 里的 turn-state 都没进会话状态；只有 WS 当前 attempt 内部记住了。

### 方案

1. **状态字段、轮次与 `turnTracker`**
   - `conv/codex/state.go` 的 `wsState` 增加 `Turn string json:"turn,omitempty"`、`TurnState string json:"turn_state,omitempty"`。`Turn` 只在 `TurnState` 非空时写；没有 token 且没有旧 token 要清时老状态字节不变。
   - 轮次身份复用现有 `turnOf(r, x)` 的 turn_id（和 `x-codex-turn-metadata` 的 turn_id 同源，按逻辑用户轮计算，工具跟进不递增、新用户消息递增）；Build 在 `officialRequest` 之前算好 turn。
   - `turnTracker`（新，`conv/codex/state.go`）持有本次请求的状态机：`turn`、`base wsState`（已按当前 turn 同步、保留 TUI/fallback 字段）、`token`（本轮已接受）、`ownsState`、`dirty`（需要写回）、`accepted`（本次 attempt 新接受 token）。所有来源（HTTP 响应头、WS 握手头、WS metadata、retry mark）只能经唯一入口 `observe(tok)`；`observe` 见 `token` 已非空就忽略（OnceLock），空时才接受并写 `base.Turn=当前turn`、`base.TurnState=tok`、`accepted=true`、`dirty=true`。
   - 只 `ownsState` 请求创建持久 tracker（exec、TUI main）；TUI 附带请求没有持久 tracker，但仍用本地 OnceLock 逻辑处理同一请求重试 token（不读、不发、不写持久 token）。
   - tracker 初始化：解码状态；**仅当旧状态 `(Turn != "" || TurnState != "") && Turn != 当前turn` 时**清 `Turn`/`TurnState` 并标 `dirty`（避免原本无 token 的请求被误判换轮而写空 `{}`），保留 TUI/fallback 字段；`Turn==""` 且 `TurnState!=""` 无法证明属于当前轮，保守清 token。token 优先级：**状态里当前 turn 的 token > 本次尝试重试标记 `turn_state=` > 空**；采用重试 mark 时写 `Turn=当前turn`、`TurnState=mark` 并标 `dirty`。所有 reader 构造时都把本轮生效 token 填入本地 `turnState`（side 没有持久 tracker 时从 marks 填；`Replay`/`ReplayWS` 零值 tracker 安全），这样同轮普通 `RetrySame` 没拿新头时 `carryRetryMarks`/`withTurnState` 也不会丢 token。
   - `clearTUI`/`setTempFallback`/`setDisabled`/`clearFallback` 都在 base 上操作、不清 turn 字段；字段真变化时标 `dirty`（包括清掉旧 fallback 的 `hadFallback`）。`record`/成功清理显式 `st.clearFallback()`，不要在构造新结构体时顺带丢字段。
   - Build 构造 `turnTracker` 时先把状态合并逻辑写清楚：**observe → 合并进 base → fallback/TUI 字段 mutation → 序列化**。WS 的 fallback/426 在 `Signal.Session` 前同样按这个顺序；预热 metadata 的 observe 也要先写进 base，再继续 prewarm 发正式帧。
2. **请求携带位置（对齐官方）**
   - HTTP：继续在请求头写当前生效 token（`headers.http`），请求体 `client_metadata` 不变。
   - WS：`headers.ws` 不再写 `x-codex-turn-state` 握手头（`WSHeaderOrder` 从 yaml 顺序表删掉）；`officialRequest` / `encoder` 接收生效 token，`clientMetadata` 只在 `shapeWS` 且 token 非空时写 `client_metadata["x-codex-turn-state"]`。
   - **预热 token 进正式帧**：`officialBody` 记录 `client_metadata` 的插入偏移/范围；首次预热（Build 时无 token）的响应 metadata 若 `observe` 到 token，`wsReader.prewarm` 生成正式帧 `frame(id)` 时在注入 `previous_response_id` 的同时补写 `client_metadata["x-codex-turn-state"]`（原帧已有不重复写）。已有 token 时预热帧和正式帧都带上。
   - side 请求不发持久 token；同一请求 RetrySame 标记仍可用（本地 OnceLock）。
3. **响应捕获（统一走 `observe`）**
   - HTTP：`reader`/`rawReader.ReadHead` 看到响应头 `x-codex-turn-state` 就 `observe`（错误状态也捕获；只要响应带了 token 就保留，避免 401/429/5xx 或 2xx 后截断时丢）。HTTP SSE 事件不取 turn-state。
   - WS：`wsReader.ReadHead` 只在**新握手**（`!reused`）捕获 101 响应头；核心 `Reuse` 时会把建连时缓存的旧握手响应头再交给 `ReadHead`，不能当新来源（TUI 新一轮复用连接时不能被上一轮 token 污染）。`wsReader.Feed` 的 `response.metadata` 与 `codex.response.metadata` headers 经 `setTurnStateFrom` 调 `observe`（预热和正式都算）；JSON headers 名字大小写不敏感、值兼容字符串或字符串数组取首项。
   - 每类 reader 的本地 `turnState`/`w.turnState` 初始化为 tracker 已接受 token；`observe` 接受新值时同步更新，被 OnceLock 忽略的新值不改本地值。tracker 为 nil（side/无状态）时保留本地 OnceLock 行为。
4. **写回矩阵（只 ownsState；`Step.Session` 绝不在 Feed 写；只有最外层 reader 有权落盘）**

   | 路径 | 成功 | 失败（核心会缺读者信号时也覆盖） |
   |---|---|---|
   | HTTP `reader`（converted） | `Finish()` 且 `complete && Failure==nil`：`out.Session=tracker.bytes()`，条件是 `dirty || TurnState!="" || base.hasFallback()` | 失败步 `emit`/`contextFailure`/`Classify` 可给 `Signal.Session`；截断/读错由可选 `FailureState` 接口覆盖（见下） |
   | HTTP `rawReader` | 同上（`Finish()` 成功） | 同上 |
   | HTTP fallback（shapeWS 但改走 HTTP） | `httpFallback` **不保存 `state []byte` 快照**，持动态 `*turnTracker`/base；`Finish` 成功从当前 tracker 序列化交合并 base（保留原 fallback 截止值、换轮清 token） | `ReadHead`/`Feed`/`Classify`/`Finish` 失败路径若 `tracker.dirty`，从当前 tracker 序列化写 `Signal.Session`；没有新状态才交给 `KeepSession` |
   | WS `wsReader`（exec/TUI main） | TUI main 的 `record` 在 base 上显式 `clearFallback()`、写 `r/n/h/a/p`；exec 成功 `Finish` 写合并/清理后的 base；条件 `dirty || TurnState!="" || hadFallback` | `Finish` 临时回退：先 observe 进 base，再 `setTempFallback`，`Signal.Session=base.bytes()`；`Classify` 426 同理 `setDisabled`；其他失败若 `tracker.dirty`：序列化前 `clearTUI()`（失败后连接/续传状态不保留），保留 Turn/TurnState 与 fallback 字段，写 `Signal.Session` |
   | TUI side | 不写 token | 不写 token（KeepSession 保留主状态） |

   - **只有最外层 reader 有落盘权**：WS 的 `warm`/`main` 内层 reader、HTTP fallback 包裹的内层 reader 都不写 `Step.Session`/`Signal.Session`，只共享同一个 tracker 的 `observe()` 与生效 token；避免内层覆盖外层 TUI/fallback 合并结果。
   - **核心通用出口补一个可选接口**：`convert.FailureState`（`FailureSession() []byte`）。`core` 在 `send` 失败（非取消）、`res.sig.Session == nil` 时检查 reader 是否实现它，非 nil 就赋给 `res.sig.Session` 再 `settle`。这样 HTTP 200 响应头先给 token、随后流截断（`Finish` 返回 incomplete、核心自己构造 Truncated/empty_body）或网络读错（`reading.broken`，不调 Finish）也能按 `tracker.dirty` 写回 token；没有新 token/状态变化时返回 nil，普通失败忘掉规则不变。`FailureState` 只负责状态字节，不改变核心原有 Failure/outcome/T信号语义。核心补对应单测（截断/读错/取消/普通失败）。
   - `Signal.Session` 里写回的是合并后的整份 `wsState`：`observe`/fallback 变更先合并进 base；失败写回前 `clearTUI()`（避免保留失效的 `Resp`/`N`/`Hist`/`Reply`/`Props`，TUI main 的 fallback/426 本来就清 TUI）；成功写回换轮清掉旧 token 时如果 TUI/fallback 仍在，写出不带旧 `Turn`/`TurnState` 的合并状态。`TurnState` 新值只在本轮首次取得时写入。`KeepSession` 只在没有 `Signal.Session` 时兜底，有 `Signal.Session` 优先写新状态。
5. **边界与不改**
   - 轮次边界用现有 `turnOf`（请求历史推算的 turn_id）近似官方客户端每轮一个 `ModelClientSession` 的生命周期；两个不同逻辑轮如果请求历史计数/turn_id 相同（例如完全相同的单条请求）会被当作同轮，这是无状态网关的已知边界。
   - 换账号/节点：session key 含 node，换节点状态隔离；同节点凭据刷新不改变轮次 owner；如以后同节点换 owner 需要清空，另行建模。
   - Batch A 已记录的 `sampling_request_id`/`predecessor_response_ids`/WS client session attribution 仍不做；Batch B 已知边界（`Retry-After` 延长冷却、stream 错误重试耗尽后改 HTTP、握手 `x-codex-websocket-max-message-bytes` 预判）仍不做；错误表、上下文超限、fallback 时长/状态机不变。
   - 老状态没有 Turn/TurnState 时字节/行为不变（golden 不动）；只有新 token 或换轮清 token 才出现新字段或清理写回。现有测试需同步：WS 握手头带 token、同轮新头覆盖旧 token 的断言改为新位置/OnceLock 忽略。
   - 注意同轮请求在非 fallback 路径遇 `RetrySame` 且没拿新 token 时，`settle` 默认忘掉状态；下一次 attempt 靠 `Marks` 里的 `turn_state=` 救回，因此必须保证所有 reader 构造时把本轮生效 token 填入本地 `turnState`。

### 验收

- 单测（conv/codex，reader/rawReader/WS/TUI/fallback）：
  - 位置：HTTP 请求带 `x-codex-turn-state` 头、WS 握手头不带、WS 预热/正式 `client_metadata` 在 token 非空时才带；老测试无 token 的字节/golden 不变；同步旧测试断言。
  - 捕获与持久：WS 101 头仅新握手（Reuse 不重复、不误吸旧握手头）、WS 两种 metadata（headers 大小写/数组兼容）、HTTP 响应头（含 2xx/401/429/5xx）；HTTP SSE 事件不捕。第一轮响应/预热 token 进 Step.Session；**预热响应的 token 要出现在同一次尝试随后的正式 WS 帧 client_metadata**；同轮下一请求发送；同轮后续新 token 被忽略（OnceLock）；新用户轮清 token 不发；旧轮状态加 TUI/fallback 字段时只清 turn 字段；原无 Session 的普通无 token 请求不产生空 `{}` 条目。
  - 来源顺序（HTTP/raw 都测）：HTTP 响应头 ts-1 后同轮下一请求头 ts-2 → 仍带 ts-1；WS 101 ts-1 后 metadata ts-2 → 仍 ts-1；预热 metadata ts-1 后正式响应 metadata ts-2 → 仍 ts-1；HTTP fallback 成功/失败同时捕获新 token 合并正确。
  - 失败：token 后 429/5xx（HTTP）、流内错误、HTTP 200 截断/读错（FailureState）、连接截断（临时 fallback）、426（握手）都用 Signal.Session/核心出口保留 token 并与 fallback 字段合并；失败写回清 TUI 字段（含 lostPrev）；普通无 token 失败仍按原规则；TUI side 轮次状态不变；无 StickyKey 不创建条目；TTL 只刷新已有 key。
  - TUI：主请求增量 + turn 字段共存；fallback 清 TUI 保留 turn；恢复 WS 后带原 turn；恢复成功后旧 `http_until_ms` 被清且写回；附带请求期间主轮次状态不变。
- 核心：`FailureState` 接口在截断/读错/取消/普通失败下的行为。
- app 端到端：同一会话内工具跟进（同 turn）WS/HTTP 请求带回第一响应/预热 metadata 的 token（WS 在 client_metadata、HTTP 在头）；新用户轮不带；426/临时回退后轮内 token 仍保留。`fakecodex` 需要在回复/预热里发 `response.metadata` 带 `x-codex-turn-state`（或 HTTP 回复头）用于测试。

### Batch D 实现记录（2026-12-24）

- 新增核心可选接口 `convert.FailureState`（`FailureSession() []byte`）：`core/attempt.go` 在 `send` 失败、非取消且 `res.sig.Session==nil` 时在 `c.enter/leave` 内取读者状态写回；不改变原有 Failure/outcome/信号语义，仍是失败关闭 borrowed/held 连接。核心补测试（`core/session_signal_test.go` 的 `hook`/`hooksig`：失败钩子写回、`Signal.Session` 优先）。
- `conv/codex/state.go`：`wsState` 加 `Turn`/`TurnState`（omitempty）；新增 `turnTracker`（OnceLock `observe`、换轮清 token、`dirty`、`clearFallback`/`setTempFallback`/`setDisabled`/`setTUI`、失败写回前 `clearTUI`）。老状态无 token 字节不变；换轮仅清 `Turn`/`TurnState` 保留 TUI/fallback。
- `conv/codex/official.go`：`officialRequest` 接收 turn-state，WS `client_metadata` 非空才写 `x-codex-turn-state`；`officialBody` 记 `metaEnd/hasTurnState`，新增 `frameToken` 把预热响应 metadata 学到的 token 补进同次正式帧。
- `conv/codex/conv.go`：Build 先算 `turnOf` 和 tracker；WS 握手头不再写 `x-codex-turn-state`（yaml `ws_header_order` 同步删）；HTTP 头继续写；`https?` fallback 的 `httpFallback` 改为动态 tracker（不存 `state []byte` 快照），仅最外层 reader 落盘；`reader`/`rawReader` 加 observe/Finish 成功写 `Step.Session`/`FailureSession`。
- `conv/codex/ws.go`/`raw.go`：`wsReader` 持 tracker；ReadHead 仅非 `reused` 捕获握手头；两种 metadata headers 大小写/数组兼容；`Finish` 回退先合并 token 再 `setTempFallback`；426 同理；成功清 fallback 并写状态；`record` 在 base 上 `clearFallback` 写 TUI；内部 warm/main 不落盘。HTTP SSE 不捕事件 turn-state；HTTP 响应头（任意状态）捕获。
- `testsupport/fakecodex`：`Reply.TurnState`（HTTP 响应头 / WS `response.metadata`）、`Server.SetWarmTurnState`（预热 metadata）。
- 最终外审（openai、agy）复核通过；按 agy 意见把 tracker 拆 `dirty`（成功写回）与 `failDirty`（仅 observe 接受新 token 或 fallback 字段实际变化才失败写回），换轮/重复禁用/缺回复编号等普通失败不写空状态、不刷 TTL；TUI 完成缺 id 先清旧 TUI 字段；core `FailureState` 钩子跳过 `fatal`；`FailureSession` 有 `Signal.Session` 时不调用。
- 测试：`conv/codex/turn_state_test.go`（携带位置、预热 token 进正式帧、101 头、同轮 OnceLock/新轮清空、Reuse 忽略旧头、JSON headers 大小写数组、HTTP/WS/raw 失败 FailureSession、HTTP fallback 动态状态、新轮写 `{}` 仅旧条目、无新 token 失败不写、TUI 合并/恢复/side/缺 id、HTTP SSE 不取、特殊字符 token）；现有 Batch B `TestTurnState`/`TestWSFallbackMarksCarried` 断言同步；`core/session_signal_test.go` FailureState 测试；`app/turn_state_test.go`（WS 跨请求/新轮、预热 token 进正式帧、HTTP 头跨请求）。根模块全量、sdk 全量、分层检查、diff check 均通过。

## Batch E：Codex 0.180.0 响应排除头对齐（已实现）

### 依据与缺口

对比 0.172/0.180 源码里所有 `x-codex-*` 头名，0.180 新增两个默认响应头（0.172 没有）：

1. `x-codex-exclude`：`core/src/client.rs` 的 `build_responses_headers` 给 HTTP 请求和 WS 握手都写。值由 `UsageAttributionPolicy` 决定（`core/src/responses_headers.rs`）：默认 `Exclude` → `"tools,usage.attribution"`；宿主可设 `Retain` → `"tools"`。CLI/exec 默认 `Exclude`。
2. `x-codex-exclude-stream-fields`：`with_default_stream_exclusions` 给 API provider 设默认 `"delta.sequence_number,reasoning.added.encrypted_content"`，HTTP 请求和 WS 握手都带；provider 已有同名头（包括空值）时保留原值（官方测试 `client_websockets.rs` 验证空值覆盖不写默认、`client.rs`/`output_token_replay.rs` 验证默认值）。
   - 官方测试 `client_websockets.rs:319`、`output_token_replay.rs:123`、`client.rs:4634` 有值断言；0.172 无这两个头。

Rosetta 的 `conv/codex` 目前没有这两个头，所有 HTTP/WS 请求都比 0.180 官方少。

### 方案

1. **配置**：`conv/codex/official.yaml` 加两个 Wire 值（结构在 `conv/codex/conv.go`）：
   - `exclude: "tools,usage.attribution"`（`Wire.Exclude`）
   - `exclude_stream_fields: "delta.sequence_number,reasoning.added.encrypted_content"`（`Wire.ExcludeStreamFields`）
   注释写明 0.180 源码依据、默认 `Exclude` 与 `Retain` 的值。空串表示不写这个头；用户也可用通用 `headers` 选项覆盖/删除这两个官方头（名字不进 `fixed`，和 `x-codex-beta-features` 一样可配置）。`Validate` 不额外限制值（允许空，方便opt out）。
2. **发送位置**：`headers.ws` 握手和 `headers.http` 请求都写；都不属于 `ReplaceHeaders` 跳过的身份头（对应官方 `build_responses_headers`/provider 默认头始终加；与 `x-codex-window-id`、`x-codex-turn-metadata` 同类，始终写）。
   - 官方 `merge_request_headers` 先 provider headers（`x-codex-exclude-stream-fields`）再 extra headers（`build_responses_headers` 里先插 `x-codex-exclude`，再 `x-codex-beta-features`）；两个 yaml 头顺序表把 `x-codex-exclude-stream-fields`、`x-codex-exclude` 放在 `x-codex-beta-features` 前面（0.180 私有样本待补后按真实抓包校正；顺序本身在 HTTP/2 不保证，WS 用源码插入顺序推断）。
   - 不改请求体，不加到 `client_metadata`；只加这两个头。
3. **选项/覆盖语义**：`headers` 选项最后 Apply，仍可把 `x-codex-exclude`/`x-codex-exclude-stream-fields` 改成任意值（含空值）或 `delete: true`；`Wire` 字段为空时不生成该头，避免出现空占位。
4. **不改**：`OutputTokenReplay` 的 `include:["reasoning.encrypted_content","output.encrypted_content"]` 是 UnderDevelopment、默认关闭的特性，不默认加；host-supplied `CodexResponsesHeaders`（按模型/扩展注入）不建模；`x-codex-cyber-access-program`、`x-codex-guardian`、`x-codex-imagegen-request-id` 是特性/专用请求头，不默认发。

### 验收

- `conv/codex` 单测：
  - 默认 HTTP 请求头、WS 握手头都带两个头且值正确；顺序在 `x-codex-beta-features` 前；无 `x-codex-turn-state` 的请求不新增其他变化（只多这两个头）。
  - WS 请求体 `client_metadata` 不带这两个头；HTTP body 不变。
  - `headers` 选项覆盖值/空值/删除、`Wire` 字段留空、`replace_headers: true` 时仍保留（与官方始终加一致）分别断言。
- 更新受影响的固定输入/golden：`conv/codex/official_batch_b_test.go` 的固定请求哈希/预期、`test/compare1a/testdata/golden/requests.json.gz`（及 `claude_to_codex` 若影响）、`app/testdata/golden2/codex-e2e.json`；逐项核对差异只来自两个新头及位置。`TestOfficial*` 有 0.180 私有样本后按私有样本复核（当前无样本跳过）。
- 根模块全量、sdk 全量、`scripts/check-layers.sh`、`git diff --check` 通过。

### Batch E 实现记录（2026-12-24）

- `conv/codex/conv.go`：`Wire` 加 `Exclude`（默认 `tools,usage.attribution`；`tools` 等价官方 Retain）和 `ExcludeStreamFields`（默认 `delta.sequence_number,reasoning.added.encrypted_content`）；`headers.ws`/`headers.http` 在 Wire 值非空时写对应头，不受 `replace_headers` 跳过，仍在 `reorder` 后经 `Pass`/`Apply`，通用 `headers` 选项可覆盖/显式空值/删除；空串 Wire 不生成头。schema 说明压到 20 字内。
- `conv/codex/official.yaml`：加两个默认值和源码/顺序推断注释；`ws_header_order`、`http_header_order` 把两个头放在 `x-codex-beta-features` 前面。
- 测试：`conv/codex/headers_exclude_test.go` 覆盖默认 HTTP/WS 头值/顺序/body 不带、`opt.Load` 空串（HTTP/WS 都不是空值头）、Retain、headers 覆盖/显式空值/删除、`replace_headers` HTTP/WS 仍发送、quota/card/use 旁路默认不带。解码路径核对：`sdk/format/responses` 与 `tui` 不依赖被排除的 `sequence_number`/response `tools`，签名从 `output_item.done` 取。
- `app/testdata/golden2/codex-e2e.json` 用 `ROSETTA_RECORD2=1` 重录，新增两个头；`test/compare1a` 的请求 golden 只比请求体，不受影响。`TestOfficial*` 有 0.180 私有样本后按样本复核。
- 最终外审（openai、agy）无必须改，建议已处理（注释与测试注释同步）；根模块全量、sdk 全量、`scripts/check-layers.sh`、`git diff --check` 通过。

## Batch F：Codex 0.180.0 sampling_request_id 对齐（已实现）

### 依据与缺口

0.172 没有、0.180 新增两个内部 metadata 字段（`codex-rs/core/src/responses_metadata.rs` 与 `session/turn.rs`）：

- `sampling_request_id`：`run_sampling_request` 一次逻辑 sampling 新建一个 UUIDv4（`SamplingRequest::new`），同一次 sampling 的 HTTP 重试、换连接、换传输复用同一个值；同一个 turn 内工具调用后的下一次 sampling 新建。只放在 `client_metadata["x-codex-turn-metadata"]` 的 canonical JSON 里，且只在 `include_internal_metadata=true` 时发送（内置 OpenAI provider 默认 true；自定义 provider 默认 false，官方还会对 https 的允许官方 API/chatgpt host 放行）。HTTP 请求体 `client_metadata`、WebSocket 正式帧 `client_metadata` 都带；HTTP/WS 握手头的兼容 `x-codex-turn-metadata`（`compatibility_headers`）不带；`Prewarm` kind 的 metadata 在创建时还没有采样对象，不带。官方另有 `generating && !executed_tool_calls.captures_result_bodies()` 条件，Rosetta 不建模这个特殊 tool-recording/guardian 流程。
- `predecessor_response_ids`：来自 pending lineage/reports；无状态网关不建模，Batch F 仍省略（缺失表示未知，不伪造 `[]`）。
- `ws_request_header_oai_client_session`：仅 WS 相关特性，仍不做。

Rosetta 的 `client_metadata` 在 HTTP 请求体和 WS 帧里都已经写出 `x-codex-turn-metadata`，但还没有 `sampling_request_id`，0.180 内置 provider 的请求会少这个字段。

### 方案

1. **生命周期映射**：一次网关请求在同一节点上（`convert.Attempt.RequestID` + `a.Node`，同一次请求内的同节点重试、WS→HTTP 临时回退、401 刷新、strip_thinking 等都不变）当作一次逻辑 sampling；`sampling_request_id` 由 `uuidOf(4, "sampling", a.RequestID, a.Node)` 生成（UUIDv4 形状），`a.RequestID == ""` 时不生成（避免固定常量）。不同网关请求即使同一会话/同一轮也各自不同；RequestID 是核心按请求生成的不透明编号，不从对话内容推导。
   - 同一请求若 `RetryOther` 换了节点，`a.Node` 变化会得到新 ID，不把同一个 sampling ID 发给两个账号（和 `session.Upstream`、`installation_id` 的节点隔离口径一致）。
   - TUI 的 title/followup/subagent 等附带请求也走 `officialRequest` 发 `/responses`，各自是一次 sampling，各有自己的 ID；只有 `quota_query`/`credit_query`/`card_use` 走 `sideRequest` 不走 `officialRequest`，不产生该字段。
   - 已知边界：客户端自己没有收到回复、重新发一条完全相同的 HTTP 请求时，rosetta 会当作新的逻辑 sampling，生成新值；官方进程内重试会复用旧值。这是无状态网关不能识别客户端重试的边界。当前一次 Build 只产生一次上游 sampling；若以后同一网关请求内会发多个上游 sampling，需要重新定义边界。
2. **发送范围与位置**：
   - 只加在请求体 `client_metadata["x-codex-turn-metadata"]` 的 canonical JSON 里；HTTP 请求体和 WS 正式请求帧都加。预热帧（`request_kind=prewarm`）不加；HTTP/WS 握手头的 `x-codex-turn-metadata` 不加；`client_metadata` 顶层不加同名键。
   - 仅在“需要内部 metadata”的 provider 下加：`o.shapeOf(BaseURL)==shapeWS`（配置成内置 WebSocket provider：auto 的 chatgpt 地址或 `transport: websocket`；它临时回退 HTTP 时仍是这个 provider，所以 HTTP 回退正文也加）。`transport: http` 或自定义 HTTP 地址的 `shapeOf` 是 `shapeHTTP`，不加（对齐官方自定义 provider 的 `include_internal_metadata` 默认 false；样本 exec-custom 即使 Host 也是 chatgpt 也不加）。不新增配置项；这里用 Rosetta 的 shape 作为 provider 代理条件，不完全等价官方 host allowlist（例如 `transport: http` 的 chatgpt 地址按这里不加），作为已知取舍记录。
   - 键序按官方 `CodexTurnMetadataPayload`：正式请求在 `root_turn_id` 之后、`thread_source` 之前插入；预热没有 `root_turn_id`，但本就不加。
3. **实现落点**：
   - `conv/codex/official.go`：`ids` 加 `sampling`（非空表示请求体内部 metadata 要带 sampling ID）；`clientMetadata` 在 `!prewarm && x.sampling != ""` 时把 `sampling_request_id` 写进 `x-codex-turn-metadata` 的 JSON，`headers.ws`/`headers.http` 调用的 `turnMetadata` 永远不带。
   - `conv/codex/conv.go`：`Build` 在 `o.shapeOf(a.BaseURL) == shapeWS && a.RequestID != ""` 时设置 `x.sampling = uuidOf(4, "sampling", a.RequestID, a.Node)`；不改变 shape、传输选择、请求头顺序、TUI 增量切分。
   - 不改核心、核心接口或 SDK 通用 Responses；`predecessor_response_ids`、client session attribution、`MAX_TURN_METADATA_BYTES` 的裁剪顺序不在本批。
4. **测试和验收**：
   - `conv/codex` 单测：WS 正式帧和 HTTP 内置回退请求体的 `x-codex-turn-metadata` 有合法 UUIDv4 `sampling_request_id`；预热帧、HTTP/WS 握手头、`client_metadata` 顶层没有；同 RequestID + 同 Node 的两次 Build/重试值相同且字节一致；同 RequestID 换 Node 值不同；不同 RequestID（即使同会话）值不同；`RequestID==""` 不写；自定义 HTTP provider 的请求体没有，`transport: websocket` 非内置地址有，强制 HTTP 的 chatgpt 地址没有；UUID 格式、键位置、无 `predecessor_response_ids`/`ws_request_header_oai_client_session`。
   - 更新 Batch A/字节回归断言与固定哈希：`conv/codex/official_batch_b_test.go` 里 WS 正式帧改为期望有 sampling ID（固定 RequestID 算固定值），预热帧仍无；HTTP custom 仍无；`conv/codex/official-allow.yaml` 加 `body.client_metadata.x-codex-turn-metadata#sampling_request_id`（有 0.180 私有样本时是动态编号）。
   - 重录受影响的 golden：`test/compare1a/testdata/golden/{requests,claude_to_codex}.json.gz`（固定 `RequestID=req0123456789abc`，只多 sampling 字段）、`app/testdata/golden2/codex-e2e.json`（`<uuid>` 归一化）；核对差异只来自该字段。app 端到端补一条 WS 无输出断连→HTTP 回退用同一 sampling ID、下一请求用新 ID。
   - 根模块全量、sdk 全量、`scripts/check-layers.sh`、`git diff --check`。

### Batch F 实现记录（2026-12-24）

- `conv/codex/official.go`：`ids` 加 `sampling`（空表示不写）；`clientMetadata` 把 `x.sampling` 传给 `turnMetadata`，仅正式请求（`!prewarm` 且非空）在请求体 `client_metadata["x-codex-turn-metadata"]` 的 `root_turn_id` 后、`thread_source` 前写 `sampling_request_id`；`headers.ws`/`headers.http` 调 `turnMetadata` 固定传空串，兼容头不带；预热帧不写。
- `conv/codex/conv.go`：`Build` 在 `o.shapeOf(a.BaseURL)==shapeWS && a.RequestID != ""` 时设 `x.sampling = uuidOf(4, "sampling", a.RequestID, a.Node)`；条件取配置的 provider 形状（`shapeOf` 而非回退后的 `shapeFor`），所以内置 WS 回退 HTTP 仍带，自定义/强制 HTTP 不带；同 RequestID+同节点重试/回退复用，换节点或新请求换值。
- 测试：`conv/codex/sampling_test.go` 覆盖 WS 正式帧/预热/握手头/顶层、HTTP 回退、自定义 HTTP、强制 WS/HTTP、空 RequestID、换节点/换请求、键序、TUI 预热/完整历史/增量；`conv/codex/official_batch_b_test.go` 字节回归更新 WS 正式帧哈希并断言正式帧有合法 UUIDv4、预热帧无；`app/sampling_test.go` 端到端覆盖 WS 无输出断连→HTTP 回退同 ID、下一次请求新 ID；`conv/codex/official-allow.yaml` 加 `body.client_metadata.x-codex-turn-metadata#sampling_request_id`（动态编号）。
- 重录 golden：`test/compare1a/testdata/golden/{requests,claude_to_codex}.json.gz`、`app/testdata/golden2/codex-e2e.json`，差异来自正式请求体的 `sampling_request_id`；app golden2 中正式帧均带、预热帧不记录，均无顶层/兼容头字段。
- 最终外审（openai、agy）无必须改；建议已处理（断言层级、TUI 路径测试、`turnMetadata` 分支合并）。根模块全量、sdk 全量、`scripts/check-layers.sh`、`git diff --check` 通过。

## Batch G：Codex 0.180.0 官方 OAuth 直连报文剩余对齐（已实现）

依据本地隔离抓包（Codex CLI 0.180.0，dummy ChatGPT auth，经本机 TLS 代理访问 chatgpt.com，不碰 `~/.codex` 凭据）：

- 官方 WS 握手真实顺序：Host、Connection、Upgrade、Sec-WebSocket-Version、Sec-WebSocket-Key、chatgpt-account-id、authorization、user-agent、originator、**x-codex-installation-id**、version、x-codex-exclude-stream-fields、x-codex-exclude、x-codex-beta-features、x-client-request-id、session-id、thread-id、x-codex-window-id、x-codex-turn-metadata、x-codex-routing-hint、openai-beta、sec-websocket-extensions。
- 官方正式 WS 帧 `client_metadata["x-codex-turn-metadata"]` 的真实键顺序：`root_turn_id` -> `sampling_request_id` -> **`predecessor_response_ids`: []** -> `thread_source`。
- 官方握手 `x-codex-turn-metadata` 是 prewarm kind，不含 sampling/predecessor；正式帧才含。

实现：
- `conv/codex/conv.go`：`officialOAuthHost(baseURL)` 只认 https 的 api.openai.com / chatgpt 允许主机；`headers.installation` 控制 `x-codex-installation-id`（WS 握手和 HTTP 回退都带，非官方 host 不带）。
- `conv/codex/conv.go`/`official.yaml`：ws/http 头顺序加 `x-codex-installation-id`（WS 在 originator 后、version 前）。
- `conv/codex/official.go`：正式请求 turn metadata 在 `sampling_request_id` 后输出 `predecessor_response_ids: []`。
- 测试/资料：`sampling_test.go` 补握手头值/顺序、HTTP 回退头、自定义 host 不带头、predecessor 空数组断言；`official_batch_b_test.go` 更新 WS 字节哈希；重录 `app/testdata/golden2/codex-e2e.json`、`test/compare1a/testdata/golden/{requests,claude_to_codex}.json.gz`；`official-allow.yaml` 加 `header.x-codex-installation-id`。根模块全量、`devkit`、`check-layers.sh`、`git diff --check` 通过。openai、agy 代码外审均无必须改。

边界：空 `predecessor_response_ids` 只覆盖普通请求；待消息/pending lineage 非空列表仍未建模。完整 Codex/Claude 2.1.358 官方样本目录和第四关零差异验证仍需继续补。

## Batch C：Claude Code 2.1.358（已实现）

2026-12-23 用本机 `/home/ham/.local/bin/claude` 2.1.358 在隔离网络里对假上游抓包（直连 `api.anthropic.com` 的形状和指向本机形状都抓了；`claude -p` 的 OAuth/API key 和交互式 OAuth 都有），并对照二进制字符串核对：

- 版本：`conv/anthropic/official.yaml` 的 `client_version` 改 `2.1.358`；`subscriber_extras` 资源名改 `claude-code/2.1.358/subscriber-extras.json`（仓库里没有官方原文，部署时要补这个资源文件）。
- `cch_seed`：没有变，`0x4D659218E32A3268` 仍在 2.1.358 二进制里（movabs 立即数，文件偏移 29515539，指令 `0x357af11`）；之前修订二写的“已不存在”是查字节序写错了。
- billing：字段和顺序不变（`cc_version` → `cc_entrypoint` → `cch` → `cc_prompt_id` → `cc_turn_origin` → `cc_prompt_index` → `cc_turn_index`）；指纹算法不变（2.1.358 + `hi` 得 `.79a`）。
- anthropic-beta：
  - 新增 `tool-provenance-2026-10-26`（claude -p 的 OAuth 直连主请求有、交互式 cli 不发，指向本机/key 也没有；放在 `inline-tools` 后、`advisor-tool` 前）；`cyber-verification-status-2026-10-26` 是 API key 直连官方才有，放进 `beta_order`，不放进订阅号的 `first_party_betas`。
  - `server-side-fallback` 的生效字符串为 `2026-07-01`、`message-threads` 为 `2026-08-12`（12-24 重新直连官方抓包校正；此前按二进制推断写的 `06-01` / `12-01` 与实际报文不符，见 Batch H）。
  - 交互式本地抓包确认 `dangerous-tool-use-2026-09-03`、`thinking-display-updates-2026-08-18`、`afk-mode-2026-01-31` 仍存在且顺序不变；额度探测的 `quota_betas` 五个值和原配置相同。
  - 用假上游（没有真实账号设置/模型目录）抓包时，`inline-tools`、`advisor-tool`、`message-threads`、`thread`、`eager_input_streaming` 等账号/开关控制的部分默认不出现；`first_party_betas` 里保留原有规则，只更新上述 beta 值并新增 `tool-provenance`（它按主请求实测，辅助请求暂与 inline-tools 同组按非额度探测推断）。
- system 拆分：2.1.358 的交互式（`cc_entrypoint=cli`）会话段开头哈希仍是 `a5d00a6c…`；`claude -p`（`sdk-cli`）的 SDK 提示在会话段前多了 `# Text output` 一段，哈希变为 `45bcce80…`。`system_split` 改成按入口的映射，`splitSystem` 按 billing 的 `cc_entrypoint` 选哈希。
- metadata.user_id：2.1.358 指向本机时客户端多写 `cc_entrypoint`，直连官方时不写；`ownIdentity` 发上游前去掉这个键，保留其它键和顺序。
- TLS：2.1.358 ClientHello（1503 字节）套件改为含 `0xc027` 并调整顺序，扩展去掉 5、18，签名算法前面加 ML-DSA `0x0904–0x0906`；其余（版本、组、key_share、ALPN、点格式、PSK 模式）不变。
- 测试/资料：现行默认版本字面量、示例资源路径、Web mock/e2e 假最新版（改成 `2.1.359`）同步到 `2.1.358`；历史 2.1.331/2.1.332 的样本编号、源码出处和 11-24 验证记录保留原版本标注；`conv/anthropic` 的合成期望和 golden/compare1b 重新生成。本轮只在临时目录抓包（不入库），仓库外还没有 `testdata/private/official/claude-code/2.1.358/` 私有样本，`TestOfficial*` 仍按无样本跳过；后续重录时放这个目录。抓包还确认 `X-Stainless-Package-Version` 0.128.0、`X-Stainless-Runtime-Version` v26.12.1、头顺序、额度探测模型 Haiku 4.5 和 `quota_betas` 与旧配置一致。

## 测试和验收（Batch A）

- 新/更新单测：
  - HTTP 主请求：`client_metadata` 有 `originator`、无 `mcp_attribution`；`x-codex-turn-metadata` 请求头无 `sampling_request_id`；
  - WS 预热帧：有 `originator`、无 `mcp_attribution`、无 `sampling_request_id`、无 `predecessor_response_ids`、无 `ws_request_header_oai_client_session`；
  - WS 正式首轮：有 `originator`，无 `mcp_attribution`/`predecessor_response_ids`/client session/sampling_request_id（Batch A 不产生；sampling_request_id 已在 Batch F 补上）；
  - HTTP 形状同样不写 sampling/predecessor/client session；
  - 配置写 `mcp_attribution` 按未知键报错，wire 不发送；
  - 版本字面量/模型清单最低版本/fakecodex 相关测试。
- Golden/固定输入：
  - `test/compare1a/testdata/golden/requests.json.gz`（Codex 请求）及相关 golden 重新生成并逐项核对，只接受版本与 `client_metadata`（originator、去掉 mcp_attribution）的预期差异；turn metadata 不新增 sampling/predecessor；
  - `app/testdata/golden2/codex-e2e.json`、`conv/codex/official_batch_b_test.go` 的固定输入字节回归更新为 0.180.0 期望（7 个场景重新算哈希并注明来源）；
  - 其它硬编码 `0.172.0` 的测试/注释同步更新；
  - `TestOfficial*` 无 `0.180.0` 私有样本时跳过，跳过项单独列。

## 参考位置（临时，不在仓库）

- Codex 0.172.0 / 0.180.0 源码：`/home/ham/.claude-accounts/ds/jobs/81759b19/tmp/codex172`、`.../codex180`
- Claude Code 2.1.358 原生包：`.../tmp/cc358/package/claude`
- 本机假上游抓包：`.../tmp/cc358-local-body.json`

## Batch H：Codex 0.180.0 / Claude Code 2.1.358 四链路官方样本收口（已实现）

12-24 补齐四链路官方私有样本并让 `go test ./conv/codex ./conv/anthropic` 全部官方对照通过（私有样本在 `testdata/private/official/...`，不提交）：

- Codex 0.180.0：
  - 新抓并落盘 `exec-unset`（plain/tool/long/two-turn）、`exec-openai`（plain/tool/two-turn）、`exec-custom`（plain/tool）、`tui-unset`（two-turn/tool + side 额度/点数）、`tui-openai`（two-turn + side）样本；TLS 连接样本补 `conn.json`、side 头按 HTTP/2 记。
  - 回复项的 `turn_id` 用回复段 UUIDv7（`replyID`/`metaReply`）：同一段连续模型回复项（reasoning/assistant message/function_call）共用一个回复段号，工具结果或新回复段换一个，且与客户端轮次 `turn_id` 不同；user/dev/tool_result 仍用客户端轮次（样本只抓到单条 assistant 回复，连续/分段按客户端项边界推断，`TestReplyTurnIDs` 覆盖）。
  - `predecessor_response_ids` 按会话状态记上一段回复 id + 轮次（`Resp`/`RespTurn`）：只在主请求（`ownsState`）、轮次非空且 `RespTurn` 精确等于本轮时带一个，跨轮/缺轮次/附带请求都不带；WS→HTTP 回退成功也写回回复 id/轮次（`httpFallback` 统一校验非空上游回复 id）；TUI 续传态判定改为 `Resp` + `Props`，避免回退写的 `Resp` 误当已有续传态跳过预热。只在内部 `x-codex-turn-metadata` 写，兼容头不带。官方自定义 HTTP provider 的 `exec-custom/tool/002` 样本同样带 `sampling_request_id` 和 `predecessor_response_ids`，所以生成条件不按 provider 形状限制。
  - 交互式 TUI 补充 `reasoning.summary: "auto"`、`stream_options.reasoning_summary_delivery: "sequential_cutoff"`、正式（非 prewarm）帧 `workspace_kind: "projectless"`；相应新增 Codex 选项 `tui_reasoning_summary`、`tui_reasoning_summary_delivery` 与 `turn_metadata.workspace_kind`。
  - 测试同步：`official-allow.yaml` 允许 `predecessor_response_ids[*]`；`exec-custom/tool` 用同一 runner 连续发两段（回复体补 output_text 让核心记会话成功）；WS 正式帧固定哈希更新；`TestUserAgent` 平台改为按形状检查；quota/credits 平台值按新抓包改 Ubuntu 24.4.0。
- Claude Code 2.1.358：
  - 新抓并落盘 `tui-unset`（two-turn/tool、15 个 count_tokens）、`tui-local`（OAuth 指向本机 6 个请求 + 15 个 count_tokens）、`tui-local-key`（key 登录 4 个请求 + 14 个 count_tokens），带真实回复；`p-unset`/`p-official` 旧样本继续用于 `claude -p`。
  - 交互式直连官方的新抓包实测：`thread: create` 发完整 system/tools/safeguards；`thread: continue` 只留 billing 块、不带 tools（主请求 new turn 仍带 safeguards，tool_result 续请求不带）；`claude -p`（sdk-cli）的 continue 仍发完整 system/tools（`p-unset/tool/017`）。转换器 `rewrites` 按 `cc_entrypoint` 区分（`cli` 最小 continue，`sdk-cli` 完整）。
  - 指向本机的交互式客户端只有第一轮主请求带 `safeguards`；转换器在 thread 状态记最近一次主请求的 safeguards 原文（`threadState.Safe`），下一轮新用户消息缺 safeguards 时原样补回并插在 `output_config` 前，工具结果续请求不补。
  - beta 规则校正：`server-side-fallback` 默认值改 `2026-07-01`；`tool-provenance-2026-10-26` 只显式在 `sdk-cli`（claude -p）补，交互式 `cli`、空/未知入口都不补（新抓包确认 TUI 主请求/建议/标题都不带；`beta_test` 覆盖入口边界）；thread 状态同时记 `cc_entrypoint`，cli/sdk-cli 切换时不再续；safeguards/fallbacks 插入缺 `output_config` 时退到 `stream` 前；key/OAuth 的 TUI 头与结构对照通过。
  - 抓包配置：本机 OAuth/key 都经本地 TLS mock 代理走所有 HTTPS（MCP 连接快速失败，避免 `WaitForMcpServers` 进入工具表；key 登录在 `.claude.json` 预置 `customApiKeyResponses.approved` 跳过首次确认弹窗）；`/api/eval` 返回真实 cachedFeatureFlags，mock tool 判断只看 messages。
  - 测试：`TestOfficialTUI*`/`TestOfficialTUIKey*`/`TestLocalizeMatchesLocalTUI`/`TestOfficialCatches` 全通过；count_tokens 样本按配对顺序重编号对齐，`countTokens` 对 `x-stainless-timeout` 只比类型（该值按请求体大小计算，key 工具数比 OAuth 少一个）。
- 回归：合成 golden `test/compare1a/testdata/golden/{requests,claude_to_codex}.json.gz` 因 Codex 回复项 `turn_id` 改为回复段号而重录；`test/compare1b/anthropic` golden 按 `tool-provenance` 仅 sdk-cli 规则重录；根模块 `go test ./...` 与 `sdk` 模块 `go test ./...` 全通过（仅缺 `testdata/private/cap` 的 perf 测试按设计跳过）。openai、agy 外审（含复核）通过。
