# Batch B 设计：通用 Responses 清掉 Codex 订阅假设（2026-12-23，修订二）

范围：`sdk/format/responses` 的通用协议编码和 `conv/codex` 的 Codex 订阅 profile 拆分；顺手修 `responses`/`chat` 上游非流式直通的 `Accept` 头。Batch A 的五方法 Codec、`Input`、`Head.Raw`、`Once` 契约不改；Chat 转换不扩功能。

本轮按 openai 和 agy 第一轮意见修订。三处争议的取舍写在第七节。

## 一、通用 Responses 的协议行为

通用 `Codec.EncodeRequest` 只写客户端语义和 Responses 协议字段，不带 Codex 订阅策略。原则：显式 IR 字段优先于同名 `Ext`，未由 IR 表达的原生扩展保留，禁止的字段删除；每个对象不生成重复键。

| 字段 | 通用 Responses 行为 |
|---|---|
| `instructions` | 各段系统文字非空才写这个键。仍逐块扫系统提示记非文字块的丢弃；全为空时不写键、不占位 |
| `max_tokens` | `MaxTokens > 0` 写 `max_output_tokens`；`0` 表示没给，不写；负值不写并记丢弃 |
| `temperature`、`top_p` | 指针非空就写（`0` 是显式值）；没给不写 |
| `stop` | 标准 Responses 没有这个字段：有值不写，记丢弃（Reason 说明 Responses 协议不支持）；空不记 |
| `reasoning` | 只有客户端给了思考配置才写 `reasoning`（见下节） |
| `store` | 网关无状态、入口不支持 `previous_response_id`，主动写 `false`。这是 Rosetta 无状态策略，不是协议必填；同格式 `PassRequest` 收到原文 `store:true` 仍原样发 |
| `previous_response_id` | `EncodeRequest` 明确丢弃并记原因（网关无状态）；不能和 `store:false` 一起发。同格式直通不改 |
| `include` | 不是协议必填。显式客户端 `Ext[responses].Known["include"]` 保留；只有本次实际写出 `reasoning.effort` 时才并集加入 `reasoning.encrypted_content`（缺才加，保留客户端其它值、不重复）。没写 reasoning 不主动加 include（避免非推理模型报 encrypted content 不支持）；代价是没写 thinking、目标模型默认思考时不一定回加密内容 |
| `prompt_cache_key` | 有 `UpstreamSession` 写会话值；没有不主动写，显式 `Ext` 里原有的保留 |
| 工具 schema | 走共享 `schema.FunctionParameters` 基础整理：空/非对象换空 schema，`type:object` 缺 `properties` 补空；不删 `$schema`、`$id`、`uniqueItems`、数值边界、pattern 等合法约束。顶层缺 `type` 按函数工具惯例补 `type:"object"`（保留现有通用行为，放共享或 responses 小处理） |
| 工具 `strict` | 客户端显式带的布尔值原样写（原生 Responses 和 Claude/Chat 转入都读 `Ext` 里显式 `strict`）；没有显式值一律写 `"strict":false`，不省略。原因：Responses 省略 `strict` 会向严格模式规范化，Claude Code 的非严格 schema 会被改语义或报错；显式 `true` 不降级，交给上游校验。同格式直通不改 |
| 工具 `tool_choice` | 客户端给了才写：IR `ToolChoice` 按 auto/any/none/指定工具写；原生对象（如指定 `web_search_preview`）从 `Ext[responses].Known["tool_choice"]` 原样写回。客户端没给不写，不再默认 `"auto"` |
| `parallel_tool_calls` | IR 三态指针非空就写（`false` 也写）；nil 不写，不再默认 `true` |
| 推理项 `id` | 继续**不写** `id`。网关写 `store:false`，上游不保存项，回传 `rs_...` id 会 404（现有 `up_input.go` 注释已记，对 chatgpt.com 核过）。保留签名校验：必须是 assistant 思考块、有可用 `encrypted_content`、模型和账号一致；只有 id 无密文不能重放 |
| `web_search` | `ToolWebSearch` 带 `Ext[responses]` 原生定义（`web_search`、`web_search_preview`）时原样写回工具定义，并计入 `hasTools`，保留原生 `tool_choice` 和搜索相关 `include`；没有原生定义的（Claude 风格）仍报 `ErrWebSearch`（核心转 400）。这只做原生定义重编码，不新增 Claude 搜索结果/引用转换 |
| `Accept` 请求头 | 按实际发往上游是否流式决定：同格式非流式直通不带 `Accept: text/event-stream`（不强制补 `application/json`）；转换（上游一律流式）和同格式流式直通带。`Accept` 仍在 `Fixed` 里，不改 `Steps` 签名 |

### reasoning 换算

客户端没写思考（`Mode==""` 且 `Effort==""`）不写 `reasoning`。

| 来源 | 行为 |
|---|---|
| `Mode==""` 且有显式 `Effort`（Claude `output_config.effort` 独立于 thinking） | 按 adaptive 档位处理，不丢 |
| `off` | 不写 `reasoning`，记丢弃（兼容接口不一定收 `none`，同 Chat 转换） |
| `budget == -1` | 不写，记丢弃（Responses 没有“上游自己定”） |
| `budget <= 0`（含 0 和其它负数） | 不写，记丢弃 |
| `budget > 0` | `<2048 low`、`<16384 medium`、其余 `high`，记改写 |
| `adaptive` 空档位 | `high`（Claude adaptive 默认），记改写 |
| `adaptive` `minimal`/`low`/`medium`/`high`/`xhigh` | 原样写 |
| `adaptive` `max` | 写 `high`，记改写（通用上游不保证收 `max`/`xhigh`；Codex profile 自己保留 `max→xhigh`） |
| `adaptive` 其它未知档位 | 写 `high`，记改写（不把任意来源字符串当标准协议值发上游） |
| 未知 `Thinking.Mode` | 不写，记丢弃（不再兜底 `medium`） |

`hasReasoning` 以实际写出 `reasoning.effort` 为准；先算 effort 再建 `buildExt` 占位，`include` 只看 `hasReasoning`。

### buildExt 占位

按实际输出的键建占位：编码器要写的 IR 字段（`model`、`instructions` 仅写了才占、`input`、`tools`、`tool_choice`、`parallel_tool_calls`、`reasoning.effort`、`store`、`stream`、`include`、`prompt_cache_key`、`text.format`、`max_output_tokens`、`temperature`、`top_p`）和要故意丢弃的字段（`previous_response_id`、`stop`）占位；没写的字段不占位，原生扩展保留。显式 `reasoning.summary` 等未由 IR 表达的字段保留。IR 字段和 `Ext` 同名时 IR 优先，不出重复键。

## 二、Codex 订阅行为搬回 `conv/codex`

Codex 官方组装的现有行为不变，不再依赖通用 Responses 默认：

- 工具 schema 的 Codex 清理（删 `$schema`/`$id`/`uniqueItems`/超 int64 边界/问题 pattern）迁入 `conv/codex`（新文件 `schema.go`），测试跟着搬。通用 Responses 不调用。删除导出 `responses.NormalizeSchema`，仓内调用迁到包内私有函数。
- 思考档位：Codex 保留没写思考默认 `medium`、`max→xhigh`、不认识→`medium`、`off→none`、未知模式→`medium`、budget `-1` 不写、budget `<=0→none`；逻辑放 `conv/codex` 私有函数，不调用通用 `responses.Encoder.Effort`。通用 `Effort` 收回为包内私有方法。
- `DropUnsent`：Codex 自己记录并删除 `max_tokens`/`temperature`/`top_p`/`stop`（原因保持“Codex 订阅后端不收这个参数”）；通用 Responses 不调用。删除导出 `responses.Encoder.DropUnsent`，逻辑搬入 `conv/codex`。
- Codex 的顶层仍按官方形状写固定字段、`strict:false`、`parallel_tool_calls:false`、工具顺序和丢弃原因；`conv/codex/official.go` 不改成通用 `encodeRequest`。
- 推理项：**Codex 官方组装一直写 `id`**（优先沿用签名里的 `rs_`，没有时按会话生成），保持现状并加回归测试。通用 Responses 不写 `id`（见第一节）。
- Codex 请求固定发 `store:false`、`include`，HTTP/WS 预热帧行为不变。

### SDK 破坏性变化（与 Batch A 一起记升级说明）

- 删除导出：`responses.NormalizeSchema`、`responses.Encoder.DropUnsent`、`responses.Encoder.Effort`（收回私有）。仓内只有 `conv/codex` 调用，全部迁移；不保留转发入口。
- 不新建 profile 框架，不给每个字段加开关；后续有真实兼容端点差异再扩转换器选项。`EncodeOptions` 仍为空。

## 三、通用 Responses 边界确认

- 不恢复 `RawRequest`/`RawReply`，不改 Batch A 的懒 `Input`、`Head.Raw`、`Once`、五方法签名。
- `responses.Encoder` 的通用输入/工具/输出写法继续供 Codex 复用，只把平台假设默认改成协议行为。
- `Dropped` 只在 SDK 返回丢弃清单，单测校验路径/动作/原因；不为此改核心接口，不宣称线上已打日志。

## 四、Accept 实现

`responses`/`chat` 的 `Upstream.Headers` 用与 `BuildWith` 相同的同格式直通条件（`in.Raw != nil && len(in.Raw.Body) > 0 && a.ClientFormat == 本格式 && !a.ClientStream`）决定是否带 `Accept: text/event-stream`；转换和流式直通带，非流式直通不带。`Accept` 留在 `Fixed`，避免被 `headers`/`pass_headers` 注入。

## 五、测试和验收

1. 通用 Responses 单测（含原生 `DecodeRequest → EncodeRequest` 回环）：
   - 普通 Claude 请求无 effort：不出现 `reasoning`、不注入默认档位；`max_tokens`→`max_output_tokens`、`temperature`/`top_p`（含 0）写出、`stop` 不写且记丢弃、负 MaxTokens 不写记丢弃。
   - 仅 `output_config.effort`：显式档位不丢。
   - `off`、`budget=-1`、`budget=0`、其它负数、未知 `Thinking.Mode`：不写 `reasoning`、不写 `include`，各记丢弃。
   - `budget>0` 三档换算；`adaptive` 空→high；`max`→high；未知档位→high；标准档位原样。
   - 写出 reasoning 时 `include` 含 `reasoning.encrypted_content`；客户端已有其它 include 值时合并、不覆盖、不重复；无 reasoning 且有原生 include 时保留、不误吞；`buildExt` 不产生重复键；原生 `reasoning.summary` 无 effort 时保留。
   - `instructions` 为空/只含非文字块：不写键但记丢弃。
   - `strict`：显式 true/false（含 Claude/Chat 显式值）保留；Claude 普通工具缺省写 `false`；原生 Responses 缺省在 IR 重编码写 `false`；同格式直通原文不动。
   - 工具 schema 合法约束（`$schema`、`uniqueItems`、边界、pattern、`$defs`）不删；空对象/缺 properties 补基础字段。
   - `tool_choice` 客户端没给不写；给了写；原生指定 web_search 对象原样写回；`parallel_tool_calls` 三态（nil 不写、false 写、true 写）。
   - 推理历史：同模型同账号有密文有 id 只写密文不写 id；无 id 一样；只有 id 无密文不写；换模型/换账号丢弃；内部 `acct` 不进上游请求。
   - 原生 `web_search`/`web_search_preview`：工具定义（类型和字段）、原生 tool_choice、include 一起保留；Claude 风格 web_search 仍报 `ErrWebSearch`；`hasTools` 计入原生搜索工具。
   - `previous_response_id` 从 IR 重编码丢弃并记原因；`store:false` 仍写；同格式 `PassRequest` 原文不变。
   - 头：`responses`/`chat` 上游同格式非流式直通无 SSE Accept；流式直通和跨格式转换有；`Accept` 在 `Fixed` 断言保留。
2. Codex 回归（公开固定输入字节级测试，不靠会跳过的私有样本 `TestOfficial*`）：
   - `strict:false`、`parallel_tool_calls:false`、默认 effort=medium、`max→xhigh`、未知→medium、off→none、budget 规则、schema 清理全部与改前一致。
   - 推理项 id：有 id 沿用、无 id 生成、换模型丢弃、换账号丢弃（官方路径）。
   - 采样参数仍记丢弃；HTTP、WS 正式帧和预热帧请求体不变。
3. 多轮工具调用端到端：
   - 第一轮 reasoning + function_call，第二轮带 function_call_output，历史顺序正确、密文/ID 规则符合上面（通用无 id，Codex 有 id）。
   - 加一条 `app` 层 CC → Responses 假上游端到端用例，检查完整上游 JSON 和头（含 strict、max_output_tokens、无 reasoning、无 SSE Accept 场景若适用）。
4. 现有 SDK、core、conv、test/compare、app 测试通过（`TestUseCardCodex` 日期过期已知）；`scripts/check-layers.sh` 通过。

## 六、文件清单（实现时）

- `sdk/format/responses/up_request.go`、`up_tools.go`、`up_effort.go`、`up_ext.go`、`upstream.go`、`responses.go`、注释和测试。
- `sdk/llm/schema/parameters.go`（若补顶层 type）。
- `conv/codex/schema.go`（新）、`official.go`、`conv.go` 和测试（搬入 schema/effort/drop 逻辑）。
- `sdk/format/chat/upstream.go` 和测试（Accept）。
- `docs/sdk.md`（导出变化和协议行为）、`docs/host.md`（对应章节注释同步，若需要）。

## 七、第一轮外审争议取舍

- **推理项 id**：openai 认为通用编码器“有 id 就写、保持校验”；agy 指出现有 `store:false` 下带 id 会 404，且 `up_input.go` 注释已有核实记录。按 agy 和协议行为：通用继续不写 id，Codex 官方路径保持写 id（原设计写反，已改）。
- **`strict` 默认**：openai 指出 Responses 省略会向严格模式规范化，agy 指出缺省为 strict 会 400。共同结论：显式保留；缺省写 `false` 保护 Claude/Chat 非严格工具。原生 Responses 缺省在 IR 重编码也写 `false`（同格式直通不受影响），作为保守选择记录。
- **effort 映射**：openai 希望不把 `off→none`、`max`、未知值当通用协议默认；agy 指出 `none`/`max` 在常见目标模型 400。采用 Chat 转换已有先例：`off` 不写并记丢弃，`max` 和未知档位落到 `high` 并记改写，空 adaptive→high 记改写。Codex profile 单独保留 `max→xhigh`、`off→none` 等原策略。

## 八、验收现状和人工验收清单（2026-12-23）

已由公开合成测试覆盖：

- 通用 Responses 字段、思考档位、`include` 合并、`strict` 三态、工具 schema 基础整理、原生 `web_search`、推理项不写 `id`、`previous_response_id`/`stop` 丢弃、`tool_choice` 原始字节不重复。
- app 层 CC → Responses：带工具两轮思考回放（流式/非流式、`strict:false`、通用字段、无推理 id）、带 `thinking` 的 adaptive/disabled 字段、换号/换模型/strip_thinking、长工具名。
- 同格式直通：Responses/Chat 流式带、非流式不带 SSE `Accept`，请求原文不变。
- Codex 官方组装字节回归：固定输入对照迁移前 HEAD `239e9d4` 的 SHA-256，覆盖 HTTP 请求体、WS 正式帧和预热帧；场景含基础、长工具名、`keepNames`、纯文本默认 medium 与采样丢弃、结构化输出 + off、多轮工具/推理。

依赖私有样本（本机没有时跳过，不能当作已验证）：

- `testdata/private/official/codex/0.172.0`：`TestOfficial*` 官方真实样本对照。
- `test/compare1b` 的真实抓包对照 `TestCompareCaptures`。

待有真实账号时人工验收（不伪造自动化测试）：

1. 真实 Responses 兼容上游：CC 带思考 + 工具两轮，确认 `store:false` 下不写推理 `id`、密文能续轮、工具结果顺序正确。
2. 真实上游工具 `strict:true` 和 `strict:false` 各自的 schema 行为；缺失 `strict` 的 Claude 工具显式写 `false` 不改变调用语义。
3. 原生 `web_search`/`web_search_preview` 工具定义、`tool_choice`、搜索 `include` 重编码后上游接受；Claude 风格搜索工具仍按设计回 400。
4. 真实兼容端点的非流式同格式直通和流式转换，核对 `Accept` 与请求原文。
5. Codex 真实订阅号跑一轮普通对话和一轮工具调用；有官方抓包时补跑 `TestOfficial*`。

已知不是本批引入的行为差异：Codex `keepNames=true` 时工具定义和历史调用保留原始长工具名，但指定工具的 `tool_choice` 仍经共享 `ToolChoice` 缩短。当前测试 `TestCodexKeepNamesToolChoiceKnownDifference` 锁住现状，待以后单独处理。
