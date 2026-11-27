# 按范围改报文的计划

写于 2026-11-19（北京时间），基于提交 `696f862`。本文只是计划，没有改代码。动手前要用户点头；第十一节的问题要用户定。

> **11-20 外审后的说明：**规则的写法以 [rule-spec.md](rule-spec.md) 为准。本文的 `scope` 已改名 `match`，`header.set`、`header.del` 合成 `header: {set, remove}`，`json.del` 改叫 `json.remove`，`block.delete` 改叫 `block.remove`，过滤写成 `[?@.x == "v"]`（rule-spec 9.6 有全表）。本文的例子保留原写法，实现时按 rule-spec 改。层在本文 6 层的基础上加了组、用户两层（rule-spec 9.2）。管理权限只用管理员账号密码登录（第七节已改）。

## 一、结论

1. **一句话：**所有“按全局、上游、账号、客户端 key、模型改报文”的需求，都写成同一种规则；规则加一个声明式的 `scope`（范围）字段；现有的 4 种专用请求头配置全部删掉，改写成规则。
2. 规则有两个来源：配置目录里的文件（管理员写、进 git），和数据库里的规则（命令行、以后的管理网页写）。两个来源由同一个编译器编进同一份快照，用同一套样例测试、同一个热加载。
3. 新概念只有 3 个：**范围**（`scope`）、**原件**（路径前缀 `origin.`，客户端发来的、没改过的请求）、**数据库规则**（受限的规则来源）。它们替掉的东西列在第六节。
4. 性能：每次尝试按事实（facts）先挑出这次要跑的规则（“执行表”），流事件阶段不再逐条求 `when`。50 个账号各 3 条规则时，每个流事件的规则开销和“只有命中的 3 条”一样。
5. 分 7 批做，预计共约 4100 行（含测试），每批能单独提交、单独验收（第九节）。

## 二、词表

kernel.md 第二节、host.md 第二节的词照用。本文新加的词：

| 叫法 | 意思 | 例子 |
|---|---|---|
| 范围（scope） | 规则上的一个字段：按几个事实的值决定这条规则对哪些请求生效 | `scope: {account: cx02}` |
| 范围键 | 范围里能写的键，每个对应一个事实 | `entry`、`key`、`model`、`upstream`、`account` |
| 范围层 | 按范围里最窄的那个键给规则分的层，决定阶段内的先后 | 写了 `account` 的规则在“账号层” |
| 执行表（Plan） | 按一次尝试的事实，从快照里挑出的每个阶段要跑的规则 | cx01 的执行表里没有 cx02 的规则 |
| 原件 | 客户端发来的请求，`inbound` 之前的样子，规则只能读 | `origin.model` 是 `claude-sonnet-4-5` |
| 文件规则 | 配置目录 `rules/*.yaml` 里的规则（现有的） | `examples/codex/rules/10-inbound.yaml` |
| 数据库规则 | 存在数据库 `rules` 表里的规则，写法和文件规则一样，但受限（第七节） | 管理网页给 cx02 加的一条规则 |
| 受保护的头 | 数据库规则不能读、不能写的请求头 | `Authorization`、`Session_id` |

## 三、现状

### 3.1 规则现在已经能做到的

1. **整个报文都能改。**方法、URL、请求头、请求体、回复头、每条流事件（kernel.md 第一节第 3 条）。
2. **规则能按事实分开。**例子：`when: 'facts.account == "cx01"'`。事实由 `pipeline` 填：`entry`、`key` 从 ① 起有，`model`、`upstream`、`stream` 从 ② 起有，`account`、`attempt`、`switched` 从 ③ 起有（`pipeline/facts.go` 第 5 到 15 行；填的地方 `pipeline/call.go` 第 93 行、`pipeline/attempt.go` 第 33 行）。
3. **每次尝试从 ② 的结果重新跑 ③④。**所以换号以后，上一个号的改动不会留下（kernel.md 第七节规矩 1）。
4. **保存就生效，坏了不生效。**文件热加载、内嵌样例不过整份不生效、旧快照接着用（kernel.md 第八节，`internal/chain/loader.go` 第 91 行起）。
5. **`rosetta rules test`** 能拿样本看命中、改写前后差异、最终字节（kernel.md 4.8，`cmd/rosetta/test.go`、`cmd/rosetta/diff.go`）。

### 3.2 现在做不到、或做得别扭的

| # | 问题 | 代码位置 |
|---|---|---|
| 1 | **每条规则每次都求 `when`。**`Run` 按书写顺序逐条求值。50 个账号各 3 条 `client_out` 规则时，每个流事件要求 150 次 `when`，约 115 微秒（按 kernel.md 第九节“只读 facts 的条件 0.77 微秒”推算）；一个 2000 个事件的回复约 230 毫秒 CPU | `internal/chain/chain.go` 第 205 到 209 行 |
| 2 | **`Has` 只看整个阶段。**③ 只要有一条给 cx02 的规则，cx01 的请求也要做中间格式的 JSON 视图 | `internal/chain/chain.go` 第 315 行；`pipeline/out.go` 第 18 行 |
| 3 | **请求头有 4 种专用配置**，和规则是两套东西：`upstreams[].headers`、`replace_headers`、`pass_headers`、账号的头 | `config/config.go` 第 43 到 45 行；`core/core.go` 第 20 行；`executor/headers.go` 第 44 到 72 行；数据库 `accounts.headers` 列 |
| 4 | **`{version}` 只在专用配置里能用。**规则里写不了，换身份头只能写死版本号 | host.md 18.3 末尾的“注意” |
| 5 | **⑥ 读不到客户端原来的模型名。**⑥ 的请求是 ① 改过的，模型名已经被映射成 `gpt-6.1-sol` | host.md 5.2 的表 |
| 6 | **账号的头改不了。**只能删号再加号 | host.md 19.10 第 1 条 |
| 7 | **规则只能放文件。**管理网页没法只改一个账号的规则；多副本时要每个副本的文件一样 | `internal/chain/compile.go` 第 326 行 `rules` |
| 8 | 另一份计划的工具表（`upstreams[].tools`）又是一套新配置 | `docs/plan-features.md` 4.4 |

### 3.3 sub2api 怎么做，为什么不够通用

sub2api 每种“按范围改”都是单独的功能：单独的存储、单独的匹配、单独的界面。

| 功能 | 位置（`~/sub2api-release-0214/backend/internal/` 下） | 范围 | 能改什么 | 为什么不够通用 |
|---|---|---|---|---|
| 请求头覆写 | `service/account_header_override.go` 第 12 到 65 行（禁改名单）、第 104 行 `GetHeaderOverrides`、第 176 行 `ApplyHeaderOverrides` | 只按账号；第 12 到 15 行写明只对几种平台的 api key 账号生效 | 只改请求头，值是写死的文字 | 不能按 key、模型；不能删头；不能改体 |
| 账号的模型映射 | `service/account.go` 第 626 行 `GetModelMapping`、第 995 到 1018 行 `ResolveMappedModel` | 只按账号 | 只改模型名 | 存在凭据 JSON 里（`model_mapping`），和头覆写各自缓存一份 |
| 渠道的模型映射 | `service/channel.go` 第 67 行 `ModelMapping map[string]map[string]string` | 按渠道再按平台 | 只改模型名 | 和账号的映射是两份代码，同一件事写两遍 |
| 错误透传规则 | `model/error_passthrough_rule.go` 第 12 到 29 行；`service/error_passthrough_service.go` 第 157 到 180 行 `MatchRule` | 只按平台 | 只看状态码和关键字；只能改状态码和错误文字 | 存数据库、单独缓存；和请求那边的规则是两套 |
| 系统提示清洗（我们自己的补丁） | `~/sub2api-0222/backend/internal/server/middleware/system_prompt_cleanup.go` 第 27 行；`service/setting_prompt_clean.go` 第 31 行；`server/routes/gateway.go` 第 48 行 | 只有全局 | 只能按正则删系统提示里的句子 | 存在 settings 表的一个 JSON 列表里；设了就盖掉内置默认（记忆里 11-19 那次的坑） |
| 改写 cache_control 的开关 | `service/domain_constants.go` 第 694 行 `rewrite_message_cache_control` | 只有全局 | 一种写死的改写，只有开和关 | 每加一种改写就要加一个开关和一段代码 |

结论：sub2api 每个功能各管“一个范围 × 一个部位”。rosetta 的内核已经能改任何部位，缺的只是“范围”这一维。所以 rosetta 不照抄这些功能，只给规则加范围。

## 四、设计

### 4.1 范围（`scope`）

**先说结论：**加一个声明式字段 `scope`，不只靠 `when`。

写法：

```yaml
- name: cx02.no-sentence
  stage: upstream
  scope: {account: cx02}          # 一个值
  do: [...]

- name: laptop-and-desk
  stage: request
  scope: {key: [ann-laptop, ann-desk], model: "gpt-6*"}   # 列表是“任一个”；几个键是“都要满足”
  do: [...]
```

范围键（宿主在代码里定义一处，内核不认识它们的意思）：

| 范围键 | 对应的事实 | 最早在哪个阶段有 | 值的写法 | 例子 |
|---|---|---|---|---|
| `entry` | `facts.entry` | ① `inbound` | 精确值 | `claude` |
| `key` | `facts.key` | ① `inbound` | 精确值 | `ann-laptop` |
| `model` | `facts.model`（① 改过以后、发给上游的模型名） | ② `request` | 通配（`*`、`?`） | `gpt-6*` |
| `upstream` | `facts.upstream` | ② `request` | 精确值 | `codex` |
| `account` | `facts.account` | ③ `upstream` | 精确值 | `cx02` |

为什么要 `scope`，不只靠 `when`：

1. **能先筛掉。**`when` 是任意表达式，没法建索引。`scope` 是“键 = 值”，能按值查表（4.6）。
2. **能在加载时查阶段。**例子：`scope: {account: cx02}` 写在 ② `request` 上，加载就报错：“② 还没选号，`account` 从 ③ `upstream` 起才有”。现在写 `when: facts.account == "cx02"` 在 ② 上永远为假，没人发现。
3. **网页好编辑。**范围就是几个下拉框；`when` 只能给一个文本框。
4. **能定先后。**见 4.2。

`scope` 和 `when` 都写时，两个都要满足。`when` 照旧管别的条件，例如 `event.name == "message_start"`。

**一个意思一种写法：**`when` 顶层写了 `facts.<范围键> == "字面量"`（用 `&&` 连着的一项），加载报错，提示改写成 `scope`。例子：`when: 'facts.account == "cx01" && resp.status == 429'` 报“`facts.account == "cx01"` 写成 `scope: {account: cx01}`”。用 `||`、`!=`、`in` 的不管（第十一节第 8 问）。

**① 想按模型挑请求：**① 时还没有 `facts.model`，照旧写 `when: 'glob(get("model"), "claude-*")'`。按客户端原来的模型挑，在任何阶段都写 `glob(get("origin.model"), …)`（4.3）。

### 4.2 阶段内的先后：窄的说了算

**先说结论：**先按范围层排，同一层再按书写顺序。全部执行的阶段从宽到窄跑（窄的后跑，盖掉宽的）；`mode: first` 的阶段（`error`）从窄到宽跑（窄的先命中）。两种都是“窄的说了算”。

范围层（从宽到窄）：

| 层 | 规则的范围里最窄的键 | 例子 |
|---|---|---|
| 0 全局 | 不写 `scope` | 删计费头 |
| 1 入口 | `entry` | 只对 claude 入口 |
| 2 模型 | `model` | `gpt-6*` |
| 3 上游 | `upstream` | `codex` |
| 4 key | `key` | `ann-laptop` |
| 5 账号 | `account` | `cx02` |

1. 一条规则写了几个键，按其中最窄的那个算层。例子：`{upstream: codex, account: cx02}` 在账号层。
2. 同一层里：先文件规则（文件按路径排、文件里按书写顺序，和现在一样），再数据库规则（按规则名排）。
3. 例子（全部执行的阶段 ④ `outbound`）：上游层的规则把 `User-Agent` 设成 A，账号层的规则设成 B。cx02 的请求发出的是 B。这和现在请求头的 ③④ 层（账号盖上游）一样。
4. 例子（`error` 阶段）：全局有 `codex.429-transient`（同号重试），账号层有一条“cx03 遇到 429 直接换号”。cx03 的 429 先命中账号层那条，换号；别的号照旧重试。
5. **代价：**`block.keep` 写在窄层、`block.delete` 写在宽层时，删在前、钉在后，钉不住。要钉住就把两条写在同一层。`rules check` 发现这种情况（同一阶段、宽层删、窄层钉的挑块写法有重叠）报警告（推断：实际很少见）。
6. 现在的配置全部是全局层，先后不变。
7. 11-20 起，层按 rule-spec.md 9.2：全局 → 入口 → 模型 → 上游 → 组 → 用户 → key → 账号（组、用户来自管理网页第二版）。

### 4.3 原件：路径前缀 `origin.`

**先说结论：**内核的 `doc.Flow` 加一个只读的 `Origin *Request`，路径加一个前缀 `origin.`。宿主把客户端原件放进去（`pipeline.Inbound.Client`，server 已经删掉客户端的 key 头，`server/server.go` 第 107 行）。

| 写法 | 意思 | 例子 |
|---|---|---|
| `origin.model` | 原件请求体里的 `model` | `claude-sonnet-4-5` |
| `origin.header.anthropic-beta` | 原件的请求头 | `interleaved-thinking-2025-05-14` |
| `origin.url.path` | 原件的路径 | `/v1/messages` |

1. 只能读。`json.set`、`json.del` 等写 `origin.` 开头的路径，加载就报错。
2. 7 个阶段都有。`rules test` 用样本本身当原件。
3. 它替掉两样东西：
   - `pass_headers`：写成 ④ 规则 `header: {set: {X-Foo: '${get("origin.header.X-Foo")}'}}`（rule-spec 9.6：模板为 `null` 时跳过，原件没有这个头就不发）。
   - “回复里把模型名改回来”不用成对操作：⑥ 读 `origin.model` 就行（例 3）。

### 4.4 成对改写：请求里改了，回复里还原

**先说结论：**不加通用的成对操作。分两种：

| 情况 | 怎么还原 | 例子 |
|---|---|---|
| 回复里要放回的是**客户端原来发的值** | 回复阶段的规则读 `origin.` | 模型名：⑥ 写 `${get("origin.model")}` |
| 改的是**格式包认识的名字**，回复里每处都要按表换回 | 中间格式自带的还原表 `tool_names`（已有，`codec/ir/ir.go` 第 41 到 42 行），格式包解析回复时按它换回 | 工具改名：③ 用宿主操作 `tool.rename` 改名，同时往 `tool_names` 写一行；`codec/codex/stream.go` 第 31 行照旧按表换回 |

理由：通用的成对操作要知道“回复里哪些位置放着这个值”。工具名在回复里出现在哪，是格式知识（Claude 的 `content_block.name`、Responses 的 `item.name`），内核不该知道。格式包已经有这张表，只差让规则也能写。

要改的一处：`codec/codex/request.go` 第 28 到 31 行现在先把 `r.ToolNames` 清空再写缩短表。改成“先按规则写的表改名、再缩短，两张表合起来”。

### 4.5 新的事实和阶段

| 名字 | 是什么 | 替掉了什么 | 例子 |
|---|---|---|---|
| `facts.version` | 这个上游当前生效的客户端版本号（host.md 18.2），④ 起有 | 专用配置里的 `{version}` 占位符 | `User-Agent: "codex_cli_rs/${facts.version} (Mac OS 26.5.2; arm64)"` |
| 阶段 `models` | 拉模型清单的那个请求，每个号每次同步 1 次（host.md 18.5）；`on: request`，`mode: all` | 拉清单时叠 ③④ 层的那段代码（`executor/codex/sync.go` 第 75 行） | 见例 4 |
| 规则的 `stage` 能写列表 | 同一条规则用在几个阶段 | 为了身份头写两条一样的规则 | `stage: [outbound, models]` |

为什么要 `models` 阶段：上游按请求头里的版本号决定能用哪些模型（host.md 18.1）。改了发对话的身份头，拉清单也要用同样的头，不然清单和实际能用的对不上。拉清单的请求没有对话请求体，`json.*` 规则不该碰它，所以单独一个阶段，身份头规则写 `stage: [outbound, models]`。

`models` 阶段的事实：`upstream`、`account`、`version`。没有 `key`、`entry`、`model`。范围写了 `key` 或 `model` 的规则放进 `models` 阶段，加载报错。

### 4.6 执行表：先按范围筛

**先说结论：**快照编译时按范围建索引；pipeline 每次尝试调一次 `Snapshot.Plan(facts)`，拿到这次尝试每个阶段要跑的规则，之后每个流事件都直接用它。

1. **编译时**，每个阶段建：
   - 全局层的规则列表；
   - 每个精确值范围键一张表：值 → 规则列表（例子：`account` 表里 `cx02` → 3 条）；
   - `model` 的通配规则单独一个列表。
   每条规则带一个序号（按 4.2 的先后编好）。
2. **挑的时候**：每个范围键查一次表，`model` 的通配列表逐个比，再按序号把几个短列表合起来。一条规则写了几个键时，挂在最窄的键下面，挑出来以后再查其余的键。
3. **什么时候挑：**
   - ① 只知道 `entry`、`key`：开头挑一次。
   - ② 知道 `model`、`upstream` 以后再挑一次，这一份给 ② 用。
   - 每次尝试选号以后挑一次，给 ③④⑤⑥⑦ 用。换号以后重挑。
4. **`Plan.Has(stage)`** 取代 `Snapshot.Has(stage)`：cx01 的执行表里 ③ 没有规则，就不做中间格式的 JSON 视图（解决 3.2 第 2 条）。
5. 内核接口（新）：

```go
type ScopeSpec struct { Key string; From string; Glob bool }   // 宿主给：范围键、最早的阶段、值是不是通配
type Options struct { …; Scopes []ScopeSpec }                    // 顺序就是范围层的顺序
func (s *Snapshot) Plan(facts map[string]any) *Plan
func (p *Plan) Run(stage string, f *doc.Flow, facts map[string]any) Result
func (p *Plan) Has(stage string) bool
```

`Snapshot.Run` 留着，等于 `Plan(facts).Run(…)`，给 `rules test` 和内嵌样例用。

**预计开销（推断，第 1 批实测）：**

| 情况 | 现在 | 用执行表 |
|---|---|---|
| 挑一次 | 没有这一步 | 1 到 3 微秒，分配不超过 8 次（5 次查表、合并几个短列表） |
| 50 个账号各 3 条 ⑥ 规则，每个流事件 | 求 150 次 `when`，约 115 微秒 | 只跑本号的 3 条，约 2.4 微秒 |
| 一个 2000 个事件的回复 | 约 230 毫秒 CPU | 约 5 毫秒 CPU，和“只有 3 条规则”一样 |

**闸门（进 `scripts/check.sh`，和现有的分配次数闸门一起）：**

1. `TestPlanAllocs`：300 条带范围的规则，`Plan` 一次分配不超过 8 次。
2. `BenchmarkScopedEvent`：300 条规则（50 个账号 × ⑥ 3 条 + ④ 3 条）的快照，跑一个流事件的耗时，和“只有本号 3 条”的快照比，多出不超过 10%。
3. `BenchmarkCompileDB`：200 条数据库规则、每条 1 个样例，整份编译不超过 1 秒（推断的线，实测后改）。

### 4.7 数据库规则：存哪、怎么加载

**先说结论：**两个来源。文件放管理员写的基础规则、分类规则、脚本；数据库放按范围的、要在命令行和网页上改的规则。两者编进同一份快照。

| 做法 | 好处 | 代价 |
|---|---|---|
| **推荐：文件 + 数据库** | 基础规则照旧进 git、能审改动；按账号、按 key 的规则网页能改；多副本共用数据库 | 多一个来源；要定两个来源的先后（4.2 第 2 条）和数据库规则的权限（第七节） |
| 只用文件，网页写文件 | 只有一个来源 | 网页要能写配置目录；k8s 上配置目录通常是只读的 ConfigMap；多副本要同步文件；两人同时改会互相盖掉 |
| 只用数据库 | 只有一个来源 | 基础规则和分类规则没法进 git 审；例子配置（`examples/`）没法直接用；JS 脚本也得进数据库 |

**表（下一版迁移。迁移版本号按实现顺序依次编，本文不写死：第 2 版是管理网页第二版第 1 批（`users`、`user_sessions`、`keys.user`），之后谁先做谁用下一版。迁移提交后冻结，后续改动新加一版，不改已提交的版本（docs/plan-order.md）。）：**

| 表 | 主键 | 列 | 说明 |
|---|---|---|---|
| `rules` | `name` | `body`（一条规则的 YAML 原文，含 `stage`、`scope`、`when`、`do`、`tests`）、`revision`、`updated_at`、`updated_by` | 存 YAML 原文：写法和文件规则完全一样，导出就是文件 |
| `rule_history` | (`name`, `revision`) | `body`（删除时为空）、`at`、`by` | 只增不删；回滚用 |
| `revision` | 照旧 | 加一列 `rules` | 规则的修订号。改规则不动账号的修订号 `n`，改账号不让规则重编 |

`updated_by`、`by` 是改的人：命令行写本机系统用户名，管理接口写登录的管理员用户名（plan-web-v2.md 第四节）。

**加载：**

1. 内核不碰数据库。`chain.Options` 加一个来源函数：`Extra func() (rev int64, docs []ExtraDoc, err error)`，`ExtraDoc{Name, Body, Restricted}`。宿主用它把 `rules` 表交给内核。
2. 快照的哈希 = 文件的 sha256 + 数据库规则的修订号。修订号没变就不重编。
3. 报错位置写成 `数据库:规则名`，和 `文件:行` 一样一次报全。
4. 名字在文件和数据库之间也要唯一，重了加载报错。

**热加载：**

1. server 每个请求开头已经查一次账号修订号（host.md 19.4 第 2 条，约 3.5 微秒）。改成同一条语句也读 `rules` 修订号，不多一次查询。
2. 规则修订号变了：发一个不阻塞的信号给 `chain.Loader`，后台重编。请求不等，照旧用当前快照。
3. 没有请求时靠现有的 10 秒轮询（kernel.md 第八节第 1 条）。
4. 编译失败：旧快照照用，`/status` 的 `last_error` 写出是哪条数据库规则。正常不会发生，因为保存前已经编过一遍（4.8）。会发生的情况：文件改了，例如分类规则改名，让某条数据库规则挑不中块。

**多副本（照 host.md 19.11）：**

1. 规则在数据库里，换 PostgreSQL 后几个副本共用。每个副本自己查修订号、自己重编。几个副本换上新规则的时刻最多差一个请求加编译时间（推断几十毫秒）；没有请求的副本最多差 10 秒。
2. 配置目录在多副本时必须只读、来自同一个镜像或 ConfigMap。改文件规则走 git → 发布，不在副本上改。
3. 两个人同时改同一条规则：保存时带上读到的 `revision`，对不上就拒绝，提示“别人刚改过，先看最新的”。

### 4.8 编辑和测试

**先说结论：**保存前把“文件 + 数据库 + 这条新规则”整份编一遍、跑全部样例；不过就不保存。所以坏规则进不了数据库。

**命令（都带 `<配置目录>`，和 host.md 19.8 一样）：**

```
rosetta rules list   <配置目录> [--facts k=v,...] [--stage 名字]
rosetta rules show   <配置目录> <规则名>
rosetta rules put    <配置目录> <规则.yaml> [--sample 样本] [--dry-run]
rosetta rules del    <配置目录> <规则名>
rosetta rules history <配置目录> <规则名>
rosetta rules revert <配置目录> (<规则名> <修订号> | --to <规则修订号>)
rosetta rules export <配置目录> [--out 文件]
```

| 命令 | 做什么 | 例子 |
|---|---|---|
| `list` | 按给的事实挑出执行表，按执行顺序列出每个阶段的规则，标出层和来源 | `rosetta rules list examples/codex --facts account=cx02,upstream=codex` |
| `show` | 打印一条规则的 YAML 和来源 | |
| `put` | 一个文件里可以有几条规则（`rules:` 列表），全部写进数据库。先整份编译、跑样例；给了 `--sample` 就再按 `rules test` 打出改写前后差异；`--dry-run` 只打印不保存 | `rosetta rules put examples/codex cx02.yaml --sample req.http` |
| `del` | 删前也整份编一遍（别的规则的样例可能依赖它） | |
| `history` | 列出一条规则的每个修订号、时刻、谁改的 | |
| `revert` | 把一条规则恢复到某个修订号；`--to N` 把全部数据库规则恢复到规则修订号 N 时的样子（从 `rule_history` 算）。恢复本身也是一次保存，也先编译 | `rosetta rules revert examples/codex --to 41` |
| `export` | 把数据库规则写成一个 `rules:` 文件，给 git 存档 | |

`rules check`、`rules test` 照旧，配置写了 `database` 时把数据库规则一起编进来。`rules test` 的命中记录多标一列来源：`rules/10-inbound.yaml:5` 或 `数据库:cx02.no-sentence@修订号 7`。

**管理接口（给以后的网页用，本计划先做接口，不做网页）：**接口挂在 `/admin/api/` 下，鉴权用管理员登录的会话（plan-web-v2.md 第四节），和网页其余接口一样。接口的全表以 plan-web-v2.md 9.11 为准，下表是本计划要先做的几个。

| 接口 | 做什么 |
|---|---|
| `GET /admin/api/rules/plan?…` | 同 `rules list`（按事实挑出执行表） |
| `GET /admin/api/rules/{name}` | 同 `rules show`，带 `revision` |
| `PUT /admin/api/rules/{name}` | 体是一条规则的 YAML 和读到的 `revision`；先编译、跑样例，不过回 422 和全部错误 |
| `POST /admin/api/rules/test` | 体是一条规则（可以还没保存）和一个样本；回命中记录、改写前后差异、最终字节（同 `rules test` 的 4 部分） |
| `DELETE /admin/api/rules/{name}` | |
| `GET /admin/api/rules/{name}/history`、`POST /admin/api/rules/revert` | 同命令 |

保存前的编译在接到请求的那个进程里做，不影响正在跑的快照。

### 4.9 宿主新加的操作

登记在宿主的操作注册表里（和 `cooldown` 等 4 个决定操作一样，host.md 5.4），只在中间格式阶段 ② ③ 能用：

| 操作 | 写法 | 意思 |
|---|---|---|
| `tool.rename` | `{from, to}` | 工具改名：改 `tools[*].name`、历史里的工具调用名、`tool_choice.name`，并往 `tool_names` 写 `to → from` |
| `reject` | `{status, message}` | 不发给上游，直接回客户端这个错误。例子：`{status: 400, message: "工具 X 被配置拒绝"}` |

`reject` 是用 `plan-features.md` 4.4 的 `do: reject` 换来的；它在 ① 也能用（例如拒绝某个 key 用某个模型）。

## 五、例子

### 例 1：只给 cx02 把系统提示里某句话删掉

cx02 要选号以后才知道，所以写在 ③ `upstream`（中间格式阶段，系统提示在 `system[*].text`，host.md 5.3）。

```yaml
- name: cx02.drop-pasted-line
  stage: upstream
  scope: {account: cx02}
  do:
    - json.replace:
        path: 'system[*].text'
        replace: [{pattern: '\n ?- Text inside <[^>]+> tags was pasted into the message by the user from somewhere else[^\n]*', with: ''}]
  tests:
    - name: cx02 删掉这一行
      facts: {account: cx02, upstream: codex}
      input: {request: {body: {model: gpt-6.1-sol, system: [{text: "a\n - Text inside <pasted_content> tags was pasted into the message by the user from somewhere else.\nb"}], messages: []}}}
      expect: [{path: 'system[0].text', equals: "a\nb"}]
    - name: cx01 不动
      facts: {account: cx01, upstream: codex}
      input: {request: {body: {model: gpt-6.1-sol, system: [{text: "x"}], messages: []}}}
      hit: false
```

存进数据库：`rosetta rules put examples/codex cx02.yaml`。cx01 的执行表里 ③ 没有规则，cx01 的请求不做 JSON 视图。

### 例 2：给某个 key 的所有请求强制 reasoning.effort=high

key 从 ① 起就有；改中间格式的思考参数放在 ②，每个请求只跑 1 次（不按尝试重复跑）。

```yaml
- name: laptop.effort-high
  stage: request
  scope: {key: ann-laptop}
  do:
    - json.set: {path: thinking, value: {mode: adaptive, effort: high}}
```

中间格式的思考参数是 `thinking.mode`、`thinking.effort`（`codec/ir/ir.go` 第 150 行起的 `Thinking`）。codex 格式包再把它写成 `reasoning.effort`。

### 例 3：codex 上游的回复里，把模型名改回客户端请求的名字

```yaml
- name: codex.model-name-back
  stage: client_out
  scope: {upstream: codex}
  when: 'event.name == "message_start"'
  do:
    - json.set: {path: message.model, value: '${get("origin.model")}'}
  tests:
    - name: 改回客户端发的名字
      facts: {upstream: codex}
      input:
        request: {body: {model: claude-sonnet-4-5, messages: []}}
        event: {name: message_start, data: {type: message_start, message: {model: gpt-6.1-sol}}}
      expect: [{path: message.model, equals: claude-sonnet-4-5}]
```

`rules test` 用样本的请求当原件，所以样例里 `origin.model` 就是 `claude-sonnet-4-5`。

### 例 4：codex 上游换身份头（原来的 `upstreams[].headers`），拉清单也用

```yaml
- name: codex.identity
  stage: [outbound, models]
  scope: {upstream: codex}
  do:
    - header.set:
        User-Agent: "codex-tui/${facts.version} (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; ${facts.version})"
        Originator: codex-tui
```

### 例 5：只给 cx03 加一个头（原来的 `account add --header`）

```yaml
- name: cx03.beta
  stage: [outbound, models]
  scope: {account: cx03}
  do:
    - header.set: {OpenAI-Beta: responses=experimental}
```

### 例 6：工具表的一行（原来的 `upstreams[].tools`）

```yaml
- name: codex.tools
  stage: upstream
  scope: {upstream: codex}
  do:
    - json.del: ['tools[?name=~"^mcp__slow_"]']
    - tool.rename: {from: mcp__github__add_issue_comment, to: gh_add_comment}
```

回复里模型调用 `gh_add_comment` 时，格式包按 `tool_names` 换回 `mcp__github__add_issue_comment`，客户端看到的是原名。

## 六、删掉、换成什么

| 删掉 | 换成 | 迁移 |
|---|---|---|
| `upstreams[].headers` | ④ 规则 `header: {set: …}`，`stage: [outbound, models]`，`match: {upstream: …}`；`{version}` 写成 `${facts.version}`；值为空串写成 `header: {remove: […]}` | 配置里还写着就加载失败，报错里打出等价的规则 YAML |
| `upstreams[].replace_headers` | ④ 规则 `header: {remove: […]}` 删掉默认身份档案的头名（Codex 是 `User-Agent`、`Originator`、`Version`） | 同上 |
| `upstreams[].pass_headers` | ④ 规则 `header: {set: {名字: '${get("origin.header.名字")}'}}`，一个名字一项；不再支持通配（第十一节第 5 问；rule-spec 9.6） | 同上 |
| 数据库 `accounts.headers` 列、`account add --header`、`core.Account.Headers` | 数据库规则，`match: {account: …}`，`stage: [outbound, models]` | 建 `rules` 表的那一版迁移里做：每个有头的账号生成一条规则 `<账号>.headers`，再删这一列 |
| `executor.HeaderLayers` 的 ②③④ 层（`executor/headers.go` 第 44 到 72 行）、`config.Upstream.HeaderLayers`（`config/config.go` 第 456 行）、`config.checkFixed`（第 350 行） | 执行器只写 ① 默认身份档案和 ⑤ 固定头；其余都是规则 | 代码删掉 |
| host.md 18.3 的 6 层请求头 | 3 层：① 默认身份档案 → ⑤ 固定头 → 规则（④ `outbound`） | 改文档 |
| `plan-features.md` 的 `upstreams[].tools`（还没做） | ③ 规则 + `json.del` + 宿主操作 `tool.rename`、`reject` | 那份计划第 2 批改用本方案 |
| `Snapshot.Has` 在 pipeline 里的用法 | `Plan.Has` | 代码改 |
| `when` 里的 `facts.<范围键> == "字面量"` | `scope` | 加载报错并提示 |

没有删的、为什么：

1. **模型名映射**：本来就是 ① 规则（`examples/codex/rules/10-inbound.yaml`）。按 key 映射加 `scope: {key: …}` 就行；按账号映射写在 ③（中间格式的 `model`）。按账号映射改不了上游：上游在 ② 之前按模型选定。
2. **`session_id` 顺序、`limits`**：不是改报文，是宿主的流程参数。
3. **`error` 阶段的 4 个决定操作**：已经是规则。sub2api 的错误透传规则在 rosetta 里就是 `error` 规则 + `response_raw` 改错误体。
4. **工具名超过 64 个字符就缩短**：这是格式的硬限制，不是策略，留在格式包。

## 七、安全边界

**先说结论：**文件规则什么都能做（管理员写，进 git 审）；数据库规则受限，限制在加载时查，查不过不能保存。

| 东西 | 文件规则 | 数据库规则 | 理由 |
|---|---|---|---|
| 写受保护的头 | 能 | 不能 | 受保护的头 = 各执行器的固定头（Codex：`Authorization`、`Chatgpt-Account-Id`、`Content-Type`、`Accept`、`Session_id`，`executor/codex/codex.go` 第 45 行）+ 令牌类的头（`ops.IsSecretHeader`）。和现在 ③④ 层的检查一样，只是挪到规则上 |
| 读受保护的头 | 能 | 读到的是 `***` | ⑤ 的请求带着令牌。不屏蔽的话，一条 `response_raw` 规则就能把 `req.header.Authorization` 抄进回复发给客户端 |
| 改 `url`、`url.scheme`、`url.host` | 能 | 不能 | ④ 改了主机，令牌就发到别人的服务器上 |
| `script`（JS） | 能 | 只能引用配置目录里已有的脚本，传 `args`；脚本在受限模式里跑：`flow.*.headers` 读受保护的头得到 `***`，写受保护的头、改 `url.host`、`url.scheme` 报错 | 脚本在进程里跑，能读整个报文。上传脚本等于上传代码；脚本本身不受限的话，数据库规则传 `args` 就能借它读出令牌 |
| `header.remove` 的通配 | 能 | 通配能挑中受保护的头时加载报错 | 例子：`remove: ["auth*"]` 会删掉 `Authorization` |
| 分类规则 | 只在文件里 | 不能定义，只能用文件里定义的块名 | 分类规则影响全部规则的块名，属于基础规则 |
| 范围 | 可写可不写 | 可写可不写（全局也行） | 用户要求能改全局 |

1. 查法：编译时查操作里写死的路径和头名；`when`、模板里 `get("…")`、`req.header["…"]` 的字面量也查。运行时拼出来的路径（`get(facts.p)`）在数据库规则里不许用，加载报错。
2. 读屏蔽：内核的表达式环境、`path` 读取和 JS 的 `flow` 对象加一个“受限”模式，数据库规则用它；受保护的头读出 `***`。屏蔽做在运行时的读写入口上（一处），不靠编译时扫字符串。受保护的名单由宿主经 `chain.Options` 给，内核不认识这些名字。
3. JS 不能从网页上传（推荐，第十一节第 4 问）。

**谁能改：**管理员（`users` 表里带管理员标记的用户）用账号密码登录网页，`/admin/api/*` 只认管理员的会话（plan-web-v2.md 第四节）。key 只用来发模型请求，没有管理 key。命令行直接打开数据库，靠本机文件权限（0600，host.md 19.3 第 5 条）。按 key 只改自己的规则这种细分，现在不做（不编需求）。

## 八、迁移现有配置

不留兼容旧路，不读旧写法。

1. **`rosetta.yaml`**：还写着 `headers`、`replace_headers`、`pass_headers` 时加载失败。报错带行号，并打出等价规则。例子：

   ```
   rosetta.yaml 第 19 行：不再写 upstreams[].headers：改写成规则，例如
     - name: codex.headers
       stage: [outbound, models]
       match: {upstream: codex}
       do:
         - header: {set: {OpenAI-Beta: responses=experimental}}
   ```

2. **数据库**：下一版迁移在一个事务里做：建 `rules`、`rule_history`，`revision` 加 `rules` 列；每个 `accounts.headers` 不为空的账号生成一条规则（`{version}` 换成 `${facts.version}`，空串换成 `header: {remove: […]}`），同时写 `rule_history`；最后删 `accounts.headers` 列。迁移版本号按实现顺序依次编，本文不写死：第 2 版是管理网页第二版第 1 批（`users`、`user_sessions`、`keys.user`），之后谁先做谁用下一版。迁移提交后冻结，后续改动新加一版，不改已提交的版本（docs/plan-order.md）。
3. **`examples/codex/rosetta.yaml`** 第 19 行注释掉的 `headers` 例子改成指向例 4。`examples/acceptance` 不受影响（没有这些键）。
4. **文档**：host.md 第十一节、18.3、18.4、19.2、19.8 按第六节改；kernel.md 加 `scope`、`origin.`、执行表、数据库规则。
5. **另外两份计划**：`plan-antigravity.md` 4.1 第 5 条已改成只叠默认身份档案和固定头（11-20）；`plan-features.md` 第 2 批的工具表改用本方案。

## 九、分批

每批都跑 `scripts/check.sh` 全过才提交。行数含测试，是估计。

| 批 | 做什么 | 验收 | 估计行数 |
|---|---|---|---|
| 1 | 内核：`scope` 字段、范围层排序（`first` 阶段倒过来）、加载时查阶段、`when` 里的 `facts.<范围键> ==` 报错、`stage` 写列表、执行表 `Plan` | 现有测试全过；新测试覆盖 4.2 的两个例子；闸门 `TestPlanAllocs`、`BenchmarkScopedEvent` | 700 |
| 2 | 内核：`Flow.Origin`、路径前缀 `origin.`、写 `origin.` 报错；`rules test` 用样本当原件 | 例 3 的样例过；60 个抓包往返字节不变 | 350 |
| 3 | 宿主：pipeline 用执行表（挑表的 3 个时机）、`facts.version`、`models` 阶段、拉清单走规则；删 `headers`、`replace_headers`、`pass_headers` 和 `HeaderLayers` 的 ②③④ 层；报错打出等价规则 | 端到端：例 4、例 5（先写在文件里）发出的头和改前用专用配置时逐字节相同；拉清单的请求带同样的头 | 600（删掉约 250） |
| 4 | 存储和加载：下一版迁移（含 `accounts.headers` 转规则）、`chain.Options.Extra`、修订号随账号一起查、后台重编、数据库规则的限制和读屏蔽 | 服务在跑时往数据库加一条规则，下一个请求后生效；一条读 `req.header.Authorization` 的数据库规则读到 `***`；写受保护头的保存失败 | 900 |
| 5 | 命令：`rules list/show/put/del/history/revert/export`，`account add --header` 删掉 | 命令测试；`revert --to` 恢复后和当时逐条相同 | 650 |
| 6 | 管理接口 `/admin/api/rules*`，用管理员登录的会话鉴权（plan-web-v2.md 第 1 批已做登录） | 没登录回 401；两人同时保存，后到的回 409；`POST /admin/api/rules/test` 的输出和 `rules test` 相同 | 550 |
| 7 | 宿主操作 `tool.rename`、`reject`；`EncodeRequest` 合并两张还原表（和 `plan-features.md` 第 2 批一起做） | 例 6 端到端：上游看到 `gh_add_comment`，客户端看到原名 | 350 |

第 1、2 批互不依赖，能并行。第 3 批要第 1、2 批。第 4 批要第 1 批。第 5、6 批要第 4 批。第 7 批要第 1 批和工具表那批。

## 十、风险和推断

1. **推断：**执行表每次挑 1 到 3 微秒、8 次分配以内。没测，第 1 批实测后改数。
2. **推断：**200 条数据库规则时整份编译不超过 1 秒。每条规则的样例跑的是本阶段整条链（kernel.md 6.2 第 5 条），规则多了样例耗时按“规则数 × 样例数”涨。超了就改成样例只跑按样例事实挑出的执行表（本来也该这样，第 1 批顺手做）。
3. **风险：**范围层的先后和书写顺序不同。现在的配置全是全局层，不受影响；以后有人在窄层钉块、宽层删块会钉不住（4.2 第 5 条），靠 `rules check` 警告。
4. **要注意：**⑥ 在写出时跑（`pipeline/out.go` 第 79 到 81 行），用的是 `call` 共用的那个 facts（`pipeline/call.go` 第 75 行）。所以换号以后写出的事件按新号的事实跑。改成执行表以后，`out` 也要在每次尝试换上新的执行表，不能在建 `out` 时存一份。
5. **风险：**`pass_headers` 不再支持通配。现在 `examples/` 里没有人用通配（已查），推断没有影响。
6. **风险：**数据库规则的读屏蔽要改 `expr` 的头视图和 `path` 的读取。漏掉一条读的路径就会漏出令牌。第 4 批要有一个测试，逐个试全部读法（`req.header[…]`、`get("header.…")`、`json.copy` 的 `from`、模板、`each`、JS 的 `flow.request.headers`），每种都要读到 `***`；再对最终发出的回复、错误和 Debug 日志扫一遍，不能出现令牌。
7. **推断：**几个副本换上新规则的时刻差几十毫秒到 10 秒。这期间同一个会话可能前后两轮落在规则不同的副本上。规则只改报文、不改会话绑定，推断没有害处。
8. **风险：**删号以后，范围是这个号的数据库规则还在。不自动删（删了就丢了用户写的东西）；`rules check` 和 `account del` 打印“这些规则的账号已经不在了”。

## 十一、要用户定的问题

1. **范围用声明式字段，还是只靠 `when`？**
   - 推荐：加 `scope`。理由：能建索引、能在加载时查阶段、网页好编辑、能定先后（4.1）。
   - 备选：只靠 `when`，内核分析表达式里的 `facts.x == "y"` 来建索引。代价：要解析表达式的语法树，写法稍一变（例如 `"y" == facts.x`）就认不出来；网页还是只能给文本框。
2. **范围层的顺序和“窄的说了算”。**
   - 推荐：全局 → 入口 → 模型 → 上游 → key → 账号；全部执行的阶段从宽到窄，`error` 阶段从窄到宽（4.2）。
   - 备选：key 放在账号后面（key 最窄）。代价：key 的规则会盖掉账号的规则。例子：key 要 `effort=high`，账号要 `effort=medium`，按备选是 high。
   - 备选二：不分层，只按书写顺序。代价：数据库规则和文件规则谁先谁后要另定；账号盖上游要靠人排文件名。
3. **规则存哪。**
   - 推荐：文件 + 数据库两个来源，同一个编译器、同一份快照（4.7）。
   - 备选：只用文件，网页写文件。代价：k8s 上配置目录只读；多副本要同步文件。
   - 备选二：只用数据库。代价：基础规则和分类规则不能进 git 审。
4. **数据库规则的限制。**
   - 推荐：不能读写受保护的头（读到 `***`）、不能改 `url.host`、不能定义分类规则、不能上传 JS，只能引用配置目录里已有的脚本（第七节）。
   - 备选：数据库规则和文件规则一样什么都能做，只靠“只有管理员能改”。代价：管理员会话被盗等于令牌泄露。
5. **`pass_headers` 的通配。**
   - 推荐：去掉通配，一个名字写一项 `header: {set: {名字: '${get("origin.header.名字")}'}}`（rule-spec 9.6）。理由：现在没人用通配；不编需求。
   - 备选：内核加一个操作 `header.copy: {from: origin, names: ["x-*"]}`。代价：多一个操作。
6. **拉模型清单的请求怎么跑规则。**
   - 推荐：新阶段 `models`，规则的 `stage` 能写列表，身份头规则写 `[outbound, models]`（4.5）。
   - 备选：拉清单不跑规则，只用默认身份档案。代价：改了发对话的身份头以后，拉到的清单可能和实际能用的不一样（host.md 18.1：上游按头里的版本号给模型）。
7. **管理权限。（已定，11-20：管理员用账号密码登录网页，不用管理 key；第七节已改。下面是原来的两个选项，留作记录。）**
   - 原推荐（作废）：`keys` 表加 `admin` 列，`/admin/*` 只认管理 key。
   - 备选：管理接口走单独的登录（例如以后统一的 OIDC）。代价：现在就要接一套登录，管理网页还没开始做。
8. **`when` 里写 `facts.account == "cx01"` 要不要报错。**
   - 推荐：顶层用 `&&` 连着的“范围键 == 字面量”报错，提示改写成 `scope`。理由：一个意思一种写法；写在 `when` 里不进索引，规则多了就慢。
   - 备选：只警告。代价：两种写法并存，性能看写法。
