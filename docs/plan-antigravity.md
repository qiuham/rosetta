# 接入 Antigravity 上游的计划

写于 2026-11-20（北京时间），基于提交 `696f862`。本文只是计划，没有写代码。动手前要用户点头；第十二节的问题要用户定。

本文用 host.md 的词（第二节）。新加的词在第十一节的表里。

> **进度（11-20）：**格式名已定 `antigravity`。第 1、2 批已在分支 `antigravity`（工作区 `~/rosetta-antigravity`）写完，提交 `7358b85`（生成请求）、`8e721c9`（解析回复流、错误体、流里失败），还没合进 main。和本文不同的 3 处已改进本文：工具名缩短的公用函数定名 `codec.ShortToolNames`（11.1）；`ParseError` 也认外面套了一层数组的错误体（3.6）；只有签名的 part 到流结束都没有块可挂时，补一个只有签名的思考块（3.5）。
>
> **外审后的规矩（11-20）：**上游的行为凡是只照源码推断、没用真请求核实的，不写成默认的重试、冷却规则，标“真上游核实后再定”（5.2）。

## 一、结论

1. **接法和 Codex 一样：**加一个格式包 `codec/antigravity`、一个执行器 `executor/google`（配置 `executor: google`；执行器按厂商分，用户 11-20 定）。号的凭据类型是 `oauth`（`accounts.auth`）。`pipeline`、`pool`、`catalog`、`server` 不改。
2. **格式名叫 `antigravity`，不叫 `gemini`。**理由：Claude 模型也走这个格式。叫 `gemini` 会写出“Claude 模型走 gemini 格式”这种话（第十二节问题 1）。
3. **请求体分两层：**内层是 Gemini 的 generateContent，外层是 Cloud Code 的包装。格式包写外层里和账号无关的字段（`model`、`userAgent`、`requestType`、`request`）。执行器只补两项：`project`（项目编号）、`requestId`（每次尝试的编号）。
4. **思考签名照 Codex 的做法装进 rs1：**`rs1.antigravity.<base64>`。签名挂在工具调用、文字上时，用已有的“只有签名的思考块”带回。现有 `codec/claude` 不用改。
5. **令牌是 Google OAuth。**推断 Google 的 refresh token 能重复用（依据见 4.2）。所以刷新失败的处理比 Codex 松：结果未知时不标 `needs_human`。
6. **项目编号第一次用时自动开通**（`loadCodeAssist`，没有就 `onboardUser`），经 `store` 写回凭据表。多副本时也只走 `store`（host.md 19.11）。
7. **假 429 用规则处理，不写进代码。**`examples/acceptance` 里已有删两句触发句的分类规则和 `block.remove`（原 `block.delete`，rule-spec 8.3）。Antigravity 的例子配置在 ② `request` 阶段按上游名套用它（第五节）。
8. **分 6 批做**，每批能单独提交、单独验收，合计约 6000 行（含测试，第十一节）。
9. **和代理 A 的计划**（`docs/plan-features.md`）只有 2 处要等对方：OpenAI 入口的签名带回、联网搜索。粘性会话、账号代理、存储迁移都能并行，只是合并时要排顺序（第九节）。

## 二、上游的样子（照源码，没发过真实请求）

### 2.1 地址

| 用途 | 地址 | 依据 |
|---|---|---|
| 发对话（流式） | `POST {base}/v1internal:streamGenerateContent?alt=sse` | sub2api `pkg/antigravity/client.go` 第 34 到 40 行；CPA `runtime/executor/google_executor_request.go` 第 44 到 57 行 |
| 查账号、项目 | `POST {base}/v1internal:loadCodeAssist` | sub2api `client.go` 第 469 到 493 行 |
| 开通项目 | `POST {base}/v1internal:onboardUser` | sub2api `client.go` 第 542 到 627 行 |
| 模型清单和额度 | `POST {base}/v1internal:fetchAvailableModels`，请求体 `{"project":"…"}` | sub2api `client.go` 第 650 到 700 行 |
| 刷新令牌 | `POST https://oauth2.googleapis.com/token` | sub2api `oauth.go` 第 24 行；CPA `antigravity_executor_auth.go` 第 162 行 |
| 最新版本号 | `GET https://antigravity-hub-auto-updater-974169037036.us-central1.run.app/manifest/latest-arm64-mac.yml`，YAML 里的 `version` | CPA `misc/antigravity_version.go` 第 32 行、第 222 到 260 行 |

`{base}` 有两个：

| 名字 | 地址 | 谁用 |
|---|---|---|
| prod | `https://cloudcode-pa.googleapis.com` | sub2api 免费号发对话、查额度（`oauth.go` 第 56 行） |
| daily | `https://daily-cloudcode-pa.googleapis.com` | CPA 全部号默认（`antigravity_executor_request.go` 第 649 到 656 行）；sub2api 付费号（`service/antigravity_gateway_retry.go` 第 50 到 71 行） |

注意两点：

1. sub2api 的注释说：免费号的令牌发到 daily 的 sandbox 地址会回 401（同文件第 50 到 57 行，issue #3611）。
2. 拉模型清单必须用发对话的同一个地址。sub2api 的注释说，别的地址可能列出这个地址用不了的模型（`client.go` 第 690 到 692 行）。

计划：地址按上游配置 `base_url` 定，默认 daily（第十二节问题 3）。不做“一个地址失败换另一个”：一个上游一个地址，要两个地址就配两个上游。

### 2.2 请求体的外层

```json
{
  "project": "proj-abc123",
  "requestId": "agent-3f2b…",
  "userAgent": "antigravity",
  "requestType": "agent",
  "model": "gemini-4-neon-high",
  "request": { "contents": [...], "systemInstruction": {...}, "tools": [...],
               "toolConfig": {...}, "generationConfig": {...}, "sessionId": "-4821…" }
}
```

| 字段 | 值 | 谁写 | 依据 |
|---|---|---|---|
| `project` | 凭据里的项目编号 | 执行器 | sub2api `gemini_types.go` 第 6 到 13 行 |
| `requestId` | `agent-` 加这次尝试的编号 | 执行器 | sub2api `request_transformer.go` 第 183 行；CPA `antigravity_executor_request.go` 第 769 到 771 行 |
| `userAgent` | 固定 `antigravity` | 格式包 | 两家都写死（sub2api 第 184 行；CPA 第 729 行） |
| `requestType` | `agent` | 格式包 | 只有纯网页搜索请求是 `web_search`（第九节） |
| `model` | IR 的 `Model` | 格式包 | |
| `request.sessionId` | 由上游会话值算出（3.1） | 格式包 | |

执行器补字段的写法：格式包写出的请求体以 `{` 开头，执行器在 `{` 后面插入 `"project":"…","requestId":"…",`。只拼字节，不重新解析。`outbound` 规则看到的是补完的整个请求体。

### 2.3 回复流的外层

每个 SSE 事件的 `data` 是 `{"response":{candidates, usageMetadata, modelVersion, responseId}, "traceId":…}`（sub2api `gemini_types.go` 第 147 到 159 行）。格式包读 `response` 下面的内容。**这是推断，没用真实抓包核对**；假服务照它合成。第 2 批已按这个形状写完。第 3 批开工前（用户批准后），先用一个号发一条最简的请求抓真流核对外层；对不上就先改 `DecodeStream` 和假服务（11.2）。

### 2.4 默认请求头

发对话、拉清单、`loadCodeAssist` 只发 3 个头：`Content-Type`、`Authorization`、`User-Agent`（sub2api `client.go` 第 46 到 51 行，注释写“与 Antigravity-Manager 保持一致，只设置这 3 个”；CPA `antigravity_executor_request.go` 第 111 到 113 行同样）。

| 头 | 值 | 层（host.md 18.3） | 依据 |
|---|---|---|---|
| `User-Agent` | `antigravity/hub/{version} (aidev_client; os_type=darwin; arch=arm64)` | ① 默认身份 | CPA `misc/antigravity_version.go` 第 126 到 133 行。CPA 在已知版本后面加 `; cl=<编号>`，2.33.0 没有编号，就不加 |
| `Content-Type` | `application/json` | ⑤ 固定头 | |
| `Authorization` | `Bearer <access_token>` | ⑤ 固定头 | |
| `Accept` | `text/event-stream`（发对话时） | ⑤ 固定头 | 两家都不发；Go 不写也行。写上是为了和 Codex 的固定头名单一致，**没核实**上游在不在乎 |

**更正 host.md 18.10：**那一行把 `X-Goog-Api-Client: gl-node/22.21.1` 列为 Antigravity 的默认头。两家都只在开通项目、隐私设置这几个接口发它（CPA `auth/antigravity/auth.go` 第 347 行；sub2api `client.go` 第 886、929 行），发对话不发。本计划照两家：发对话不带它。

不同接口用不同的 `User-Agent`（照 CPA）：

| 接口 | `User-Agent` | 依据 |
|---|---|---|
| 发对话、拉清单、`loadCodeAssist` | 上表的短写法 | CPA `misc/antigravity_version.go` 第 156 到 166 行 |
| `onboardUser` | 短写法后面加 ` google-api-nodejs-client/10.3.0`，另发 `X-Goog-Api-Client: gl-node/22.21.1`、`Accept: */*` | CPA 同文件第 168 到 184 行；`auth/antigravity/auth.go` 第 343 到 347 行 |
| 刷新令牌 | `Go-http-client/2.0` | CPA `antigravity_executor_auth.go` 第 166 到 167 行，注释说真客户端刷新令牌用 Go 的默认头 |
| 查版本号 | `electron-builder`，加 `Cache-Control: no-cache` | CPA `misc/antigravity_version.go` 第 230 到 231 行 |

**注意：UA 用哪一家没定。**sub2api 写 `antigravity/hub/{version} windows/amd64`，默认版本 2.23.0（`oauth.go` 第 37 行、第 124 到 129 行）。本机记录还写过：手动测接口时 UA 要写 `antigravity/cli/1.5.5` 这类命令行客户端的写法，否则模型表里不列 gemini-4（11-15 的记录，那时 sub2api 用的是 2.23.0）。所以“hub 2.33.0 能不能列出 gemini-4”**没核实**，提到第 3 批开工前、用户批准后先查它（11.2；第十二节问题 2）。

### 2.5 HTTP/1.1

CPA 给 Antigravity 强制用 HTTP/1.1，注释说真客户端就是这样（`antigravity_executor.go` 第 115 到 120 行、第 285 到 300 行）。Go 连 Google 默认走 HTTP/2。计划：执行器自己的 `http.Transport` 关掉 HTTP/2（`ForceAttemptHTTP2 = false`、`TLSNextProto` 置空）。头的顺序在 HTTP/1.1 上会被看到；host.md 第十二节第 8 条没做头顺序，本计划也不做，记进风险。

## 三、格式包 `codec/antigravity`

**先说结论：**照 `codec/codex` 的写法：请求直接拼字节；工具 schema 清洗结果按原始字节缓存（host.md 17.5）；流解析读 `doc` 树。只当上游，不当入口（rosetta 没有 Gemini 入口）。

```go
package antigravity // codec/antigravity

type Codec struct{}                       // 实现 codec.Upstream；零值可用
var ErrWebSearch = errors.New("rosetta 还不支持把网页搜索工具发给 Antigravity")
const DummySignature = "skip_thought_signature_validator"
func (Codec) Format() core.Format         // core.FormatAntigravity
func (Codec) EncodeRequest(r *ir.Request) ([]byte, ir.Dropped, error)
func (Codec) DecodeStream(r *ir.Request) codec.StreamDecoder
func (Codec) ParseError(status int, h http.Header, body []byte) ir.ErrorInfo
```

### 3.1 请求：中间格式 → antigravity

| 中间格式 | antigravity | 依据 |
|---|---|---|
| `Model` | 外层 `model` | |
| `System` 的文字块 | `request.systemInstruction = {"role":"user","parts":[{"text":…},…]}`，一块一个 part | sub2api `request_transformer.go` 第 342 到 420 行；CPA `antigravity_claude_request.go` 第 943 到 945 行（role 都是 `user`） |
| `Messages` 里 `Role == system` 的消息 | 文字接到 `systemInstruction.parts` 后面 | sub2api 同文件第 118 到 124 行 |
| `user`、`assistant` 消息 | `contents[] = {"role":"user" 或 "model","parts":[…]}` | sub2api `gemini_types.go` 第 26 到 30 行 |
| `text` 块 | `{"text":…}`；空白或 `(no content)` 跳过，记丢弃清单（例行） | sub2api 第 504 到 507 行 |
| 带 `Ext[antigravity]` 的 `text` 块 | `{"text":…,"thoughtSignature":…}` | 设计稿 9.3 |
| `thinking` 块 | `{"text":…,"thought":true,"thoughtSignature":…}`；签名怎么取见 3.2 | sub2api 第 509 到 536 行 |
| `image`、`document`，base64 | `{"inlineData":{"mimeType":…,"data":…}}` | sub2api 第 538 到 547 行 |
| `image`、`document`，URL 或文件编号 | 不发，记丢弃清单 | antigravity 只收 base64（设计稿 9.7） |
| `tool_use` | `{"functionCall":{"name","args","id"},"thoughtSignature"?}` | sub2api 第 549 到 567 行 |
| `tool_result` | `{"functionResponse":{"name","id","response":{"result":文字}}}`；结果里的图片接在后面，成单独的 `inlineData` part | sub2api 第 568 到 597 行、第 643 到 670 行。`name` 用前面同编号的 `tool_use` 的名字 |
| `tool_result.IsError` | 照 sub2api `parseToolResultContent` 的写法（第 600 到 640 行） | 实现时照抄，测试里写明 |
| `Tools`（函数工具） | `request.tools = [{"functionDeclarations":[{"name","description","parameters"}]}]`，全部放进一个对象 | sub2api 第 802 到 905 行 |
| `Tools`（`web_search`） | 本计划第 1 到 6 批回 `ErrWebSearch`，客户端收到 400 | 同 host.md 9.2；第九节等代理 A |
| `ToolChoice`：`auto`、没写 | `toolConfig.functionCallingConfig.mode = "VALIDATED"` | sub2api 第 155 到 163 行，注释说没有 `toolConfig` 上游会拒 |
| `ToolChoice`：`any` | `mode = "ANY"` | Gemini 公开文档 |
| `ToolChoice`：`none` | `mode = "NONE"` | 同上 |
| `ToolChoice`：`tool` | `mode = "ANY"`，`allowedFunctionNames = [短名]` | 同上 |
| `ParallelTools` | 不发，记丢弃清单（例行） | Gemini 没有这一项 |
| `MaxTokens` | `generationConfig.maxOutputTokens`；0 不写 | |
| `Sampling` | `temperature`、`topP`、`stopSequences` | |
| `Thinking` | 见 3.3 | |
| `OutputFormat` | 不发，记丢弃清单 | Claude Code 不用它；不编需求 |
| `UpstreamSession` | `request.sessionId`：上游会话值前 16 个十六进制字符当 64 位数，去掉最高位，写成 `-` 加十进制。空就不写 | 照两家的样子（sub2api `request_transformer.go` 第 25 到 41 行；CPA `antigravity_executor_request.go` 第 803 到 826 行）。上游认不认别的写法**没核实** |
| `Ext[claude].cache_control` 等 | 不发，记丢弃清单（例行） | 设计稿 9.7 |

工具名：Gemini 函数名最长 64 个字符（推断，照 Codex 的上限）。超长的照 host.md 9.3 缩短，反向表写进 `r.ToolNames`。缩短的代码在 `codec/codex/toolname.go`，计划把它搬进 `codec` 包当公用函数，两个格式包共用（第 1 批，改动 `codec/codex` 一个文件）。

**不写的东西：**身份提示词。sub2api 默认在系统提示开头加一段 “You are Antigravity…”（`request_transformer.go` 第 193 到 210 行、第 385 到 405 行）。CPA 把同样的话注释掉了，不发（`antigravity_executor.go` 第 49 行）。本计划照 CPA 不发。要发，写一条 ② `request` 规则，不改代码。

### 3.2 签名

**先说结论：**和 Codex 一样，签名打包进 `rs1.antigravity.`，签名里带模型名和账号标记。账号标记 `acct` 的算法现在是 `codec/codex` 私有的 `acctTag`，计划搬进 `codec/ir`（`ir.AcctTag`），两个格式包共用。

写给客户端时，签名包的样子：

```
rs1.antigravity.<base64url({"ext":{"thoughtSignature":"EuYB…","acct":"5f0c…"},"model":"gemini-4-neon-high","dir":"prev","kind":"tool_use"})>
```

- 思考块上的签名：写进这个思考块的 `signature`，没有 `dir`、`kind`。
- 工具调用、文字上的签名：`codec/claude` 在那一块后面补一个只有签名的思考块（`dir=prev`）。这是现有的通用做法（host.md 第八节），`codec/claude` 不用改。
- Claude 模型的签名也原样装进去，不解 base64。CPA 给 Claude 客户端时先解掉一层 base64（`antigravity_claude_response.go` 第 27 到 41 行），因为它要把签名装成真 Claude 签名的样子。rs1 包住了就不用装。

生成上游请求时，一个块带不带签名，按下表定：

| 情况 | Gemini 模型 | Claude 模型 | 依据 |
|---|---|---|---|
| 有 `Ext[antigravity]`，模型和账号都对得上 | 原样写 `thoughtSignature` | 原样写 | |
| 签名来自另一个模型 | 换成 `skip_thought_signature_validator`，记丢弃清单（改写） | 思考块整块丢掉；工具调用、文字不带签名；记丢弃清单 | sub2api `request_transformer.go` 第 109 到 111 行、第 518 到 566 行 |
| 签名来自另一个账号 | 同上 | 同上 | sub2api `service/gemini_native_signature_cleaner.go` 第 9 到 20 行：换号后旧签名验不过（推断签名按账号绑定） |
| 没有 `Ext[antigravity]`（例如真 Claude 签名、Codex 推理） | 思考块丢掉；工具调用补 `skip_thought_signature_validator` | 思考块丢掉 | 同上 |
| Claude 模型丢过思考块 | — | 本请求不开思考（`thinkingConfig` 不写），记丢弃清单 | sub2api 第 127 到 136 行：缺签名的思考块会让上游回签名错误 |

`skip_thought_signature_validator` 是 Google 文档给的跳过校验的值（https://ai.google.dev/gemini-api/docs/thought-signatures ，sub2api 第 480 到 483 行引用）。只对 Gemini 模型有用，Claude 模型不收（sub2api 第 519 到 521 行的注释）。

模型分两类的判断：模型名以 `claude-` 开头算 Claude 模型，其余算 Gemini 模型。这是格式知识，放在格式包里（照 sub2api 第 111 行、CPA `antigravity_executor_request.go` 第 79 行）。

**兜底：**上游还是回签名错误时，error 规则用现有的 `strip_thinking` 修正重试一次（5.2 的 `ag.400-signature`）。sub2api 还有第二级“把工具调用改成文字”（设计稿叫 `downgrade_tool_blocks`，sub2api `antigravity_gateway_claude.go` 第 168 到 200 行）。本计划不做，等真上游见过“删了思考块还回签名错误”再加。

### 3.3 思考参数

| 中间格式 | antigravity | 依据 |
|---|---|---|
| 没写 | 不写 `thinkingConfig` | |
| `off` | `thinkingConfig: {thinkingBudget: 0}` | 设计稿 9.6 |
| `budget`，n > 0 | `{thinkingBudget: n, includeThoughts: true}`；Claude 模型且 `maxOutputTokens ≤ n` 时，`maxOutputTokens` 改成 n + 1000，记丢弃清单（改写） | sub2api 第 63 到 80 行、第 712 到 735 行 |
| `budget`，n = -1 | `{thinkingBudget: -1, includeThoughts: true}` | 设计稿 9.6 |
| `adaptive`，任何档位 | `{thinkingBudget: -1, includeThoughts: true}`；档位记丢弃清单（改写） | sub2api 11-19 的补丁 3：发 `thinkingLevel: XHIGH` 会被 Google 回 400，官方客户端也一样，统一改发 `-1`（本机记录） |

例子：Claude Code 发 `thinking: {type: adaptive}` 加 `effort: xhigh`，发给 Antigravity 的是 `thinkingBudget: -1`。`includeThoughts` 不写的话，上游不回思考，也不回签名（设计稿 9.6）。

### 3.4 工具 schema 清洗

**先说结论：**照 CPA 的做法（`util/gemini_schema.go`），不照 sub2api 的白名单。理由：sub2api 只留 7 个键（`schema_cleaner.go` 第 291 到 305 行），`anyOf`、`nullable` 全丢，丢掉的约束也不留说明。CPA 把删掉的约束写进 `description`，模型还看得到。

清洗结果按原始字节缓存，和 `codec/codex` 的 `schemacache.go` 一样（缓存只省时间，不改结果）。

| 做法 | 关键字 | 依据 |
|---|---|---|
| 展开再删 | `$ref` 指向本 schema 的 `$defs`、`definitions` 的展开；之后删 `$defs`、`definitions` | CPA 第 141 到 143 行 |
| 改写 | `const` → 单值 `enum`；`enum` 的值都写成字符串 | CPA 第 145 到 146 行；sub2api 第 256 到 288 行、第 436 到 452 行 |
| 改写 | `type: ["string","null"]` → `type: "string"` 加 `nullable: true` | CPA 第 167 到 169 行（`flattenTypeArrays`） |
| 合并 | `allOf` 合进 `properties`、`required` | CPA 第 161 到 163 行 |
| 改写 | `prefixItems` → `items` | sub2api 第 123 到 139 行 |
| 搬进 `description` 再删 | `minLength`、`maxLength`、`exclusiveMinimum`、`exclusiveMaximum`、`pattern`、`minItems`、`maxItems`、`uniqueItems`、`contains`、`format`、`default`、`examples`、`minimum`、`maximum`、`multipleOf` | CPA 第 1657 到 1671 行 |
| 直接删 | `$schema`、`$id`、`$comment`、`additionalProperties`、`patternProperties`、`propertyNames`、`unevaluatedProperties`、`unevaluatedItems`、`if`、`then`、`else`、`not`、`dependentRequired`、`dependentSchemas`、`contentSchema`、`additionalItems`、`readOnly`、`writeOnly`、`deprecated`、`title`、`x-` 开头的键 | CPA 第 468 到 474 行、第 642 行 |
| 补 | `type: object` 没有属性时补一个 `reason` 属性并设为必填（VALIDATED 模式要求） | CPA 第 188 到 191 行；sub2api 第 362 到 376 行 |
| 补 | `type: array` 没有 `items` 时补 `items: {type: string}` | CPA 第 185 行；sub2api 第 379 到 395 行 |
| 对齐 | `required` 里只留 `properties` 里有的名字 | sub2api 第 397 到 413 行 |
| 只对 Claude 模型 | 多分支的 `anyOf`、`oneOf` 压成一支 | CPA 第 59 到 70 行：Claude 那一侧会回 “JSON schema is invalid”（CPA issue 3662） |

**注意：**只清洗 schema 本身，不碰对话里工具调用的参数。CPA 第 20 到 27 行专门警告过：拿整个请求去清洗，会把参数里叫 `title`、`format` 的键删掉，上过生产。

`enum` 两家不同：sub2api 把值转成字符串，CPA 对 Antigravity 工具删掉全部 `enum`、只在 `description` 里留提示（CPA 第 81 行 `dropAllEnums`、第 1495 行）。计划照 sub2api 留着。**没核实**哪个对，第 6 批用一个带数字 `enum` 的工具试。

### 3.5 回复流：antigravity → 中间格式

照设计稿 9.4 的“antigravity 格式的流”表，补上本计划定的细节：

| 情况 | 中间格式事件 | 依据 |
|---|---|---|
| 第一个事件 | `message_start`，`ID` 取 `responseId`，`Model` 取 IR 的模型名 | |
| `{"text":…,"thought":true}` | 思考块；和上一个 part 种类不同就换块 | 设计稿 9.4 |
| `{"text":…}` | 文字块 | |
| `{"functionCall":{name,args,id}}` | 工具调用块，参数整段作为一个参数增量。带 `name` 的新调用一定换块；只带 `args` 的接在当前块 | 设计稿 9.4；CPA `antigravity_claude_response.go` 第 425 到 470 行 |
| `functionCall` 没有 `id` | 编号是 `toolu_ag_` 加 `responseId` 的 sha256 前 12 个十六进制字符、`_`、块序号。同样的流得到同样的编号 | 设计稿 9.4。sub2api 用随机数（`stream_transformer.go` 第 377 到 380 行），不确定。下一轮把这个编号原样写回 `functionCall.id`、`functionResponse.id`，上游收不收**没核实** |
| part 带 `thoughtSignature` | 当前块上一个签名增量：`Delta.Ext[antigravity].Known = {thoughtSignature, acct}`，`Model` 填本次模型 | |
| 文字为空、只带签名的 part | 挂当前块；没有当前块，先记下，挂到下一个块。落在回答文字上的签名丢掉：当前块是文字、记下的签名等到的下一个块是文字、到流结束都没有下一个块，这三种都丢（11-20 改；原来补一个只有签名的思考块，它排在回答后面当最后一块，`claude -p` 的结果成了空串） | CPA `antigravity_claude_response.go` 第 273 到 276 行、`signature_cache.go` 第 127 行（文字后的签名等于丢掉）；不照 sub2api `stream_transformer.go` 第 502 到 506 行的 `trailingSignature` |
| `usageMetadata` | `Usage`：`Input = promptTokenCount − cachedContentTokenCount`（不小于 0），`CacheRead = cachedContentTokenCount`，`Output = candidatesTokenCount + thoughtsTokenCount`，`Reasoning = thoughtsTokenCount` | sub2api 第 109 到 118 行 |
| `finishReason` | 记下来，不马上结束；读到流结束再发 `message_delta`、`message_stop` | 设计稿 9.4（用量可能在尾块） |
| 停止原因 | 用过工具 → `tool_use`；`MAX_TOKENS` → `max_tokens`；`SAFETY`、`RECITATION`、`PROHIBITED_CONTENT`、`SPII`、`BLOCKLIST` → `refusal`；`STOP` → `end_turn`；其余 → `other` | sub2api 第 524 到 530 行；设计稿 9.4 停止原因表 |
| `finishReason: MALFORMED_FUNCTION_CALL` 且没有可见输出 | 不算正常结束；`Failure()` 报出，错误体 `{"error":{"type":"malformed_function_call",…}}`，状态码 502 | CPA 第 106 到 110 行；设计稿 5.5 |
| 流里的 `{"error":{…}}` | `Failure()` 报出，状态码按 `error.code` | |
| `groundingMetadata` | 本计划不处理，只带原事件 | 等代理 A（第九节） |
| 流结束，没见过 `finishReason` | `Finish()` 返回 `complete=false`，pipeline 记 `incomplete_stream` | 现有约定 |

“写过内容”的判断照 host.md 5.5 第 12 条：思考块要有文字或签名才开块。只有一个空 part 不开块，这时流里失败还能换号重试。

### 3.6 错误体

`ParseError` 读 Google 的错误体：

```json
{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED",
  "details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"model":"gemini-4-neon-high"}},
             {"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"15s"}]}}
```

| `error.status` | 错误种类（host.md 4.1 第 3 条） |
|---|---|
| `INVALID_ARGUMENT`、`FAILED_PRECONDITION` | `invalid_request` |
| `UNAUTHENTICATED` | `authentication` |
| `PERMISSION_DENIED` | `permission` |
| `NOT_FOUND` | `not_found` |
| `RESOURCE_EXHAUSTED` | `rate_limit` |
| `UNAVAILABLE` | `overloaded` |
| `DEADLINE_EXCEEDED` | `timeout` |
| 其余、没有 `status` | 按 HTTP 状态码（和 `codec/codex` 的 `statusType` 一样） |

外面套了一层数组的写法（`[{"error":{…}}]`）也认，取第一个（第 2 批的实现）。错误文字取 `error.message`。错误体样子的依据：sub2api `service/antigravity_rate_limit_test.go` 第 172 到 178 行、第 350 到 370 行。

## 四、执行器 `executor/google`

### 4.1 接口

```go
package google // executor/google

const DefaultBaseURL = "https://daily-cloudcode-pa.googleapis.com" // 第十二节问题 3
const DefaultTokenURL = "https://oauth2.googleapis.com/token"
const DefaultVersionURL = "https://antigravity-hub-auto-updater-974169037036.us-central1.run.app/manifest/latest-arm64-mac.yml"
const DefaultVersion = "2.33.0" // CPA 回退值 2.29.0；2026-11-20 实测 manifest 是 2.33.0
const DefaultSkew = 3 * time.Minute
var FixedHeaders = []string{"Authorization", "Content-Type", "Accept"}
var DefaultProfile = map[string]string{"User-Agent": "antigravity/hub/{version} (aidev_client; os_type=darwin; arch=arm64)"}
type Options struct { BaseURL, TokenURL, VersionURL, ClientID, ClientSecret string; Skew time.Duration
	Client *http.Client; Creds CredStore; Now func() time.Time; Profile map[string]string; Version func() string }
// 令牌的读、刷、拦用 executor/oauth（oauth.Tokens），本包只写 Exchange
func New(opt Options) *Executor
type CredStore interface { Credential(…); SaveTokens(…); SaveProjectID(…) } // 见 4.5：只写自己那几列，互不覆盖
func FillCredential(c store.Credential) store.Credential       // 导入时补 state
// 实现 executor.Executor、executor.VersionSource、executor.ModelLister（原 Syncer 已拆成这两个）；不实现 executor.UsageReader（4.6）
```

`Format()` 返回 `core.FormatAntigravity`。`core` 加这个常量。

`Build` 的步骤：

1. 取令牌（4.2）。
2. 取项目编号（4.3）。
3. 在请求体的 `{` 后插入 `"project"`、`"requestId"`（2.2）。
4. 地址：`{BaseURL}/v1internal:streamGenerateContent?alt=sse`。
5. 请求头：写 ① 默认身份档案（`{version}` 换成当前版本号），再写 ⑤ 固定头。账号专用的头不在执行器里：写成数据库规则 `match: {account: …}`、`stage: [outbound, models]`（plan-rewrite-scope.md 第六节删了 `acct.Headers`）。

`Send` 和 Codex 一样：发出去，不管状态码都返回 `Result`。用自己的 HTTP/1.1 客户端（2.5）。`Options.Client` 给了就用它（测试注入）。

### 4.2 Google OAuth 和刷新令牌

| 项 | 值 | 依据 |
|---|---|---|
| client_id | `1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com` | sub2api `oauth.go` 第 28 行；CPA `auth/antigravity/constants.go` 第 6 行，两家相同 |
| client_secret | 两家源码里都有，值相同（sub2api `oauth.go` 第 73 行；CPA `constants.go` 第 7 行）。这是装在桌面客户端里的公开值 | 代码里写常量，配置能换（`Options.ClientSecret`） |
| scope | 刷新时不用传 scope | 刷新请求只有 `client_id`、`client_secret`、`grant_type=refresh_token`、`refresh_token`（CPA `antigravity_executor_auth.go` 第 154 到 158 行） |
| 登录时的 scope（本计划不做登录，只记下） | `cloud-platform`、`userinfo.email`、`userinfo.profile`、`cclog`、`experimentsandconfigs`；CPA 多一个 `aicode` | sub2api `oauth.go` 第 43 到 47 行；CPA `constants.go` 第 11 到 18 行 |
| 回复 | `{access_token, expires_in, token_type, scope}`；`refresh_token` 通常没有 | sub2api `client.go` 第 61 到 67 行 |
| access token 寿命 | 推断 3600 秒（Google 惯例）；sub2api 存的过期时刻再提前 300 秒（`antigravity_oauth_service.go` 第 187 行） | |

**refresh token 能不能重复用：推断能，没核实。**第 6 批第 1 步先连刷两次核实（第十节第 1 行）。依据：

1. sub2api 刷新失败后，拿同一个 refresh token 最多再试 3 次（`antigravity_oauth_service.go` 第 169 到 210 行）。只能用一次的令牌不会这样写。
2. 两家都只在回复里有新 refresh token 时才换掉旧的（sub2api 同文件第 464 到 466 行；CPA `antigravity_executor_auth.go` 第 138 到 140 行）。回复里没有时，继续用旧的。
3. Google 的 OAuth 文档说 refresh token 一直有效，直到用户撤销、半年没用或超过数量上限；没有说用一次就作废。

所以刷新的规矩和 Codex（host.md 第七节）不同：

| 刷新结果 | Codex 现在 | Antigravity 计划 |
|---|---|---|
| `invalid_grant`、`invalid_client`、`unauthorized_client`、`access_denied`，或 401 | `state = relogin` | 同（sub2api 第 260 到 270 行的不可重试名单） |
| 发出后超时、网络错、5xx、429 | `state = needs_human`，不再自动刷 | 不写 `state`。这次算网络错（`kind: net`）；下一个请求还能再刷 |
| 2xx 但没有 `access_token` | `needs_human` | 同 `net`，记 Error 日志 |
| 2xx 没有新 `refresh_token` | `needs_human` | 正常：继续用旧的 |

其余照 Codex：离过期不到 3 分钟就刷新；同一个账号同时只刷一次（进程内 singleflight）；客户端断开不打断；30 秒超时；新令牌先 `SaveTokens` 成功再用（只写令牌几列，不碰 `project_id`，4.5）；上游回 401 时 `Refresh(sent)` 比较令牌换没换过。凭据里没有过期时刻时，当作已经过期，第一次用就刷新（Google 的 access token 不是 JWT，读不出过期时刻）。

代码组织：**已做（11-20，backend 分支）。**anthropic 执行器的 Claude 订阅号也要刷新令牌，所以 singleflight、内存拦截、`Refresh(sent)` 比较这一套已经搬进 `executor/oauth`（`oauth.Tokens`），openai、anthropic 共用；各家只写 `oauth.Exchange`（发刷新请求、解析回复）。`executor/google` 照这样写。**注意：**`oauth.Tokens` 现在只有严格的做法（结果未知写 `needs_human`）；上表里 Antigravity 要松的做法（结果未知算 `net`、不写 `state`），做第 3 批时要给 `oauth.Tokens` 加一项选项（推断约 20 行）。

### 4.3 项目编号

**先说结论：**项目编号存在凭据里（新列 `project_id`，4.5）。导入时有就直接用；没有就在第一次 `Build` 时开通，写回数据库。

开通的步骤（照 CPA `auth/antigravity/auth.go` 第 97 到 135 行、第 320 到 404 行，sub2api `client.go` 第 469 到 627 行）：

1. `loadCodeAssist`，请求体 `{"metadata":{"ideType":"ANTIGRAVITY","ideVersion":"{version}","ideName":"antigravity"}}`。
2. 回复里 `cloudaicompanionProject`（字符串，或 `{"id":…}`）有值：就是项目编号。
3. 没有：从 `allowedTiers` 里挑 `isDefault: true` 的 `id`，没有就用 `currentTier.id`；调 `onboardUser`，请求体 `{"tierId":…,"metadata":{"ideType":"ANTIGRAVITY","platform":"PLATFORM_UNSPECIFIED","pluginType":"GEMINI"}}`。
4. `onboardUser` 回 `done: false` 时每 2 秒再问一次，最多 5 次；`done: true` 时取 `response.cloudaicompanionProject`。
5. 拿到后 `SaveProjectID` 写回（只写 `project_id` 一列，4.5），再继续 `Build`。

规矩：

- 同一个账号同时只开通一次（和刷新共用 singleflight 的写法，键不同）。
- 每次开通的上限是 30 秒；客户端断开不打断。
- 失败分两种：
  - 网络错、5xx、429：返回普通错误，这次算 `kind: net`，下一个请求再试。
  - 4xx（例如 403 账号没资格）：写 `state = needs_human`，返回 `*AuthError`。理由：这个号要人工看；`Check` 看到 `needs_human` 会一直不过，挑号时不会反复撞开通。
- 例子：新导入的号 ag02 没有项目编号。10:00:07 第一个请求挑到 ag02，`Build` 先调 `loadCodeAssist`，拿到 `proj-abc123`，写进数据库，再发对话。第二个请求直接用数据库里的值。

多副本：不靠“`onboardUser` 是幂等的”这个推断（没核实）。单进程用 singleflight；多副本时开通和刷新令牌一样，先锁凭据行（host.md 19.11 已列的那件），拿到锁的副本开通，别的副本等它写完再读。

sub2api 每次刷新令牌都重新调 `loadCodeAssist`（`antigravity_oauth_service.go` 第 302 到 325 行）。本计划不这样做：项目编号不会每小时变；不编需求。上游回“invalid project resource name”时由 error 规则处理（5.2）。

### 4.4 版本号和模型清单（`VersionSource`、`ModelLister`）

`LatestVersion`：

1. `GET {VersionURL}`，头 `User-Agent: electron-builder`、`Cache-Control: no-cache`。
2. 回复体最多读 4096 字节（照 CPA 第 247 行），按 YAML 读 `version`。
3. 不是 `x.y.z` 就报错。只升不降、30 秒上限，都由 `catalog` 管（host.md 18.2、18.5）。

YAML 用现有依赖 `gopkg.in/yaml.v3`（内核已经用它）。

`Models`：

1. 取令牌和项目编号（和 `Build` 一样）。
2. `POST {BaseURL}/v1internal:fetchAvailableModels`，请求体 `{"project":"…"}`，头和发对话一样：① 默认身份档案、⑤ 固定头，再跑 `models` 阶段的规则（plan-rewrite-scope.md 4.5）。
3. 回复是 `{"models":{"gemini-4-neon-high":{"displayName":…,"quotaInfo":{"remainingFraction":0.8,"resetTime":"2026-11-20T15:00:00Z"},…},…},"deprecatedModelIds":{…}}`（sub2api `client.go` 第 650 到 683 行）。
4. 每个键变成一个 `ModelEntry{Slug: 键, Visibility: "list"}`。`Priority`、`MinVersion` 没有，写零值。
5. `deprecatedModelIds` 不进清单。

`app.defaultVersion("antigravity")` 返回 `DefaultVersion`。`catalog` 不用改（host.md 18.6 最后一段）。

### 4.5 存储的改动

`credentials` 表加两列（下一版迁移。迁移版本号按实现顺序依次编，本文不写死：第 2 版是管理网页第二版第 1 批（`users`、`user_sessions`、`keys.user`），之后谁先做谁用下一版；迁移提交后冻结，后续改动新加一版（docs/plan-order.md）。`email` 列管理网页第二版第 7 批也要，哪边先做哪边加，另一边直接用）：

| 列 | 意思 | 例子 |
|---|---|---|
| `project_id` | Antigravity 的项目编号；Codex 账号为空 | `proj-abc123` |
| `email` | 账号的邮箱，只给 `account list` 显示 | `a@example.com` |

`store.Credential` 加 `ProjectID`、`Email` 两个字段。契约测试 `storetest` 加一项：两列能写能读。

**写凭据拆成两个方法，互不覆盖：**现在的 `SaveCredential` 整行覆盖。开通项目和刷新令牌会同时发生（两个请求、两个副本，或网页上重新登录）：拿着旧 `Credential` 刷新的那一边，会把另一边刚写的 `project_id` 盖成空。所以拆成：

| 方法 | 只写哪几列 | 谁用 |
|---|---|---|
| `SaveTokens` | `access_token`、`refresh_token`、`id_token`、`expires_at`、`state` | 刷新令牌、网页重新登录（plan-web-v2.md 5.4） |
| `SaveProjectID` | `project_id` | 开通项目（4.3） |

加号（`account add`、网页登录加新号）照旧整行写。Codex 执行器的刷新也改用 `SaveTokens`。契约测试加一项：先 `SaveProjectID`，再用不带项目编号的令牌 `SaveTokens`，`project_id` 还在。

不复用 `account_id` 列。理由：`account_id` 是 ChatGPT 的账号编号，写进 `Chatgpt-Account-Id` 头。项目编号是另一样东西；一个词一个意思（第十二节问题 5）。

### 4.6 用量

**Antigravity 的回复头里没有额度头。**依据：sub2api 的 Antigravity 代码只读 `x-request-id` 这一个回复头（`antigravity_gateway_claude.go` 第 162、443 行）；CPA 也不读别的头。所以执行器不实现 `executor.UsageReader`。

额度只有接口能查：`fetchAvailableModels` 里每个模型的 `quotaInfo.remainingFraction`（剩余比例，0 到 1）和 `resetTime`。sub2api 换算成“已用百分比 = (1 − 剩余比例) × 100”（`antigravity_quota_fetcher.go` 第 147 到 152 行）。

现在的 `usage` 表按“账号 + 窗口长度”存，Antigravity 是按模型给，放不进去。计划：同步模型清单时，把每个模型的已用百分比和重置时刻也记进清单的 JSON（`ModelEntry` 加两个可选字段），`/status` 和 `rosetta sync` 能看到，挑号不看。不另发请求。第十二节问题 4 要用户定做不做。

### 4.7 凭据导入的格式

`rosetta account add <配置目录> ag01 --upstream antigravity --credentials ag01.json`，JSON 文件：

```json
{
  "access_token": "ya29.…",
  "refresh_token": "1//0g…",
  "expires_at": "2026-11-20T06:30:00Z",
  "project_id": "proj-abc123",
  "email": "a@example.com",
  "state": "ok"
}
```

| 字段 | 必填 | 意思 |
|---|---|---|
| `access_token` | 否 | 没有或过期了，第一次用时刷新 |
| `refresh_token` | 是 | |
| `expires_at` | 否 | 没有就当已过期 |
| `project_id` | 否 | 没有就第一次用时开通（4.3） |
| `email` | 否 | 只用来显示 |
| `state` | 否 | 同 host.md 第七节 |

导入文件是明文的，只是输入：`account add` 读完以后，库里存的是主密钥加密后的密文（plan-web-v2.md 7.2），文件由用户删掉（4.8 第 3 步）。`id_token`、`account_id` 对 Antigravity 没意义，写了也不用。`antigravityexec.FillCredential` 只补 `state`。`cmd/rosetta` 读 JSON 的代码加两个键。报错照 host.md 第七节第 1 条：写清路径和原因，不带文件内容。

### 4.8 从 sub2api 导出一个号

sub2api 的账号在 PostgreSQL 的 `accounts` 表里（`ent/schema/account.go` 第 36 行），凭据是 JSON 列 `credentials`，软删除列 `deleted_at`。Antigravity 号是 `platform = 'antigravity'`、`type = 'oauth'`。`credentials` 里的键：`access_token`、`refresh_token`、`expires_at`（unix 秒的字符串，已经提前了 300 秒）、`project_id`、`email`、`plan_type`（`antigravity_oauth_service.go` 第 459 到 480 行）。

**以下步骤由用户在 sub2api 的机器上做，本计划的实现步骤不查生产库。**

第 1 步，只读列出号，不打印令牌：

```bash
PGOPTIONS='-c default_transaction_read_only=on' psql "$SUB2API_DSN" -X -v ON_ERROR_STOP=1 -c "
SELECT id, name, status, schedulable,
       credentials->>'email'      AS email,
       credentials->>'project_id' AS project_id,
       credentials->>'plan_type'  AS plan_type,
       to_timestamp((credentials->>'expires_at')::bigint) AS expires_at,
       length(credentials->>'refresh_token') AS refresh_token_len
FROM accounts
WHERE platform = 'antigravity' AND type = 'oauth' AND deleted_at IS NULL
ORDER BY id;"
```

第 2 步，把一个号（例子里是编号 123）直接写进权限 0600 的文件，不经过屏幕：

```bash
umask 077
PGOPTIONS='-c default_transaction_read_only=on' psql "$SUB2API_DSN" -X -A -t -v ON_ERROR_STOP=1 -c "
SELECT json_build_object(
  'access_token',  credentials->>'access_token',
  'refresh_token', credentials->>'refresh_token',
  'expires_at',    to_char(to_timestamp((credentials->>'expires_at')::bigint) AT TIME ZONE 'UTC',
                           'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"'),
  'project_id',    credentials->>'project_id',
  'email',         credentials->>'email')
FROM accounts
WHERE id = 123 AND platform = 'antigravity' AND type = 'oauth' AND deleted_at IS NULL;" > secrets/ag01.json
test -s secrets/ag01.json && echo 导出了 || echo 没有这个号
```

第 3 步：`rosetta account add examples/antigravity ag01 --upstream antigravity --credentials secrets/ag01.json`，然后马上删掉 `secrets/ag01.json`。rosetta 库里存的是加密后的令牌，不留明文文件。

**注意：**导出以后 sub2api 和 rosetta 都会用同一个 refresh token 刷新。按 4.2 的推断，两边互不作废；但两边共用这个号的额度。验收期间建议在 sub2api 里把这个号设成不可调度。

## 五、错误和规则

### 5.1 假 429

**先说结论：**不写代码，用现有的分类规则和 `block.delete`。

事实（本机 11-15、11-19 的记录）：Antigravity 对 Claude Code 的请求回 429 “Resource has been exhausted (e.g. check quota).”，`error.details` 为空，不是额度满。触发的是 Claude Code 系统提示里两处：

1. “Dual-use security tools (C2 frameworks…” 开头的那一句。
2. Harness 一节里 “ - Text inside <pasted_content> tags was pasted into the message by the user…” 那一整行（2.1.326 起有）。

只删这两处，请求就 200。

rosetta 已有的做法：`examples/acceptance/classify/claude-code.yaml` 把它们切成块 `system/claude-code/main/intro/dual-use`、`system/claude-code/main/harness/pasted-content`；`examples/acceptance/rules/10-inbound.yaml` 的 `cc.strip-429-triggers` 在 ① `inbound` 阶段删掉。

Antigravity 的例子配置照搬，改两处：

```yaml
rules:
  - name: ag.strip-429-triggers
    stage: request            # ② 才知道上游；① 还没定上游
    match: {upstream: antigravity}
    do:
      - block.remove: [system/**/dual-use, system/**/pasted-content]
```

- 放在 ② `request`：只对发 Antigravity 的请求删，发 Codex 的不动。② 的报文是中间格式的 JSON，系统提示也在 `system[*].text`，分类规则的路径一样（host.md 5.3）。**分类规则在 ② 上能不能切出同样的块，实现时用 `rosetta rules test` 核对**；不能就退回 ① 并用 `glob(get("model"), "gemini-*")` 当条件。
- Claude Code 换了措辞时，只改分类规则的正则，不用编译。

### 5.2 error 规则（`examples/antigravity/rules/90-error.yaml`）

照 host.md 5.4 的写法，`mode: first`，按这个顺序。全部规则写 `match: {upstream: antigravity}`。

**先说结论：**第 5 批的例子只放“已核实”一列是“是”的规则。其余的规则行为只照 CPA、sub2api 的源码推断，没见过真回复，标“真上游核实后再定”：第 6 批真上游见到对应的回复、核对过字段以后再加进例子。没有规则命中时按 `return` 回错（host.md 5.5），不会白白冷却或反复重试。

| 规则 | 什么时候命中 | 怎么办 | 依据 | 已核实 |
|---|---|---|---|---|
| `ag.429-quota` | 429，`error.details[*].reason` 是 `QUOTA_EXHAUSTED` 或 `INSUFFICIENT_G1_CREDITS_BALANCE` | 冷却 `retryDelay` 秒，没有就 1 小时；换号 | CPA `antigravity_executor_credits.go` 第 232 到 260 行 | 否，真上游核实后再定 |
| `ag.429-rate-short` | 429，`reason` 是 `RATE_LIMIT_EXCEEDED`，`retryDelay` 小于 3 秒 | 不冷却；等 3 秒，同一个号再试 1 次 | CPA 同处，阈值 3 秒（`antigravity_executor.go` 第 48 行） | 否，真上游核实后再定 |
| `ag.429-rate-long` | 429，`reason` 是 `RATE_LIMIT_EXCEEDED`，`retryDelay` 不小于 3 秒 | 冷却 `retryDelay` 秒（没有就 30 秒）；换号 | CPA 同处；sub2api 默认 30 秒（`antigravity_gateway_service.go` 第 35 行） | 否，真上游核实后再定 |
| `ag.429-bare` | 429，`error.details` 没有或为空 | 回错，不冷却 | 假 429 的样子（本机 11-15、11-19 实测）；sub2api 11-19 补丁 3 也改成“没说明的 429 不锁” | 是 |
| `ag.503-capacity` | 503，`reason` 是 `MODEL_CAPACITY_EXHAUSTED`，或文字含 `No capacity available` | 不冷却；等 5 秒，同一个号再试 1 次 | sub2api `antigravity_gateway_retry.go` 第 133 到 175 行：容量是各号共享的，换号没用 | 否，真上游核实后再定 |
| `ag.400-signature` | 400，文字含 `signature`，或同时含 `expected` 和 `thinking` | 同一个号再试 1 次，`fixes: [strip_thinking]` | sub2api `antigravity_gateway_claude.go` 第 487 到 505 行 | 否，真上游核实后再定 |
| `ag.400-project` | 400，文字含 `invalid project resource name` | 冷却 1 分钟，换号 | sub2api 同文件第 792 到 815 行：Google 间歇性的错 | 否，真上游核实后再定 |
| `ag.401` | 401 | 强制刷新令牌，同一个号再试 1 次 | 和 Codex 的 `codex.401` 同一个做法 | 是（做法通用，不靠上游细节） |
| `ag.malformed-call` | `facts.kind == "stream_failed"`，`error.type` 是 `malformed_function_call` | 同一个号再试 1 次 | 设计稿 5.5 | 否，真上游核实后再定 |
| `credentials-unreadable`、`auth-broken` | 同 Codex 的两条 | 同 | host.md 5.4 | 是 |

不加 403、404、5xx 的规则（同 host.md 第十二节第 29 条）：没规则时本来就回错。

`retryDelay` 的读法：Google 的 `RetryInfo.retryDelay` 是 protobuf 的 Duration，JSON 里写成秒数加 `s`，例如 `"15s"`、`"0.201506475s"`。规则模板去掉 `s` 再转数。下面是第 6 批核实以后要加的样子（写法照 rule-spec：`match`、RFC 9535 过滤）：

```yaml
  - name: ag.429-rate-long
    stage: error
    match: {upstream: antigravity}
    when: >-
      resp.status == 429 &&
      exists('error.details[?@.reason == "RATE_LIMIT_EXCEEDED"]') &&
      (get('error.details[?@.retryDelay].retryDelay') ?? "") matches "^[0-9]+(\\.[0-9]+)?s$" &&
      float(trimSuffix(get('error.details[?@.retryDelay].retryDelay'), "s")) >= 3
    do:
      - cooldown: {reason: rate_limited, seconds: '${float(trimSuffix(get("error.details[?@.retryDelay].retryDelay") ?? "", "s"))}', for: 30s, min: 1s}
      - switch_account: true
```

为什么这样写：

1. `reason` 用过滤判断有没有，不用 `in`：`get` 回的是一个字符串，expr 的 `in` 右边要数组或映射，写字符串会出错，整条规则跳过。
2. `retryDelay` 先用 `matches` 查是不是“数字加 s”，再转数。`"4m50s"`、`"500ms"` 这种写法（sub2api `antigravity_rate_limit_test.go` 第 461、476 行，推断是测试自己写的）不满足，这条规则不命中，不会在 `float` 那里出错。

**要核对的一件事（实现时用 `rosetta rules test`）：**`trimSuffix`、`float` 是表达式库自带的函数，rule-spec 附录 C.4 列了 `float()`，`trimSuffix` 第 4 批核对 expr v1.17.8 的函数清单时确认。拦掉了就用 `replace` 改写。

## 六、配置例子（`examples/antigravity/`）

```yaml
listen: 127.0.0.1:3000
database: data/rosetta.db
upstreams:
  - name: antigravity
    executor: google        # 执行器按厂商分（用户 11-20 定），号的凭据类型是 oauth
    models: auto
    sync: auto
    # base_url: https://cloudcode-pa.googleapis.com   # 默认 daily；免费号要写 prod（2.1）
    # version: 2.33.0
```

`limits` 已删（plan-features.md 6.3）；重试轮次、等待总量用全局的 `routing`，本例不写，用默认值。

规则文件：

| 文件 | 内容 |
|---|---|
| `classify/claude-code.yaml` | 从 `examples/acceptance` 复制（或在 README 里写明共用） |
| `rules/10-inbound.yaml` | 模型名映射，例如 `claude-sonnet-*` → `gemini-4-neon-high`；去掉计费头（同 `examples/codex`） |
| `rules/20-request.yaml` | `ag.strip-429-triggers`（5.1） |
| `rules/90-error.yaml` | 5.2 表里“已核实”是“是”的规则；其余等第 6 批 |

Gemini 模型去掉 `maxOutputTokens` 这件事 CPA 做了（`antigravity_executor_request.go` 第 88 到 90 行），理由没写。本计划不放进例子；真上游遇到输出被截断再加一条 `outbound` 规则：`json.remove: request.generationConfig.maxOutputTokens`。

## 七、测试和验收

### 7.1 假 Antigravity（`testsupport/fakeag`）

照 `testsupport/fakecodex` 的写法（httptest，排回复，记请求）。要模拟的：

| 接口 | 要模拟的 |
|---|---|
| `POST /v1internal:streamGenerateContent?alt=sse` | 流：纯文字；思考 + 签名 + 文字；带签名的工具调用（签名只在第一个调用上）；只有签名的空 part；没有 `id` 的工具调用；`usageMetadata` 只在 `finishReason` 之后的尾块；`MALFORMED_FUNCTION_CALL` 没有可见输出；流里的 `error`；不发 `finishReason` 就断 |
| 同上，非 2xx | 429 三种（`RATE_LIMIT_EXCEEDED` 带短的和长的 `retryDelay`、`QUOTA_EXHAUSTED`、`details` 为空的假 429）；503 `MODEL_CAPACITY_EXHAUSTED`；400 签名错误；400 `invalid project resource name`；401 |
| 同上，检查请求 | 外层有 `project`、`requestId` 以 `agent-` 开头、`userAgent` 是 `antigravity`；头里有 `User-Agent`、没有 `X-Goog-Api-Client`；连接是 HTTP/1.1 |
| 同上，触发句 | 系统提示里有那两句时回假 429（端到端测 5.1 的规则） |
| 同上，版本门槛 | 模型在清单里、最低版本高于 UA 里的版本时回 400（照 fakecodex 18.9 第 5 条的思路，错误文字自己合成） |
| `POST /v1internal:loadCodeAssist` | 有项目；没有项目但有 `allowedTiers` |
| `POST /v1internal:onboardUser` | 先回 `done: false`，第二次回 `done: true`；403 |
| `POST /v1internal:fetchAvailableModels` | 合成清单，带 `quotaInfo`；检查请求体的 `project` |
| `POST /token` | 正常（不带新 refresh token）；`invalid_grant`；500；超时 |
| `GET /manifest/latest-arm64-mac.yml` | `version: 2.33.0`；坏的 YAML |

字段名照 sub2api、CPA 源码合成，**不是真实抓包**。第 6 批拿到真回复后，按真回复改假服务（同 host.md 18.9 的做法）。

### 7.2 用 60 个真实抓包

抓包在 `testdata/private/cap/`，不进仓库；没有时测试跳过（`perfcap.Load`）。本计划的实现步骤也不打开它们，只让测试读。

| 测试 | 放哪 | 查什么 |
|---|---|---|
| 转换 | `codec/antigravity/roundtrip_test.go` | 每个抓包 `claude.DecodeRequest` → `antigravity.EncodeRequest` 不出错；输出是合法 JSON；`tools` 里没有 3.4 要删的关键字；丢弃清单只有预期的几种 |
| 签名往返 | 同上 | 假流回带签名的思考和工具调用，`codec/claude` 写给客户端，再读回来，生成的请求里 `thoughtSignature` 原样回来 |
| 分配次数闸门 | `codec/antigravity/perf_test.go` | 照 host.md 17.8：每个抓包各比各的（`perfcap.CheckCaptureAllocs`），4 种合成形状各一个上限，冷缓存也量；名字以 `Allocs` 结尾，`check.sh` 第 5 项会跑 |
| 转换速度 | `codec/perf_test.go` 加一组 | 60 个抓包解码 + 生成的中位数；目标和 Codex 一样不超过 0.3 毫秒（`ROSETTA_PERF=1`） |
| 端到端 | `test/accept/captures_antigravity_test.go` | 照 `TestCaptures`：60 个抓包经 rosetta 发给假 Antigravity，客户端收到合法的 claude SSE；第 2 轮签名带回；同一会话的 `sessionId` 不变 |
| 触发句 | `examples/antigravity` 的规则样例 | 两个真实抓包（Dual-use 那句、pasted_content 那行）经 ② 规则后不含触发句，其余字节不变 |

### 7.3 真上游验收（第 6 批）

**要用户提供：**

1. 1 到 2 个 Antigravity 号的凭据 JSON（按 4.8 从 sub2api 导出，或给 refresh token）。
2. 这些号是免费号还是付费号（决定用 prod 还是 daily，2.1）。
3. 同意验收期间在 sub2api 里把这几个号设成不可调度。

**会向这些地址发请求：**

| 地址 | 什么时候 |
|---|---|
| `https://oauth2.googleapis.com/token` | 刷新令牌 |
| `https://daily-cloudcode-pa.googleapis.com`（或 prod）的 `loadCodeAssist`、`onboardUser` | 号没有项目编号时 |
| 同一地址的 `fetchAvailableModels` | `rosetta sync`、启动时 |
| 同一地址的 `streamGenerateContent` | 每个对话请求 |
| manifest 地址 | 同步版本号（每 6 小时一次） |

**步骤（每步只用 1 个号，确认了再往下）：**

1. `rosetta rules check examples/antigravity`：查配置、规则、凭据，不发请求。
2. `rosetta sync`：看版本号是不是 2.33.0 或更高；看清单里有没有 gemini-4 系列和 Claude 系列。没有 gemini-4 时，先在账号头里试 CLI 的 UA（2.4 的注意），记下结果。
3. `claude -p "说一句话"`，模型映射到一个 Gemini 模型：看到回答；`/status` 看请求记录。
4. Claude Code 让模型读一个文件再回答：完成一轮工具调用；第 2 轮请求里签名原样回去（rosetta 的 Debug 日志看丢弃清单没有 `thoughtSignature`）。
5. 同样的事用一个 Claude 模型（经 Antigravity）做一遍。
6. 关掉 `ag.strip-429-triggers` 发一个真实 Claude Code 请求：预期假 429；再打开：预期 200。
7. 带数字 `enum` 的工具：看上游收不收（3.4 的注意）。
8. 记下真回复和 3 种上游的差异，按真回复改假服务和本文。

不做：故意把号的额度打满来测 429。429 的规则按源码写，真上游遇到时再核对。

## 八、和现有约定的差异

| # | 现有约定 | 本计划 | 理由 |
|---|---|---|---|
| 1 | host.md 18.10：Antigravity 默认头含 `X-Goog-Api-Client` | 发对话不带它 | 两家都只在开通项目时发（2.4） |
| 2 | 第七节：刷新结果未知写 `needs_human` | Antigravity 不写 | 推断 Google 的 refresh token 能重复用（4.2） |
| 3 | 设计稿 5.5：429 带 `retryDelay` 冷却“gemini 家族” | 冷却整个号 | rosetta 只有账号一级冷却（host.md 第十二节第 7 条） |
| 4 | 设计稿 5.5：503 容量不足换号 | 同一个号等 5 秒再试 | sub2api 新代码的注释：容量是各号共享的 |
| 5 | 设计稿 5.5：签名错误重试 2 次，第二次 `downgrade_tool_blocks` | 只做 `strip_thinking` 一次 | 没见过真回复，先不加修正函数 |
| 6 | 设计稿 2.1：daily 失败后试 prod | 一个上游一个地址 | 不加对冲；要两个地址就配两个上游 |
| 7 | 设计稿 9.6：`adaptive` 发 `thinkingLevel` | 发 `thinkingBudget: -1` | sub2api 11-19 补丁 3 实测 `XHIGH` 被拒 |

## 九、和代理 A（`docs/plan-features.md`）的关系

代理 A 做：同格式转发、工具表加联网搜索、粘性会话、OpenAI 入口。交点：

| 功能 | 和 Antigravity 的交点 | 要不要等 | 谁做什么 |
|---|---|---|---|
| OpenAI 入口（`/v1/responses`） | Codex 格式的客户端经中间格式发给 Antigravity。请求方向不用等：`codec/antigravity` 只吃中间格式 | 签名带回要等 | A 的 codex 入口格式包要把 `Ext[antigravity]`（思考块、工具调用、文字上的签名）打包成 `rs1.antigravity.` 带回，例如放进 `reasoning` 项的 `encrypted_content`。这个口子由 A 定；本计划只提要求：通用地处理“别家的 `Ext`”，不要只认 codex |
| 联网搜索 | Gemini 有 `googleSearch` 工具；纯搜索请求要 `requestType: web_search`，sub2api 还把模型换成 `gemini-2.5-flash`（`request_transformer.go` 第 58 到 59 行、第 91 到 104 行）；`googleSearch` 和函数工具不能混用，混用回 400（同文件第 864 到 875 行，issue 6464）；结果在 `groundingMetadata` | 要等 | A 定中间格式里搜索工具和搜索结果的样子。之后 `codec/antigravity` 加：只有搜索工具时写 `googleSearch` 和 `requestType`；混用时删搜索工具记丢弃清单；`groundingMetadata` 转成 A 定的搜索结果事件。换模型用 ③ 规则，不写死。之前回 400（3.1） |
| 粘性会话 | 同一会话固定一个号，rs1 的账号标记就不会对不上，签名不再被丢；上游会话值也稳定 | 不用等 | A 照 host.md 19.11 经 `store` 做。本计划不依赖它；没有它也能用，只是换号时签名被丢（3.2） |
| 同格式转发 | rosetta 没有 Gemini 入口，Antigravity 没有同格式转发 | 无关 | — |
| 账号代理（A 的计划第 727 行：`accounts` 加 `proxy` 列） | 执行器要按账号走代理；本计划的 HTTP/1.1 连接池要按代理分开 | 不用等 | A 先合：`executor/google` 照 A 给 Codex 的写法读 `Account.Proxy`。本计划先合：A 合进来时顺手给 `executor/google` 也接上（约 20 行） |
| 格式名 `codex` 改名 `responses`（A 的计划第 822、910 行） | `ir.AcctTag`、工具名缩短从哪个包搬出来 | 不用等 | 两个函数搬进公用包以后，和格式名无关；谁后合谁改引用 |

A 的计划第 862 到 876 行已经写了“别家的签名打成 `rs1.` 包放进 `reasoning.encrypted_content`”，和上表第一行的要求一致。

能并行的：本计划的第 1 到 6 批都不改 A 会改的文件。可能撞的文件：

| 文件 | 本计划改什么 | 处理 |
|---|---|---|
| `codec/ir`（`AcctTag`） | 加一个函数 | 第 1 批先合；A 要改 `codec/ir` 的公开类型时先看本计划 |
| `codec`（工具名缩短搬过来） | 加公用函数 | 同上 |
| `app/app.go` | 登记格式包、执行器、固定头、默认版本号 | 各加各的几行，合并时手工合 |
| `store` 迁移 | 加 `credentials.project_id`、`email` | 版本号按实现顺序依次编，谁先做谁用下一版；迁移提交后冻结，后续改动新加一版（docs/plan-order.md） |
| `core/core.go` | 加 `FormatAntigravity` | 一行 |

## 十、风险和推断

| # | 内容 | 核实办法 |
|---|---|---|
| 1 | 推断 Google refresh token 能重复用（4.2） | 真上游：连刷两次，两次都成功 |
| 2 | hub 版 UA 2.33.0 能不能列出 gemini-4（2.4） | 第 6 批第 2 步 |
| 3 | 回复流外层是 `{"response":…}`（2.3） | 第 6 批第 3 步抓一条 |
| 4 | 推断签名按账号绑定（3.2） | 真上游：A 号的签名发给 B 号，看回什么 |
| 5 | `sessionId` 的写法（3.1）、合成的工具调用编号能不能写回（3.5） | 第 6 批第 4 步 |
| 6 | `toolConfig` 两家不同：sub2api 总写 `VALIDATED`，CPA 只对 Claude 模型写 | 第 6 批第 3、5 步看有没有 400 |
| 7 | `enum` 的处理两家不同（3.4） | 第 6 批第 7 步 |
| 8 | HTTP/1.1 上头的顺序和真客户端不同，可能被识别（2.5） | 没有办法直接核实；被拒时再做头顺序 |
| 9 | 分类规则在 ② 阶段能不能切块（5.1） | 第 5 批 `rosetta rules test` |
| 10 | `trimSuffix`、`float` 在内核表达式里能用（5.2） | 第 5 批 `rosetta rules check` |
| 11 | 推断 `onboardUser` 幂等（4.3） | 设计不靠它：多副本时锁凭据行再开通（4.3）；不专门测 |
| 12 | sub2api 和 rosetta 同时用一个号：额度共用（4.8） | 验收时在 sub2api 里停用这个号 |
| 13 | Claude Code 新版本换了触发句的措辞 | 再遇到假 429 先看日志里有没有删到；改分类规则的正则 |
| 14 | `fetchAvailableModels` 列出的模型里有内部用的名字（例如补全用的） | 第 6 批看清单；`models: auto` 接到不能对话的模型，只是客户端写了也会被上游拒 |

## 十一、新名字、分批

### 11.1 新名字

| 名字 | 种类 | 意思 |
|---|---|---|
| `antigravity` | 格式名（`core.FormatAntigravity`）、例子上游名 | Cloud Code `v1internal` 的请求和回复，内层是 Gemini generateContent |
| `codec/antigravity` | 包 | 格式包，只当上游 |
| `executor/google` | 包 | 执行器：Google 令牌、项目编号、外层两个字段、请求头、版本号和模型清单 |
| `testsupport/fakeag` | 包 | 假 Antigravity 服务 |
| `examples/antigravity` | 目录 | 能跑的例子配置 |
| `antigravity.DummySignature` | 常量 | `skip_thought_signature_validator` |
| `antigravity.ErrWebSearch` | 变量 | 网页搜索工具还不支持 |
| `ir.AcctTag` | 函数 | 账号标记，从 `codec/codex` 搬来 |
| `codec.ShortToolNames`、`codec.ShortToolName` | 函数 | 工具名缩短，从 `codec/codex` 搬来（第 1 批已做） |
| `store.SaveTokens`、`store.SaveProjectID` | 方法 | 写凭据拆成两个，互不覆盖（4.5） |
| `executor.Refresher`（名字待定，问题 6 定了才有） | 类型 | 刷新令牌的公用部分 |
| `store.Credential.ProjectID`、`Email` | 字段 | 项目编号、邮箱 |
| `credentials.project_id`、`credentials.email` | 列 | 同上 |
| `ModelEntry.UsedPercent`、`ResetAt`（问题 4 定了才有） | 字段 | 模型的额度 |
| `Options.ClientSecret` | 字段 | Google OAuth 的 client_secret |
| `project`、`requestId`、`userAgent`、`requestType`、`request.sessionId` | 上游请求的字段 | 2.2 |

配置键不加新的：`base_url`、`token_url`、`version_url`、`version`、`headers` 都是现有的。

### 11.2 分批

每批都过 `scripts/check.sh`；每批只 `git add` 自己的文件。行数是推断，含测试。

| 批 | 内容 | 验收 | 预计行数 |
|---|---|---|---|
| 1（已做，`7358b85`） | `core.FormatAntigravity`；`ir.AcctTag`、工具名缩短搬进公用包（改 `codec/codex` 的引用）；`codec/antigravity` 的 `EncodeRequest`：外层、内容、工具、schema 清洗和缓存、思考参数、签名还原 | 合成样例的逐字段测试；60 个抓包转换不出错（7.2 第 1 行）；分配次数闸门；`codec/codex` 的 `TestSameAsBefore` 照旧全过 | 1500（代码 800，测试 700） |
| 2（已做，`8e721c9`） | `codec/antigravity` 的 `DecodeStream`、`ParseError`、`Failure` | 3.5 表每一行一个流样例；签名往返测试（经 `codec/claude`）；流解析的分配次数闸门 | 1100（代码 500，测试 600） |
| 3 | `executor/google`：令牌刷新、项目开通、`Build`、`Send`、`Check`、固定头；存储迁移和两列；`SaveTokens`、`SaveProjectID`（4.5）；`account add` 读新键；`app` 组装；`testsupport/fakeag` 的对话、令牌、开通接口 | 执行器单元测试（刷新失败的 4 种、开通的 3 种、并发只刷一次、401 后比较令牌）；`app` 端到端：一个号完成一轮工具调用；`storetest` 新项 | 1700（代码 800，测试 900） |
| 4 | `VersionSource`、`ModelLister`（manifest、`fetchAvailableModels`）；假服务补这两个接口；问题 4 定了就加额度字段 | `rosetta sync` 打出版本号和清单；`models: auto` 能路由；同步失败保留旧清单 | 500 |
| 5 | `examples/antigravity`：配置、分类规则、4 个规则文件（error 规则只放已核实的，5.2）、README；`test/accept` 的 60 个抓包端到端；触发句端到端 | `rosetta rules check`、`rules test` 全过；7.2 的端到端和触发句两行 | 800 |
| 6 | 真上游验收（7.3）；按真回复改假服务；改 host.md（18.10 的更正、新的一节） | 7.3 的 8 步 | 300 |

第 1、2 批已做完。第 3 批开工前，用户批准后先用一个号做 3 件只读的小核实，结果写回本文和假服务：抓一条最简的流（核对 2.3 的外层）；用 hub 版和 cli 版两种 User-Agent 各拉一次模型清单（第十二节问题 2）；连刷两次令牌（4.2）。第 4 批依赖第 3 批。第 5 批依赖第 1 到 4 批。第 3 批要等主密钥那一批（凭据加密存，docs/plan-order.md）。

## 十二、要用户定的问题

1. **格式名、包名。（已定，11-20：`antigravity`。）**
   - 推荐：`antigravity`（`codec/antigravity`、`executor/google`）。理由：Claude 模型也走这个格式，叫 `gemini` 会和模型家族混；也和设计稿、host.md 18.10 一致。
   - 备选：格式叫 `gemini`，外层由执行器包。代价：“gemini 格式发 Claude 模型”这种说法；执行器要给每个流事件拆外层，多一次解析。
   - 可以吗？

2. **User-Agent 用哪一家。**
   - 推荐：照 CPA 用 hub 版 `antigravity/hub/{version} (aidev_client; os_type=darwin; arch=arm64)`，版本号从 manifest 同步。第 3 批开工前先核实它能列出 gemini-4（11.2），列不出就改用 cli 版。
   - 备选：照本机 11-15 的经验用命令行版 `antigravity/cli/{version}`。代价：命令行版的版本号没有自动来源，要手写进配置；CPA、sub2api 都没这样做。
   - 可以吗？

3. **默认地址。**
   - 推荐：daily（`https://daily-cloudcode-pa.googleapis.com`）。理由：CPA 全部用它，sub2api 付费号用它，本机 sub2api 也走它。
   - 备选：prod。代价：和两家对付费号的做法不同。免费号必须用 prod，到时在配置里写 `base_url`。
   - 你的号是付费号吗？默认 daily 可以吗？

4. **额度。**
   - 推荐：同步模型清单时顺手记下每个模型的已用百分比和重置时刻，`/status` 能看，挑号不看。不多发请求，约 80 行。
   - 备选：不做。代价：rosetta 里看不到 Antigravity 号还剩多少，只能去 sub2api 或官方客户端看。
   - 可以吗？

5. **项目编号、邮箱存哪。**
   - 推荐：凭据表加 `project_id`、`email` 两列。
   - 备选：项目编号写进现有的 `account_id` 列。代价：一个列两个意思（Codex 是 ChatGPT 账号编号，Antigravity 是项目编号），违反“一个词一个意思”。
   - 可以吗？

6. **刷新令牌的公用代码。**（已做，见 4.2 代码组织。）
   - 推荐：把 `executor/codex/refresh.go` 里和厂商无关的部分（singleflight、内存拦截、401 后比较令牌）搬进 `executor` 包，两个执行器共用。约多改 150 行，`executor/codex` 的测试照旧全过。
   - 备选：`executor/google` 自己写一份。代价：约 200 行重复代码，以后修一处要记得修两处。
   - 可以吗？

7. **登录。**
   - 推荐：本计划只做导入（`account add`），号从 sub2api 导出。网页上登录加 Google 号由 plan-web-v2.md 第 11 批统一做（`executor.Login`），不加命令行的登录命令。
   - 备选：加 `rosetta account login antigravity`（浏览器授权、手动贴回 code）。代价：多约 300 行，多一个命令；现在的号都在 sub2api 里，用不上。
   - 可以吗？

8. **Claude 模型经 Antigravity 时丢了思考块，要不要关思考。**
   - 推荐：照 sub2api 关掉这个请求的思考（3.2 表最后一行）。理由：Claude 要求工具调用那一轮以思考块开头，缺了会回 400。
   - 备选：只丢块，不关思考，靠 `ag.400-signature` 规则兜底重试。代价：每次换号多一次 400 和一次重试。
   - 可以吗？
