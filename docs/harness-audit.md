# 上游原生 harness 形状盘点（2026-12-23）

范围：普通对话请求的“协议格式 × 目标 harness 形状”。同格式只表示不用跨协议换结构，不表示可以原样透传；Claude Code 的 `base_url` 指向本机时按第三方端点发（本机形状），发官方 Anthropic 前要把形状补回直连官方。本文也区分请求输入（Raw / IR）、请求组装、回复和特殊操作，避免把“请求组装”扩大成所有路径。

结论先说：内置上游里只有 `anthropic-sub`、`codex`、`antigravity` 做了官方 harness 形状组装；`anthropic-key` 是半官方接入；通用 SDK 上游（`claude` / `chat` / `responses`）没有原生 harness 补全，通用 Responses/Chat 还带着 Codex 假设和待核实的兼容策略。`testdata/private` 不在本机，依赖私有样本的第四关对照测试会跳过，本轮不等于官方形状已复核。

## 现有插件和入口

- 客户端插件：`claude_code`（Claude Messages，入口还带 `Classify`、`count_tokens` 识别）；`codex_cli`（Responses，入口拒收 `previous_response_id`）；`openai_compatible`（Chat，适用 cursor/opencode/pi）。三个插件的 `official.yaml` 还定义路径、`key_from`、`models_paths`。
- `app/harness.go` 的 `detectHarness` 只把识别出的客户端名写进请求记录，不选择上游形状；而且 `cursor`/`pi`/`agy` 没配 User-Agent 前缀，实际认不全。
- 各转换器各自判断客户端模式：`anthropic-sub` 用 billing 块和头认 Claude Code（认不出才 cloak），`codex`/`antigravity` 用 `originator`、billing 等字段判交互式/一次性。
- `LLM 格式名` 的 `antigravity` 是 SDK 格式名，`google` 是插件名；`deepseek` 是 DeepSeek 平台插件（注册了 DeepSeek 执行器/地址/余额），只是复用 SDK 的三种通用格式上游，不是“任意平台通用插件”。

## 逐转换器盘点

| 插件 / 转换器 | 协议格式 | 目标 harness / 账号 | 请求输入 → 出网组装 | 原生形状补全 | 回复 | 缺口 / 推断 |
|---|---|---|---|---|---|---|
| `anthropic` / `anthropic-sub` | Claude Messages | Claude Code 订阅 OAuth 直连 Anthropic 2.1.358 | 主请求、辅助请求、下一句建议：同格式从 Raw.Body 取，跨格式先 IR 编码，再走 `assemble`；`count_tokens` 请求体原样发、只补头；额度/套餐/用卡走独立构建 | 有，按请求条件补：7 个第一方计算头（不是 6 个）、第一方 beta、billing 项和 cch、system 拆分、工具 `eager_input_streaming`/advisor、thread/diagnostics、fallbacks、辅助请求模型、订阅附加工具/邮箱块；无 billing 且请求头不像 CC 时先 cloak 成 `claude -p` | Claude 入口 `RawReply:true`：回复直通，只过滤 `ReplyHeaders` 并跟踪会话；跨格式回复经解码 | 同格式和 `count_tokens` 当前不执行 `model_map`（与路由/日志假定不一致，已知 bug）；同格式也不跑 `system_prompt`；`strip_thinking` 是重试标记（`count_tokens` 是 Once 不重试），同格式路径也不处理；推断/未核实：子代理无样本、其他 turn origin、第一方 beta 规则、工具耗时头 `x-claude-code-prev-tool-durations` 用轮次间隔估算、工具使用统计头 `x-claude-code-sandy-plover` 的排序/mcp 推断、thread 重试状态码、OAuth 用量查询/用卡无抓包（额度探测有样本）、部分 `claude_code` 选项值 |
| `anthropic` / `anthropic-key` | Claude Messages | Anthropic 官方 API key | 走 SDK `claude.Upstream`：Claude 入口请求体原样发，只 `MapBodyModel`；跨格式 IR 编码 | 无请求体官方形状组装；但继承订阅号 TLS 档案、路径 `?beta=true`、默认上限、Relay 转发客户端指纹头/回复头白名单、错误表 | Claude 入口回复直通 | 没有“CC 用 API key 直连官方 api.anthropic.com”的私有样本对照；混合号池里 OAuth 客户端可能带订阅专属 beta 透传给 key 上游（风险）；同格式不执行 `system_prompt`/`strip_thinking`；现有 `official_key_test.go` 测的是 key 登录客户端 → OAuth 订阅上游，不是 `anthropic-key` 上游 |
| `openai` / `codex` | Responses | Codex 0.180.0 订阅 OAuth | 所有普通对话都从 IR 重新组装 `officialRequest`（没有按入口格式读 Responses 再转）；HTTP/WS 握手带 0.180 的 `x-codex-exclude` 与 `x-codex-exclude-stream-fields` 默认响应排除头（`replace_headers` 不跳过，headers 选项可覆盖/删除）；`transport=auto` 按地址选 WS/HTTP，WS 早期无输出断连临时回退 HTTP 5 分钟（`http_until_ms`）、握手 426 整会话禁用（`ws_disabled`），回退/禁用状态存在会话里；交互式主请求在 WS 分支走 `tuiWS` 增量；turn-state 按逻辑轮持久（OnceLock 首个 token；HTTP 放请求头、WS 放请求体 `client_metadata`，预热 metadata 的 token 补进正式帧）；`sampling_request_id` 按网关请求+节点生成，只放正式请求体 `client_metadata["x-codex-turn-metadata"]`（同请求同节点重试/回退复用，预热/兼容头不带，自定义 HTTP provider 不带）；`FailureState` 让核心在截断/读错失败时也能写回状态 | 有（按分支/条件）：有可发送工具时生成 `additional_tools`、developer 基础指令、`client_metadata`、WS 预热帧和 `previous_response_id`、按会话算的 UUID/轮次/项编号、头顺序/originator、交互式增量等 | Responses 流式入口 `RawReply:true` 回复直通（同时跳过工具名缩短）；非流式/跨格式回复经 `responses.Decoder` | 官方对照先 `project()` 排除非 `functions` 命名空间、custom 工具、非基础 developer 消息、environment_context、custom_tool_call、commentary；`codex exec` 工具第 3 条增量未验证；推理项/函数调用 `create_time` 推断；项时间和 `turn_started_at` 用请求时刻，进程重开不保留官方逐项时刻；`history_initialization`、交互式 HTTP 头、额度/用卡字段等有推断；turn-state 的轮次边界用请求历史 `turnOf` 近似官方每轮 `ModelClientSession`（完全相同历史的重放可能视为同轮）；`sampling_request_id` 用网关 RequestID+节点近似逻辑 sampling（客户端重试视为新请求、未来单请求多发 sampling 需重定边界）；`predecessor_response_ids` 普通请求输出空数组，非空 pending lineage 不建模；client session attribution 仍不产生；WS 回退未做 `Retry-After` 延长冷却、stream 错误重试耗尽后改 HTTP、握手 `x-codex-websocket-max-message-bytes` 发送前预判；426 禁用按节点上的会话近似 |
| `google` / `antigravity` | SDK 格式 `antigravity`（Google Cloud Code proto JSON） | agy 1.5.18 OAuth（1.5.16 为旧版对照开关） | 无同格式直通，凡聊天/起标题都走 IR 组装；入口可以是 Claude / Responses / Chat；解析 claude 模型等 | 有：交互式/`-p` 两种形状，外层 project/requestId/model/userAgent/requestType、官方 systemInstruction、用户消息标签和时间、工具/签名、labels、标题请求、会话状态 | 回复经解码 | 主基准 1.5.18，1.5.16 只作旧版对照；部分推断：无样本的错误输出、部分用户消息、签名分支、标题输出包装、模型目录外枚举名、工具签名按账号绑定、HOME 推断、模型目录控制最大输出/思考档位（不原样映射客户端采样/输出上限）；官方原文依赖资源文件，本机私有样本缺失时第四关跳过 |
| `deepseek` / `deepseek-claude` | Claude Messages | DeepSeek API key（兼容上游） | 同格式直通只 `MapBodyModel`；跨格式 IR → `sdk/format/claude` 编码 | 无原生 harness 补全；不转客户端 `anthropic-beta` | 同格式回复直通；跨格式解码 | 兼容端点字段差异没有统一处理；同格式原样发时端点拒收字段不会自动删 |
| `deepseek` / `deepseek-chat` | Chat Completions | DeepSeek API key（兼容上游） | 同格式直通只 `MapBodyModel`；跨格式 IR → `sdk/format/chat` 编码 | 无原生 harness 补全 | 同格式直通；跨格式解码 | 无通用 Chat 上游的兼容策略/官方形状；同格式非流式直通也发 `Accept: text/event-stream`（SDK `chat.Upstream` 固定写） |
| `deepseek` / `deepseek-responses` | Responses | DeepSeek API key（兼容上游） | 同格式直通只 `MapBodyModel`（不调用编码器）；跨格式 IR → `sdk/format/responses` 编码 | 无原生 harness 补全；跨格式编码沿用了 Codex 订阅假设（见下） | 同格式直通；跨格式解码 | 见下面“通用编码器中的 Codex 假设和待核实的兼容策略” |

## 通用编码器中的 Codex 假设和待核实的兼容策略（P0）

第 1–5 项发生在通用 Responses 的跨格式 IR 编码路径（同格式直通不调用编码器）；第 6 项的头也影响同格式直通。`DropUnsent` 只登记丢弃原因，不负责删字段；真正问题是编码器没有写出对应字段。需要按协议/provider 能力逐项决定，不支持的字段不能简单原名照搬。不能把所有固定行为都直接认定为错误：例如 Chat 编码器拒绝 WebSearch、跨格式固定流式和 `stream_options.include_usage`，要先逐项定成协议策略还是 provider 假设。

1. **工具 schema 清理**：`NormalizeSchema` 会删 `$schema`、`$id`、`uniqueItems`、超 int64 数值边界、含 `\p{}`/`\P{}`/`\0` 的 pattern；这是 Codex 后端假设，不应默认作用于通用 Responses。
2. **采样/输出上限**：跨格式编码不写 `max_output_tokens`、`temperature`、`top_p`、`stop`；`DropUnsent` 只记录“Codex 订阅不收”。通用 Responses 至少要按 Responses 协议正确映射 `max_output_tokens`，并按 provider 支持写 `temperature`/`top_p`；标准 Responses 没有 `stop`，支持则映射，否则记为协议不支持或明确丢弃/报错，不能把现状当默认。
3. **思考档位**：`Effort()` 在客户端没写思考时也默认 `reasoning.effort: "medium"`；`off→none`、`max→xhigh`、`codexEfforts` 映射明确标“推断 Codex 收，没核实”。发给非推理模型或通用端点可能直接 400。
4. **顶层固定字段**：总是写 `instructions`（空也写）、`store:false`、`include:["reasoning.encrypted_content"]`，有会话时写 `prompt_cache_key`；这些是 Codex 请求策略，不全是 Responses 协议必需。
5. **工具/推理适配**：函数工具固定 `strict:false`；推理项不写 `id`（照 Codex `store=false` 规避 404 的经验）；`web_search` 一律拒绝；默认并行工具等策略。
6. **头**：`responses.Upstream.Headers`、`chat.Upstream.Headers` 固定写 `Accept: text/event-stream`，同格式非流式直通也会发这个头。
7. **官方 Codex 自身依赖**：`conv/codex/official.go` 也直接调用 `NormalizeSchema`、`DropUnsent`、`Effort()`；拆分 Codex 假设时保留 Codex 路径行为，不能一起删掉。

## 官方路径的验证状态与缺口

- **私有样本缺失**：本机 `testdata/private` 不在，依赖私有官方抓包的第四关测试会 `t.Skip`，包括但不限于 `conv/*/official_test.go`（含 `TestLocalize*`、`TestOfficialKey` 等用样本的测试）、`official_tui_test.go`、`official_conn_test.go`、`official_quota_test.go`、`official_identity_test.go`、`official_more_test.go`、`conv/codex/credits_test.go`（缺样本跳过；`conv/anthropic/credits_test.go` 用源码推导固定期望，不依赖抓包）、`loadcodeassist_test.go`、`executor/google/official_test.go`、`TestCaptures*` 和 `testdata/private/cap` 抓包测试。部分 official 测试有公开合成/golden 仍会跑，不能笼统说全部跳过；公开测试通过不等于官方形状已验证。需要报告跳过项；恢复私有样本后按允许清单外 0 差异验收。
- **Anthropic 推断项**：早期部分本机请求由直连样本反推，后续补录了交互式（含标题、两轮主请求、工具结果、下一句建议）和 key 登录本机样本；不同测试分别用反推输入、真实本机输入和结构对照。仍有推断：子代理无样本、`cc_turn_origin` 其他来源、第一方 beta 条件、`x-claude-code-prev-tool-durations` 用轮次间隔估算、`x-claude-code-sandy-plover` 排序/mcp、advisor 细节、device_id 按节点算、`disable_messages`/Team 席位倍数；额度探测有官方样本，OAuth 用量查询/用卡无对应抓包，采用源码推导固定期望。
- **Codex 推断项**：`create_time` 部分由输出项推断；请求内 `create_time`/`turn_started_at_unix_ms` 用请求时刻；`history_initialization` 一律 new；turn-state 轮次边界按请求历史近似；HTTP 交互式头、额度/用卡字段、部分刷新参数；官方对照有投影排除项（见上表）。
- **Antigravity 推断项**：无样本错误分支/部分用户消息/签名分支/标题输出包装/模型目录外枚举名/工具结果混排其他块拆 model+user/HOME；模型目录外的采样/输出上限处理；官方对照主要按结构比较，部分思考和签名不比。
- **通用兼容层**：DeepSeek/Kimi 的缓存 token 计量和错误码字段也是推断；没有样本。
- **API key 目标**：`anthropic-key` 无“CC API key 直连官方”样本；OpenAI 官方 API key（Chat/Responses）没有单独官方 profile，用 `deepseek` 通用兼容路径也不会按官方形状组装。

## 统一设计建议（两维）

1. **协议格式**：`claude` / `chat` / `responses` / `antigravity` 等，格式包负责结构转换。
2. **目标 harness profile**：如 `claude-code-sub`、`claude-api-key`、`codex-sub`、`agy`、`generic-compatible`。profile 决定同格式是原样透传还是形状补全、头/身份/billing/thread/缓存/工具标记、字段删补改、版本与私有样本期望；共享 TLS 档案以及 `count_tokens`、刷新、模型清单、额度/套餐/用卡等控制面/旁路请求的策略和版本，避免对话层与连接/控制面形状分裂。刷新、额度等业务实现仍留在执行器/插件，不搬进协议格式包或报文改写层。
3. **入口来源 harness 与上游目标 harness 分开**：`detectHarness` 只作入口识别/记录；目标 profile 由上游插件/账号配置选。不要把“入口格式 == 上游格式”当原样直通的条件。
4. **接口卡点要先解决**：当前 `core/attempt.go` 在解码、取凭据、建 `Attempt` 之前调用 `Upstream.Mode(op, entryFormat, clientStream)`；此时能拿到 `n.Opts`、`n.Endpoint.BaseURL`、`c.ins.*`、`c.caller.Harness`，但没有 `cred.Attrs`；另外 `plugin.Attempt.Caller` 是字符串，没有 `Caller.Harness`（客户端身份在业务层 `plugin.Caller` 上）。优先方案：
   - 固定 profile 复用现有 converter 注册和账号选择机制；如果同一 converter 确实需要按账号动态选模式，再给 `Mode` 传解码前可取得的只读上下文（Opts、BaseURL 等）；客户端 Harness 如确有业务需要再单独传，不作为目标 profile 的默认选择依据。
   - 把 `RawRequest` 始终设为 false 只能让 Build 同时拿 Raw 和 IR，不能解决按账号动态选择 `RawReply`；还会让原本无需解码的请求提前 Decode，可能改变兼容行为，不只是性能问题。只在允许提前解码、回复模式可预先确定的场景用。
   注意 `RawRequest` 只表示“核心不解码 IR”，不等于出网报文不改：`anthropic-sub` 就是 Raw 输入再组装的反例。
5. **通用兼容 profile 不冒充官方**：把 Responses/Chat 里的 Codex 假设迁到 Codex profile/插件选项；通用上游默认按协议和 provider 能力映射，必要字段（如 `max_output_tokens`）明确写出，不支持的字段进丢弃或明确报错，不悄悄删；Chat 的 WebSearch 拒绝/固定流式等策略也逐项定性质。
6. **统一报文改写层边界**：只做明确、局部、可验证的兼容差异（JSON 路径 set/add/remove/rename/copy）。不能改鉴权、传输头、身份/会话/签名/协议转换结果；涉及 `cch`、thread 摘要、Codex 增量摘要等派生字段时，必须规定在组装前改，或禁止改受保护路径并重算；每次尝试基于原始输入重建，不能污染重试。同格式直通时只有配置了改写才解析 JSON，保留无改写时的原文性能。

## 优先事项与验收标准

**P0：先清泄漏和已知不一致**
- 从通用 `sdk/format/responses`（和 `sdk/format/chat` 的固定 Accept）剥离/选项化 Codex 假设：`NormalizeSchema`、采样/输出上限缺失与 `DropUnsent` 文案、默认 `reasoning.effort`、固定 `store/include/prompt_cache_key/instructions` 策略、`strict:false`/推理 id 省略/`web_search` 拒绝、非流式直通 `Accept`。Chat 的 WebSearch 拒绝/固定流式先定协议策略，不直接当错。
- 修复或明确 `anthropic-sub` 同格式和 `count_tokens` 忽略 `model_map` 的不一致（至少路由、日志、实发模型一致）；同格式 `system_prompt` 和重试标记 `strip_thinking` 的处理也明确（count_tokens 是 Once 不重试）。
- 验收：负向单测/端到端覆盖——通用 Responses 跨格式正确映射 `max_output_tokens`、`temperature`、`top_p`，`stop` 按目标能力映射或明确报不支持；未开思考不注入 `reasoning`；不删合法 schema 关键字；非流式直通不发 SSE Accept；`anthropic-sub` 同格式 `model_map` 生效或有明确拒绝。

**P1：落两维 profile，补 API key 缺口**
- 解决 core `Mode` 看不到选项/profile 的接口卡点；收敛入口客户端识别（`app/harness.go` 与各转换器重复判断）职责。
- 补抓真实样本核实 `anthropic-key`（CC API key 直连官方 vs 普通 Anthropic SDK）及 OpenAI 官方 API key（Responses/Chat）线形，再决定是否建独立官方 profile；处理混合号池 `anthropic-sub`/`anthropic-key` 的 beta/身份头互不污染。
- 验收：Claude / Responses / Chat 三入口 × 各 profile 的同格式/跨格式矩阵；混合号池端到端；`count_tokens` 本地估算/上游转发都覆盖。

**P2：报文改写层与官方门禁**
- 定义受限改写层规格、执行阶段、受保护字段和与签名/会话摘要的先后顺序。
- 公开合成测试与私有样本第四关分开汇报：列跳过测试和原因（官方门禁至少覆盖 `TestOfficial*`、`TestLocalize*`、`TestCaptures*`、conn/quota/identity/credits/loadcodeassist/反例）；关键样本缺失或跳过不得计为通过；恢复 `testdata/private` 后跑通且允许清单外 0 差异才算官方形状已验证。
