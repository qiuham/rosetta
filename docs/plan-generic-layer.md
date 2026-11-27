# 通用层计划：规则只出决定、WebSocket、TLS 指纹

写于 2026-11-20（北京时间），基于提交 `58988e9`。本文只是计划，没有改代码。动手前要用户点头；每件事的“要用户定的问题”要用户定。

参考代码：sub2api 在 `~/sub2api-release-0214/backend`（下称 A），CPA 在 `~/src-ref/CLIProxyAPI`（下称 B）。行号是本次读到的。

## 一、结论

1. **原则：**内核和通用层只认识 HTTP 报文、WebSocket 消息和连接。上游、客户端、账号、冷却这些业务知识，只写在配置、规则、宿主的格式包和执行器里。
2. **决定（第三节）：**内核删掉宿主登记的业务操作（`cooldown`、`switch_account`、`retry_same`、`return`）。换成一个通用操作 `decision`：它只往本次运行的“决定”对象里合并数据。每个阶段能写哪些字段，由宿主给一份 JSON Schema，内核加载规则时照它查。
   - 例子：`- decision: {then: switch_account, cooldown: {reason: window_exhausted, for: 1h}}`。内核不懂 `then`，宿主懂。
3. **WebSocket（第四节）：**一条 WebSocket 消息就是一个“事件”，和 SSE 事件同类，多两样东西：方向（跟请求走还是跟回复走）、种类（文字、二进制、关闭）。握手就是普通 HTTP 请求。不加阶段：现有 4 个改报文的阶段正好是“客户端那侧、上游那侧”乘“两个方向”。
   - 这次只做内核的事件模型（W1）。宿主的中继、Codex 的 WebSocket 模式排在后面。
4. **TLS 指纹（第五节）：**连接层搬成新包 `executor/transport`，按“连接档案”建客户端。档案说用哪种 ClientHello、走 HTTP/1.1 还是 HTTP/2。默认档案就是 Go 标准库，不改。
   - 先搬包、让 ALPN 由档案算出（T1，很小；ALPN 问题已在 `c5529f6` 修好），再加 utls 档案（T2）。
   - 第一版只支持 HTTP/1.1 的档案。两家参考也只在 HTTP/1.1 上套指纹。
5. **三样通用小能力（第六节）：**路径的任意深度 `..`（RFC 9535 的 descendant segment）；事实 `facts.time`（请求到达时刻，Unix 毫秒）和格式化函数 `timefmt`；连接档案的 `body: chunked | length`。
6. **先后（第七节）：**决定最先；WebSocket 的内核模型紧跟着做；TLS 指纹在决定之后、WebSocket 宿主之前；三样小能力各自独立，能插空做。

## 二、词表

kernel.md、host.md、rule-spec.md 的词照用。本文新加的词：

| 叫法 | 意思 | 例子 |
|---|---|---|
| 决定（decision） | 一次 `Run` 里规则交给宿主的结论，是一份 JSON。内核只存、只合并，不解释 | `{"then":"switch_account","cooldown":{"reason":"window_exhausted","for":"1h"}}` |
| 决定 schema | 宿主给内核的 JSON Schema，按阶段说决定里能写什么 | `error` 阶段能写 `then`、`cooldown`、`retry`、`rebind` |
| 消息 | WebSocket 的一条完整消息（分片已拼好）。本文不说“帧”，帧是线上的切片 | Codex 发的一条 `{"type":"response.create",…}` |
| 方向（`event.dir`） | 事件跟哪边走：`request` 是从发请求的一方发往另一方，`response` 反过来 | 客户端发给上游的消息是 `request` |
| 种类（`event.kind`） | `sse`、`text`、`binary`、`close` | 上游回的文字消息是 `text` |
| 中继 | 宿主里把两条 WebSocket 连接接起来的那段代码 | 客户端的连接接上 Codex 的连接 |
| 连接档案 | 连接层的一组参数：ClientHello 用哪种、HTTP 版本、ALPN | 档案 `node-cc`：抓来的 Claude Code ClientHello，HTTP/1.1 |
| JA3、JA4 | 按 ClientHello 算出的指纹字符串，服务方用它认客户端 | Claude Code（Node.js 24）的 JA4 是 `t13d1714h1_5b57614c22b0_7baf387fc6ff`（A `internal/pkg/tlsfingerprint/dialer.go:55-58`） |

## 三、决定：规则只出决定，宿主执行

### 3.1 结论

1. 照 OPA 的“策略出决定、调用方执行”，加 Kubernetes 准入的“改报文和给结论分开”。改报文用现有的通用操作；给结论用一个通用操作 `decision`。
2. `decision` 的写法是一个对象，按 JSON Merge Patch（RFC 7396）合并进决定。值能写模板 `${…}`。
3. 宿主按阶段给决定 schema。阶段没有 schema，就不能写 `decision`，加载报错。
4. 宿主不再往内核的操作表登记任何操作。`ops.Registry.RegisterIn` 的“只能用在某些阶段”整套删掉。
5. `tool.rename` 判断为报文改写，不是决定。它改的工具名和还原表 `tool_names` 都在中间格式这份文档里。用通用操作或 JS 写，不加新操作（3.11）。

### 3.2 现在哪里不合原则

| # | 现在 | 哪里不合 | 出处 |
|---|---|---|---|
| 1 | 宿主把 `cooldown`、`switch_account`、`retry_same`、`return` 登记进内核操作表，和 `json.set` 平起平坐 | 业务动词进了内核的表 | `pipeline/decide.go:65-77`，`app/app.go:45` |
| 2 | 这 4 个操作把结论写成一条改动记录（`Change.What` 是 JSON 字符串），pipeline 再从 `Hits[0].Changes` 里按操作名捞回来 | 改动记录被拿来传结论，一个东西两个用处 | `pipeline/decide.go:296-327` |
| 3 | 规则规范写了宿主语义：“一条规则写了几个决定操作，按 `return` > `retry_same` > `switch_account` 取一个” | 内核文档在定业务的先后 | rule-spec.md 5.2 第 6 条 |
| 4 | `docs/rule.schema.json` 手写了宿主操作和冷却原因的枚举（`window_exhausted` 等） | 内核的 schema 认识业务词 | `docs/rule.schema.json:580-718` |
| 5 | 计划还要加宿主操作 `tool.rename`、`reject`、`rebind` | 越加越多 | rule-spec.md 8.4 |
| 6 | 内核注释里有 4 处厂商名 | kernel.md 11.2 要求 `grep` 没有输出 | `internal/chain/compile.go`、`internal/expr/facts.go`、`internal/ops/http.go`、`internal/path/parse.go` 各 1 处 |

第 6 条和决定无关，顺手在 D1 里改成中性的例子。

### 3.3 参照范式

| 范式 | 它怎么做 | 本文拿什么 |
|---|---|---|
| OPA（Open Policy Agent） | 策略求出一份 JSON 的“决定”（例如 `{"allow": false, "reason": "…"}`），调用方按它执行；策略不执行任何动作 | 规则只写决定，宿主执行；决定是一份 JSON |
| Kubernetes 准入 webhook | 回复里有两样：`patch`（改对象）和 `allowed`、`status`（结论） | 改报文用 `json.*`、`header` 等；结论用 `decision`，两样分开 |
| Envoy ext_authz | 外部服务回“放行 / 拒绝 + 状态码 + 要加的头”，Envoy 执行 | `reject` 是决定里的一项，宿主执行 |
| JSON Merge Patch（RFC 7396） | 用一个对象表示修改：对象逐键合并，`null` 删键，数组整个换 | 决定的合并规则 |
| JSON Schema 2020-12 | 已经在用（`docs/rule.schema.json`，库 `santhosh-tekuri/jsonschema/v6`） | 宿主的决定 schema；内核用同一个库在加载时查 |

### 3.4 名字

**推荐叫 `decision`，操作名、路径根、对象都用这一个词。**

| 候选 | 好处 | 代价 |
|---|---|---|
| **`decision`（推荐）** | 和 OPA 的叫法一样；操作 `decision:`、读的路径 `decision.then`、对象都叫一个词（一个意思一个词）；和现有的 `header:`、`url:`、`method:` 一样是名词操作 | 无 |
| `decide` | 动词，读着像动作 | 读的路径还得叫 `decision.`，一个东西两个词 |
| `verdict`、`result` | 无 | 没有参照；`result` 和内核的 `Result` 撞 |
| `emit` | 无 | 像“发事件”，和 SSE 事件混 |

### 3.5 写法

```yaml
- name: codex.429-usage-limit
  stage: error
  match: {upstream: codex}
  when: 'resp.status == 429 && (get("error.type") == "usage_limit_reached" || get("error.code") == "usage_limit_reached")'
  do:
    - decision:
        cooldown: {reason: window_exhausted, until: '${get("error.resets_at")}', seconds: '${get("error.resets_in_seconds")}', for: 1h}
        then: switch_account
  tests:
    - name: 带 resets_at
      facts: {upstream: codex}
      input:
        response: {status: 429, body: {error: {type: usage_limit_reached, resets_at: 1763600000}}}
      hit: true
      expect:
        - {path: decision.then, equals: switch_account}
        - {path: decision.cooldown.until, equals: 1763600000}
```

约定：

1. `decision` 的值必须是对象。对象里的字符串都是模板（kernel.md 4.5 约定 1）。整段就是一个 `${…}` 时保留类型：上例的 `until` 是数字 `1763600000`，不是字符串。
2. 内核只看 schema，不看字段意思。`then`、`cooldown` 这些名字只在宿主的 schema 和宿主代码里出现。
3. 一项 `decision` 可以和别的操作写在同一条规则里。例子：`reject` 前先 `json.remove` 一段，没意义但合法。
4. 读决定用路径根 `decision.`（只读）：`get("decision.then")`、样例的 `expect`、JS 的 `flow.decision`。写只能用 `decision` 操作（一个意思一种写法）。

### 3.6 合并规则

**先说结论：**照 RFC 7396 合并；规则全做或全不做；`first` 阶段只有第一条命中的规则算。

1. **一次 `Run` 从空决定开始。**`Run` 开头把 `Flow.Decision` 置空，结束时放进 `Result.Decision`。决定不跨阶段带。宿主要前一个阶段的结论，自己从前一次的 `Result` 拿。
2. **同一条规则里几项 `decision`：**按书写顺序合并。后写的同名键盖前面的。
3. **合并的意思（RFC 7396）：**对象逐键合并；值是 `null` 就删这个键；数组、字符串、数字整个换。
   - 例子：已有 `{"cooldown":{"reason":"capacity","for":"60s"},"then":"switch_account"}`，再合并 `{"cooldown":{"for":"10s"}}`，得 `{"cooldown":{"reason":"capacity","for":"10s"},"then":"switch_account"}`。
   - 例子：合并 `{"reject": null}` 撤掉宽层规则写的拒绝。
4. **模板算出 `null`：**等于没写这个键（RFC 7396 的删除）。例子：`until: '${get("error.resets_at")}'`，回复里没有 `resets_at` 时决定里就没有 `until`。现在 `cooldown` 的做法是“值为空看下一个”，结果一样。
5. **全做或全不做：**`decision` 写在规则的报文副本上（`Flow.Decision` 是不可变的 JSON 树，`Flow.Clone` 复制指针，O(1)）。规则出错，它写的决定和它改的报文一起丢掉。
6. **`all` 阶段（除 `error` 外）：**每条命中的规则都合并。规则按层从宽到窄跑（rule-spec 5.2），所以窄层后合并、盖掉宽层。和改报文的语义一致。
   - 例子：全局规则拒绝带 `opaque` 工具的请求，账号层 cx03 的规则写 `decision: {reject: null}` 放行 cx03。
7. **`first` 阶段（`error`）：**第一条命中且成功的规则做完就停（现有语义，`internal/chain/chain.go:242`）。所以决定只来自这一条规则。宿主的“第一条命中的说了算”不变。
8. **命中了但没写 `decision`：**决定是空的。宿主按空决定处理（`error` 阶段等于 `return`，和现在“没有规则命中”一样）。
9. **宿主不靠规则的书写先后定业务先后。**现在的“`return` > `retry_same` > `switch_account`”删掉：`then` 只有一个值，后写的盖前面的（3.10）。

### 3.7 宿主的决定 schema

1. **宿主怎么给：**`chain.HostConfig` 加一项 `Decisions map[string][]byte`，键是阶段名，值是 JSON Schema 原文。宿主用 `go:embed` 放在自己的包里，例如 `pipeline/decision.schema.json`。内核不知道里面写的是什么。
2. **加载时查（编译规则的那一步）：**
   - 规则的 `stage` 里有一个阶段没有 schema：报“`decision` 不能用在阶段 outbound（宿主没给这个阶段的决定 schema）”。
   - 每项 `decision` 的字面值照这个阶段的 schema 查。`stage` 写列表时每个阶段都查。
   - 报错带行号：jsonschema 的错误给出实例位置（JSON Pointer，例如 `/cooldown/reason`），内核按它找回 YAML 节点的行。例：`rules/90-error.yaml:12 codex.429-usage-limit 第 1 个操作：decision /cooldown/reason 只能是 window_exhausted、rate_limited、auth、capacity、manual、model_missing`。
3. **模板怎么过 schema：**加载时查的是写下的样子，模板是字符串。所以宿主 schema 里能写模板的字段写成 `anyOf: [实际类型, 模板]`。“模板”由内核 schema 给（`$defs/template`：含 `${` 的字符串），宿主用 `$ref` 引用。现在的 `rule.schema.json` 已经这样写 `until`、`seconds`（第 636、639 行）。
4. **schema 的顶层不许有 `required`。**理由：决定是几项合并出来的，单独一项本来就不全。宿主给的 schema 顶层写了 `required`，组装时报错。子对象里可以写，例如 `cooldown` 必须有 `reason`。
5. **运行时不再查**（省时间）。例外两处：
   - JS 写的决定在运行时查（加载时看不到）。不合 schema 算这条规则出错，全做或全不做。
   - 内嵌样例和 `rosetta rules test` 把算出的最终决定再查一遍，帮写规则的人发现模板算出了错类型。
6. **宿主读决定时照样要防坏值。**例子：`until` 算出字符串 `"abc"`，宿主按“没写”处理（现在 `pool.Until` 就是这样）。

依赖：`github.com/santhosh-tekuri/jsonschema/v6` v6.0.3 已经在 `go.mod` 里（现在只给测试用）。内核用它要在 kernel.md 11.8 的依赖表里加一行，理由“决定 schema 的加载时检查；纯 Go，无 cgo”。

### 3.8 编辑器补全：内核 schema 加宿主 schema

1. **只在一处定义。**内核的规则 schema 搬进代码：`internal/chain/rule.schema.json`（`go:embed`），里面 `decision` 只写成“对象”。宿主的决定 schema 在 `pipeline/decision.schema.json`。
2. **合并出编辑器用的文件。**新命令 `rosetta rules schema` 把两份合成一份：对每个有决定 schema 的阶段加一段 `if: {stage 是它} then: {decision 用它的 schema}`。
   - `stage` 写成列表时：编辑器只按列表查不了“每个阶段都满足”，合并后的文件对列表放宽；真正的检查在加载时做（3.7 第 2 条）。
3. **`docs/rule.schema.json` 改成生成的文件。**测试查“文件内容等于命令的输出”，不一样就失败，提示重新生成。现在的 `TestSchemaHasEveryOp`、`TestSchemaExtraOps`（`app/ruleschema_test.go:55`、`:183`）改成查这一条。
4. 编辑器的用法不变：规则文件第一行写 `# yaml-language-server: $schema=../docs/rule.schema.json`。

### 3.9 样例、`rules test` 和 JS

**样例：**`expect` 的路径能写 `decision.`，4 种检查照用。rule-spec 10.3 里“查 `error` 阶段的决定（以后再加）”这条，这次就做，不加新键。

```yaml
expect:
  - {path: decision.then, equals: retry_same}
  - {path: decision.retry.times, equals: 1}
  - {path: decision.cooldown, absent: true}
```

**`rosetta rules test`：**命中记录里 `decision` 打成一行“决定合并了 {…}”；输出最后加一段“最终决定”，打整份 JSON。

**JS：**

| 写法 | 意思 |
|---|---|
| `flow.decision` | 当前决定的只读懒视图；没有决定时是 `null` |
| `flow.mergeDecision(obj)` | 按 3.6 的规则合并；运行时照 schema 查（3.7 第 5 条） |

```js
// scripts/cool-by-header.js：按回复头算冷却秒数，头没有就不冷却
module.exports = function (flow) {
  const s = flow.response.headers.get('x-reset-after')
  if (s == null) return
  flow.mergeDecision({cooldown: {reason: 'rate_limited', seconds: Number(s)}, then: 'switch_account'})
}
```

### 3.10 宿主怎么用

**`error` 阶段的 schema（`pipeline/decision.schema.json` 里 `error` 那一段）：**

| 键 | 写法 | 意思 | 替掉什么 |
|---|---|---|---|
| `then` | `return`、`switch_account`、`retry_same` 之一 | 这次失败怎么办 | `return: true`、`switch_account: true`、`retry_same` 本身，以及三者的先后规则 |
| `retry` | `{times, wait, wait_header, refresh, fixes}` | `then: retry_same` 时的参数；别的 `then` 时不看 | `retry_same` 的配置 |
| `cooldown` | `{reason, until, seconds, for, min, max, backoff, scope}` | 冷却这个号 | `cooldown` 操作 |
| `rebind` | 布尔 | 会话绑定跟不跟着换号 | 计划中的宿主操作 `rebind` |

**`inbound`、`request`、`upstream` 阶段的 schema：**

| 键 | 写法 | 意思 | 替掉什么 |
|---|---|---|---|
| `reject` | `{status, message}`；`status` 400 到 599 | 不发给上游，直接回这个错误 | 计划中的宿主操作 `reject` |

**宿主的代码：**

1. `pipeline/decide.go`：删 4 个工厂和 `Register`；`decide` 改成读 `Result.Decision` 这棵 JSON 树，拼出现有的 `pipeline.Decision`。`pool.Until`、`headerWait` 不变。约 376 行减到约 200 行。
2. 请求阶段：①②③ 跑完看 `Result.Decision.reject`，有就用入口格式包的 `Fail` 回这个错误，不再往下走。
3. `app/app.go:45` 的 `pipeline.Register(reg)` 删掉；改成把决定 schema 交给 `chain.Options.Host.Decisions`。
4. `internal/ops`：删 `Registry.RegisterIn` 的阶段参数和 `Registry.Stages`（`internal/ops/ops.go:154-176`、`:239`）。`Register` 照旧给 `script` 这类通用插件用。
5. `rosetta rules check` 照旧能加载宿主的配置：命令和服务都调同一个 `app.ChainOptions`（现在就是）。

### 3.11 `tool.rename` 算什么

**判断：报文改写，不是决定。**理由：

1. 它要改的东西都在一份文档里：③ `upstream` 阶段看到的是中间格式的 JSON，工具表在 `tools[*].name`，历史里的调用在 `messages[*].blocks[*].tool_use.name`，指定工具在 `tool_choice.name`，还原表就是 `tool_names`（`codec/ir/ir.go:24-43`、`:100-102`、`:132-135`）。
2. 回复里换回原名，格式包已经按 `tool_names` 在做（`codec/codec.go:83-87`；`codec/antigravity/stream.go:32-34`）。规则只要往表里写一行，不要宿主做任何动作。
3. 所以“成对改写”在中间格式里不是两件事：请求那半是改文档，回复那半是格式包的现有行为。

**写法：**用通用操作就能写，不加 `tool.rename`。

```yaml
- name: codex.tool-rename-gh
  stage: upstream
  match: {upstream: codex}
  do:
    - json.set: {path: 'tools[?@.name == "mcp__github__add_issue_comment"].name', value: gh_add_comment}
    - json.set: {path: 'messages[*].blocks[?@.tool_use.name == "mcp__github__add_issue_comment"].tool_use.name', value: gh_add_comment}
    - json.set: {path: 'tool_choice[?@.name == "mcp__github__add_issue_comment"].name', value: gh_add_comment}  # 推断：过滤能不能用在对象上要核实，不能就改用 when
    - json.set: {path: 'tool_names.gh_add_comment', value: mcp__github__add_issue_comment}
```

四项要写同一个名字，容易漏。所以推荐在 `examples/` 放一个脚本 `scripts/tool-rename.js`，规则写 `- script: {file: scripts/tool-rename.js, args: {from: …, to: …}}`。脚本属于配置，不进内核，不加概念。

**限制：**同格式直接转发时没有中间格式、没有还原表，② ③ 也不跑（host.md 5.6）。这时要改名就得在 ④ 改请求、在 ⑥ 改回复事件，两条规则自己配对。现有的“② ③ 规则挑中的请求全部直接转发就报错”（rule-spec 9.5）照样提醒。

### 3.12 迁移对照表

| 现在 | 新写法 |
|---|---|
| `- cooldown: {…}` | `- decision: {cooldown: {…}}` |
| `- switch_account: true` | `- decision: {then: switch_account}` |
| `- retry_same: {times: 1, wait: 1s}` | `- decision: {then: retry_same, retry: {times: 1, wait: 1s}}` |
| `- retry_same: {}`（只用默认值） | `- decision: {then: retry_same}` |
| `- return: true` | `- decision: {then: return}` |
| 一条规则写了 `cooldown` 加 `switch_account` | 合成一项：`- decision: {cooldown: {…}, then: switch_account}` |
| `- rebind: false`（计划中） | `- decision: {rebind: false}` |
| `- reject: {status, message}`（计划中） | `- decision: {reject: {status, message}}` |
| `- tool.rename: {from, to}`（计划中） | 4 项 `json.set`，或 `- script: {file: scripts/tool-rename.js, args: {from, to}}`（3.11） |

**要改的地方（本次 grep，2026-11-20）：**

| 位置 | 个数 |
|---|---|
| `examples/codex/rules/90-error.yaml` | 13 条规则（18 处操作） |
| `examples/antigravity/rules/90-error.yaml` | 4 条规则（6 处） |
| `test/accept/testdata/stages/rules/05-accept.yaml` | 1 条（2 处） |
| Go 测试里内嵌的规则：`pipeline/pipeline_test.go` 15 处，`app/anthropic_test.go`、`app/antigravity_test.go`、`app/ruleschema_test.go`、`pipeline/direct_test.go` 各 1 处 | 19 处 |
| 文档的例子：host.md 5.4，rule-spec.md 例 3、例 5、8.4，plan-features.md 6.9，plan-antigravity.md | 约 10 处 |

**代价：**

1. 约 50 处，手改。一次性转换程序（rule-spec 12.3 的做法）不划算：形状少，手改约 1 小时。
2. **语义差一处：**现在 `cooldown` 的模板求值出错按“没写”处理（`pipeline/decide.go` 的 `cooldown.Apply`）。新写法里模板出错，这条规则整条不生效（kernel.md 4.5 约定 5，所有操作一样）。`error` 阶段里，出错的规则不算命中，接着找下一条。现有 18 条规则的模板只读 `get(…)` 和头，读不到是 `nil` 或空串，不会出错（已逐条看过）。
3. **得到的：**内嵌样例能断言决定了（现在 `error` 阶段的样例只能写 `hit`）。

### 3.13 和 rule-spec.md、rule.schema.json 怎么合

| 文件 | 改什么 |
|---|---|
| rule-spec.md 5.2 第 6 条 | 删“按 `return` > `retry_same` > `switch_account` 取一个”；改成“决定按 3.6 合并” |
| rule-spec.md 5.4 第 4 条的级别表 | 删“宿主”这一级；剩“核心”和“只限文件” |
| rule-spec.md 8.4 宿主操作 | 整节换成“决定”：内核只有 `decision` 一个操作；宿主的键表搬进 host.md 5.4 |
| rule-spec.md 10.3 | 删“查 `error` 阶段的决定”这条“不加”；改写进 10.1 的例子 |
| rule-spec.md 附录 C.1 | 加 `decision` 不是变量的说明：用 `get("decision.…")` 读 |
| rule-spec.md 附录 B（路径 EBNF） | 路径根加 `decision`，只读 |
| `docs/rule.schema.json` | 变成 `rosetta rules schema` 的输出（3.8） |
| kernel.md 4.1、4.5、4.6、4.7 | `Flow.Decision`、`decision` 操作、JS 两个写法、`HostConfig.Decisions`、`Result.Decision` |
| host.md 5.4 | 4 个操作的表换成决定的键表（3.10）；规则写法举例改新写法 |

### 3.14 新名字表

| 新名字 | 在哪 | 意思 | 替掉什么 |
|---|---|---|---|
| 操作 `decision` | `internal/ops` | 往决定里合并一个对象 | 宿主的 `cooldown`、`switch_account`、`retry_same`、`return`；计划中的 `reject`、`rebind`、`tool.rename` |
| 路径根 `decision.` | `internal/path` | 只读当前决定 | 无（新能力：样例能断言决定） |
| `doc.Flow.Decision *doc.Node` | `internal/doc` | 本次 `Run` 的决定 | 改动记录 `Change.What` 里的 JSON 字符串 |
| `chain.Result.Decision *doc.Node` | `internal/chain` | 交给宿主的决定 | `pipeline` 从 `Hits[0].Changes` 捞结论 |
| `chain.HostConfig.Decisions map[string][]byte` | `internal/chain` | 宿主给的决定 schema，按阶段 | `Registry.RegisterIn` 的阶段限制 |
| `flow.decision`、`flow.mergeDecision` | `internal/plugin/js` | JS 读写决定 | 无（JS 以前写不了结论） |
| `rosetta rules schema` | `cmd/rosetta` | 合出编辑器用的 schema | 手写的 `docs/rule.schema.json` |
| `pipeline/decision.schema.json` | `pipeline` | 宿主的决定 schema | `rule.schema.json` 里手写的宿主操作 |
| 决定键 `then`、`retry`、`cooldown`、`rebind`、`reject` | 宿主 schema | 见 3.10 | 7 个宿主操作名 |

删掉的：`pipeline.Register`、`pipeline.OpCooldown` 等 4 个常量、`ops.Registry.RegisterIn` 的阶段参数、`ops.Registry.Stages`、rule-spec 的“宿主操作”一节和“宿主”级别。

### 3.15 分批

每批跑 `scripts/check.sh` 全过才提交。行数含测试，是估计。

| 批 | 做什么 | 验收 | 估计行数 | 依赖 |
|---|---|---|---|---|
| D1 | 内核：`Flow.Decision`、`decision` 操作（RFC 7396 合并、模板）、路径根 `decision.`（只读）、`Result.Decision`、样例能断言 `decision.`、`rules test` 打印、JS 两个写法；内核注释里的 4 处厂商名 | RFC 7396 附录 A 的例子做成表驱动测试全过；`first` 阶段只留第一条命中规则的决定；出错的规则不留决定；没有 `decision` 的规则分配次数不变（`TestPipelineAllocs` 上限不动）；`grep` 厂商名没有输出 | 650 | 无 |
| D2 | 宿主 schema：`HostConfig.Decisions`、加载时按阶段查、错误带行号、顶层 `required` 报错；内核 schema 搬进 `internal/chain`；`rosetta rules schema`；`docs/rule.schema.json` 由生成得出 | 写错的冷却原因报到正确的行；没有 schema 的阶段写 `decision` 报错；生成的文件和仓库里的一样 | 450 | D1 |
| D3 | 宿主迁移：`pipeline/decision.schema.json`；`decide.go` 改读决定；删 `Register`、`RegisterIn` 的阶段、`Stages`；改 18 条 YAML 规则、19 处 Go 测试 | `app` 的端到端测试（`failure_test.go`、`e2e_test.go`）不改断言全过；每条 `error` 规则的样例加上决定断言 | 600（净减约 150） | D2 |
| D4 | 请求阶段的 `reject`（替掉 rule-spec 第 9 批的一半）；`examples/` 加 `scripts/tool-rename.js` 和它的规则、样例 | rule-spec 例 5 端到端：上游看到 `gh_add_comment`，客户端看到原名；`reject` 回入口格式的错误 | 300 | D3 |
| D5 | 文档：3.13 表里的全部 | 文档里的规则例子全部过生成的 schema（`TestSchemaSpecExamples` 照跑） | 250 | D3 |

合计约 2250 行。rule-spec 第 9 批（`tool.rename`、`reject`，原估 350 行）并进 D4，原批删掉。plan-features 的 `rebind`（5.8）到时直接写决定键，不再加操作。

### 3.16 风险和推断

1. **推断：**`tool_choice[?…]` 这种过滤写在对象上，RFC 9535 的过滤只对数组和对象的成员起作用，写法要在 D4 核实；不行就改成带 `when` 的单独一项。
2. **风险：**JSON Schema 的报错文字是英文。D2 要把常见的几种（枚举、类型、多余的键、缺键）翻成中文，其余原样附上。
3. **风险：**`anyOf` 写模板会让 schema 的报错变长（每个分支各报一次）。D2 只报最贴近的那个分支（库给了 `BasicOutput`，按最深的位置取）。没核实效果。
4. **推断：**以后的宿主（不是 rosetta 网关）也能用同一个机制，只要给自己的 schema。现在没有第二个宿主，不为它多做。

### 3.17 要用户定的问题

一次问一条，从第 1 条开始。

1. **名字用 `decision` 还是 `decide`？**
   - 推荐：`decision`。理由：操作、路径根、对象一个词；照 OPA 的叫法。
   - 备选：`decide`。代价：读的路径还叫 `decision.`，一个东西两个词。
2. **合并用 RFC 7396，还是“后命中的规则整个换掉决定”？**
   - 推荐：RFC 7396。理由：窄层能只改一个键（例如只把冷却改短），也能用 `null` 撤掉宽层的拒绝。
   - 备选：整个换。代价：窄层要把宽层写的全部抄一遍；改宽层时窄层不跟着变。
3. **`error` 的三种做法合成一个键 `then`，还是保留三个键？**
   - 推荐：`then` 一个键。理由：三个值互斥，一个键就没有“同时写了几个取哪个”的问题，先后规则从文档里删掉。
   - 备选：保留 `switch_account: true` 等三个键。代价：宿主还要定先后；合并时可能同时出现两个。
4. **`tool.rename` 用 4 项通用操作，还是放一个例子脚本？**
   - 推荐：例子脚本 `scripts/tool-rename.js`（配置里的东西），规则一行。理由：不加内核概念；4 处名字不会漏改。
   - 备选：只写 4 项 `json.set`。代价：每改一个名字写 4 项。
   - 备选二：宿主操作 `tool.rename`。代价：违反本文原则，又回到宿主往内核登记操作。
5. **模板求值出错，整条规则不生效，还是这一个键当没写？**
   - 推荐：整条不生效，和所有操作一样。理由：一个规矩；现有规则不会触发（3.12）。
   - 备选：这一个键当没写（现在 `cooldown` 的做法）。代价：`decision` 的语义和别的操作不一样，要单独记。

## 四、WebSocket

### 4.1 结论

1. **一条 WebSocket 消息 = 一个事件**，和 SSE 事件用同一个 `doc.Event`，加两个字段：方向 `Dir`（`request`、`response`）、种类 `Kind`（`sse`、`text`、`binary`、`close`）。
2. **握手 = 普通 HTTP 请求**（`GET`，带 `Upgrade` 头），走现有阶段；地址、头、令牌都能改。
3. **不加阶段。**现有 4 个改报文的阶段正好是“哪一侧”乘“哪个方向”（4.6 的表）。
4. **只转消息，不转控制帧。**ping、pong 每一跳自己应答，不进规则；分片拼成整条消息再交给规则。照 mitmproxy：它的 WebSocket 钩子也只给完整的数据消息。
5. **文字消息是 JSON 就按 JSON 改；二进制消息不解析，原样转。**规则能删掉二进制消息，不能改它的内容。
6. **这次只做内核的事件模型（W1，约 450 行）。**宿主的中继、Codex 的 WebSocket 模式在 TLS 指纹之后。

### 4.2 参照范式

| 范式 | 怎么做 | 本文拿什么 |
|---|---|---|
| RFC 6455 | 消息由帧组成；控制帧（ping、pong、close）可以插在分片中间；中间方可以改分片方式（第 5.4 节） | 规则只看整条消息；控制帧按跳处理 |
| mitmproxy | `websocket_message` 钩子每条消息调一次；`message.is_text`、`message.from_client`；`message.drop()` 丢掉；`inject.websocket` 补发；`websocket_end` 给关闭码 | 方向、种类两个字段；`event.remove`；关闭当一个事件 |
| Envoy、nginx | 升级以后当 TCP 隧道，不看内容 | 不拿：我们要按消息改 |
| A、B 的中继 | 两家都按消息转，保留文字、二进制类型，逐条改 JSON（模型名、工具名） | 证明“逐条消息跑规则”够用（4.11） |

### 4.3 内核的文档模型要改什么

```go
type Event struct {
    Name  string    // SSE 的 event: 行；WebSocket 消息为空
    Data  Body      // SSE 的 data:；text 消息的内容（是 JSON 就是树）；binary 消息只放 Raw，不解析
    Extra []string  // 只给 SSE
    Dir   Dir       // 新：零值 DirResponse（所以 SSE 不用改）；DirRequest 是从发请求的一方发出的
    Kind  Kind      // 新：零值 KindSSE；KindText、KindBinary、KindClose
    orig  *sseOrig
}
```

1. **方向用 HTTP 的词，不用“上游、客户端”。**内核不认识上游。`request` = 和请求同向，`response` = 和回复同向。和 `StageSpec.On` 的两个值同一套词。
2. **为什么要方向字段：**内核不知道阶段名的意思（阶段名是配置里的字符串），没法从阶段名推出方向。方向还管两件内核的事：
   - 不写前缀的 `header.名`：事件方向是 `request` 时指请求头，`response` 时照旧（有回复用回复头）。
   - `rosetta rules test` 喂样本：`request` 方向的事件喂给 `on: request` 的阶段，反过来一样。
3. **关闭当一个事件。**`Kind` 是 `close`，`Data` 是 JSON `{"code":1000,"reason":"…"}`。规则能改关闭码和原因。例子：把上游的 1009（消息太大）原样给客户端，好让客户端退回 HTTP（B 这样做，`sdk/api/handlers/openai/openai_responses_websocket.go:69-123`）。
4. **二进制消息不解析。**宿主建事件时 `Data` 只放 `Raw`，不调 `ParseBody`。`json.*` 在它上面是“挑空了”（现有规矩：非 JSON 体上的 `json.remove` 算挑空）。
5. **条件能读两个新变量：**`event.dir`、`event.kind`。SSE 事件分别是 `"response"`、`"sse"`。
   - 例子：`when: 'event.kind == "text" && event.dir == "request" && get("type") == "response.create"'`。
6. **JS：**`flow.event.dir`、`flow.event.kind` 只读。
7. **样例：**内联的 `input.event` 能写 `dir`、`kind`，默认 `response`、`sse`。`.ws` 样本文件（一行一条消息，带方向）等宿主 W2 有真抓包时再定格式，不先编。

### 4.4 一对一、删掉、拆开、合并

| 做法 | 能不能做 | 怎么做 | 什么时候做 |
|---|---|---|---|
| 一对一改 | 能 | 现有操作改 `event.data`、`event.name` | 现在就能 |
| 删掉 | 能 | 新操作 `event.remove`（无参数）：本阶段结束后 `Flow.Event` 是 `nil`，宿主不写出。SSE 也能用。宿主已经会处理 `nil`（`pipeline/attempt.go:250-254`、`pipeline/out.go:88-93`） | W1 |
| 拆成几条 | 设计好，先不做 | 新操作 `event.add: {name, data, kind}`：在当前事件后面补一条，方向同当前事件。`Result` 带回补发的列表。照 mitmproxy 的 `inject.websocket` | 有真实需要时（现在没有用例，不编） |
| 几条合成一条 | 内核不做 | 合并要攒前面的事件，是跨事件的状态。内核每次 `Run` 只看一条，不存状态。要合并就在宿主的格式包或 JS 里攒（JS 的模块变量是跨请求共用的，不能存，见 kernel.md 4.6 第 6 条），所以实际只能在宿主做 | 不做 |

`event.remove` 照 rule-spec 8.1 的“部位.动词”起名，`remove` 的意思和 `json.remove` 一样。

### 4.5 背压和顺序

1. **每条连接两个 goroutine**，一个方向一个：读一条消息 → 跑阶段 → 写出 → 再读下一条。中间没有队列。
2. **背压靠 TCP。**写不出去就阻塞，不读下一条；对面的发送窗口满了自己停。内存里每个方向最多压一条消息。
3. **同一方向保持顺序**（同一个 goroutine 按顺序做）。两个方向之间不保证顺序，WebSocket 本身也不保证。
4. **规则执行是同步的。**一条消息的规则没跑完，下一条不读。JS 有 CPU 时间上限（默认 50 毫秒），所以一条消息最多卡 50 毫秒乘 JS 规则数。
5. **快照：**每条消息开始时取 `Current()`；版本没变就复用执行表。理由：Codex 的一条 WebSocket 连接能开几个小时，不能一直用连接建立时的旧规则。

### 4.6 哪个阶段处理哪个方向

**先说结论：不加阶段，不改名。**现有的阶段按“哪一侧、哪个方向”排开就是 4 格：

| | `request` 方向 | `response` 方向 |
|---|---|---|
| 客户端那一侧 | ① `inbound`：握手请求原件；客户端发来的每条消息 | ⑥ `client_out`：写给客户端的每条消息（含关闭） |
| 上游那一侧 | ④ `outbound`：发给上游的握手请求；发给上游的每条消息 | ⑤ `response_raw`：上游的握手回复；上游发来的每条消息 |

1. ② `request`、③ `upstream` 是中间格式阶段。WebSocket 两头同格式直接转发时不跑，和 HTTP 的直接转发一样（host.md 5.6）。
2. ⑦ `error` 照旧：握手被上游拒（不是 101）时，回复就是普通 HTTP 回复；连接里来了错误消息、还没写出内容时，宿主把它当失败交给 ⑦（和 SSE 流里失败一样）。
3. **代价：**`inbound` 原来“每个请求跑 1 次”，现在 WebSocket 时每条客户端消息还跑 1 次。规则要分清就写 `event.dir`、`event.kind`，或者写 `when: 'event.name == "" && event.kind == "sse"'` 这类条件（推断：多数规则只关心其中一种，写一个条件就够）。kernel.md 第七节的“跑几次”一列改写成“握手 1 次，每条消息 1 次”。
4. 备选（不推荐）：加 4 个阶段 `ws_in`、`ws_out`、`ws_up`、`ws_down`。代价：阶段从 7 个变 11 个；同一条“改模型名”的规则要在 HTTP 和 WebSocket 各写一遍。

### 4.7 连接级的状态放哪

照 host.md 19.11：要在几个请求之间共享的状态一律经过 `store`。

| 状态 | 放哪 | 理由 |
|---|---|---|
| 这条连接的事实（`key`、`upstream`、`account`、`attempt`） | 宿主的连接对象（内存） | 只活在这一条连接里，连接断了就没用；不算“几个请求之间共享” |
| 这条连接用的上游连接 | 同上 | 同上 |
| 会话绑定（会话 → 账号） | `store`（plan-features 5.7 的 4 个方法） | 下一条连接、别的副本要用 |
| `previous_response_id` → 账号（粘性） | `store`，和会话绑定同一张表（推断：以会话键存，不另建表） | 同上；A 按它挑号（`openai_gateway_handler.go:2813-2826`） |
| 并发名额 | `store.Slots`（plan-features 6.7） | 一条 WebSocket 连接占一个名额，从握手到关闭 |
| 规则 | 不存状态 | 内核每次 `Run` 只看一条消息 |

**中途换号：**一轮（一条 `response.create` 到它的结束事件）还没写出内容时失败，能换号：关掉旧的上游连接，用新号连上游，重发这一条。写出过内容就不换，按关闭码回错（4.8）。换号以后旧号的 `previous_response_id` 在新号上找不到：A 的做法是去掉 `previous_response_id`，用完整输入重来（`openai_gateway_handler.go:3210-3221`）。这是 Codex 的业务知识，放在 `executor/openai` 或规则里，不进中继。

### 4.8 断线和关闭码

| 情况 | 中继怎么做 | 照谁 |
|---|---|---|
| 客户端断开（读出错、关闭帧） | 关上游连接，关闭码 1001（Going Away）；上游请求跟着取消 | A `passthrough_adapter.go:1471-1490` |
| 上游正常关闭（1000）且这一轮已经结束 | 原样把关闭码给客户端 | B `sideband.go:635-685` |
| 上游在一轮没结束时关闭 | 当失败交给 ⑦；没写过内容能换号 | A `passthrough_relay.go:557-565` 把这种当失败 |
| 上游关闭码是 1005、1006、1015 | 这 3 个不能写在线上（RFC 6455 7.4.1），改成 1011 发给客户端 | B 改成 1000；推荐 1011，因为对面是非正常断开（推断，没核实客户端怎么处理） |
| 号都不能用（冷却、额度） | 1013（Try Again Later） | A `openai_gateway_handler.go:3984-4040` |
| rosetta 自己出错 | 1011（Internal Error） | 同上 |
| 第一条消息不合法、太大 | 1008（Policy Violation）、1009（Message Too Big） | A `openai_gateway_handler.go:2497-2535`；B 用 1009 让客户端退回 HTTP |
| 两个方向都空闲超过 `idle_timeout` | 1001 | A 的空闲超时（`passthrough_adapter.go:599-617`） |

关闭原因的文字不超过 123 字节（RFC 6455 的上限）。A 截到 120 字节（`passthrough_adapter.go:1271-1275`）。

关闭事件过 ⑥ `client_out`，规则能改码和原因；改成不合法的码（例如 1005）时，中继报 Warn 并改成 1011。

### 4.9 性能和分配闸门

1. **每条消息的代价和一个 SSE 事件一样：**解析一次（1 KB 以下 1 次分配，kernel.md 4.1 第 10 条）、按执行表跑阶段、写出。Codex 的增量消息约 200 字节，和 SSE 的增量事件同量级。
2. **阶段没有规则就整段跳过**（`Plan.Has`），文字消息也不解析，原样写出。
3. **闸门：**W2 加 `TestRelayAllocs`：没有规则时转一条 200 字节的文字消息，每条的分配次数不超过“读消息的 1 次 + 写出 0 次”加 20% 余量。有 1 条 ⑥ 规则改一个字段时，和 SSE 的同一条规则比，不多于 2 次。具体数 W2 量完再定。
4. **消息大小上限：**默认 16 MB（`websocket.max_message`）。A 把库默认的 32 KB 调大了（`openai_ws_client.go:158-159`），Codex 第一条消息带全部输入，可能有几 MB（推断，没量过）。
5. **压缩：**两边各自协商 permessage-deflate，中继按消息转，不管压缩。CPU 代价在库里（推断：每条增量消息解压约几微秒，没量）。

### 4.10 宿主侧：库、入口、执行器

**库：推荐 `github.com/coder/websocket` v1.8.14。**

| 库 | 好处 | 代价 | 谁在用 |
|---|---|---|---|
| **`coder/websocket` v1.8.14（推荐）** | 纯 Go，没有任何依赖（它的 `go.mod` 只有一行 `go 1.23`）；`Dial` 收一个 `*http.Client`，握手走我们自己的连接层，代理、连接档案（TLS 指纹）都复用；接口带 `context` | ping、pong 不暴露给调用方（对我们正好，4.1 第 4 条） | A 的 Codex 入口和上游（`openai_ws_client.go:115-167`） |
| `gorilla/websocket` v1.5.3 | 成熟；能拿到 ping、pong | 拨号用自己的 `Dialer`（`NetDialContext`、`Proxy`、`TLSClientConfig`），代理和 TLS 指纹要再接一遍，等于两处定义 | B（`codex_websockets_connection.go:34-57`） |
| `gobwas/ws` | 分配少 | 太底层，分片、压缩要自己管 | 都没用 |

**握手必须走 HTTP/1.1。**WebSocket over HTTP/2（RFC 8441）两个库都不支持。所以连上游 WebSocket 用的客户端，ALPN 只能报 `http/1.1`。这正好是 5.3 的 ALPN 问题：连接层的“HTTP 版本”只能在一处定。

**入口：**`server` 加 `GET /v1/responses`（带 `Upgrade: websocket`）。`POST /v1/responses` 已经有（OpenAI 入口）。A、B 还注册了 `/backend-api/codex/responses`（A `routes/gateway.go:395-397`，B `server_routes.go:132`）。我们先只做 `/v1/responses`，Codex 命令行配自定义地址时用它（推断：Codex 命令行在地址后面拼 `/responses`，没核实）。

**执行器怎么连上游：**

1. 执行器照旧 `Build` 出握手请求：`GET`、`wss://…`、带令牌的头。④ `outbound` 跑在它上面。
2. 连接层 `transport.DialWS(ctx, client, req)` 用这个号的客户端（同一个代理、同一个连接档案）握手。
3. 握手回复过 ⑤；不是 101 就是普通失败，交给 ⑦。
4. 连接建好后，消息按 4.6 的表过阶段。

两家都没给 WebSocket 上游套 TLS 指纹（A 用标准 TLS，`openai_ws_client.go`；B 的 Codex WebSocket 也没有，`codex_websockets_connection.go:246-301`）。我们复用同一个客户端，配了档案就自然套上。

### 4.11 第一个用例：Codex 命令行的 WebSocket 模式

**协议的样子（两家代码一致的部分）：**

| 项 | 内容 | 出处 |
|---|---|---|
| 上游地址 | `wss://chatgpt.com/backend-api/codex/responses`（订阅号）；api key 号是 `wss://api.openai.com/v1/responses` | A `openai_ws_forwarder_payload.go:29-76`、`openai_gateway_service.go:31-33`；B `codex_websockets_execute.go:108-112` |
| 握手头 | `Authorization: Bearer …`；`OpenAI-Beta: responses_websockets=2026-02-06`（第 2 版；第 1 版是 `2026-02-04`）；`ChatGPT-Account-ID`、`originator`、`session_id`、`version`、`User-Agent`；转客户端的 `x-codex-turn-state`、`x-codex-turn-metadata`、`x-codex-beta-features`、`x-client-request-id` | A `openai_ws_forwarder.go:17-21`、`openai_ws_forwarder_payload.go:78-197`；B `codex_websockets_request.go:93-200`、`codex_websockets_connection.go:29` |
| 客户端发的 | 文字消息 `{"type":"response.create", …}`，其余字段和 HTTP `POST /responses` 的请求体一样；后面几轮带 `previous_response_id` 和新增的输入 | A `openai_ws_forwarder_ingress.go:237-260`；B `codex_websockets_connection.go:185-199`、`openai_responses_websocket_requests.go:121-147` |
| `response.append`（第 1 版的写法） | A 拒绝：“response.append is not supported in ws v2; use response.create with previous_response_id”；B 接受，自己拼成完整输入 | A `openai_ws_forwarder_ingress.go:255`；B `openai_responses_websocket.go:32-34` |
| 上游发的 | 文字消息，事件和 SSE 的一样：`response.created`、`response.output_text.delta`、`response.completed`、`response.failed`、`response.incomplete`、`error` 等 | A `openai_ws_v2/passthrough_relay.go:1316-1338` |
| 一条连接几轮 | 多轮，一轮接一轮，不重叠（A 拒绝重叠的 `response.create`，`openai_gateway_handler.go:2966-2967`） | A、B |
| 退回 HTTP | B：上游握手回 426 且客户端不是 WebSocket 时改走 HTTP（`codex_websockets_execute.go:206-213`）；关闭码 1009、1012 让客户端自己退回 HTTP | B |

**rosetta 的第一步（W3、W4）：**客户端 WebSocket ↔ Codex 上游 WebSocket，同格式直接转发。

1. 第一条客户端消息到了才挑号、连上游（A 也是先等第一条，`openai_gateway_handler.go:2497-2535`，因为模型名在消息里）。
2. 认轮次、认“写没写出内容”、认失败，用 responses 格式包的 `WatchStream`（host.md 5.6 第 3 条），它已经认 SSE 的这些事件；消息内容一样，只是外面不是 SSE。
3. 内容前失败换号、冷却、重试都走 ⑦ 和决定，和 HTTP 一样。
4. 先不做：客户端 WebSocket ↔ 上游 HTTP（A 的 `http_bridge`）、客户端 HTTP ↔ 上游 WebSocket、`response.append`。

**OpenAI Realtime（只列，不做）：**`wss://api.openai.com/v1/realtime?model=…`，语音和文字的双向事件，二进制音频。B 全套做了（`server_routes.go:103-118`，`internal/client/codex/live/sideband.go:30`），中继是两个方向原样复制字节；A 只给 Grok 做了 `/v1/realtime`。本文的事件模型能装下它（文字事件按 JSON 改，音频走二进制原样转），宿主不做。

### 4.12 现在做哪一小步，以后做哪些

| 现在（W1） | 以后 |
|---|---|
| `doc.Event` 加 `Dir`、`Kind`；条件变量 `event.dir`、`event.kind`；不写前缀的 `header.名` 按方向取；操作 `event.remove`；样例内联写方向和种类；`rules test` 按方向喂阶段；JS 两个只读字段；kernel.md 第七节“跑几次”改写 | W2 中继；W3 入口和执行器；W4 轮次、换号、粘性；`event.add`；`.ws` 样本文件格式；WebSocket ↔ HTTP 桥接；Realtime |

W1 不碰宿主，也不加依赖。做完以后 SSE 的行为、字节、分配次数都不变（`Dir`、`Kind` 的零值就是 SSE）。

### 4.13 新名字表

| 新名字 | 在哪 | 意思 | 替掉什么 |
|---|---|---|---|
| `doc.Event.Dir`、`doc.DirRequest`、`doc.DirResponse` | `internal/doc` | 事件方向 | 无（以前只有回复方向） |
| `doc.Event.Kind`、`doc.KindSSE`、`KindText`、`KindBinary`、`KindClose` | `internal/doc` | 事件种类 | 无 |
| 条件变量 `event.dir`、`event.kind` | `internal/expr` | 读方向、种类 | 无 |
| 操作 `event.remove` | `internal/ops` | 丢掉当前事件 | 无（以前规则删不了事件） |
| 包 `wsrelay` | 仓库根（宿主） | 中继：两个方向、关闭码、空闲超时、上限 | 无 |
| `transport.DialWS` | `executor/transport` | 用这个号的客户端连上游 WebSocket | 无 |
| 配置 `websocket: {max_message, idle_timeout, ping_every}` | `rosetta.yaml` 顶层 | 默认 16 MB、5 分钟、30 秒（照 A 的 30 秒保活 `openai_ws_pool.go:23-32`、B 的 5 分钟空闲 `codex_websockets_connection.go:30`） | 无 |
| 依赖 `github.com/coder/websocket` v1.8.14 | 宿主 | WebSocket 库 | 无 |

### 4.14 分批

| 批 | 做什么 | 验收 | 估计行数 | 依赖 |
|---|---|---|---|---|
| W1 | 4.12 左列 | SSE 的往返测试（60 个抓包）字节不变；分配闸门不动；内联样例能写 `request` 方向的文字消息并被 `inbound` 规则改；`event.remove` 在 SSE 和消息上都生效；二进制消息上 `json.set` 报错、`json.remove` 挑空 | 450 | D1（两批都改 `doc`、`ops`，排在后面少冲突） |
| W2 | `wsrelay`：两个方向、按消息过阶段、关闭码表（4.8）、ping、空闲超时、大小上限；假 WebSocket 服务做对端 | 4.8 表的每一行一个测试；`TestRelayAllocs`；`go test -race` 下 100 条连接并发收发 | 700 | W1、T1 |
| W3 | 入口 `GET /v1/responses` 升级；`transport.DialWS`；`executor/openai` 建握手请求；假 Codex 加 WebSocket 模式（照 4.11 的表） | 端到端：客户端发两轮 `response.create`，第二轮带 `previous_response_id`，两轮的增量都收到；④ 的规则改了握手头，假 Codex 看到改后的头 | 800 | W2 |
| W4 | 轮次、内容前失败换号、⑦ 和决定、粘性经过 `store`、并发名额 | 第一个号在第一轮内容前回 `rate_limit`，换第二个号，客户端收到完整回复；写出内容后失败，客户端收到关闭码 1011 | 600 | W3、D3、plan-features 粘性那批 |

### 4.15 风险和推断

1. **没核实：**真 Codex 命令行什么条件下用 WebSocket、连的路径。两家只告诉了上游那一侧；客户端那一侧本文按两家的入口路由推断。W3 开工前在本机用真 Codex 命令行连假服务看一次（不连外网）。
2. **推断：**`inbound` 阶段每条消息都跑，规则写得粗（不看 `event.kind`）时，握手和消息都会改到。`rules check` 可以加警告“这条 ① 规则没区分握手和消息”，W1 先不加，看实际规则再说。
3. **风险：**长连接上热加载换了规则，同一轮里前后消息可能用两版规则（4.5 第 5 条）。影响小：规则一般按消息独立改。
4. **风险：**Codex 的 WebSocket 第 2 版协议日期 `2026-02-06` 是两家写死的值，上游升级后可能变；放在执行器的默认头里，`version` 那样能用规则改。

### 4.16 要用户定的问题

1. **库用 `coder/websocket` 还是 `gorilla/websocket`？**
   - 推荐：`coder/websocket`。理由：握手走我们自己的 `*http.Client`，代理和 TLS 指纹只在一处定；没有依赖。
   - 备选：`gorilla/websocket`。代价：代理、TLS 指纹要在它的 `Dialer` 上再接一遍。
2. **ping、pong 进不进规则？**
   - 推荐：不进，每一跳自己应答。理由：它们是一跳一跳的（像逐跳的头），转给对面没意义；mitmproxy 也不给。
   - 备选：当 `kind: ping` 的事件进规则。代价：每 30 秒多跑一次阶段；规则要多写条件排除它。
3. **W1 这次就做，还是等宿主要做 WebSocket 时一起做？**
   - 推荐：这次做（排在 D1 后面）。理由：内核的模型先定死，宿主以后只加代码；W1 不加依赖、不影响 SSE。
   - 备选：等 W2 一起做。代价：W2 时再改 `doc` 和全部事件代码，和那时正在改的别的批冲突多。

## 五、TLS 指纹

### 5.1 结论

1. **连接层搬成新包 `executor/transport`**，它只认识“连接档案”和代理，不认识上游。现在的 `executor/transport.go`（连接池参数、`NewClient`、`NewHTTP1Client`）和 plan-features 8.4 计划的 `executor.Clients`（按代理缓存客户端）合进来，一处定。
2. **默认不改：**没写档案就是 Go 标准库的 TLS 和 HTTP/2，和现在一样。
3. **档案只描述连接：**ClientHello 用哪种（Go 默认、utls 预置的 `chrome` 等、或抓来的原始字节）、HTTP 版本、ALPN。执行器给自己的默认档案（例如 Antigravity：HTTP/1.1、不发 ALPN），配置能按上游改。
4. **第一版只做 HTTP/1.1 的档案。**两家都只在 HTTP/1.1 上套指纹（A 关 HTTP/2；B 的 Claude 档案 ALPN 只有 `http/1.1`）。HTTP/2 的指纹（SETTINGS 顺序、窗口、伪头顺序）Go 改不了，不做（5.5）。
5. **ALPN 只在一处定：**由档案的 HTTP 版本算出，标准库客户端也一样（5.3）。11-21 的 ALPN 问题已在 `c5529f6` 修好，搬包时保持；utls 也不会和它冲突。

### 5.2 两家怎么做

| | A（sub2api） | B（CPA） |
|---|---|---|
| 库 | `refraction-networking/utls` v1.8.2（`go.mod:37`） | 同上（`go.mod:30`） |
| 给谁套 | 只给 Anthropic 订阅号（OAuth、setup token），而且每个号单独打开，默认关（`internal/service/account.go:2476-2497`） | 按地址：`api.anthropic.com` 用照 Claude Code 2.1.220 抓的 ClientHello；`chatgpt.com` 用 `HelloChrome_Auto`；别的地址不套。Gemini、Antigravity 不套（`internal/runtime/executor/helps/utls_client.go:469-477`） |
| 为什么 | 配置注释：“用于模拟 Claude CLI (Node.js) 的 TLS 握手特征，避免被识别为非官方客户端”（`internal/config/config.go:1504-1505`）。提交历史是浅的，没有提交说明 | 代码注释：Claude 档案“reproduces the deterministic Node/OpenSSL ClientHello emitted by Claude Code 2.1.220 on macOS arm64. Keep this spec in sync with a fresh native capture”（`utls_client.go:199-255`）。plan-features 6.12 记过 B 的提交 249f9691：Go 标准库的 JA3 和真 Claude Code 不一样，会被 Cloudflare 认出来 |
| 档案怎么定 | 手写 `ClientHelloSpec`：17 个加密套件、曲线、签名算法、扩展顺序、ALPN 默认 `http/1.1`（`dialer.go:55-361`）；能存进数据库按号选，`-1` 随机选一个（`tls_fingerprint_profile_service.go:177-195`） | Claude：手写 spec；chatgpt.com：utls 预置 |
| HTTP 版本 | 只走 HTTP/1.1（`http_upstream.go:1448-1490`，`ForceAttemptHTTP2: false`） | Claude：HTTP/1.1；chatgpt.com：看协商出的 ALPN，`h2` 就用 `x/net/http2` 的 `NewClientConn`，用的是 Go 默认的 SETTINGS 和伪头顺序，不是 Chrome 的（`utls_client.go:116-173`）；每个请求新建连接，不复用 |
| 头顺序 | 不管 | Claude 那条路在线上重排 HTTP/1.1 的头顺序和大小写（`utls_client.go:268-322`、`:424`；`internal/httpwire/ordered_conn.go:21-24`） |
| 代理 | socks5：`x/net/proxy` 打通后握手；http：手写 CONNECT 后握手；**https 代理退回不套指纹**（`http_upstream.go:1473-1476`：“The fingerprint dialer emits a plaintext CONNECT preface and cannot establish TLS to an HTTPS proxy”） | http、https、socks 都先打通再握手（`sdk/proxyutil/proxy.go:214-249`） |
| WebSocket | 不套 | 不套 |
| 别的 | 配置里的 `gateway.tls_fingerprint.*` 没有代码在读，是死配置；`deploy/README.md:612-615` 写的档案和代码对不上 | Antigravity 不发 ALPN，照原生客户端（`antigravity_executor.go:299-301`：“Native Antigravity sends no ALPN extension”） |

### 5.3 ALPN 问题（已修，搬包时保持）

**先说结论：**已在 main `c5529f6` 修好：`NewHTTP1Client` 用 `Transport.Protocols` 只开 HTTP/1.1，并清掉从默认 Transport 复制来的 `NextProtos`（`executor/transport.go` 的 `NewHTTP1Client`）。T1 搬包时保持这个写法，下面记原因，给以后改连接层的人看。

1. **当时的现象：**只关 HTTP/2（`ForceAttemptHTTP2 = false`、`TLSNextProto` 置空表）时，ClientHello 里的 ALPN 还可能报 `h2, http/1.1`。服务端选了 `h2`，客户端按 HTTP/1.1 读，报 `malformed HTTP response "\x00\x00\x1e\x04…"`（读到的是 HTTP/2 的 SETTINGS 帧）。
2. **原因：**`http.Transport.Clone()` 先对源 Transport 做一次“设置 HTTP/2 默认值”（Go 1.26 `net/http/transport.go:337-338`），给源的 `TLSClientConfig.NextProtos` 填上 `h2`、`http/1.1`。第一次克隆 `http.DefaultTransport` 之后，它就带着这两项；之后克隆出来的客户端也带着。
3. **测试要注意：**`TestHTTP1Client` 把 `TLSClientConfig` 整个换成新的（`executor/transport_test.go`），换掉以后就没有复制来的 `NextProtos`，测不到这个问题。T1 的回归测试只设 `RootCAs`，不整个换。
4. **一处定的规矩（T1 起）：**`NextProtos` 由档案的 HTTP 版本和 ALPN 算出，显式写上，不靠“克隆时带进来什么”。HTTP/1.1 档案默认 `["http/1.1"]`；Antigravity 默认不发 ALPN（照 B `antigravity_executor.go:299-301`；`c5529f6` 是清空，也就是不发，和 B 一致）。
5. **和 utls 不冲突的规矩：**用 utls 时，ALPN 写在 ClientHello 的扩展里，不在 `tls.Config` 里。档案的 HTTP 版本和 ClientHello 里的 ALPN 必须一致，加载时查：抓来的 ClientHello 里 ALPN 有 `h2`、档案却是 HTTP/1.1，报错。A 的推断坑就在这里：数据库里的档案报了 `h2`，`net/http` 不认识 `*utls.UConn`，照样按 HTTP/1.1 说话（A 代码里没有这项检查）。

### 5.4 设计

**包 `executor/transport`（宿主，不认识上游）：**

| 名字 | 意思 |
|---|---|
| `transport.Pool` | 连接池参数（现在的 `executor.Transport`，改名，键不变） |
| `transport.Profile` | 连接档案：`Hello`（`go`、`chrome`、`firefox`、`safari`、`edge`、`ios`、`file`）、`File`（抓来的 ClientHello，十六进制）、`HTTP`（`1.1` 或 `auto`）、`ALPN`（不写时由 `HTTP` 算）、`Body`（`length` 或 `chunked`，请求体怎么发，见 6.3） |
| `transport.Clients` | 按（档案名，代理地址）缓存 `*http.Client`；`For(profile, proxy string) (*http.Client, error)`。只在内存里，丢了能重建（合 host.md 19.11） |
| `transport.DialWS` | 用 `Clients` 给的客户端握手 WebSocket（4.10） |

**配置：**

```yaml
transport:                    # 已有：连接池参数，照旧
  max_idle_conns_per_host: 120
  profiles:                   # 新：连接档案，名字自己起
    node-cc: {hello: file, file: tls/claude-code-2.1.x.hex}   # 抓来的 ClientHello；HTTP 版本跟它的 ALPN 走
    chrome:  {hello: chrome, http: "1.1"}                     # 第一版只能 1.1（5.1 第 4 条）

upstreams:
  - {name: claude, executor: anthropic, models: auto, transport: node-cc}
  - {name: codex, executor: openai, models: auto}            # 不写：执行器的默认档案；openai 的默认就是 Go 标准库
```

1. **执行器给默认档案**（执行器知道自己的客户端长什么样，这是宿主的业务知识）：`google` 的默认是 `{hello: go, http: "1.1", alpn: [], body: chunked}`（替掉 `app` 执行器表里的 `http1` 一栏，host.md 23.1；`body` 见 6.3）；其余是 `{hello: go, http: auto, body: length}`。
2. **按上游选：**`upstreams[].transport` 写档案名，盖掉执行器的默认。写了不存在的名字，加载报错带行号。
3. **按代理：**代理是号的列（plan-features 8.4）。档案和代理正交，客户端按（档案，代理）缓存。
4. **按账号：**第一版不做。要不同号用不同档案，就拆成两个上游。理由：两家里只有 A 按号选，而 A 按号选的原因是它一个平台下混着订阅号和 api key 号；我们按上游分号，不用。
5. **https 代理不能套指纹**（A 的结论，`http_upstream.go:1473-1476`；推断 B 能做是因为它先和代理握 TLS 再在里面握第二层，没细看）。我们的做法：档案不是 `go`、代理是 `https://` 时，加号、改代理、加载配置都报错“档案 node-cc 不能走 https 代理，换 http 或 socks5 代理”。不悄悄退回不套指纹（不许静默探测、不留旧路）。

**为什么用配置项，不用规则的 `match` 或决定：**

| 做法 | 好处 | 代价 |
|---|---|---|
| **配置项 `upstreams[].transport`（推荐）** | 连接在启动、热加载时就建好；同一个号每次都是同一个指纹；加载时能查档案和代理、HTTP 版本对不对得上 | 多一个配置键 |
| ④ `outbound` 的决定 `decision: {transport: chrome}` | 层（上游、账号、key）现成；不加配置键 | 每次尝试按规则算，条件写得不小心就会同一个号一会儿 Chrome 一会儿 Go，反而显眼；连接池跟着规则抖；规则管的是报文，连接不是报文 |

**档案的 ClientHello 从哪来：**

1. `hello: chrome` 等：用 utls 预置的 `HelloChrome_Auto` 等（v1.8.2 里 `HelloChrome_Auto` 是 Chrome 133，`u_common.go:615`）。
2. `hello: file`：抓真客户端的原始 ClientHello，用 utls 的 `Fingerprinter.FingerprintClientHello`（`u_fingerprinter.go:36`）转成 spec。不手写几十个扩展参数。抓的办法见 5.7：让真客户端连本机的抓包服务，ClientHello 在验证证书之前就发了，所以不用外网、不用让客户端信任我们的证书。
3. 不做 A 的“数据库里存档案、按号随机选”：没有需求。

### 5.5 utls 和 Go 的 HTTP 怎么配合

| 事 | 做法 | 已知的坑 |
|---|---|---|
| HTTP/1.1 | `http.Transport.DialTLSContext` 返回握好手的 `*utls.UConn`；`Protocols` 只开 HTTP1 | `net/http` 只认 `*tls.Conn` 才看协商的 ALPN；拿到 `*utls.UConn` 一律按 HTTP/1.1 说话。所以 ClientHello 的 ALPN 里不能有 `h2`（5.3 第 6 条） |
| HTTP/2 | 第一版不做 | 要做就得用 `golang.org/x/net/http2` 的 `Transport`，自己管 ALPN 分流：协商出 `h2` 走它、`http/1.1` 走 HTTP/1.1（B 是每个请求新建连接，没有复用，`utls_client.go:116-173`）。SETTINGS 的顺序、窗口更新、伪头顺序（Go 是 `:authority :method :path :scheme`，Chrome 是 `:method :authority :scheme :path`）都改不了，Chrome 的 ClientHello 配 Go 的 HTTP/2，指纹反而对不上（推断，B 就是这样） |
| HTTP/1.1 的头顺序 | 第一版不做 | `net/http` 写头时按名字排序（Go 1.26 `net/http/header.go:167-195`，`Host`、`User-Agent` 除外），改不了。B 在连接上重排字节。要做就是档案加一项 `header_order`，用一个连接包装重排，T4 再说 |
| 会话恢复 | 照 utls 默认；不加 B 的 `OmitEmptyPsk` 等开关 | 真客户端第二次连接会带 PSK，我们不带时指纹略有差别（推断，没量） |
| 握手超时 | 用连接池已有的 `TLSHandshakeTimeout`（Go 默认 10 秒） | B 另加了可配的超时（`utls_handshake_timeout.go:12-40`），我们先不加 |

**依赖：**`github.com/refraction-networking/utls` v1.8.2。纯 Go，依赖 `andybalholm/brotli`、`klauspost/compress`、`golang.org/x/crypto`、`x/net`、`x/sys`（它的 `go.mod`），都是纯 Go，没有 cgo。两家都用这个版本。

### 5.6 对分配和性能的影响

1. **只在建连接时多花：**utls 是 crypto/tls 的分支，握手的 CPU 和标准库同量级（推断，T2 实测）。连接复用以后，每个请求不多分配。
2. **HTTP/1.1 的代价：**一条连接同时只跑一个请求。并发 100 个流式请求就是 100 条连接。连接池上限 `max_conns_per_host` 默认 1024，够。
3. **没写档案的上游：**走的代码和现在完全一样，零代价。
4. **闸门：**T2 加 `BenchmarkHandshake`（标准库 vs `node-cc` 档案，本地服务），报每次握手的耗时和分配；加 `TestClientReuse`：同一个（档案，代理）连发 100 个请求只握手 1 次。

### 5.7 怎么验证指纹真的生效

**本地起一个能算 JA3、JA4 的测试服务，不连外网。**

1. **测试服务（`executor/transport/fingerprint_test.go` 里的工具函数）：**`crypto/tls` 服务端，在 `GetConfigForClient` 里拿到 `ClientHelloInfo`。Go 1.24 起它带扩展的原始顺序（`Extensions`），加上加密套件、曲线、点格式、签名算法、ALPN、版本，够算 JA3 和 JA4。GREASE 值按规范去掉。
2. **测试：**每个档案连一次测试服务，算出的 JA3、JA4 和期望值比。
   - `go` 档案：等于 Go 标准库的值（测试里现算，不写死，Go 升级不用改测试）。
   - `node-cc` 档案：用 A 记下的 Claude Code（Node.js 24）的值做期望：JA3 `44f88fca027f27bab4bb08d4af15f23e`，JA4 `t13d1714h1_5b57614c22b0_7baf387fc6ff`（A `dialer.go:55-58`）。前提是我们的抓包文件就是那个版本；抓的是别的版本就用抓包时打出的值。
   - HTTP/1.1 档案：JA4 第一段的最后两个字符是 `h1`（例如 `t13d1714h1`），ALPN 不能出现 `h2`（5.3 的回归测试）。
3. **抓真客户端：**新命令 `rosetta tls capture --listen 127.0.0.1:8443 --out tls/claude-code-2.1.x.hex`。起同一个服务，把收到的第一个 ClientHello 原样存成十六进制，并打出 JA3、JA4。真客户端指向它（例如把 Claude Code 的地址设成 `https://127.0.0.1:8443`），握手后证书不被信任，客户端报错退出，但 ClientHello 已经收到了。
4. **线上核对：**不做。不向任何外部指纹网站发请求。

### 5.8 新名字表

| 新名字 | 在哪 | 意思 | 替掉什么 |
|---|---|---|---|
| 包 `executor/transport` | 宿主 | 连接层：连接池参数、档案、按（档案，代理）缓存客户端、WebSocket 握手 | `executor/transport.go`；plan-features 8.4 的 `executor.Clients` |
| `transport.Profile` | 同上 | 连接档案 | `NewHTTP1Client` 和 `app` 执行器表的 `http1` 一栏 |
| 配置 `transport.profiles` | `rosetta.yaml` | 档案表 | 无 |
| 配置 `upstreams[].transport` | `rosetta.yaml` | 这个上游用哪个档案 | 无 |
| `rosetta tls capture` | `cmd/rosetta` | 抓真客户端的 ClientHello | 无 |
| 依赖 `refraction-networking/utls` v1.8.2 | 宿主 | 自定义 ClientHello | 无 |

### 5.9 分批

| 批 | 做什么 | 验收 | 估计行数 | 依赖 |
|---|---|---|---|---|
| T1 | 搬包 `executor/transport`；`Profile` 只有 `go` 一种；保持 `c5529f6` 的 ALPN 写法，改成由档案算出；`google` 的默认档案替掉 `http1` 一栏；5.3 的回归测试（只设 `RootCAs`） | 先克隆过默认 Transport 再建 HTTP/1.1 客户端，连开了 HTTP/2 的本地服务，用的是 HTTP/1.1；Antigravity 档案的 ClientHello 里没有 ALPN 扩展；现有执行器测试全过 | 200 | 无（ALPN 已修，只剩搬包、档案和测试） |
| T2 | utls：`chrome` 等预置、`file` 抓包文件；`transport.profiles`、`upstreams[].transport`；按（档案，代理）缓存；http、socks5 代理上握手；https 代理加 utls 档案时报错；ALPN 和 HTTP 版本对不上时报错 | 5.7 第 2 条的测试；`TestClientReuse`；`BenchmarkHandshake`；代理测试用本地假代理 | 700 | T1、plan-features 账号代理那批（代理列） |
| T3 | `rosetta tls capture` | 用 utls 的 `chrome` 档案连抓包服务，存下的文件再读成档案，两次的 JA4 一样 | 250 | T2 |
| T4（以后） | HTTP/2 档案（`x/net/http2`、ALPN 分流、连接复用）；HTTP/1.1 头顺序 | 不估；等真被拦、而且确定原因是这两项时再做 | 不估 | T2 |

### 5.10 风险和推断

1. **风险：**真客户端升级后指纹会变，要重抓。B 在注释里写了“Keep this spec in sync with a fresh native capture”。所以档案放文件，重抓只换文件，不改代码。
2. **推断：**只套 TLS、不管头顺序和 HTTP/2，对“按 JA3、JA4 拦”的服务有用，对“TLS 和 HTTP 指纹一起看”的服务不够。没核实 Anthropic、chatgpt.com 用哪种。
3. **风险：**utls 的 `HelloChrome_Auto` 跟着库版本走（v1.8.2 是 Chrome 133）。不升库就一直是 133；升库指纹会变。档案写 `chrome` 时，升 utls 要当成一次行为变更。
4. **推断：**plan-features 6.12 的“现在做没有收益”是在没有 Anthropic 订阅号的时候写的。host.md 第二十一节已经接了 Claude 订阅号（OAuth），两家都正好给这种号套指纹，所以现在有收益（推断：没有被拦的实证）。

### 5.11 要用户定的问题

1. **按什么选档案：上游的配置项，还是号的列，还是规则的决定？**
   - 推荐：上游的配置项 `upstreams[].transport`，执行器给默认。理由：同一个号的指纹固定；加载时就能查档案和代理、HTTP 版本对不对。
   - 备选一：号的列 `transport`（像代理那样）。代价：多一列和命令选项；现在没有需要按号分的情况。
   - 备选二：④ 的决定。代价：指纹可能随规则条件变来变去；连接池跟着抖。
2. **第一版只支持 HTTP/1.1 的档案，还是连 HTTP/2 一起做？**
   - 推荐：只做 HTTP/1.1。理由：两家都只在 HTTP/1.1 上套；Go 改不了 HTTP/2 的指纹，做了 Chrome 的 ClientHello 配 Go 的 HTTP/2，反而对不上。
   - 备选：照 B 给 `chrome` 档案走 HTTP/2。代价：约 500 行；每个请求新建连接（B 的做法），或者自己写 ALPN 分流的连接池。
3. **T2 什么时候做：决定之后马上做，还是等真被拦再做？**
   - 推荐：决定之后马上做 T1、T2。理由：Claude 订阅号已经接了，两家都给这种号套指纹；T1 现在只剩搬包和档案（ALPN 已修），还要装下 6.3 的 `body: chunked`，Antigravity 要用。
   - 备选：只做 T1，T2 等日志里出现 `cf-mitigated` 再做（plan-features 6.12 的原推荐）。代价：被拦以后才开始做，号可能已经被标记（推断）。
4. **自定义档案用抓包文件，还是照 A 手写参数？**
   - 推荐：抓包文件 + `rosetta tls capture`。理由：几十个参数不用手抄；真客户端升级时重抓一次就行。
   - 备选：手写参数（A 的 `Profile` 结构，`dialer.go:21-33`）。代价：容易抄错；改一项要对着抓包逐项核。

## 六、三样通用小能力：任意深度、请求到达时刻、请求体怎么发

用户 11-20 批准补进本文。三样都不认识业务：第一样是路径语法，第二样是一个事实加一个函数，第三样是连接档案的一项。

### 6.1 任意深度挑节点 `..`

**先说结论：**照 RFC 9535 的 descendant segment 加 `..`，从 rule-spec 7.3 的“不支持”挪到“支持”。语义、顺序都照 RFC；写的时候先改深的、后改浅的。

**需求：**Antigravity 要把工具 schema 里每一层的 `type` 改成大写（`object` → `OBJECT`），用户 11-20 给的需求。现在格式包不做这件事：`codec/antigravity/schema.go` 的 `cleanSchema` 只清理字段，类型照旧小写。以后这类“递归改写”都用 `..` 写成规则，不写进格式包。

```yaml
- name: ag.schema-type-upper
  stage: outbound
  match: {upstream: antigravity}
  do:
    - each:
        path: 'request.tools[*].functionDeclarations[*].parameters..type'
        do:
          - if:
              when: 'type(it) == "string"'      # 有的 schema 里有一个属性就叫 type，它的值是对象，跳过
              then: [{json.set: {path: '@', value: '${upper(it)}'}}]
```

例子：`{"type":"object","properties":{"path":{"type":"string"}}}` 改成 `{"type":"OBJECT","properties":{"path":{"type":"STRING"}}}`。

**写法（RFC 9535 第 2.5.2 节）：**

| 写法 | 意思 | 例子 |
|---|---|---|
| `..名字` | 当前节点和它的全部子孙里，名叫这个的键的值 | `parameters..type` |
| `..*`、`..[*]` | 当前节点和全部子孙的每个子节点 | `parameters..*` |
| `..[?过滤]` | 当前节点和全部子孙的子节点里，满足过滤的 | `..[?@.type == "object"]` 挑出全部对象类型的 schema |
| `..[3]` | 当前节点和全部子孙里，每个数组的第 3 个 | 少用 |

**语义：**

1. **顺序：**先序、按文档里的先后：一个节点排在它的子孙前面；数组按下标；对象按键在原文里的顺序（我们的树保住了键的顺序，kernel.md 4.1 第 1 条）。RFC 只规定“节点在子孙前”，对象成员的先后没规定；我们定成原文顺序，所以每次结果一样。
2. **和 `[?…]` 组合：**过滤作用在“当前节点和每个子孙”的子节点上，和 RFC 一样。过滤里面不能再写 `..`（现有规矩：过滤里的相对路径只能有键和下标）。
3. **和 `#N` 组合：**`#N` 作用在 `..` 挑出的这一组上。例子：`..[?@.type == "object"]#0` 是文档里第一个对象类型的 schema。
4. **重复键：**照 kernel.md 4.1 第 1 条，读最后一个同名键。
5. **写：**
   - `json.set` 写到 `..` 挑中的位置时不新建（和通配、过滤一样）。
   - 挑中的位置可能一个是另一个的祖先（例如 `..*`）。写的时候按文档顺序倒过来做：先改深的、后改浅的。所以 `json.remove` 不会去删已经删掉的子孙；`Update` 改祖先时拿到的是子孙已经改过的值。
   - `each` 照旧在开始时一次展开全部位置，按文档顺序（先浅后深）走。`do` 里只改叶子的值没问题；改了某个祖先的结构（例如把一个 schema 换成字符串），它下面还没走到的位置对不上，报错，这条规则不生效（现有规矩：`each` 发现位置变了就报错，kernel.md 4.5 第 8 条）。
6. **挑空不算错**，和别的写法一样。

**性能上限：**

1. `..` 要走完整棵子树，会把懒解析的节点全展开。kernel.md 第九节实测：1 MB 请求展开全部节点、读全部字符串约 7.3 毫秒。所以 `..` 只该写在小的子树下面（例如工具的 `parameters`），不该写在根上。
2. **上限：**一次求值最多走 100,000 个节点，超了这条规则出错，报“路径 X 用 `..` 走了超过 100000 个节点，写窄一点”。100,000 是推断的值：Claude Code 的 30 多个工具 schema 加起来约 2,000 个节点（推断，没数），留 50 倍。P1 量完再定。
3. **跳过不可能挑中的子树（推断能省一半以上，没量）：**`..名字` 时，一个子树的原文里没有 `"名字"` 这几个字节、也没有反斜杠，就整棵跳过，不展开。原文里有反斜杠时不跳（键可能写成转义的 `"\u0074ype"`）。
4. **规则加载时警告：**路径以 `..` 开头、或 `..` 前面只有 `$`，`rules check` 报警告“从根走全部节点，1 MB 请求约 7 毫秒”。

**对分配闸门的影响：**

1. 不写 `..` 的路径走的代码不变，`TestPipelineAllocs` 的上限不动。
2. 新加 `BenchmarkDescendant`：在一个约 60 KB 的工具 schema 样本上跑上面的大写规则。验收线：每次不超过 1 毫秒；分配次数量完定闸门（`TestDescendantAllocs`），留 20% 余量。
3. `each` 每改一个位置要复制从根到它的那条路（kernel.md 4.5 第 8 条）。`..` 挑中的位置深、多时，这条路长。上例约 200 个 `type`、深度约 8 层，推断约 1,600 次节点复制，量出来超线再考虑“一次改多处”的写法（现在不编）。

**要改的文档：**

| 文件 | 改什么 |
|---|---|
| rule-spec.md 7.3 | “不支持”那一行去掉 `..`；不算偏离，照 RFC |
| rule-spec.md 7.4 | 加“写的时候先深后浅”（上面第 5 条） |
| rule-spec.md 附录 B（EBNF） | 加 `descendant-segment = ".." ( member-name / "*" / bracketed-selection )`，照 RFC 9535 第 2.5.2.1 节 |
| kernel.md 5.3 的路径表 | 加一行 `..名字` |
| kernel.md 第九节 | 加 `BenchmarkDescendant` 的实测 |
| `docs/rule.schema.json` | 路径只查“是非空字符串”（`$defs/path`、`writePath`），`..` 不用改 schema；只改 `path` 的说明文字。语法检查在 `rules check` |

### 6.2 请求到达时刻：事实 `facts.time`

**先说结论：**宿主在收到请求时记下时刻，作为事实 `facts.time` 传给规则，值是 Unix 毫秒（整数，UTC）。条件里的 `now()`、`date()` 照旧禁用。模板里要写成日期时用新函数 `timefmt(毫秒, 格式, 时区)`。

**为什么这样：**条件里禁用 `now`，是为了样例每次跑结果一样（rule-spec 附录 C.4，`internal/expr/expr.go:402`）。时刻改成宿主传进来的事实以后，规则照样能按时刻判断，样例里把时刻写死就行。

**名字和类型：**

| 候选 | 好处 | 代价 |
|---|---|---|
| **`facts.time`，Unix 毫秒整数（推荐）** | CloudEvents 的属性就叫 `time`，Envoy 的叫 `request.time`；整数能直接比大小、做加减；没有时区问题 | 人读不出是几点，样例里要写 `1795140007000` 这样的数 |
| `facts.time`，RFC 3339 字符串（`2026-11-20T02:00:07Z`） | 人能读 | 比大小、做加减要先解析；不同写法（时区、毫秒位数）按字符串比会错 |
| `facts.now` | 无 | 名不副实：它是请求到达的时刻，不是“现在”；重试时也不变 |

**约定：**

1. **什么时刻：**入口收到请求头的时刻（`server` 的处理函数一开始）。一个请求的全部阶段、全部尝试用同一个值。WebSocket 连接上，每条客户端消息到达时更新一次（推断，W3 定）。
2. **从哪个阶段起有：**① 起每个阶段都有，和 `entry`、`key` 一样。
3. **不能写进 `match`**（不是匹配键）。
4. **样例：**`facts: {time: 1795140007000}`（北京时间 2026-11-20 10:00:07）。样例没写时是 `nil`；规则读了它又没判空，样例会出错，写规则的人马上能看到。
5. **时区：**值本身没有时区。按北京时间判断要在 `timefmt` 里写时区。

**新函数 `timefmt`：**

| 写法 | 意思 | 例子 |
|---|---|---|
| `timefmt(毫秒, 格式)` | 按 UTC 把时刻写成文字 | `timefmt(1795140007000, "%Y-%m-%dT%H:%M:%SZ")` 得 `2026-11-20T02:00:07Z` |
| `timefmt(毫秒, 格式, 时区)` | 按 IANA 时区名写 | `timefmt(facts.time, "%Y-%m-%d %H:%M", "Asia/Shanghai")` 得 `2026-11-20 10:00` |

1. **格式用 strftime 的写法**（`%Y`、`%m`、`%d`、`%H`、`%M`、`%S`、`%z` 等）。理由：C、Python、Ruby、PostgreSQL 都用它，比 Go 的 `2006-01-02` 写法好记。实现用 `github.com/ncruces/go-strftime` v1.0.0：它已经在 `go.mod` 里（经 SQLite 间接引入），纯 Go；改成直接依赖，kernel.md 11.8 加一行。
2. **时区数据编进程序**（`import _ "time/tzdata"`，约 450 KB）。理由：结果不能看机器装没装时区数据（本机 WSL 和 k8s 的容器可能不一样）。
3. 时区名写错、格式里有不认识的 `%` 写法：字面量的在加载时报错；运行时拼出来的，这条规则出错。
4. 是纯函数（同样的输入同样的输出），所以不破坏“样例可重复”。

**例子：**北京时间晚上 11 点到早上 7 点之间，给请求加一个头。

```yaml
- name: night-tag
  stage: outbound
  when: 'int(timefmt(facts.time, "%H", "Asia/Shanghai")) >= 23 || int(timefmt(facts.time, "%H", "Asia/Shanghai")) < 7'
  do:
    - header: {set: {X-Night: "1"}}
  tests:
    - name: 北京时间 23:30
      facts: {time: 1795188600000}
      input: {request: {body: {}}}
      hit: true
```

**要改的文档：**rule-spec 附录 C.2 的事实表加 `time`；附录 C.3 加 `timefmt`；host.md 5.2 的事实表加 `time`；kernel.md 4.3 的函数表加 `timefmt`。

### 6.3 请求体怎么发：`body: length | chunked`

**先说结论：**连接档案加一项 `body`：`length`（默认，现在的做法，发 `Content-Length`）或 `chunked`（发 `Transfer-Encoding: chunked`）。`google` 执行器的默认档案用 `chunked`。

**为什么是连接层的事，规则做不了：**

1. Go 发请求时，`Content-Length`、`Transfer-Encoding` 两个头不从头表里取，按请求的 `ContentLength` 字段算（Go 1.26 `net/http/request.go:99-105`，`reqWriteExcludeHeader`）。规则写 `header: {set: {Transfer-Encoding: chunked}}` 不生效。
2. 现在 `executor.Send` 用 `bytes.NewReader` 建请求体（`executor/http.go:20`），Go 就知道长度，发 `Content-Length`。
3. 这只关系到报文怎么分帧，不改内容，和 TLS、HTTP 版本是一类，所以放进连接档案。

**做法：**

1. `body: chunked` 时，发送前把请求的 `ContentLength` 设成 `-1`（长度未知），并设好 `GetBody`（连接复用失败时 Go 要重发）。Go 在 HTTP/1.1 上就会用 chunked。
2. HTTP/2 没有 chunked。档案是 `http: auto` 又协商到 HTTP/2 时，`chunked` 的效果是“不发 `content-length` 头”（推断：Go 的 HTTP/2 在长度未知时不发这个头，没核实）。
3. 分块的大小不模仿：Go 按它的缓冲写（推断约 4 KB 到 32 KB 一块，没量）。官方客户端每块多大没核实。
4. `rosetta rules test` 打的“最终发出的字节”照旧只到头和体，不显示分块；`--transport` 之类的选项不加。

**依据：**官方 Antigravity 客户端用 `Transfer-Encoding: chunked`，rosetta 现在用 `Content-Length`（用户 11-20 给的事实，本文没有自己核实；A、B 的 Antigravity 代码里没找到 chunked 的写法）。

**验收：**本地假服务看收到的请求：`google` 默认档案是 chunked、没有 `Content-Length`；别的执行器照旧有 `Content-Length`；连接复用失败时重发的请求体完整。放在 T1（约 50 行）。

### 6.4 新名字表

| 新名字 | 在哪 | 意思 | 替掉什么 |
|---|---|---|---|
| 路径写法 `..` | `internal/path` | 任意深度挑节点 | rule-spec 7.3 的“不支持 `..`” |
| 事实 `time` | 宿主 `pipeline/facts.go`、`server` | 请求到达时刻，Unix 毫秒 | 无（条件里的 `now()` 照旧禁用） |
| 函数 `timefmt` | `internal/expr` | 时刻写成文字 | 无 |
| 依赖 `ncruces/go-strftime` v1.0.0（间接改直接）、`time/tzdata` | 内核 | 格式化、时区数据 | 无 |
| 档案项 `body: length \| chunked` | `executor/transport` | 请求体怎么发 | 无 |

### 6.5 分批

| 批 | 做什么 | 验收 | 估计行数 | 依赖 |
|---|---|---|---|---|
| P1 | `..`：解析、展开（先序）、写的时候先深后浅、节点上限、跳过不可能挑中的子树、`rules check` 的警告；EBNF 和文档 | RFC 9535 里 descendant 的例子全过；上面的大写规则在样本上只把字符串 `type` 改成大写，别的字节不变；`BenchmarkDescendant` 不超过 1 毫秒；`TestPipelineAllocs` 不动 | 500 | 无 |
| P2 | `examples/antigravity` 加大写规则和样例 | 端到端：假 Antigravity 收到的 schema 里每层 `type` 都是大写 | 100 | P1 |
| F1 | `facts.time`、`timefmt`、时区数据 | 样例写死时刻能判断；`timefmt` 的格式表驱动测试（含 `Asia/Shanghai`、边界：跨日、跨年） | 250 | 无 |
| T1 里加 | `body: chunked` | 6.3 的验收 | 50 | T1 |

### 6.6 风险和推断

1. **推断：**节点上限 100,000、跳过子树能省多少，都没量，P1 量完再定。
2. **风险：**`..type` 会挑中名叫 `type` 的属性（值是对象），也会挑中写成数组的 `type`（`["string","null"]`）。规则要自己判类型（例子里的 `if`）。数组形式要不要改、怎么改，P2 照官方客户端的抓包定（没核实）。
3. **风险：**`facts.time` 让规则能按时刻变行为，排查问题时要看请求的到达时刻。请求记录里已经有时间，够用。
4. **没核实：**官方 Antigravity 客户端的 chunked 分块大小；HTTP/2 上长度未知时 Go 发不发 `content-length`。

### 6.7 要用户定的问题

1. **`..` 一次最多走多少个节点？**
   - 推荐：100,000，超了这条规则出错。理由：防止有人在根上写 `..` 把 1 MB 请求全展开；工具 schema 用不到这么多。
   - 备选：不设上限，只靠 `rules check` 警告。代价：写错一条规则，每个请求多花约 7 毫秒，不容易发现。
2. **`facts.time` 用 Unix 毫秒整数，还是 RFC 3339 字符串？**
   - 推荐：Unix 毫秒整数。理由：能直接比大小、做加减；没有时区和写法不一致的问题；要显示时用 `timefmt`。
   - 备选：RFC 3339 字符串。代价：比较要先解析；按字符串比会因为时区、毫秒位数写法不同而出错。
3. **`timefmt` 的格式用 strftime 写法，还是 Go 的写法（`2006-01-02 15:04`）？**
   - 推荐：strftime。理由：大多数语言和数据库都用它；库已经在 `go.mod` 里。
   - 备选：Go 写法。代价：不写 Go 的人不认识；好处是不用依赖。
4. **`google` 执行器默认就用 `chunked`，还是先做成选项、默认不变？**
   - 推荐：默认 `chunked`，照官方客户端。理由：执行器的默认档案就该像它模仿的客户端；配置能改回 `length`。
   - 备选：默认 `length`，要的人自己配。代价：和官方客户端不一样的地方多一处（推断：分帧方式能被服务端看到）。

## 七、总表：先后

**先说结论：**D1 → W1 → D2 → D3 → T1 → T2 → D4、D5、T3 → W2 → W3 → W4。决定最先；WebSocket 的内核模型紧跟着定下来；TLS 指纹排在 WebSocket 宿主前面，因为 WebSocket 的上游握手要复用连接层。第六节的 P1、F1 不依赖别的批，能插空做；P1 要在 Antigravity 的规则（P2）之前。

| 顺序 | 批 | 内容 | 估计行数 | 依赖 | 说明 |
|---|---|---|---|---|---|
| 1 | D1 | 内核 `decision`、决定对象、读决定、样例断言 | 650 | 无 | 最先：后面的批都按新写法写规则 |
| 2 | W1 | 内核事件加方向、种类，`event.remove` | 450 | D1 | 和 D1 都改 `doc`、`ops`，串着做少冲突；做完内核模型就定死了 |
| 3 | D2 | 宿主 schema 校验、生成编辑器 schema | 450 | D1 | |
| 4 | D3 | 宿主迁移，删宿主操作 | 600 | D2 | 做完内核里没有业务操作了 |
| 5 | T1 | 连接层搬包、档案（只有 `go`）、ALPN 由档案算出、`body: chunked` | 250 | 无 | 能和 D1 到 D3 并行；ALPN 已在 `c5529f6` 修好 |
| 6 | P1 | 路径 `..` | 500 | 无 | 能和 D1 到 D3 并行（改 `path`，D1 也改 `path` 的路径根，先合 D1 少冲突） |
| 7 | F1 | `facts.time`、`timefmt` | 250 | 无 | 能并行 |
| 8 | T2 | utls 档案 | 700 | T1、账号代理那批 | |
| 9 | P2 | Antigravity 的大写规则 | 100 | P1、D3 | |
| 10 | D4 | `reject`、`tool-rename.js` | 300 | D3 | 替掉 rule-spec 第 9 批 |
| 11 | D5 | 文档（含第六节要改的文档） | 300 | D3、P1、F1 | |
| 12 | T3 | `rosetta tls capture` | 250 | T2 | |
| 13 | W2 | WebSocket 中继 | 700 | W1、T1 | |
| 14 | W3 | 入口、执行器连上游 WebSocket、假 Codex | 800 | W2 | |
| 15 | W4 | 轮次、换号、粘性 | 600 | W3、D3、粘性那批 | |
| 以后 | T4、`event.add`、桥接、Realtime | | 不估 | | 有真实需要再做 |

合计约 6900 行（不含“以后”）。和 plan-order.md 的关系：D1 到 D3 排在规则线第 3 波 3-5（`tool.rename`、`reject`）之前，3-5 由 D4 替掉；T1 接在第 0 波 0-3（连接池）后面；T2 在第 4 波 4-8（账号代理）之后；W2 到 W4 排在第 4 波之后。

要用户定的问题共 16 个：决定 5 个（3.17）、WebSocket 3 个（4.16）、TLS 指纹 4 个（5.11）、三样小能力 4 个（6.7）。一次问一个，从 3.17 第 1 条开始。

**11-20 按新依据核对过的问题：**

| 问题 | 新依据 | 推荐变没变 |
|---|---|---|
| 5.11 第 3 条（T2 什么时候做） | ALPN 已在 `c5529f6` 修好，T1 变小；T1 还要装 `body: chunked` | 不变，理由改写 |
| 5.11 第 2 条（只做 HTTP/1.1） | Antigravity 也只走 HTTP/1.1、不发 ALPN；`chunked` 也只在 HTTP/1.1 上有意义 | 不变，更站得住 |
| 5.11 第 1 条（按上游选档案） | `body` 也是档案的一项，按上游选正好一起选 | 不变 |
| 3.17 第 4 条（`tool.rename`） | 有了 `..` 以后，改历史里的调用名能写得短一点，但 4 处名字要一致的问题还在 | 不变 |
| 其余 | 没有新依据 | 不变 |
