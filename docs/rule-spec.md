# rosetta 规则规范

写于 2026-11-20（北京时间），基于提交 `696f862`。本文是规范稿，没有改代码。动手前要用户点头；第十七节的问题要用户定。

本文定“规则怎么写、什么意思”。每一项都先找成熟的范式对齐；不对齐的地方写理由，并给正式定义。[plan-rewrite-scope.md](plan-rewrite-scope.md)（下称“范围计划”）的设计并进本文，改动的地方在 9.6 节列出。

## 一、结论

1. **一句话：**结构照 Gateway API 的“匹配 + 有序动作”，执行顺序照 Clash 的“有序表”，条件继续用 expr-lang/expr，路径改成 RFC 9535 JSONPath 的子集，请求体操作照 JSON Patch 的动词，头和地址照 Gateway API 的 set/add/remove。
2. **规则还是一种写法**：`name`、`stage`、`match`、`when`、`do`、`tests`。新加的只有 `match` 一个字段；它就是范围计划里的 `scope`，改了名（理由见 6.2）。
3. **操作改名，不加新能力。**例子：`json.del` 改叫 `json.remove`，`json.replace` 改叫 `json.rewrite`，3 个头操作合成一个 `header: {set, add, remove, rewrite}`。改名理由：同一个动词在 JSON Patch、Gateway API 里已经有固定意思，我们照用（第八节）。
4. **路径写法只改过滤条件那一小段。**例子：`content[?type=="text"]` 改写成 `content[?@.type=="text"]`；`[?text=~"^x"]` 改写成 `[?search(@.text, "^x")]`。其余写法（`messages[*].role`、`header.Originator`、`#0`）不变（第七节）。
5. **正式定义 3 份：**规则文件的 JSON Schema（附录 A，能直接存成 `docs/rule.schema.json` 给编辑器用）、路径的 EBNF（附录 B）、条件里能用的变量和函数（附录 C）。
6. **迁移不留旧路。**仓库里约 100 条规则（YAML 文件约 25 条，Go 测试里约 75 条），用一个一次性的转换程序改，改完删掉程序（12.3 节）。
7. **分批：**本文新加 4 批（约 2200 行，含测试），排在范围计划的 7 批前面并合并成 10 批，共约 6000 行（第十五节）。

## 二、词表

kernel.md 第二节、host.md 第二节、范围计划第二节的词照用。本文改了或新加的词：

| 叫法 | 意思 | 例子 |
|---|---|---|
| 匹配（`match`） | 规则上的声明式条件：按几个事实的值挑请求。范围计划叫 `scope`，本文改叫 `match` | `match: {account: cx02}` |
| 匹配键 | `match` 里能写的键，每个对应一个事实；宿主在代码里登记 | `entry`、`model`、`upstream`、`key`、`account` |
| 层 | 按 `match` 里最窄的键给规则分的先后，范围计划叫“范围层” | 写了 `account` 的规则在账号层 |
| 条件（`when`） | 规则上的表达式条件，读报文和事实 | `resp.status == 429` |
| 操作（op） | `do` 里的一项 | `json.remove: [metadata]` |
| 内核操作 | 内核注册的操作，每个阶段都能用 | `json.set`、`header` |
| 宿主操作 | 宿主注册的操作，只在登记的阶段能用 | `cooldown`、`tool.rename` |
| 规则来源 | 规则从哪来：配置目录的文件，或数据库 | `rules/10-inbound.yaml`、数据库表 `rules` |
| 参照范式 | 本文对齐的外部规范或产品 | Gateway API、Clash、RFC 6902 |

本文不用的词：`scope`（改叫 `match`）、“范围层”（改叫“层”）。

## 三、要解决的问题

1. **规则写法是我们自己定的，没对照过成熟范式。**用户要求找成熟范式对齐，或者自己定但定义清楚。
2. **同一个动词在不同地方意思不一样。**例子：
   - `json.replace` 是“按正则改文字”，JSON Patch 的 `replace` 是“换掉整个值”。
   - `block.replace` 有两种写法，一种整块换，一种块内按正则改。
   - 删除有 `json.del`、`header.del`、`block.delete` 三种叫法。
3. **头有两种改法。**`header.set` 能改头，`json.set: {path: header.X}` 也能改头（kernel.md 4.5 约定 2）。一个意思两种写法。
4. **classify 的 `match` 是正则**（kernel.md 6.3），范围计划又要加声明式匹配。同一个词两个意思。
5. **没有正式定义。**路径语法只有表格，没有文法；规则文件没有 schema，编辑器不能补全、不能提示。
6. **范围计划的 4 种专用请求头配置要改写成规则**（范围计划第六节），改写后的规则要照本文的写法。

## 四、参照范式

“核实”一列：**是**表示本次读过官方页面；**否**表示凭记忆写的，没核实，动手前要再查。

| # | 范式 | 是什么 | 本文拿什么 | 本文不拿什么 | 出处 | 核实 |
|---|---|---|---|---|---|---|
| 1 | Kubernetes Gateway API HTTPRoute | k8s 的 HTTP 路由标准。一条规则有 `matches`（路径、头、查询参数、方法）、`filters`（改头、改地址、重定向、镜像、扩展）、`backendRefs` | ① 匹配和动作分开写；② 头的 `set`/`add`/`remove` 三个动词和意思；③ `URLRewrite` 的 `hostname`、`path`；④ “越具体越优先”；⑤ 一致性分级（Core、Extended、实现自定） | `matches` 写成列表表示“或”（理由见 6.2）；`backendRefs`（选上游是宿主的事，不在规则里） | https://github.com/kubernetes-sigs/gateway-api/blob/main/apis/v1/httproute_types.go | 是 |
| 2 | Clash / Mihomo | 代理软件的分流规则。`TYPE,值,目标` 一行一条；从上往下，第一条命中的生效；`AND`/`OR`/`NOT` 组合；`rule-providers` 把规则集放在别的文件或网址 | ① 有序表；② `error` 阶段第一条命中生效；③ 规则来源（文件、内联）的想法 | 一行写法（我们一条规则有几个操作和样例）；网址来源（不编需求） | https://wiki.metacubex.one/en/config/rules/ 、https://wiki.metacubex.one/en/config/rule-providers/ | 是 |
| 3 | Surge 的 Header Rewrite | 按地址正则改头：`http-request ^url header-add/header-del/header-replace/header-replace-regex 名 值`；HTTPS 要先开 MitM | ① `header-replace-regex`（头值按正则改）对应 `header.rewrite`；② 头不存在时 `replace` 什么也不做 | 按 URL 正则挑请求（我们按阶段和事实挑） | https://manual.nssurge.com/http/header-rewrite.html | 是 |
| 3b | Surge Body Rewrite、URL Rewrite；Quantumult X、Loon 的 rewrite | 请求体、回复体按正则或 jq 改；地址按正则改写或拒绝（`reject`）；`script-request-body` 跑脚本 | ① 文字替换用正则；② `reject` 这个词；③ 声明式写不出时用脚本 | jq（我们用路径 + 操作） | https://manual.nssurge.com/http/body-rewrite.html 、https://manual.nssurge.com/http/url-rewrite.html 、https://github.com/crossutility/Quantumult-X/blob/master/sample.conf | 否（Surge 页面换过地址，本次没打开；QX、Loon 只看过 sample） |
| 4 | JSON Pointer（RFC 6901） | 一个位置的写法：`/messages/0/content` | 只用来对照：我们的路径能挑多处，Pointer 只能指一处 | 写法本身（不能写通配和过滤） | https://www.rfc-editor.org/rfc/rfc6901 | 否（老规范，内容熟悉） |
| 4b | JSON Patch（RFC 6902） | 一组有序的修改：`add`、`remove`、`replace`、`move`、`copy`、`test`；按顺序做，任何一步出错整个补丁不生效 | ① 动词 `add`、`remove`、`move`、`copy`；② “一组操作全做或全不做”（我们已经是）；③ `move` 的 `from` 不能是 `to` 的前缀 | 位置不存在时报错（我们挑空不算错，理由见 8.2）；`test` 操作（我们用 `when`） | https://www.rfc-editor.org/rfc/rfc6902 | 是 |
| 4c | JSONPath（RFC 9535） | 挑一组 JSON 节点的写法：`$.store.book[?@.price < 10].title`；挑不到不算错，得空集 | 路径的 JSON 部分照它的子集：段的写法、过滤条件的写法、`match()`/`search()` 函数 | `..`（任意深度）、切片 `[1:3]`、并列 `[a,b]`（没人用）；I-Regexp（我们用 RE2，理由见 7.3） | https://www.rfc-editor.org/rfc/rfc9535 | 是 |
| 4d | JSON Merge Patch（RFC 7396） | 用一个对象表示修改：值为 `null` 表示删 | 只用来对照 | 整个写法（`json.set` 写对象值已经够用，加了就有两种写法） | https://www.rfc-editor.org/rfc/rfc7396 | 否 |
| 5 | expr-lang/expr | Go 的表达式库，我们现在用的 | 继续用（6.3） | | https://expr-lang.org/docs/configuration 、https://pkg.go.dev/github.com/expr-lang/expr | 是（选项名）；默认上限的具体数没核实 |
| 5b | CEL（cel-go） | Google 的表达式语言；k8s 的 CRD 校验、ValidatingAdmissionPolicy、Envoy 的 RBAC 在用；没有循环，一定结束；能事先估算代价，运行时有代价上限 | 作为备选比较（6.3） | | https://github.com/google/cel-spec/blob/master/doc/langdef.md 、https://kubernetes.io/docs/reference/using-api/cel/ | 是（语言定义）；k8s 的代价上限数字没核实 |
| 6 | Envoy | 代理。`header_mutation` 过滤器改请求头、回复头、查询参数；`retry_policy` 按回复头 `Retry-After` 等退避；Lua、WASM 过滤器 | ① 查询参数的增删改；② 按回复头算等待时间（对应 `retry_same.wait_header`、`cooldown.until`）；③ 每条路由、每层都能配改头，“越具体的越后做、越后做的说了算”（`most_specific_header_mutations_wins`） | Lua（我们用 JS） | https://www.envoyproxy.io/docs/envoy/latest/configuration/http/http_filters/header_mutation_filter ；retry：https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/route/v3/route_components.proto | header_mutation 是；retry 的字段名没核实 |
| 6b | nginx | `rewrite 正则 替换 标志`；`map $变量 $新变量 { 值 结果; ~正则 结果; }` | `map` 的想法：模型名映射写成表达式里的字面量表（例 2 的备注） | 不加 `map` 操作 | https://nginx.org/en/docs/http/ngx_http_rewrite_module.html 、https://nginx.org/en/docs/http/ngx_http_map_module.html | 否 |
| 6c | mitmproxy | 抓包改包工具。`modify_headers`（`/过滤/名/值`，值为空表示删）、`modify_body`（按正则改体）、`map_remote`（按正则改地址）；脚本的 `flow` 对象 | ① JS 插件的 `flow` 对象（已经照它，kernel.md 4.6）；② 改头“已有就覆盖” | 一行写法；“值为空表示删”（我们用 `remove`，一个意思一种写法） | https://docs.mitmproxy.org/stable/overview/features/ | 是 |
| 7 | OPA 的策略测试 | Rego 规则旁边写 `test_` 开头的测试，`with input as {...}` 换输入 | 测试和规则写在一起、加载时跑 | 单独的测试语言 | https://www.openpolicyagent.org/docs/policy-testing | 否 |
| 7b | Gateway API 一致性测试 | 每个特性一组“发这个请求 → 期望这个回复” | 样例的形状：输入报文 → 期望 | 测试套件本身（Go 代码，测实现） | https://gateway-api.sigs.k8s.io/concepts/conformance/ | 否 |

## 五、规则的整体结构

### 5.1 字段

**先说结论：**字段照 Gateway API 的“匹配 + 有序动作”分开写：`match`（声明式）和 `when`（表达式）决定命不命中，`do` 是有序的操作。

| 字段 | 必填 | 写法 | 意思 | 对应 Gateway API |
|---|---|---|---|---|
| `name` | 是 | 字母、数字开头，可含 `.`、`_`、`-`，最长 128 个字符 | 唯一名字；文件和数据库之间也唯一 | `HTTPRouteRule.name` |
| `stage` | 是 | 阶段名，或阶段名列表 | 在哪几个阶段跑 | 无（Gateway API 只有一个时机） |
| `match` | 否 | `{匹配键: 值或值列表}` | 按事实挑请求；不写就是全部 | `matches` |
| `when` | 否 | 表达式，结果是布尔 | 读报文和事实的条件；不写就是真 | 无（CEL 只用在校验） |
| `do` | 是 | 操作列表，至少 1 项 | 按顺序做 | `filters` |
| `tests` | 否 | 样例列表 | 加载时跑，不过整份配置不生效 | 一致性测试 |

规则命中 = `match` 满足 **并且** `when` 为真。

例子：

```yaml
rules:
  - name: codex.originator
    stage: outbound
    match: {upstream: codex}
    do:
      - header: {set: {Originator: codex_cli_rs}}
      - json.remove: [metadata]
```

### 5.2 执行语义

**先说结论：**一个阶段里的规则先按层排、同一层按书写顺序排。改报文的阶段全部执行；`error` 阶段第一条命中的说了算。两种都是“窄的说了算”。

1. **排序。**层从宽到窄：全局 → 入口 → 模型 → 上游 → 组 → 用户 → key → 账号（9.2 节；组从管理网页第二版的第 2 批起才有）。同一层：先文件规则（文件按路径排，文件里按书写顺序），再数据库规则（按规则名排）。
2. **全部执行的阶段**（除 `error` 外的 7 个，含新阶段 `models`）：从宽到窄跑，每条命中的规则都做。窄的后做，后做的盖掉先做的。
   - 例子：上游层规则把 `User-Agent` 设成 A，账号层规则设成 B。cx02 的请求发出的是 B。
   - 对照：Envoy 的 `most_specific_header_mutations_wins: true` 也是“越具体越后做”。Gateway API 只挑一条最具体的规则，我们全做，理由是改报文要能叠加（全局删计费头 + 账号层加一个头）。
3. **`error` 阶段**：从窄到宽找，第一条命中且成功的规则给出决定，后面不再看。
   - 例子：全局有 `codex.429-transient`（同号重试），账号层有一条“cx03 遇到 429 直接换号”。cx03 的 429 命中账号层那条，换号；别的号照旧重试。
   - 对照：Clash 从上往下第一条命中生效。我们多了“先按层排”，同一层里就是 Clash 的语义。
   - 没有规则命中：按 `return` 处理（host.md 5.5 第 1 条，不变）。
4. **一条规则全做或全不做。**操作在报文副本上做，全成功才换回（kernel.md 6.2 第 2 条，不变）。对照：JSON Patch “任何一步出错整个补丁不生效”。
5. **出错的规则跳过**，记进 `Result.Errors`，接着下一条（不变）。`error` 阶段里出错的规则不算命中，接着找下一条。
6. **一条规则里写了几个决定操作**：按 `return` > `retry_same` > `switch_account` 取一个；`cooldown` 能和它们同时有（host.md，不变）。
7. **`stage` 写列表**：同一条规则在每个阶段各跑一次，互不影响。例子：`stage: [outbound, models]`。

### 5.3 规则来源和复用

**先说结论：**照 Clash 的 `rule-providers`，规则可以来自几个来源；但只有两种来源：配置目录的文件和数据库。不做网址来源。

| Clash 的来源 | rosetta | 说明 |
|---|---|---|
| `type: file` | `rosetta.yaml` 的 `rules: [rules/*.yaml]`（已有） | 几条通配挑中同一个文件只读一次（不变） |
| `type: inline`（`payload` 写在主配置里） | 数据库表 `rules`，一行一条规则 | 写法和文件里的一条完全一样（范围计划 4.7） |
| `type: http`（定时下载） | 不做 | 没有需求；规则能改报文、能读令牌以外的一切，从网址拉规则等于从网址拉代码 |
| `RULE-SET,名字,目标`（在规则里引用一个规则集） | 不做 | 我们没有“目标”这个概念；一组规则放一个文件就是一个规则集 |

复用的 3 种办法，都不加新概念：

1. 同一条规则用在几个阶段：`stage` 写列表。
2. 同一条规则用在几个账号、几个 key：`match` 的值写列表。例子：`match: {key: [ann-laptop, ann-desk]}`。
3. 同一段复杂逻辑几处用：写成 JS 脚本，几条规则引用同一个文件，用 `args` 传参（已有）。

### 5.4 数据库规则和文件规则的统一

1. **同一个 schema。**数据库的一行存一条规则的 YAML 原文，就是附录 A 里的 `rule`。导出就是文件（范围计划 4.7）。
2. **同一个编译器、同一份快照、同一套样例。**保存前整份编一遍，样例不过就不保存（范围计划 4.8）。
3. **数据库规则受限**（范围计划第七节，不变）：
   - 不能写受保护的头（各执行器的固定头 + 令牌类的头），读到的是 `***`。
   - 不能改 `url.host`、`url.scheme`。
   - 不能定义分类规则；不能上传 JS，只能引用配置目录里已有的脚本。
   - 引用的 JS 脚本也在受限模式里跑：`flow.*.headers` 读受保护的头得到 `***`，写受保护的头、改 `url.host`、`url.scheme` 报错。屏蔽做在运行时的读写入口上，不靠编译时扫字符串。
   - `header.remove` 的通配（例如 `auth*`、`*`）能挑中受保护的头时，加载报错。
   - 路径和头名必须是字面量，加载时查。条件里不许写 `get(facts.p)` 这种运行时拼出的路径。
4. **限制用一致性分级的想法表达**（照 Gateway API 的 Core、Extended）。每个操作登记时带一个“谁能用”的标记，加载时查：

| 级别 | 意思 | 操作 |
|---|---|---|
| 核心 | 每个阶段、两种来源都能用 | `json.*`、`header`（受保护的头除外）、`block.*`、`each`、`if` |
| 宿主 | 只在宿主登记的阶段能用 | `tool.rename`、`reject`、`cooldown`、`switch_account`、`retry_same`、`return` |
| 只限文件 | 数据库规则不能用，或只能部分用 | `url` 的 `host`、`scheme`；`script` 引用新文件 |

## 六、匹配和条件

### 6.1 分工

**先说结论：**`match` 只按事实挑请求，能建索引；`when` 管其余的一切。两个不重叠。

| | `match` | `when` |
|---|---|---|
| 读什么 | 只读事实里登记过的匹配键 | 报文的任何部分、全部事实 |
| 写法 | 键 = 值；列表表示任一个；`model` 能用通配 | expr 表达式 |
| 加载时查什么 | 键在这个阶段有没有（例子：`account` 写在 `request` 阶段报错） | 变量名、函数名、字面量路径 |
| 运行时 | 每次尝试按事实查一次表，挑出这次要跑的规则（执行表，范围计划 4.6） | 每条挑出的规则求一次 |
| 例子 | `match: {upstream: codex, account: cx02}` | `when: 'resp.status == 429'` |

**一个意思一种写法：**`when` 的顶层用 `&&` 连着的一项是 `facts.<匹配键> == "字面量"` 时，加载报错，提示改写成 `match`（范围计划第十一节第 8 问的推荐，本文照用）。例子：`when: 'facts.upstream == "codex" && resp.status == 429'` 报“`facts.upstream == "codex"` 写成 `match: {upstream: codex}`”。

### 6.2 `match` 的正式定义，和 Gateway API 的不同

匹配键（宿主在代码里登记，内核不认识它们的意思）：

| 键 | 对应事实 | 最早在哪个阶段有 | 值的写法 | 层 |
|---|---|---|---|---|
| `entry` | `facts.entry` | ① `inbound` | 精确值 | 1 入口 |
| `model` | `facts.model`（① 改过以后、发给上游的模型名） | ② `request` | 通配：`*` 配任意多个字，`?` 配一个字 | 2 模型 |
| `upstream` | `facts.upstream` | ② `request`；`models` 阶段也有 | 精确值 | 3 上游 |
| `group` | `facts.group`（挑号实际用的账号组，plan-web-v2.md 6.2） | ① `inbound` | 精确值 | 4 组 |
| `user` | `facts.user`（key 的主人） | ① `inbound` | 精确值 | 5 用户 |
| `key` | `facts.key` | ① `inbound` | 精确值 | 6 key |
| `account` | `facts.account` | ③ `upstream`；`models` 阶段也有 | 精确值 | 7 账号 |

`user` 和用户、key 一起做（`match` 那一批就登记）。`group` 和账号组一起做（管理网页第二版第 2 批）；那之前写 `group` 加载报错“还没有组”。层号先把组的位置留出来，以后加组不改别的层号。

语义：

1. 几个键都要满足（与）；一个键的值是列表时，等于其中任一个（或）。
2. 事实不存在时不满足。例子：`match: {account: cx02}` 在没有账号的请求上不命中。
3. 值区分大小写。
4. 一条规则的层 = 它写的键里层号最大的那个。不写 `match` 是 0 全局层。

为什么改名叫 `match`，不叫 `scope`：

1. Gateway API 叫 `matches`，Clash 叫 rules（每条是一个匹配），mitmproxy 叫 flow filter，Envoy 叫 `match`。没有一家叫 scope。
2. 它的用法就是“挑请求”，和 Gateway API 的 `matches` 一样，只是挑的依据是事实，不是头和路径。

为什么不照 Gateway API 把 `matches` 写成列表（列表里任一个满足就算）：

1. 一条规则要落在一个层里（5.2）。`[{account: cx02}, {upstream: codex}]` 这条规则算账号层还是上游层，说不清。
2. 要“或”，写两条规则，或者在 `when` 里写。例子见 5.3 第 2 条（同一个键的列表已经够用）。

为什么 `match` 不放报文的部分（状态码、路径、头）：

1. 放了就和 `when` 重叠：`match: {status: 429}` 和 `when: 'resp.status == 429'` 一个意思两种写法。
2. 报文的部分不能先建索引，放进 `match` 也换不来性能。

classify 里的 `match`（正则）改名叫 `pattern`。理由：一个词一个意思；`pattern` 在 `json.rewrite`、`split` 里已经是“RE2 正则”。

### 6.3 条件语言：expr 还是 CEL

**先说结论：**推荐继续用 expr-lang/expr，并把能用的变量和函数写成清单（附录 C）。CEL 是更“标准”的选择，但换过去的代价大、好处我们用不上多少。要用户定（第十七节第 1 问）。

| 比较项 | expr-lang/expr（现在） | CEL（cel-go） |
|---|---|---|
| 写法 | 像 Go、JS：`a ?? "x"`、`s contains "x"`、`s matches "re"`、`x in [..]` | 像 C：`s.contains("x")`、`s.matches("re")`、`x in [..]`；没有 `??`，用可选类型 `?.`、`.orValue()` |
| 例子：error 规则 | `resp.status == 429 && (get("error.message") ?? "") contains "capacity"` | `resp.status == 429 && get("error.message").orValue("").contains("capacity")`（推断：要把 `get` 定义成返回可选值） |
| 类型检查 | 有：按 Go 结构体查变量名和函数签名；`facts` 是 `map[string]any`，不查 | 有：要先声明每个变量的类型；`dyn` 不查 |
| 能不能保证结束 | 能：没有循环语句；`all`、`filter`、`map` 只遍历已有的数组 | 能：语言定义写明“CEL 程序不会无限循环”；只有宏能遍历 |
| 代价上限 | 编译时：`MaxNodes` 限表达式大小（v1.17.8 默认 `conf.DefaultMaxNodes` = 10000 个节点，`conf/config.go` 第 18 行；我们设 2000）。运行时：内存预算默认 `conf.DefaultMemoryBudget` = 1000000（同文件第 15 行），没有按步数的上限 | 编译时：能估算最坏代价（`EstimateCost`）。运行时：`CostLimit` 按步数打断。k8s 每条表达式都设了上限（具体数没核实） |
| `&&`、`||` 遇到出错 | 从左到右短路 | 两边可交换：一边已经决定结果，另一边的错误丢掉 |
| 谁在用 | Argo、CrowdSec 等（没核实，看 README 写的） | k8s（CRD 校验、ValidatingAdmissionPolicy、MutatingAdmissionPolicy）、Envoy、Gateway API 的 CRD 校验、Istio |
| 我们的实测 | 只读 `facts` 0.77 微秒，读请求头 1.0 微秒（kernel.md 第九节） | 没测；推断同一个数量级 |
| 换过去要改什么 | 不用改 | `internal/expr` 重写（766 行；表达式分析、`it` 的按需转换、模板 `${…}` 都靠 expr 的语法树）；所有 `when` 和模板改写；估计 1200 行 |

推荐 expr 的理由：

1. **CEL 最大的好处是代价上限，我们的风险小。**规则里没有用户自定的循环；遍历只发生在报文已有的数组上，耗时和报文大小成正比。文件规则是管理员写的；数据库规则另有限制（5.4）。
2. **简单表达式两种写法几乎一样。**`resp.status == 429 && get("error.code") == "x"` 两边都能直接用。差别在 `??`、`contains` 这些小地方，换了反而要用户重学。
3. **换的代价大**：约 1200 行，还要重新调性能（kernel.md 第九节的 0.77 微秒是调过的）。

不推荐的写法（两种都不要）：自己发明条件语言；在 `match` 里放 `regex`、`glob`、`not` 这类小语法（`~/gateway-design/alt-rules.md` 4.3 那种）。理由：和 `when` 重叠。

expr 收紧的两处（第 4 批已做，`internal/expr/expr.go` 的 `maxNodes`、`disabled`）：

1. 关掉 `now()`、`date()`、`duration()`、`timezone()`：结果和时间有关，样例跑不稳。要时间的用宿主操作（`cooldown` 自己算）。`timezone()` 只给 `date()` 用，一起关。
2. 每条 `when` 和模板都设 `MaxNodes` = 2000 个节点（expr 默认 10000）。理由：数据库规则是网页写的，防一条超长表达式。

## 七、定位写法

### 7.1 结论和理由

**先说结论：**路径分 3 部分：报文前缀、HTTP 部分、JSON 部分。JSON 部分改成 RFC 9535 JSONPath 的子集，另加 3 处扩展。HTTP 部分和报文前缀是我们自己的，用 EBNF 定义（附录 B）。

为什么 JSON 部分对齐 RFC 9535：

1. 现在的写法本来就是 JSONPath 的样子（`.key`、`[0]`、`[*]`、`["k"]`），只差过滤条件。改了以后，会 JSONPath 的人（kubectl、Postman、各语言的 JSONPath 库）直接能读。
2. RFC 9535 的过滤条件更全：能写 `&&`、`||`、`!`、`<`、`>`。现在只有 4 种，要组合只能写两条规则。
3. RFC 9535 的“挑不到不算错，得空集”和我们的“挑空不算出错”（kernel.md 4.2 第 1 条）一样。

为什么不用 JSON Pointer（RFC 6901）：它只能指一处，写不了 `messages[*]`、过滤。我们的规则大多要挑多处。

### 7.2 现有写法怎么映射

| 现在 | 新写法 | 变没变 | 说明 |
|---|---|---|---|
| `model`、`metadata.user_id` | 同左 | 没变 | 省略 `$` 是扩展 1 |
| `$.header`、`["anthropic-beta"]`、`['a.b']` | 同左 | 没变 | RFC 写法 |
| `messages[0]`、`messages[-1]` | 同左 | 没变 | RFC 写法 |
| `messages[*]`、`.*` | 同左 | 没变 | RFC 写法 |
| `[?type=="text"]` | `[?@.type=="text"]` | 改 | RFC 要写 `@` |
| `[?a!="v"]` | `[?@.a!="v"]` | 改 | 不存在时为真，和 RFC 一样 |
| `[?a=~"re"]` | `[?search(@.a, "re")]` | 改 | RFC 的 `search()` 是“有一段匹配”，和现在 Go 的 `MatchString` 一样 |
| `[?a]` | `[?@.a]` | 改 | RFC 的存在测试 |
| `[?@=="x"]` | 同左 | 没变 | |
| `[?name==Bash]`（不带引号的字面量） | `[?@.name=="Bash"]` | 改 | RFC 字面量必须带引号 |
| `messages[?role=="user"]#0` | `messages[?@.role=="user"]#0` | 只改过滤 | `#N` 是扩展 2 |
| `@.content`（each 里） | 同左 | 没变 | `@` 用在过滤以外是扩展 3 |
| `$ref`、`@type`（以 `$`、`@` 开头的键） | `['$ref']`、`['@type']` | 改 | RFC 的简写键不能以 `$`、`@` 开头；去掉现在的特殊规则，少一条例外 |
| `x-api-key`（键里有 `-`） | 同左 | 没变 | RFC 简写不许 `-`；我们许（偏离 1） |
| `header.Originator`、`url.query.beta`、`status`、`event.name` | 同左 | 没变 | HTTP 部分 |
| `req.`、`resp.`、`event.data` | 同左 | 没变 | 报文前缀 |
| 无 | `origin.model`、`origin.header.X` | 新 | 原件，只读（范围计划 4.3） |
| 无 | `[?@.kind=="function" && search(@.name, "^mcp__")]` | 新 | 组合条件 |
| 无 | `[?length(@.text) > 1000]` | 新 | RFC 的 `length()` |
| 挑块 `system/**/dual-use` | 同左 | 没变 | 不是路径，是块名的通配；对照 gitignore、doublestar 的 `**` |

### 7.3 和 RFC 9535 的偏离（全部列出）

| # | 偏离 | 理由 |
|---|---|---|
| 扩展 1 | 开头的 `$` 可以省 | 现有规则全省了；`model` 比 `$.model` 好读。省了以后第一段是保留字时按 HTTP 部分解释，要指 JSON 里同名的键就写 `$.` |
| 扩展 2 | `#N`：在“到这一段为止挑中的全部节点”里取第 N 个，从 0 数，负数从末尾数 | RFC 没有“挑中的这一组里取第一个”。`[0]` 作用在每个节点上，意思不同（kernel.md 第五节） |
| 扩展 3 | `@` 能用在过滤以外，表示 `each` 当前元素 | RFC 的 `@` 只在过滤里 |
| 偏离 1 | 简写键允许 `-` | 头名式的键很常见（`anthropic-beta`）；RFC 要写成 `['anthropic-beta']` |
| 偏离 2 | `match()`、`search()` 的正则是 RE2，不是 I-Regexp（RFC 9485） | I-Regexp 大体是 RE2 的子集；全局只用一种正则（RE2），不让用户记两种 |
| 不支持 | `..`、切片 `[a:b:c]`、并列 `[a,b]`、函数 `count()`、`value()` | 仓库里没人用（不编需求）。写了加载报错，报错写“不支持，见 rule-spec.md 7.3” |

### 7.4 读写的约定

kernel.md 4.2 的读写约定全部不变：挑空不算错；`json.set` 在最后一段是键时新建；同一层挑中多处只复制一次；重复键读最后一个。

挑中的顺序：按文档里的先后（RFC 9535 的节点列表顺序也是这样）。

## 八、操作

### 8.1 命名

**先说结论：**操作名写成“部位.动词”。动词只有 9 个，每个动词照一个参照范式的意思：

| 动词 | 意思 | 照谁 |
|---|---|---|
| `set` | 有就覆盖，没有就新建 | Gateway API `set`；JSON Patch `add` 作用在对象上时 |
| `add` | 再加一个：数组里插一个元素，头再加一行 | Gateway API `add`；JSON Patch `add` 作用在数组上时 |
| `remove` | 删 | Gateway API `remove`；JSON Patch `remove` |
| `move`、`copy` | 搬、抄 | JSON Patch |
| `rename` | 只改键名 | 自己定（JSON Patch 要写成 `move`，会把键挪到对象末尾） |
| `rewrite` | 按正则或字面文字改一个字符串的一部分 | Surge `header-replace-regex`、nginx `rewrite` |
| `replace` | 整个换掉（只给块用） | JSON Patch `replace` |
| `insert_before`、`insert_after` | 在块前、块后插文字 | 自己定（块不是 JSON 节点） |
| `keep` | 钉住，后面的块操作跳过它 | 自己定 |

### 8.2 公共约定

1. **挑空不算出错。**什么也不做，记一条“挑空了”（Miss）。理由：规则要用在形状各异的请求上；Gateway API 删一个不存在的头也什么都不做。和 JSON Patch 不同（它的 `remove` 要求位置存在）。
2. **出错整条规则不生效。**出错指：类型不对（往字符串上设键）、下标越界、新名字已有、模板求值出错、头值里有回车换行。
3. **字符串值都是模板**，能写 `${…}`（kernel.md 4.3，不变）。整段就是一个 `${…}` 时保留类型。
4. **模板结果是 `null` 时**：`json.set` 设成 JSON 的 `null`；`header.set`、`header.add`、`url` 的各项**跳过这一项**并记 Miss。理由：`${get("origin.header.X")}` 在原件没有这个头时不该发一个空头（这就是 `pass_headers` 的意思）。
5. **`json.*` 只写 JSON 部分**（请求体、回复体、`event.data`）。头用 `header`，地址用 `url`，方法用 `method`。`json.copy` 的 `from` 能读任何路径（含头、`origin.`）。理由：一个意思一种写法（第三节第 3 条）。
6. **`origin.` 只读。**写它加载就报错。
7. **配置错在加载时报**，带“文件:行 规则名 第几个操作”（不变）。

### 8.3 内核操作

#### JSON

| 操作 | 写法 | 挑不到 | 挑中几处 | 类型不对 |
|---|---|---|---|---|
| `json.set` | `{path, value, if_missing}` | 最后一段是键：新建，中间缺的对象一并新建；最后一段是下标、通配、过滤：Miss | 每处都设 | 父节点不是对象：出错；报文体不是 JSON：出错 |
| `json.add` | `{path, value, index}`；`path` 指数组；`index` 不写或 `-1` 追加，`-2` 是倒数第一个前面 | Miss | 每个数组都插 | 挑中的不是数组：出错；下标越界：出错 |
| `json.remove` | 路径，或路径列表 | Miss；报文体不是 JSON 也是 Miss | 全删 | 无 |
| `json.move` | `{from, to}` | `from` 挑空：Miss | `from` 挑中多处：出错（不知道搬哪个） | `to` 一处也写不上：出错；`from` 是 `to` 的前缀（照 RFC 6902）：出错 |
| `json.copy` | `{from, to}`；`from` 能是任何路径 | 同上 | 同上 | `to` 写不上：出错 |
| `json.rename` | `{path, to}` | Miss | 每处都改 | 最后一段不是键：加载报错；新名字已有：出错 |
| `json.rewrite` | `{path, pattern 或 text, with}` | Miss；挑中的都不是字符串也是 Miss | 每个字符串都改，每个字符串里全部出现处都换 | 不是字符串的跳过 |

`json.rewrite` 的 `with`：`pattern` 时 `$1`、`$name` 是分组，`$$` 是字面的 `$`；`text` 时原样。模板算出的文字里的 `$` 原样出现，不当分组（kernel.md 4.5 约定 1，不变）。一项只写一个替换；要换几处就写几项（现在的 `replace: [...]` 列表拆开）。

#### 头、地址、方法

`header`（照 Gateway API 的 HTTPHeaderFilter，加 Surge 的按正则改）：

```yaml
- header:
    remove: [x-stainless-*]                       # 名字或通配，不分大小写
    rewrite: {Anthropic-Beta: {pattern: '(^|,)\s*oauth-[0-9-]+', with: ''}}
    set: {Originator: codex-tui}                  # 有就覆盖成这一个值，没有就新建
    add: {Via: rosetta}                           # 已有同名的也再加一行
```

1. **固定先后：**`remove` → `rewrite` → `set` → `add`。所以“整套换掉”写 `remove` 加 `set` 就行（例 4）。Gateway API 没写三者的先后（推断），我们定死。
2. 回复阶段改回复头，请求阶段改请求头（不变）。
3. `set` 把同名的几个值换成一个；`remove` 删全部；`rewrite` 对每个值分别改；头不存在时 `rewrite` 是 Miss（照 Surge）。
4. `add` 加一行新的头，不和已有的值用逗号拼。Gateway API 的例子是拼成 `foo,bar`；按 RFC 9110，列表型的头两种写法等价。我们照现在的做法加一行，字节和客户端的写法一致。
5. 值里有回车、换行：出错（不变）。
6. 一项里四个键至少写一个；`set` 和 `add` 里同一个名字都写：加载报错。

`url`（照 Gateway API 的 URLRewrite；查询参数照 Envoy 的 query 增删改）：

```yaml
- url: {scheme: https, host: up.example.com, path: /v1/responses, query: {remove: [beta], set: {k: "1"}, add: {tag: a}}}
```

1. `scheme`、`host`、`path` 整个换掉。Gateway API 的 `ReplacePrefixMatch`（换路径前缀）不做：没有需求。
2. `query.set` 换掉第一个、删掉其余的同名参数，没有就追加在末尾；`query.add` 追加；`query.remove` 删全部同名的。其余参数的次序不变（kernel.md 4.2 第 10 条，不变）。先后：`remove` → `set` → `add`。
3. 现在 `url.set` 的 `url`（整个地址一次换掉）删掉：仓库里没人用（推断，迁移时 grep 核实）。

`method`：`{method: POST}`。值必须是大写字母。

#### 块

| 操作 | 写法 | 说明 |
|---|---|---|
| `block.remove` | 挑块写法，或列表 | 原 `block.delete` |
| `block.replace` | `{blocks, value}` | 整块换成新文字（JSON Patch `replace` 的意思） |
| `block.rewrite` | `{blocks, pattern 或 text, with}` | 原 `block.replace` 的块内替换写法 |
| `block.insert_before`、`block.insert_after` | `{blocks, value}` | 不变 |
| `block.keep` | 挑块写法，或列表 | 不变 |

块的编辑约定（kernel.md 4.4）全部不变。挑块写法挑不中任何块时 Miss；加载时查分类规则产生不了这个名字就报错（不变）。

#### 组合和脚本

| 操作 | 写法 | 变化 |
|---|---|---|
| `each` | `{path, do}` | 不变 |
| `if` | `{when, then, else}` | 不变 |
| `seq` | 删掉 | `do` 本来就是按顺序；只有 `ops_test.go` 第 214 行在用 |
| `script` | 文件名，或 `{file, timeout, args}` | 不变；`flow` 对象加只读的 `flow.origin`（同 `flow.request` 的读法） |

### 8.4 宿主操作

| 操作 | 写法 | 阶段 | 意思 | 来源 |
|---|---|---|---|---|
| `tool.rename` | `{from, to}` | `request`、`upstream` | 工具改名：改工具表、历史里的调用名、`tool_choice`，并往还原表 `tool_names` 写 `to → from`；回复里格式包按表换回原名 | 范围计划 4.9 |
| `reject` | `{status, message}` | `inbound`、`request`、`upstream` | 不发给上游，直接回客户端这个错误 | 范围计划 4.9；照 Clash、Surge 的 `REJECT` |
| `cooldown` | `{reason, until, seconds, for, min, max, backoff, scope}` | `error` | 冷却这个账号；`scope: model` 时只冷却这个号的这个模型 | host.md 5.4；`backoff`、`scope` 是 plan-features.md 6.9 加的（见下） |
| `rebind` | `true` 或 `false` | `error` | 会话绑定跟不跟着换到新号，盖过 `routing.rebind_on` 的默认判断 | plan-features.md 5.8 |
| `switch_account` | `true` | `error` | 换号 | 不变 |
| `retry_same` | `{times, wait, wait_header, refresh, fixes}` | `error` | 同号再试 | 不变；`wait_header` 对照 Envoy 按 `Retry-After` 退避 |
| `return` | `true` | `error` | 把错误回给客户端 | 不变 |

宿主操作写在不该在的阶段：加载报错。例子：`reject` 写在 `outbound` 报“`reject` 只能用在 inbound、request、upstream”。

`cooldown` 新加的两个写法（plan-features.md 6.9）：

| 写法 | 意思 | 例子 |
|---|---|---|
| `backoff: {base, max}` | 没有别的时刻可用时，按“同一个号连续冷却的次数”退避：base × 2^次数，不超过 max。次数存在冷却表 | 第 1 次 1 秒，第 2 次 2 秒……最多 30 分钟 |
| `scope: model` | 只冷却这个号的这个模型（`facts.model`）。不写就是整个号 | cx01 对 `gpt-6.2-sol` 回 404，cx01 发别的模型照常 |

冷却原因 `reason` 只能写宿主认识的几个：`window_exhausted`、`rate_limited`、`auth`、`capacity`、`manual`，加上 plan-features.md 6.9 新加的 `model_missing`。写别的加载报错。

### 8.5 不加的操作

| 不加 | 理由 |
|---|---|
| `json.patch`（直接写一份 RFC 6902 补丁） | 和 `json.*` 重复；JSON Pointer 写不了通配 |
| `json.merge`（RFC 7396） | `json.set` 设对象值已经够用 |
| `json.test`（RFC 6902 的 `test`） | 条件写在 `when`、`if` 里 |
| `map`（nginx 式映射表） | 表达式里写字面量表就行：`'${ {"claude-opus-4-5": "gpt-6.1-sol"}[get("model")] ?? get("model") }'` |
| `header.copy`（带通配地转原件的头） | 范围计划第十一节第 5 问：没人用通配，一个名字写一项 |
| 地址按正则改（nginx `rewrite`、mitmproxy `map_remote`） | 没有需求 |

## 九、范围：并入范围计划

### 9.1 范围就是一种声明式匹配

范围计划的 `scope` 就是本文的 `match`，语义不变：键 = 值，列表是任一个，几个键都要满足。改的只有名字（6.2）。

### 9.2 层

层的顺序照范围计划 4.2，再按管理网页第二版（plan-web-v2.md 6.3）加组、用户两层：0 全局 → 1 入口 → 2 模型 → 3 上游 → 4 组 → 5 用户 → 6 key → 7 账号。组是一池号共用的规矩，用户是对某个人的例外，key 是用户名下的一把，所以按这个先后。层号只在这里定义一处，网页从服务端拿，不自己写。它对应 Gateway API 的“越具体越优先”：Gateway API 按“精确路径 > 最长前缀 > 方法 > 头的个数 > 查询参数的个数”排，我们按“事实键的窄宽”排。

代价（范围计划 4.2 第 5 条，不变）：`block.keep` 写在窄层、`block.remove` 写在宽层时钉不住；`rules check` 报警告。

### 9.3 执行表

照范围计划 4.6，不变：快照编译时按 `match` 建索引；每次尝试挑一次，流事件直接用。

### 9.4 原件 `origin.`

照范围计划 4.3，不变。本文补两条：

1. 路径 EBNF 里 `origin.` 只能接请求的部分（方法、地址、头、JSON），不能接 `status`、`event`。
2. 样例里可以写 `input.origin`；不写时用 `input.request` 当原件（附录 A 的 `test`）。

### 9.5 新事实和新阶段

照范围计划 4.5，不变：`facts.version`（④ 起有），阶段 `models`（拉模型清单的请求），`stage` 能写列表。

另加 3 个事实（附录 C.2）：

1. `facts.user`、`facts.group`：① 起有，从 key 得到（6.2）。
2. `facts.direct`：这个请求走同格式直接转发（plan-features.md 3.4）。直接转发时 ② `request`、③ `upstream` 不跑。所以：
   - 一条 ② ③ 规则按它的 `match` 算，挑中的请求全部走直接转发：`rules check` 和保存前编译报错，文字是“上游 deepseek 走直接转发，② ③ 不跑；改写到 ① 或 ④”。
   - 只有一部分走直接转发（例如不写 `upstream` 的全局规则）：不报错；执行表和网页的“按范围看”把这两个阶段标成“直接转发，不跑”。

### 9.6 本文对范围计划改了什么

| 范围计划 | 本文 | 理由 |
|---|---|---|
| `scope` 字段 | 改名 `match` | 6.2 |
| 范围层 | 改名“层” | 少一个词 |
| `pass_headers` 改写成 `json.copy: {from: origin.header.X, to: header.X}` | 改写成 `header: {set: {X: '${get("origin.header.X")}'}}` | `json.*` 只写 JSON 部分（8.2 第 5 条）；模板为 `null` 时跳过（8.2 第 4 条），原件没有这个头就不发 |
| 头操作 `header.set`、`header.del` | 合成 `header: {set, remove}` | 8.3 |
| 例 6 `json.del: ['tools[?name=~"^mcp__slow_"]']` | `json.remove: 'tools[?search(@.name, "^mcp__slow_")]'` | 7.2 |
| 其余（执行表、数据库规则、受保护的头、`models` 阶段、`facts.version`、`tool.rename`、`reject`、命令、管理接口） | 不变 | |

## 十、样例测试

### 10.1 写法

**先说结论：**样例写法基本不变，对齐 OPA“测试和规则写在一起、加载时跑”和 Gateway API 一致性测试“输入 → 期望”的形状。改两处：输入能写原件；样例按自己的事实挑执行表。

```yaml
tests:
  - name: cx02 删掉这一行          # 可选
    facts: {account: cx02, upstream: codex}
    input:                          # file 和 request/response/event 二选一
      origin:   {body: {model: claude-sonnet-4-5}}   # 新：原件；不写时用 request
      request:  {method: POST, url: https://x/v1/messages, header: {A: b}, body: {...}}
      response: {status: 429, header: {...}, body: {...}}
      event:    {name: message_start, data: {...}}
    hit: true                       # 这条规则命不命中
    expect:                         # 每项一个检查
      - {path: model, equals: gpt-6.1-sol}
      - {path: metadata, absent: true}
      - {path: 'system[*].text', contains: "x"}
      - {path: 'system[*].text', not_contains: "y"}
```

### 10.2 语义

1. 样例跑的是**按样例的事实挑出的执行表**里，这条规则所在阶段的全部规则（范围计划第十节第 2 条：本来就该这样）。
2. `hit` 查这条规则命不命中。`match` 不满足也算没命中。
3. 4 种检查的意思不变（kernel.md 6.2 第 7 条）。`equals` 按值比，数字比数值（和 RFC 6902 `test` 的比法一样）。
4. 链上任何一条规则出错，样例不过（不变）。
5. 样例的事实里缺这个阶段该有的匹配键时，加载报警告，不报错。例子：`error` 阶段的样例没写 `account`。理由：现有样例很多只写了 `upstream`。

### 10.3 不加的东西

| 不加 | 理由 |
|---|---|
| 单独的测试文件（OPA 的 `_test.rego`） | 规则少；`input.file` 已经能引用大样本 |
| 查 `error` 阶段的决定（例如“冷却到 1763600000”） | 现在 `rules test` 打印出来能看；要自动查时再加 `expect: {decision: …}`（推断以后要，先不编） |
| 模拟事实之外的宿主状态 | 规则只读报文和事实 |

## 十一、对照表

| rosetta | Gateway API | Clash / Mihomo | Surge 等 | JSON Patch / JSONPath | Envoy / nginx / mitmproxy | 不一样的地方和理由 |
|---|---|---|---|---|---|---|
| 规则 | `HTTPRouteRule` | 一条 rule | 一行 rewrite | 补丁里的一组操作 | route、filter | 一条规则有几个操作和样例 |
| `stage` | 无 | 无 | `http-request`、`http-response` | 无 | 过滤器在链上的位置 | 我们有 8 个时机，Surge 只有请求、回复两个 |
| `match` | `matches` | `TYPE,值` | URL 正则 | 无 | route `match` | 只按事实；不写成“或”的列表（6.2） |
| `when` | 无（CEL 只用在校验） | `AND`/`OR`/`NOT` | 无 | 无 | Envoy 的 CEL 属性 | expr 表达式（6.3） |
| `do` | `filters` | 目标（代理组、`REJECT`） | 动作 | 操作数组 | header_mutation、Lua | 有序；全做或全不做（照 JSON Patch） |
| 全部执行的阶段 | 只挑一条最具体的 | 无 | 全部生效（推断） | 按顺序全做 | Envoy 每层都做，具体的后做 | 全做，窄的后做 |
| `error` 阶段 | 无 | 第一条命中生效 | 无 | 无 | Envoy `retry_policy` | 先按层排，再第一条命中 |
| 层 | 越具体越优先 | 写在前面的优先 | 无 | 无 | `most_specific_header_mutations_wins` | 按事实键的窄宽 |
| 规则来源 | 多个 HTTPRoute 对象 | `rule-providers` | 模块 | 无 | 无 | 只有文件和数据库，不从网址拉 |
| 路径 JSON 部分 | 无 | 无 | jq（Surge 推断） | RFC 9535 | 无 | 子集 + 3 处扩展（7.3） |
| `json.set`/`add`/`remove`/`move`/`copy` | 无 | 无 | 无 | `add`/`remove`/`move`/`copy` | 无 | 挑空不算错；能挑多处 |
| `json.rewrite`、`block.rewrite` | 无 | 无 | Body Rewrite 正则 | 无 | mitmproxy `modify_body` | 只改挑中的字符串；正则是 RE2 |
| `header: {set, add, remove}` | `RequestHeaderModifier`、`ResponseHeaderModifier` | 无 | `header-replace`/`add`/`del` | 无 | Envoy header_mutation；mitmproxy `modify_headers` | 一个操作两个方向，按阶段定；加了 `rewrite` |
| `header.rewrite` | 无 | 无 | `header-replace-regex` | 无 | 无 | |
| `url` | `URLRewrite`（`hostname`、`path`） | 无 | URL Rewrite | 无 | Envoy query 增删改；nginx `rewrite` | 不做前缀替换、不做正则 |
| `reject` | 无 | `REJECT` | `reject` | 无 | 无 | 带状态码和文字 |
| `cooldown`、`retry_same` | 无 | 无 | 无 | 无 | Envoy 按 `Retry-After` 退避 | 冷却作用在账号上，是我们特有的 |
| `script` | `ExtensionRef`（实现自定） | 无 | `script-request-body` | 无 | Envoy Lua/WASM；mitmproxy addon | JS（goja），CPU 时间上限 |
| 核心 / 宿主 / 只限文件 | Core / Extended / 实现自定 | 无 | 无 | 无 | 无 | 按“谁能用”分，不按“实现必须支持” |
| `tests` | 一致性测试 | 无 | 无 | 无 | 无 | 照 OPA：写在规则旁边，加载时跑 |

## 十二、迁移

### 12.1 写法怎么改

| 现在 | 新写法 |
|---|---|
| `json.del: X` | `json.remove: X` |
| `json.insert: {path, index, value}` | `json.add: {path, index, value}` |
| `json.replace: {path, replace: [{pattern, with}, {text, with}]}` | 拆成几项 `json.rewrite: {path, pattern, with}`、`json.rewrite: {path, text, with}` |
| `json.set`、`json.copy`、`json.move` 写到 `header.X` | `header: {set: {X: '${…}'}}`（`from` 的值写成 `${get("…")}`） |
| `header.set: {A: v, B: null}` | `header: {set: {A: v}, remove: [B]}` |
| `header.add: {…}` | `header: {add: {…}}` |
| `header.del: [...]` | `header: {remove: [...]}` |
| `url.set: {host, path, query: {a: null, b: "1"}}` | `url: {host, path, query: {remove: [a], set: {b: "1"}}}` |
| `method.set: POST` | `method: POST` |
| `block.delete` | `block.remove` |
| `block.replace: {blocks, replace: [...]}` | 拆成几项 `block.rewrite` |
| `seq: [...]` | 展开成几项 |
| 路径里的过滤 `[?a=="v"]`、`[?a=~"re"]`、`[?a]`、裸词字面量 | 见 7.2 |
| `when` 顶层的 `facts.<匹配键> == "v"` | `match: {键: v}`，`when` 里去掉这一项；剩下的为空就删 `when` |
| classify 的 `match: 正则` | `pattern: 正则` |

例子：`examples/codex/rules/90-error.yaml` 的 13 条规则，有 11 条以 `facts.upstream == "codex" &&` 开头，全部改成 `match: {upstream: codex}`。

### 12.2 内核和宿主要改哪些包

行数含测试，是估计。

| 包 | 改什么 | 估计行数 |
|---|---|---|
| `internal/path` | 过滤条件按 RFC 9535 子集重写（`&&`、`||`、`!`、6 种比较、`length`、`match`、`search`）；`origin.` 前缀；去掉 `$ref` 特殊规则；不支持的写法给清楚的报错 | 450 |
| `internal/ops` | 改名；`header`、`url`、`method` 三个操作重写；`json.rewrite`、`block.rewrite`；`json.*` 只许写 JSON 部分；模板 `null` 跳过；删 `seq`；操作登记带级别 | 600 |
| `internal/blocks` | classify 的 `match` 改 `pattern` | 30 |
| `internal/expr` | `facts.<匹配键> ==` 的检查；关掉 `now`、`date`；`MaxNodes` | 100 |
| `internal/chain` | `match` 字段、层、执行表、`stage` 列表、宿主操作的阶段检查、样例按执行表跑（范围计划第 1 批） | 700 |
| `internal/plugin/js` | `flow.origin`；`flow.get` 等走新路径 | 60 |
| `cmd/rosetta` | 命中记录标来源和层 | 80 |
| `docs/rule.schema.json` + 测试 | 附录 A 存成文件；测试查每个登记的操作名都在 schema 里、仓库里的全部规则文件都过 schema | 150（不含 schema 文件本身约 420 行） |
| 测试和样例的改写 | `ops_test.go`（93 处）、`path_test.go`（45 处）、`chain_test.go`（37 处）、`bench_test.go`（23 处）、examples、test/accept、app 的测试 | 改约 300 处，净增约 0 |

### 12.3 自动转换还是手改

**推荐：写一个一次性的转换程序，改完就删。**

1. 放在 `scripts/migrate-rules/`（一个 Go 小程序，约 350 行）。用 yaml.v3 的节点树改，保住注释和键的顺序。
2. 它做 12.1 表里能机械做的全部改动。`when` 里拆出 `match` 只拆最简单的形状（顶层 `&&` 连着的 `facts.键 == "字面量"`），别的原样留下，靠加载时的报错提示人改。
3. Go 测试里内嵌的 YAML 字符串，用同一个程序按“反引号里的字符串”找出来改；改不了的打印位置，人改。
4. 改完跑 `scripts/check.sh`，全过以后在同一批里删掉程序。

理由：

| 做法 | 好处 | 代价 |
|---|---|---|
| **推荐：一次性程序，改完删** | 约 100 条规则一次改对；不留旧路 | 写 350 行用一次就删 |
| 做成长期命令 `rosetta rules migrate` | 别人手里的旧规则也能转 | 命令要一直跟着写法改，等于留了旧写法的解析代码；现在只有本仓库在用（推断：用户自己的配置就是 `examples/codex`） |
| 全部手改 | 不写程序 | 约 300 处，容易漏改、改错 |

## 十三、例子

### 例 1：只给账号 cx02 删系统提示里一句话

cx02 选号以后才知道，所以写在 ③ `upstream`。③ 看到的是中间格式，系统提示在 `system[*].text`（host.md 5.3）。按块名删，不写整段正则；分类规则 `cc.harness.pasted` 已经把这一行切成块 `system/**/pasted-content`（`examples/acceptance/classify/claude-code.yaml`；用在 `examples/codex` 要把它抄过去）。

```yaml
- name: cx02.drop-pasted-line
  stage: upstream
  match: {account: cx02}
  do:
    - block.remove: system/**/pasted-content
  tests:
    - name: cx02 删掉这一行
      facts: {account: cx02, upstream: codex}
      input: {file: samples/ir-request.json}
      hit: true
      expect:
        - {path: 'system[*].text', not_contains: "<pasted_content>"}
    - name: cx01 不动
      facts: {account: cx01, upstream: codex}
      input: {file: samples/ir-request.json}
      hit: false
```

存进数据库：`rosetta rules put examples/codex cx02.yaml`。cx01 的执行表里 ③ 没有规则，cx01 的请求不做中间格式的 JSON 视图。

### 例 2：把 Claude 模型名映射成 gpt-6.1-sol，回复里改回来

① 时还没有 `facts.model`，按请求体读。回复里写客户端原来的名字，读原件。

```yaml
- name: map-claude-models
  stage: inbound
  when: 'glob(get("model"), "claude-*")'
  do:
    - json.set: {path: model, value: gpt-6.1-sol}
  tests:
    - name: sonnet 换成 gpt-6.1-sol
      input: {request: {body: {model: claude-sonnet-4-5, messages: []}}}
      hit: true
      expect:
        - {path: model, equals: gpt-6.1-sol}
    - name: 已经是 gpt 的不动
      input: {request: {body: {model: gpt-5.6-luna, messages: []}}}
      hit: false

- name: model-name-back
  stage: client_out
  match: {upstream: codex}
  when: 'event.name == "message_start"'
  do:
    - json.set: {path: message.model, value: '${get("origin.model")}'}
  tests:
    - name: 改回客户端发的名字
      facts: {upstream: codex}
      input:
        origin: {body: {model: claude-sonnet-4-5, messages: []}}
        request: {body: {model: gpt-6.1-sol, messages: []}}
        event: {name: message_start, data: {type: message_start, message: {model: gpt-6.1-sol}}}
      expect:
        - {path: message.model, equals: claude-sonnet-4-5}
```

几个模型映射到不同的名字时（nginx `map` 的意思），写一个字面量表：

```yaml
    - json.set: {path: model, value: '${ {"claude-opus-4-5": "gpt-6.2-sol", "claude-haiku-4-5": "gpt-5.6-luna"}[get("model")] ?? "gpt-6.1-sol" }'}
```

非流式回复：⑥ 的事件名是空的，模型名在 `model`。要改就再写一条 `when: 'event.name == ""'`、`path: model` 的规则。

### 例 3：429 usage_limit_reached 换号并冷却到 resets_at

```yaml
- name: codex.429-usage-limit
  stage: error
  match: {upstream: codex}
  when: 'resp.status == 429 && "usage_limit_reached" in [get("error.type"), get("error.code")]'
  do:
    - cooldown: {reason: window_exhausted, until: '${get("error.resets_at")}', seconds: '${get("error.resets_in_seconds")}', for: 1h}
    - switch_account: true
  tests:
    - name: 带 resets_at
      facts: {upstream: codex, account: cx01}
      input:
        response:
          status: 429
          body: {error: {type: usage_limit_reached, message: limit, resets_at: 1763600000}}
      hit: true
    - name: 别的 429 不归这条
      facts: {upstream: codex, account: cx01}
      input:
        response:
          status: 429
          body: {error: {type: rate_limit_exceeded}}
      hit: false
```

例子：cx01 在 2026-11-20 10:00:07 回 429，`resets_at` 是 1763600000。cx01 冷却到这个时刻；本请求换 cx02 再试。`resets_at` 没有时用 `resets_in_seconds`，都没有冷却 1 小时（host.md 5.4，不变）。

### 例 4：上游 codex 的默认身份头整套替换（原 `replace_headers` + `headers`）

```yaml
- name: codex.identity
  stage: [outbound, models]          # 发对话和拉模型清单用同一套头
  match: {upstream: codex}
  do:
    - header:
        remove: [User-Agent, Originator, Version]   # 默认身份档案的 3 个头
        set:
          User-Agent: "codex-tui/${facts.version} (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; ${facts.version})"
          Originator: codex-tui
  tests:
    - name: 整套换掉
      facts: {upstream: codex, account: cx01, version: 0.171.0}
      input:
        request:
          url: https://chatgpt.com/backend-api/codex/responses
          header:
            User-Agent: "codex_cli_rs/0.171.0 (Ubuntu 22.4.0; x86_64) xterm-256color"
            Originator: codex_cli_rs
            Version: 0.171.0
      hit: true
      expect:
        - {path: header.User-Agent, contains: "codex-tui/0.171.0 (Mac OS"}
        - {path: header.Originator, equals: codex-tui}
        - {path: header.Version, absent: true}
```

`remove` 先做、`set` 后做（8.3），所以 `Version` 被删、另两个换成新值。版本号用 `${facts.version}`，同步到新版本时不用改规则。

### 例 5：把 Claude 的 web_search 工具交给工具表转换

“工具表”不再是单独的配置（`plan-features.md` 4.4 的 `upstreams[].tools`），改写成 ③ 规则。`convert` 是默认做法：没有规则删它、拒它，格式包就把 `web_search` 转成 Responses 的 `{"type":"web_search"}`。所以“交给转换”= 不删、不拒；另外两件事写成规则：

```yaml
# ① 带搜索工具的请求换到 Codex 的模型上（plan-features.md 4.6）
- name: web-search-to-codex
  stage: inbound
  when: 'exists("tools[?search(@.type, \"^web_search_\")]")'
  do:
    - json.set: {path: model, value: gpt-6.1-sol}

# ③ 工具表：删慢工具、改名；web_search 不动，交给格式包转换
- name: codex.tools
  stage: upstream
  match: {upstream: codex}
  do:
    - json.remove: 'tools[?@.kind == "function" && search(@.name, "^mcp__slow_")]'
    - tool.rename: {from: mcp__github__add_issue_comment, to: gh_add_comment}
  tests:
    - name: web_search 留着交给格式包转换，慢工具删掉
      facts: {upstream: codex, account: cx01}
      input:
        request:
          body:
            model: gpt-6.1-sol
            messages: []
            tools:
              - {kind: web_search, name: web_search}
              - {kind: function, name: mcp__slow_scan}
              - {kind: function, name: mcp__github__add_issue_comment}
      hit: true
      expect:
        - {path: 'tools[?@.kind == "web_search"].name', equals: web_search}
        - {path: 'tools[?@.name == "mcp__slow_scan"]', absent: true}
        - {path: 'tools[?@.kind == "function"].name', equals: gh_add_comment}

# ③ 中间格式不懂的工具不悄悄丢掉，直接拒绝（原 do: reject）
- name: codex.reject-opaque-tools
  stage: upstream
  match: {upstream: codex}
  when: 'exists("tools[?@.kind == \"opaque\"]")'
  do:
    - reject: {status: 400, message: '工具 ${get("tools[?@.kind == \"opaque\"]#0.name")} 被配置拒绝'}
```

和原工具表的对应：`{kind: web_search, do: convert}` → 不写规则；`{name: "mcp__slow_*", do: drop}` → `json.remove`；`rename` → `tool.rename`；`{kind: opaque, do: reject}` → `reject`。工具名超过 64 个字符的缩短留在格式包（范围计划第六节“没有删的”第 4 条）。

`docs/rule.schema.json` 对上面 5 个例子都校验过（`app/ruleschema_test.go` 的 `TestSchemaSpecExamples` 每次都跑）。

## 十四、推荐方案一句话

结构照 Gateway API 的“匹配 + 有序动作”（`match` + `do`），执行顺序照 Clash 的有序表（改报文的阶段全做、`error` 阶段第一条命中），先按事实的窄宽分层；条件继续用 expr；路径的 JSON 部分用 RFC 9535 子集加 3 处扩展；请求体操作用 JSON Patch 的动词（`set`/`add`/`remove`/`move`/`copy`）、头和地址用 Gateway API 的 `set`/`add`/`remove` 和 `URLRewrite`、文字替换用 RE2 的 `rewrite`；正式定义是附录的 JSON Schema 和 EBNF。

## 十五、分批

每批跑 `scripts/check.sh` 全过才提交。行数含测试，是估计。“范围 N”指范围计划第九节的第 N 批。

| 批 | 做什么 | 验收 | 估计行数 | 依赖 |
|---|---|---|---|---|
| 1 | 操作改名和重写（8.3）；classify `match` → `pattern`；删 `seq`；转换程序改全部规则和测试，改完删程序 | 现有测试全过（改写后）；60 个抓包往返字节不变；`grep` 查不到旧操作名 | 900（另有一次性程序 350，同批删） | 无 |
| 2 | 路径：过滤按 RFC 9535 子集；`origin.` 前缀和 `Flow.Origin`；不支持写法的报错（= 范围 2） | RFC 9535 附带的例子里我们支持的那部分全过（推断能拿 RFC 第 2 节的例子当测试表）；例 2 的样例过 | 700 | 1 |
| 3 | `match` 字段（含 `user`；`group` 等账号组那批）、层、执行表、`stage` 列表、`when` 里 `facts.键 ==` 报错、宿主操作的阶段检查、直接转发时 ② ③ 规则的报错（9.5）、样例按执行表跑（= 范围 1） | 范围 1 的验收；例 3 的两个样例过；`TestPlanAllocs`、`BenchmarkScopedEvent` | 800 | 1 |
| 4 | `docs/rule.schema.json` 和它的测试（含 `rebind`、`cooldown.backoff`、`cooldown.scope`）；expr 收紧（`now`、`date`、`MaxNodes`）；核对 expr v1.17.8 的完整函数清单，写进附录 C.4 | 仓库里全部规则文件过 schema；每个登记的操作名都在 schema 里 | 300 | 1、3 |
| 5 | = 范围 3（`facts.version`、`models` 阶段、删专用请求头配置） | 例 4 发出的头和改前用专用配置时逐字节相同 | 600 | 2、3 |
| 6 | = 范围 4（数据库规则） | 范围 4 的验收 | 900 | 3 |
| 7 | = 范围 5（命令） | 范围 5 的验收 | 650 | 6 |
| 8 | = 范围 6（管理接口） | 范围 6 的验收 | 550 | 6 |
| 9 | = 范围 7（`tool.rename`、`reject`） | 例 5 端到端 | 350 | 3 |
| 10 | 文档：kernel.md 第四到第六节、host.md 18.3、5.4 按本文改 | 文档里的规则例子全部过 schema | 200 | 1 到 4 |

合计约 5950 行（不含一次性程序）。范围计划原来 7 批约 4100 行，本文多出的约 1850 行在第 1、2、4、10 批。

和范围计划分批的合并：范围 1 → 本文 3，范围 2 → 本文 2，范围 3 到 7 → 本文 5 到 9，顺序不变。第 1 批放最前：它改的文件最多（全部测试），越晚做冲突越多。

## 十六、风险和推断

1. **风险：改名的工作量集中在测试。**约 300 处。靠转换程序；程序改不了的打印位置，人改。
2. **推断：RFC 9535 的过滤条件写起来比现在长**（多一个 `@.`）。换来的是能组合、和标准一样。
3. **风险：`#N` 是扩展**，别的 JSONPath 工具不认。用 `rosetta rules test` 看结果，不要拿别的工具验证带 `#N` 的路径。
4. **没核实：**k8s 给 CEL 设的代价上限的具体数；Envoy `retry_policy` 的字段名；Surge Body Rewrite、URL Rewrite 页面的现行写法。动手前查。
5. **推断：Gateway API 没写 `set`、`add`、`remove` 三者的先后。**我们定成 `remove` → `rewrite` → `set` → `add`。
6. **风险：`header.add` 加一行，Gateway API 的例子是逗号拼接。**对列表型的头两种等价（RFC 9110）；对不是列表的头（例如 `User-Agent`）加两行，上游可能只认一个。写规则时用 `set`。
7. **推断：样例的事实缺匹配键只报警告。**现有样例很多只写了 `upstream`；改成报错要改很多样例。以后可以收紧。
8. **风险：`json.*` 不再能写头。**现有规则里写头的都用 `header.set`（已查 examples 和 test/accept）；`internal/ops` 的测试有几条用 `json.copy` 抄到头，要改写。
9. **范围计划第十节的风险 1 到 8 照旧。**

## 十七、要用户定的问题

一次问一条，从第 1 条开始。范围计划第十一节第 2 到 7 问（层的顺序、规则存哪、数据库规则的限制、`pass_headers` 的通配、`models` 阶段、管理权限）不变，照那边问；第 1、8 问已并进本文第 3、6 问。

1. **条件语言用 expr 还是 CEL？**
   - 推荐：继续用 expr，写出变量和函数清单（附录 C），关掉 `now`、`date`，设 `MaxNodes`。理由：简单表达式两种写法几乎一样；我们没有用户自定的循环，CEL 的代价上限用处小；不用改 1200 行。
   - 备选：换 CEL。好处：k8s、Envoy、Gateway API 都用它，有正式规范和代价上限。代价：`internal/expr` 重写、全部 `when` 和模板改写，约 1200 行；`??`、`contains` 的写法要重学。
2. **路径的 JSON 部分要不要改成 RFC 9535 子集？**
   - 推荐：改。过滤写成 `[?@.type=="text"]`、`[?search(@.text, "re")]`，另留 3 处扩展（省 `$`、`#N`、`@` 用在 each）。理由：和标准一致，过滤能写 `&&`、`||`、比较。
   - 备选：保持现在的写法，只补 EBNF。代价：自己的语法，用户要单独学；过滤不能组合。好处：不用改约 70 处过滤（多数在测试里）。
3. **声明式匹配叫 `match` 还是 `scope`，放不放报文的部分？**
   - 推荐：叫 `match`，只放事实键（`entry`、`model`、`upstream`、`user`、`key`、`account`；`group` 等账号组那批）；报文的条件都写 `when`；`when` 里写 `facts.键 == "字面量"` 报错。理由：参照范式都叫 match；只放事实键才能建索引，又不和 `when` 重叠。
   - 备选一：叫 `scope`（范围计划的叫法）。代价：没有参照；意思和 `match` 一样。
   - 备选二：`match` 也放 `status`、`path`、头（像 Gateway API）。代价：和 `when` 一个意思两种写法；换不来性能。
4. **操作要不要照 JSON Patch 和 Gateway API 改名？**
   - 推荐：改。`json.del` → `json.remove`，`json.insert` → `json.add`，`json.replace` → `json.rewrite`，3 个头操作合成 `header: {set, add, remove, rewrite}`，`url.set` → `url`，`method.set` → `method`，`block.delete` → `block.remove`，块内替换 → `block.rewrite`；`json.*` 不再写头。理由：同一个动词和参照范式意思一样；一个意思一种写法。
   - 备选：只改有歧义的两个（`json.replace`、`block.replace` 的块内写法），其余不动。代价：`del`、`delete`、`remove` 三种叫法并存；头两种写法并存。好处：测试少改约 200 处。
5. **旧规则怎么迁移？**
   - 推荐：一次性转换程序，改完同一批删掉。理由：约 100 条规则一次改对，不留旧路。
   - 备选一：长期命令 `rosetta rules migrate`。代价：一直留着旧写法的解析代码。
   - 备选二：全部手改。代价：约 300 处，容易漏。

## 附录 A：规则文件的 JSON Schema

文件是 [rule.schema.json](rule.schema.json)（第 4 批存的，只在那里定义一处；`app/ruleschema_test.go` 查它：每个登记的操作名都在里面，仓库里的规则文件和本文的例子都过，错误写法被拒）。编辑器（例如 VS Code 的 YAML 插件）在规则文件第一行写 `# yaml-language-server: $schema=../docs/rule.schema.json` 就能补全和提示。

说明：

1. schema 管写法（键、类型、必填）。意思上的检查（路径语法、条件能不能编译、匹配键在这个阶段有没有、宿主操作的阶段、挑块写法挑不挑得中）由 `rosetta rules check` 做。
2. 宿主操作写在 schema 里，是因为宿主就这一个（rosetta 网关）。换宿主时宿主自己的 schema 加进 `op` 的 `properties`。
3. 阶段名只查写法，不查在不在阶段表里（阶段表可以在 `rosetta.yaml` 里换）。
4. `$id` 用 `.invalid` 域名，表示不是一个能访问的网址。

## 附录 B：定位写法的 EBNF

写法：ISO/IEC 14977 的简写。`|` 选一个，`[ ]` 可选，`{ }` 零到多次，`(* *)` 是注释，`'…'`、`"…"` 是字面文字。空白不能出现在路径里，过滤条件里的空白除外。

```ebnf
(* ---------- 顶层 ---------- *)
path            = origin-path | req-path | resp-path | event-path | bare-path ;
origin-path     = "origin." , request-part ;            (* 只读 *)
req-path        = "req." , request-part ;
resp-path       = "resp." , response-part ;
event-path      = "event.name" | "event.data" , [ json-tail ] ;
bare-path       = http-part | json-path ;                (* 不写前缀：当前报文，见 kernel.md 5.2 *)

request-part    = "method" | url-part | header-part | json-path ;
response-part   = "status" | header-part | json-path ;

(* ---------- HTTP 部分 ---------- *)
http-part       = "method" | "status" | url-part | header-part ;
url-part        = "url" , [ "." , url-piece ] ;
url-piece       = "scheme" | "host" | "path" | "rawquery" | "query." , param-name ;
header-part     = "header." , header-name ;
header-name     = tchar , { tchar } ;                    (* RFC 9110 的 token；不分大小写 *)
tchar           = "!" | "#" | "$" | "%" | "&" | "'" | "*" | "+" | "-" | "." | "^" | "_" | "`" | "|" | "~" | digit | alpha ;
param-name      = any-char , { any-char } ;              (* 到路径结尾；按 URL 解码后的名字比 *)

(* ---------- JSON 部分（RFC 9535 子集 + 扩展） ---------- *)
json-path       = "$" , json-tail                       (* 根 *)
                | "@" , json-tail                       (* 扩展 3：each 里的当前元素 *)
                | first-segment , json-tail ;           (* 扩展 1：省略 $ *)
first-segment   = member-name | bracket ;                (* member-name 不能是保留字后接 "." 或结尾；保留字见下 *)
json-tail       = { segment } ;
segment         = "." , member-name
                | "." , "*"
                | bracket
                | "#" , int ;                           (* 扩展 2：在到这里为止挑中的节点里取第 N 个 *)
bracket         = "[" , ( string-lit | int | "*" | "?" , ws , logical-or , ws ) , "]" ;

member-name     = name-first , { name-char } ;
name-first      = alpha | "_" | non-ascii ;
name-char       = name-first | digit | "-" ;             (* "-" 是偏离 1 *)

(* ---------- 过滤条件（RFC 9535 第 2.3.5 节的子集） ---------- *)
logical-or      = logical-and , { ws , "||" , ws , logical-and } ;
logical-and     = basic , { ws , "&&" , ws , basic } ;
basic           = paren | comparison | test ;
paren           = [ "!" , ws ] , "(" , ws , logical-or , ws , ")" ;
test            = [ "!" , ws ] , ( rel-query | bool-func ) ;   (* 存在测试：挑中至少一个节点 *)
comparison      = comparable , ws , cmp-op , ws , comparable ;
cmp-op          = "==" | "!=" | "<=" | ">=" | "<" | ">" ;
comparable      = literal | rel-query | "length(" , ws , rel-query , ws , ")" ;
rel-query       = "@" , { "." , member-name | "[" , ( string-lit | int ) , "]" } ;   (* 只能挑一个节点 *)
bool-func       = ( "match" | "search" ) , "(" , ws , rel-query , ws , "," , ws , string-lit , ws , ")" ;   (* RE2；偏离 2 *)

(* ---------- 字面量 ---------- *)
literal         = string-lit | number | "true" | "false" | "null" ;
string-lit      = '"' , { dq-char } , '"' | "'" , { sq-char } , "'" ;   (* 转义照 RFC 9535：\" \' \\ \/ \b \f \n \r \t \uXXXX *)
number          = [ "-" ] , ( "0" | digit19 , { digit } ) , [ "." , digit , { digit } ] , [ ( "e" | "E" ) , [ "+" | "-" ] , digit , { digit } ] ;
int             = "0" | [ "-" ] , digit19 , { digit } ;
ws              = { " " | "\t" | "\n" | "\r" } ;
digit           = "0" | digit19 ;
digit19         = "1" | "2" | "3" | "4" | "5" | "6" | "7" | "8" | "9" ;
alpha           = "A" | … | "Z" | "a" | … | "z" ;
non-ascii       = ? U+0080 到 U+10FFFF，代理区除外 ? ;
any-char        = ? 任意字符 ? ;
dq-char         = ? 除 '"'、'\' 和控制字符外的字符，或转义 ? ;
sq-char         = ? 除 "'"、'\' 和控制字符外的字符，或转义 ? ;
```

保留字：`method`、`url`、`header`、`status`、`event`、`req`、`resp`、`origin`。它们是第一段、后面接 `.` 或结尾时，按 HTTP 部分或报文前缀解释；要指 JSON 里同名的键，写 `$.header` 或 `['header']`。

语义补充（文法表达不了的）：

1. **挑中的顺序**按文档先后。对象按键的书写顺序；重复键只算最后一个（kernel.md 4.1 第 1 条）。
2. **比较**：数字按数值比（`2 == 2.0`）；数字和字符串不相等；`<`、`>` 只对两个数字或两个字符串有意义（字符串按 Unicode 码点比），别的组合为假。`rel-query` 挑不到时是“没有”：`== 值` 为假，`!= 值` 为真（照 RFC 9535）。
3. **`length(@.x)`**：字符串是 Unicode 字符数，数组、对象是元素个数，别的是“没有”。
4. **`match(@.x, "re")`** 要整个字符串匹配；**`search`** 有一段匹配就行。`@.x` 不是字符串时为假。正则在加载时编译，写错加载报错。
5. **`#N`**：越界得空集，不报错。
6. **`origin.`** 后面不能接 `status`、`event`；写了加载报错。
7. 加载时报错写“路径 "…" 第 N 个字符：原因”（不变）。

## 附录 C：条件里能用的变量和函数

### C.1 变量

| 变量 | 类型 | 意思 | 没有时 | 例子 |
|---|---|---|---|---|
| `stage` | 字符串 | 当前阶段名 | 不会没有 | `stage == "outbound"` |
| `req.method` | 字符串 | 请求方法 | `""` | `req.method == "POST"` |
| `req.url`、`req.path` | 字符串 | 完整地址、路径 | `""` | `req.path == "/v1/messages"` |
| `req.query["名"]` | 字符串 | 查询参数的第一个值 | `""` | `req.query["beta"] == "true"` |
| `req.header["名"]` | 字符串 | 请求头的第一个值；名字不分大小写 | `""` | `req.header["user-agent"] matches "^claude-cli/"` |
| `resp.status` | 整数 | 回复状态码 | `0` | `resp.status == 429` |
| `resp.header["名"]` | 字符串 | 回复头的第一个值 | `""` | `resp.header["retry-after"] != ""` |
| `event.name` | 字符串 | 当前流事件名；非流式是 `""` | `""` | `event.name == "message_start"` |
| `facts` | 映射 | 宿主传入的事实，键见下表 | 读不存在的键得 `nil` | `facts.kind == "auth"` |
| `it` | 任意 | `each` 里当前元素；只能在 `each` 里用 | 加载报错 | `it.role == "user"` |

原件不另设变量，用 `get("origin.…")` 读。理由：少一个变量；原件只有请求。

### C.2 事实（rosetta 网关登记的）

| 键 | 类型 | 从哪个阶段起有 | 能写进 `match` |
|---|---|---|---|
| `entry` | 字符串 | ① | 是 |
| `key` | 字符串 | ① | 是 |
| `stream` | 布尔 | ② | 否 |
| `model` | 字符串 | ② | 是（通配） |
| `upstream` | 字符串 | ② | 是 |
| `group` | 字符串 | ①（管理网页第二版第 2 批起） | 是 |
| `user` | 字符串 | ① | 是 |
| `direct` | 布尔 | ②（直接转发时实际从 ④ 起能看到，9.5） | 否 |
| `account` | 字符串 | ③ | 是 |
| `attempt` | 整数 | ③ | 否 |
| `switched` | 布尔 | ③ | 否 |
| `version` | 字符串 | ④（新，范围计划 4.5） | 否 |
| `kind` | 字符串 | ⑦ | 否 |

`models` 阶段只有 `upstream`、`account`、`version`。

### C.3 函数（rosetta 加的）

| 函数 | 意思 | 例子 |
|---|---|---|
| `get("路径")` | 按路径取第一个值；没有是 `nil` | `get("error.code") == "x"` |
| `exists("路径")` | 路径至少挑中一个值，且不是 `null` | `exists("tools[?@.kind == \"opaque\"]")` |
| `glob(值, "通配")` | `*` 配任意多个字，`?` 配一个字；值不是字符串时为假 | `glob(get("model"), "claude-*")` |
| `semver(值)` | 版本号转成能比大小的字符串 | `semver(facts.version) >= semver("0.171.0")` |

`get`、`exists` 里写死的路径加载时检查。数据库规则里路径必须是字面量。

### C.4 expr 自带、允许用的

| 类 | 能用的 |
|---|---|
| 运算 | `==`、`!=`、`<`、`<=`、`>`、`>=`、`&&`、`||`、`!`、`+`、`-`、`*`、`/`、`%`、`??`、`?:`、`in`、`not in`、`..`（区间） |
| 字符串 | `contains`、`startsWith`、`endsWith`、`matches`（RE2）、`lower()`、`upper()`、`trim()`、`split()`、`replace()`、`len()` |
| 类型 | `int()`、`float()`、`string()`、`type()` |
| 数组 | `all()`、`any()`、`none()`、`one()`、`filter()`、`map()`、`count()`、`first()`、`last()` |
| 字面量 | 字符串、数字、`true`、`false`、`nil`、数组 `[…]`、映射 `{…}` |

关掉的：`now()`、`date()`、`duration()`、`timezone()`（结果和时间有关，样例跑不稳）。

第 4 批核对过 expr v1.17.8 的完整清单（`builtin/builtin.go` 的 `Builtins`）。上表以外也能用的：`find`、`findIndex`、`findLast`、`findLastIndex`、`sum`、`groupBy`、`sortBy`、`reduce`、`abs`、`ceil`、`floor`、`round`、`trimPrefix`、`trimSuffix`、`splitAfter`、`repeat`、`join`、`indexOf`、`lastIndexOf`、`hasPrefix`、`hasSuffix`、`max`、`min`、`mean`、`median`、`toJSON`、`fromJSON`、`toBase64`、`fromBase64`、`take`、`keys`、`values`、`toPairs`、`fromPairs`、`reverse`、`uniq`、`concat`、`flatten`、`sort`、`bitand`、`bitor`、`bitxor`、`bitnand`、`bitnot`、`bitshl`、`bitshr`、`bitushr`。expr 自带的 `get` 被 C.3 的 `get("路径")` 盖掉。
