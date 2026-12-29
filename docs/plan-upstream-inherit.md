# 上游转换器改成“继承再改写”：比对清单（v0.1.9，等用户批）

写于 2026-11-30（北京时间）。只读代码比对的结果，还没改代码。比对的是三个上游转换器和 SDK 里同一种格式的通用上游转换器：

| 转换器 | 比对对象 | 结论一句话 |
|---|---|---|
| Anthropic（`conv/anthropic`，`Key`、`Sub`） | `claude.Upstream`（`sdk/format/claude/upstream.go`） | `Format`、`Mode` 一模一样；`Key.Build` 只差 5 处；`Sub.Build` 是照官方 Claude Code 组装，真不一样 |
| Codex（`conv/codex`，`Converter`） | `responses.Upstream`（`sdk/format/responses/upstream.go`） | 只有 `Format` 一样；读回复的两个类型和 SDK 几乎逐行相同，只差报错的判法；`Mode`、`Build`、报错分类真不一样 |
| Antigravity（`conv/antigravity`） | SDK 里没有 Gemini 格式的通用转换器 | 没有可嵌的；但读回复的外壳、出错写法、JSON 小工具和别处重复 |

## 一、最要紧的发现：SDK 现在撑不起“继承再改写”

1. **SDK 的 `Build` 是一整块。** 组装请求头、请求体、选报错判法、建读回复的对象全写在一个方法里，调的是包里的私有函数。
   转换器嵌入以后只能把整个 `Build` 换掉，改不了其中一步。
2. **SDK 读回复的类型是私有的**（`reader`、`rawReader`、`countReader`）。转换器嵌不进去，也没法给它换报错的判法、加用量读法（`Meter`）、
   加回复头白名单（`Keep`）、加会话跟踪。所以三个转换器各自又抄了一份读回复的代码。
3. **选项结构对不上。** SDK 按 `ClaudeOptions()`、`ResponsesOptions()` 找选项，转换器的选项结构没嵌 SDK 的 `Options`，嵌了 SDK 的 `Build`
   也会悄悄退回 SDK 的默认值（地址、错误表、TLS 档案都不对）。

所以 v0.1.9 分两步：**先改 SDK，给它留好“能单独改写的步骤”；再把转换器改成嵌 SDK、只改写不同的那几步。**

## 二、重复的地方（改完应该只剩一份）

| 重复的逻辑 | 现在有几份 | 例子 |
|---|---|---|
| 读回复的 `emit`（把解码出的事件交给核心、出错时拼失败） | 6 份 | SDK 三个格式各一份，Anthropic、Codex、Antigravity 各一份，只差“错误怎么解析”“报错怎么判”两处调用 |
| 拼失败 `convert.Failure{Status, Code, Message, Detail}` | 16 份 | 散在 SDK 三个格式和三个转换器里，没有共用的函数 |
| 换模型名、套系统提示这一段（Clone、会话、`ApplySystem`、`MapModel`） | 6 份 | SDK 两份，Anthropic 两份，Codex、Antigravity 各一份 |
| `Mode`（什么时候直通） | Anthropic 和 SDK 各一份，一模一样 | `conv/anthropic/conv.go:231` ↔ `sdk/format/claude/upstream.go:181` |
| 选项校验 `Validate`、预设列表 `presets` | 各转换器和 SDK 各一份，骨架相同 | Anthropic 的 `presets` 和 SDK 的一字不差 |
| 查额度、查套餐这类“旁路请求”的读回复外壳（整段读、`Finish` 回真、出错写法 `sideVerdict`） | 三个转换器各几份 | `conv/codex/credits.go:183`、`conv/anthropic/credits.go:128` |
| JSON 小工具、扩展字段的位置和丢弃记录（`loc`、`dropExt`、`appendKey`、`strField`…） | 2 到 4 份 | Antigravity 抄了 `sdk/format/responses` 里已经导出的那些 |
| HTTP 状态码 → 错误类型 | 3 份 | Antigravity、responses、chat |

## 三、每个转换器真正要自己写的（改写的部分）

- **Anthropic `Key`（官方 API key 号）**：多转发几个客户端的头（`forward`）；回复头白名单；报错判法多看两个响应头（窗口满、Retry-After）、算出解封时刻；读用量头。
- **Anthropic `Sub`（订阅号）**：照官方 Claude Code 组装整个请求（计费块、伪装、请求头顺序、签名、思考预算……），会话跟踪、线程重试；
  查额度、查用量、查套餐、用重置卡四种旁路请求。
- **Codex**：照官方 Codex 组装请求体和请求头（originator、会话、turn 状态）；WebSocket；报错分类（429 的几种、封号、加密内容）；
  旁路请求（额度、卡、用卡）。
- **Antigravity**：几乎全是 agy 特有的（外层信封、提示词模板、会话、标题请求），只有读回复的外壳和报错的写法是通用的。
  Gemini 的通用部分（解码流、Google 错误格式）大约占四分之一；现在只有它一个用 Gemini 格式，先不拆出 SDK 的 Gemini 包。

## 四、比对时顺便看到的、要你确认的三件事

1. **Anthropic API key 号直通时不换模型名。** SDK 直通时会按模型映射改请求体里的模型名，`anthropic-key` 原样发（`conv/anthropic/conv.go:316`）。
   文档说“anthropic-key 原样发”，但看不出是不是有意不换。
2. **Anthropic 查额度的那一次请求，上游的回复头全部转给客户端**，别的请求只转白名单里的（`conv/anthropic/quota.go:50`）。看不出是不是有意的。
3. **Codex 丢掉别的格式的顶层扩展字段时不记录**（`conv/codex/official.go:389`），SDK 会记一条“丢了什么”。看不出是不是有意的。

## 五、改法（提议）

1. **改 SDK（三种格式一起）**：
   - `Build` 拆成几步，每步是一个能单独改写的方法：选项、请求头、请求体、报错判法、建读回复的对象。默认的 `Build` 按顺序调这几步。
   - 读回复的类型公开，报错判法、用量读法、回复头白名单、会话跟踪都留成能填的字段。
   - 共用的小件放一处：拼失败、旁路请求的读回复外壳、换模型名和套系统提示那一段、JSON 小工具、状态码 → 错误类型。
   - 转换器的选项结构改成嵌 SDK 的 `Options`（YAML 的键不变；网页设置的分组、先后要核对）。
2. **改转换器**，一个一个来，每改一个就跑它的官方抓包对照测试（请求逐字节和官方一样）：Anthropic `Key` → Codex 读回复 → Anthropic `Sub` → Antigravity 读回复外壳。
3. **不改的**：照官方客户端组装的部分（Anthropic `Sub` 的组装、Codex 的请求体和 WebSocket、agy 的信封和提示词）原样留着，只是挂到新的步骤上。

风险：这三个转换器都要和官方客户端发的一样。每一步都靠现有的官方抓包对照测试（`testdata/private`）兜底；没有抓包对照的地方（旁路请求）要补测试。

## 六、进度（11-30，分支 v019）

| 步 | 做了什么 | 提交 |
|---|---|---|
| 1 | SDK 的 claude 格式拆成 Steps + BuildWith，公开 Reader、RawReader、CountReader（带 Sig、HeadHook）；共用的 ir.Prepare、ir.FillMessage、ErrorInfo.Failure、convert.RawFailure；anthropic-key 改成嵌 SDK，只改写四步 | 84a247e |
| 2 | anthropic-sub 的读者嵌 SDK 的读者，只改写会话跟踪、线程重试、写回会话；转换段用 ir.Prepare；查额度也只转白名单里的回复头 | d1486d4 |
| 3 | SDK 的 responses、chat 照 claude 拆成 Steps + BuildWith，公开读者和 Signal；conv/deepseek 不变 | 1105969 |
| 4 | 旁路请求的读者外壳合成 ir.SideReader，三个转换器改用它（删 7 个读者类型、两份 sideVerdict） | f4f23fb |
| 5 | 通用 JSON 小工具放进中性包 jsonw.AppendKey、jsonw.AppendStr、jsonv.StrField（responses 的同名函数改成调它们，Codex 还在用）；chat、schema、antigravity 删掉各自的一份；antigravity 读者外壳用 ir.FillMessage、ErrorInfo.Failure | 见本次提交 |

还没做：
- Codex 转换器（等 WebSocket 502 查清再改）：读者嵌 responses.Reader/RawReader、报错判法挂 Steps.Signal、选项嵌 responses.Options。
- 扩展字段的位置 loc、丢弃记录 dropExt：antigravity 和 responses 各一份。responses.Loc 被 Codex 的 official.go 用着，挪到中性包要连 Codex 一起改，留到改 Codex 时做。
- Antigravity 的 Build 开头不用 ir.Prepare：它先套系统提示再换模型名、标题请求不换名、不删思考块，属于行为差异，没改。
