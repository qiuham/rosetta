# rosetta 改成 core + sdk 分层：Go 一个进程

写于 2026-11-23（北京时间）。本文由 Rust 版设计（原 `docs/plan-rust-core.md`）改写成 Go 版。只读调研写成，没有改代码，没有发上游请求。
同日按两家外审（`core-sdk-review-openai.md`、`core-sdk-review-ds.md`，不在仓库里）的一致意见修改。每处改了什么，见第十六节。
标记：**[实测]** 是已有试验报告里的数；**[推断]** 是按数据或文档推的，要实测；**[没核实]** 是只看了文档、没跑过。

---

## 一、用户已定

下面是用户定的，本文只写“怎么做”，不再讨论“做不做”。和 Rust 版冲突的地方，以这里为准。

| 号 | 决定 | 一句话例子 |
|---|---|---|
| 定 1 | 全部用 Go，一个进程。不用 Rust、不用 Pingora，没有控制面和数据面之间的协议。Go 标准库就是底座 | 401 以后，同一个进程里直接调刷新函数，不发跨进程消息 |
| 定 2 | 包分层：`core`、`sdk` 不导入任何业务包，由编译检查保证，别的 Go 项目能直接用；`llm` 是应用层；转换器一种格式一个；业务包管账号、用户等 | 别的项目拿 `core` + `sdk` 做“XML 接口转 JSON 接口”的网关 |
| 定 3 | Rust 版通用的部分照用：三层职责、通用信号、节点和凭据和粘性和重试和摘除的数据模型、SDK 内容和 6 条外审要求、三关才生效、无缝换进程、刷新租约、性能口径、迁移步骤。删掉 xDS 协议、Pingora、跨进程刷新时序 | 主进程 + 工作进程已在分支 `worktree-agent-a7fe4abcbb9963583` 实现并实测 |
| 定 4 | YAML 只放值，不放逻辑。每个选项由 Go 代码声明。YAML 里有没声明的字段，就拒绝加载。选项改了马上生效；Go 改了要编译、过关才生效 | 改 `thinking_level: HIGH` 马上生效；改工具清洗代码要编译 |
| 定 4a | SDK 提供通用选项，每个转换器都能用：请求头、系统提示、模型名映射、默认参数、客户端版本号、错误表。转换器只声明额外选项 | Antigravity 额外声明 `max_output_tokens` |
| 定 4b | 三层配置：转换器默认值 → 上游配置 → 账号配置，后面的盖前面的。账号 = 转换器 + 配置 + 凭据 | 账号 ag02 把 `thinking_level` 改成 `LOW`，只影响 ag02 |
| 定 4c | 网页按选项的类型自动生成表单：从 Go 结构生成 JSON Schema（描述 JSON 结构的标准格式） | `thinking_level` 是枚举，网页显示下拉框 |
| 定 5 | 默认完全照官方客户端的原生请求组装。报文结构在 Go；会随官方版本变的值放 YAML 默认值。每个上游按版本存一份官方抓包，“对照官方报文”作为第四关 | Antigravity 照 agy 1.5.13；Codex 照 Codex 命令行 |
| 定 5a | Antigravity 号被 Google 停用，申诉中。号恢复前不发任何请求、不抓新包，只用 11-20 抓的 agy 1.5.13 包 | 第四关对 Antigravity 只跑离线对照 |
| 定 6 | YAML 规则引擎退役，用通用选项和错误表替代 | 删触发句改成 `system_prompt.remove` 选项 |
| 定 7 | 不自造语言；不加对冲选项、不留兼容旧路；概念少 | 模板语言、规则表达式都不进新代码 |

**定 2 和定 4a 怎么一起落实**（两家外审都指出，按字面两条冲突）：系统提示、模型名映射、默认参数、客户端版本号、错误表都是大模型概念。放进 `sdk`，`sdk` 就懂了大模型，违反定 2。落实办法：

1. `sdk` 只给通用的东西：选项声明、加载、校验、生成 Schema 的机制，加上请求头选项 `headers`。
2. 大模型的通用选项（系统提示、模型名映射、默认参数、客户端版本号、错误表）由 `llm` 声明，叫 `llm.Common`。
3. 每个大模型转换器都嵌 `sdk.Common` 和 `llm.Common`。所以对大模型转换器来说，定 4a 的“每个转换器都能用”不变。

**例子：**一个“XML 接口转 JSON 接口”的网关只嵌 `sdk.Common`，表单里只有 `headers`，没有系统提示。

---

## 二、结论

1. **一个 Go 进程，分五层包。** `core`（通用 HTTP 转换核心）、`sdk`（写转换器的接口和工具）、`llm`（中间格式和大模型通用选项）、转换器、业务。`core` 和 `sdk` 不导入后三层，`scripts/check-layers.sh` 在每次编译时检查。仓库外另有一个独立的 Go 模块，导入 `core` 和 `sdk` 编得过、跑得通，证明能复用（4.5）。
2. **核心机制照搬 Rust 版的设计，换成 Go 写法。** 转换器接口用 Go 泛型；信号、节点、粘性、重试、摘除的数据结构不变。控制面协议换成一个函数调用：业务包把配置拼成一份快照，调 `core.Server.Apply`，原子替换。
3. **转换器接口按“一次尝试”定合同**（5.2、5.3）。`Build` 生成请求，同时交出这次尝试专用的读者；读者带着 `Build` 产生的私有状态（工具名还原表、模型名、操作等）。上游回复头一到，核心调一次 `ReadHead`，不论状态码。上游传输方式和客户端回复方式分开。Codex、Anthropic（API key、订阅）、Antigravity、DeepSeek 的现有行为逐项核对过（5.3 的核对表）。
4. **令牌刷新在同一个进程里做，失败有合同**（5.6）。刷新结果分四类，用类型表示；请求的等待和共享的刷新各有期限；凭据、租约、摘除都按“节点 + 节点世代”记。
5. **选项是 Go 结构加标签。** 一份声明同时用于：YAML 加载（拒绝没声明的字段）、校验、生成 JSON Schema、网页表单。错误表只写“状态码 + 错误码 → 信号预设的名字”，信号预设在 Go 里（6.3）。
6. **每个转换器默认照一个官方客户端组装报文。** 第四关“对照官方报文”比真正写到线上的字节，不比转换器交出的结构（7.4）。**删安全提示不是默认行为，也不是任何一关的成功条件**（6.7）。
7. **四关用同一份不可变的产物跑**（9.3）。第二关管旧行为不变，第四关管照官方的新默认，两关分开验收；性能对固定的手写基线比（第十节）。
8. **从现有 Go 代码改，不重写，第 1 步缩小**（第十一节）。第 1 步先把现有手写转换器接到新核心上，行为不变；第 2 步才改成照官方的默认值。
9. **6 个问题已定（11-23）**，见第十三节：第 1、2、6 题照推荐（两家都同意）；第 3、4、5 题用户选乙（OpenAI 方案）。

---

## 三、词表（本文固定叫法）

| 叫法 | 意思 | 例子 |
|---|---|---|
| 核心（`core` 包） | 通用 HTTP 转换引擎，不懂任何上游 | 收请求、挑节点、发上游、转回复流 |
| SDK（`sdk` 包） | 写转换器用的通用工具：选项声明机制、JSON 读写、SSE（服务器发送的事件流）读写、错误表查法、测试工具 | `sdk/sse` 的分帧器 |
| 应用层（`llm` 包） | 大模型这一类应用共用的东西：中间格式、大模型通用选项、大模型专用工具 | `llm/ir.Request`、`llm.Common` |
| 转换器 | 用 SDK 写的一种格式的转换代码，分入口转换器和上游转换器 | `conv/codex`（上游）、`conv/claude`（入口） |
| 中间格式（IR） | 入口和上游之间的统一表示，N 个入口加 M 个上游都经过它 | `ir.Request{Model, Messages, Tools, …}` |
| 中间值 | 核心对中间格式的叫法：核心只搬运，不看里面 | 核心的类型参数 `M` |
| 操作 | 一个请求要做哪件事；空串是对话。核心只转交 | `count_tokens`（数 token，转给上游） |
| 直通 | 请求或回复不经中间格式，改原文后发出或原样写回。请求和回复分开定 | Claude Code → Anthropic key 号 |
| 上游传输方式 | 发给上游的请求要流式还是非流式回复 | Codex 后端只收流式 |
| 客户端回复方式 | 客户端要流式还是非流式回复 | `codex exec` 发的非流式 Responses 请求 |
| 尝试读者 | `Build` 交出的、只给这一次尝试用的读回复的对象；带着 `Build` 产生的私有状态 | Codex 的读者带工具名还原表 |
| 分帧器 | 把上游回复的字节切成一个个事件的对象，由转换器选；核心不懂 SSE | `sdk/sse` 的分帧器；非流式时整个报文体是一个事件 |
| 选项 | 转换器在 Go 里声明的一个可配置值，有类型、默认值、说明、校验 | `thinking_level`，枚举，默认 `HIGH` |
| 通用选项 | 每个转换器都有的选项：`sdk.Common`（所有转换器）和 `llm.Common`（大模型转换器） | `headers`、`model_map` |
| 信号预设 | Go 里登记的一个有名字的信号，错误表只写它的名字 | `usage_limit` = 换节点 + 摘除到重置时刻 |
| 官方抓包 | 官方客户端发给上游的真实请求，按上游和客户端版本存在私有目录 | agy 1.5.13 的 `streamGenerateContent` 请求 |
| 产物 | 一份不可变的源码快照，加上固定的依赖、工具链、测试材料，以及从它编出的程序。四关都用同一份产物跑 | 产物 `a91c…`：源码哈希、依赖清单、对照集版本、程序 |
| 固定基线 | 性能对比用的、不随换版变的程序 | `main`（`860a9eb`）的手写链路 |
| 节点 | 核心里的一个上游目标：地址 + 转换器 + 选项 + 权重。业务里一个账号对应一个节点 | 节点 `cx01`：`chatgpt.com`，转换器 `codex` |
| 节点世代 | 同一个节点编号删了又建，世代加 1 | 账号 `cx01` 删掉重建，世代从 3 变 4 |
| 节点池 | 一组可以互相替换的节点 | 池 `codex`：`cx01`、`cx02` |
| 凭据 | 核心发请求前填进请求头的秘密值，转换器看不到 | `Authorization: Bearer eyJ…` |
| 凭据槽 | 转换器在请求头里留的位置，核心把凭据填进去；分必填、可省两种 | agy 的 `Authorization` 排在第 4 个头 |
| 快照 | 业务包拼好、交给核心的一整份配置：路由、池、节点 | 第 41 版快照 |
| 路由 | 入口路径 + 路由键 → 节点池 + 路由属性 | `/v1/messages` + `gpt-6.1-sol` → 池 `codex` |
| 路由键 | 入口转换器从请求里取的、用来查路由的字符串 | Claude 请求体的 `model` |
| 粘性键 | 入口转换器从请求里取的、让同一会话落在同一节点的字符串；核心再按调用方和池隔开 | `X-Claude-Code-Session-Id` 的值 |
| 信号 | 上游转换器把上游错误翻成的通用决定 | `{换节点, 摘除 60 秒}` |
| 摘除 | 节点在一段时间内不参加挑选 | `cx02` 摘除到 11-23 18:00 |
| 尝试 | 一个请求对一个节点的一次发送 | 第 1 次 `cx01` 回 429，第 2 次 `cx02` |
| 可写出 | 转换器告诉核心“从这个事件起可以写给客户端了” | Codex 的第一个文字增量 |
| 已提交 | 核心真的把回复头或第一个字节写给了客户端；之后不能再换节点 | 写出第一个文字块以后 |
| 计量 | 上游转换器从回复里取出的数字，核心只转交，不懂含义 | `{input_tokens: 5210}` |
| 主进程、工作进程 | 主进程只持有监听套接字、拉起工作进程；工作进程处理请求 | 换转换器时起新工作进程，旧的做完手上的请求再退 |
| 排空 | 旧工作进程停止接新连接，做完手上的请求再退 | 换版时旧进程排空 |

本文不再用 Rust 版的“样式”。同一个格式的不同登录方式，做成两个转换器，共用一个包里的代码；同一个转换器的账号之间的差别，用选项表达。例子：`anthropic-key` 和 `anthropic-sub` 是两个转换器，都在 `conv/anthropic` 包里。

“可写出”和“已提交”是两件事。转换器报可写出，核心才开始写；写成功以后才算已提交。例子：转换器报可写出以后，客户端连接已经断了，写失败，这时还没提交。

---

## 四、包分层

### 4.1 五层各管什么

| 层 | 包 | 管 | 不管 | 例子 |
|---|---|---|---|---|
| 核心 | `core` | 收发 HTTP、读全请求体、按路由选池、挑节点、填凭据、重试循环、摘除、等新凭据、回复流先攒后写、超时、看门狗、主进程和工作进程、有序写请求头 | 报文字段的意思、错误码的意思、令牌怎么来、SSE 的行格式 | 收到信号 `{换节点}`，把 `cx01` 加进本请求的排除表，挑 `cx02` |
| SDK | `sdk/...` | 选项声明和加载机制、`headers` 选项、JSON 只读树和写出器、SSE 分帧和写出、错误表查法、测试工具 | 任何格式、任何上游、任何大模型概念 | `sdk/opt` 加载三层 YAML 并校验 |
| 应用层 | `llm/...` | 中间格式、大模型通用选项 `llm.Common`、事件构造器、工具 schema 清洗、工具名缩短、签名打包、会话值 | 具体上游的报文 | `llm/ir.Event` |
| 转换器 | `conv/...` | 请求转换、照官方组装、取路由键和粘性键、选分帧器、错误翻成信号、取计量、写错误回复 | 挑哪个节点、令牌原文、存什么 | Codex 回 429 + `x-codex-primary-used-percent: 100` → `{换节点, 摘除到重置时刻}` |
| 业务 | `store`、`admin`、`catalog`、`auth` 等 | 用户、客户端密钥、账号、OAuth 登录和刷新、冷却记录、用量、请求记录、网页后端、存储、拼快照、模型清单 | 每个请求怎么转、怎么重试 | 刷新 `cx01` 的令牌，写第 8 版凭据 |

### 4.2 导入规则和编译检查

| 包 | 能导入 | 不能导入 |
|---|---|---|
| `core` | Go 标准库；白名单里的第三方库：`golang.org/x/net`、`go.yaml.in/yaml/v3`（主进程读 `listen`） | `sdk`、`llm`、`conv`、业务包 |
| `sdk` | 标准库、`core`；白名单：`go.yaml.in/yaml/v3`、`invopop/jsonschema`、`santhosh-tekuri/jsonschema` | `llm`、`conv`、业务包 |
| `llm` | 标准库、`core`、`sdk` | `conv`、业务包 |
| `conv/*` | `core`、`sdk`、`llm`、标准库的白名单（9.2） | 业务包、别的转换器包（共用代码放 `llm` 或同一个包） |
| 业务包 | 全部 | — |

白名单按实际用到的依赖写。`refraction-networking/utls`（TLS 指纹）现在不进白名单，等做 TLS 指纹时再加（第十一节“以后再做”）。

**怎么检查：**新加 `scripts/check-layers.sh`。它用 `go list -deps -json ./core/... ./sdk/...` 列出依赖，出现上表不许的包就失败。转换器的标准库白名单只查转换器包自己的直接导入；`core` 自己导入的 `net/http` 不算到转换器头上。检查按实际构建用的构建标签跑。`check.sh` 调它，每次编译都跑。

**例子：**有人在 `core/attempt.go` 里 `import "rosetta/store"`。`check-layers.sh` 报“core 导入了业务包 store”，编译检查不过。

### 4.3 核心里允许出现的概念

只有下面这些。代码评审时，`core` 里出现别的业务词就退回。

| 概念 | 说明 |
|---|---|
| 请求、回复、请求头、报文体 | HTTP 本身；请求头是有序列表，保留大小写 |
| 事件、分帧器 | 事件是回复里的一段，由转换器选的分帧器切出来；核心不懂切法 |
| 路由、路由键、路由属性 | 路由键是不透明的字符串；路由属性是不透明的键值 |
| 操作 | 不透明的字符串，核心只转交 |
| 节点、节点世代、节点池、节点属性、权重 | 节点世代：同一个编号删了又建，世代加 1 |
| 选项 | 核心只把它当 `any` 交给转换器，不看里面 |
| 凭据、凭据版本、凭据槽 | 凭据是“请求头名 → 值”的列表 |
| 粘性键 | 不透明字符串 |
| 尝试、尝试读者、重试、排除、预算 | 次数、总时长、重试占比上限 |
| 摘除 | 节点 + 截止时刻 + 原因文字（原因只用于日志） |
| 信号 | 5.4 的固定结构 |
| 可写出、已提交 | 转换器报可写出；核心写成功才算已提交 |
| 中间值、中间事件 | 两个类型参数，核心只搬运 |
| 重试标记 | 转换器自己起名的字符串，只回给同一个转换器 |
| 计量 | 名字 → 整数，带累加或替换、按尝试或按请求，核心只转交 |
| 调用方 | 业务包认出的来访身份，核心只转交 |
| 快照、快照版本 | 一整份配置，原子替换 |
| 主进程、工作进程、就绪、排空 | 无缝换进程 |

**不允许出现的词：**账号、订阅、OAuth、令牌刷新、模型、token、思考块、工具、429 的含义、SSE 的行格式、任何上游或格式的名字。

**例子：**现在的 `core/core.go` 里有 `FormatClaude`、`AuthOAuth`、`Account`。这些都是业务词，搬到 `llm` 和业务包，`core` 包名让给新核心。

### 4.4 和现有代码的对应

| 现有（`main`，`860a9eb`） | 去哪 | 说明 |
|---|---|---|
| `server`、`pipeline` | `core` | 尝试循环、先攒后写、看门狗搬进核心；业务判断搬进转换器 |
| `pool/pool.go` | `core` 的节点池 + 业务的冷却记录 | 冷却原因只留在业务和信号的原因文字里 |
| `core/core.go` | `llm`（格式名）、业务（账号） | |
| `codec/ir`、`codec/toolname.go`、`codec/tokens` | `llm` | |
| `internal/doc`（只读树、写出） | `sdk/jsonv`、`sdk/jsonw` | 只读树已经是“按需解析”的写法，照搬 |
| `codec/claude`、`codec/responses`、`codec/antigravity` | `conv/claude`、`conv/responses`、`conv/antigravity` | |
| `executor/*` 的地址、身份请求头、请求体修正（例如 `executor/openai/wire.go` 的 `codexWire`） | 转换器 | 身份值变成选项 |
| `executor/compatible`（DeepSeek、Kimi 这类 API key 兼容接口） | `conv/compatible`：`compatible-claude`、`compatible-responses` 两个转换器 | 各家差异现在写在规则里，迁到选项和错误表（6.7）；DeepSeek 照官方默认另做（第十一节第 2 步） |
| `executor/headers.go` 的 6 层请求头 | 通用选项 `headers` + 三层配置 | 6 层合成 3 层（6.4） |
| `executor/oauth`、`executor/*` 的刷新 | 业务包 `auth` | 实现 `core.Credentials` |
| `executor/transport.go`、连接层 | `core` | 连接池、TLS 档案、有序写头；沿用 `c5529f6`（只走 HTTP/1.1 时 TLS 握手也只声明 `http/1.1`） |
| 模型清单（`/v1/models`）、本地数 token | 业务包的应用路由 | 不发上游，不走尝试循环（5.2） |
| `internal/chain`、`expr`、`ops`、`plugin`、`path`、`blocks` | 删掉 | 规则引擎退役（6.7）。`blocks` 里切系统提示的功能如果还要，改成通用选项的匹配（问题 4） |
| `master/`（分支 `worktree-agent-a7fe4abcbb9963583`） | `core` | 主进程 + 工作进程 |
| 刷新租约（同一分支，`175360a`） | 业务包 `auth` | 同进程直接调 |
| `store`、`admin`、`web`、`catalog` | 业务 | |

### 4.5 “别的项目能用”怎么证明，范围多大

**怎么证明：**仓库外放一个独立的 Go 模块 `rosetta-sdk-example`，只导入 `core` 和 `sdk`，不导入 `llm`、`conv`、业务包。它做 `json-rename`：请求体的 `a` 字段改名成 `b`，回复反过来。验收：

1. 这个模块 `go build`、`go test` 都过，测试里起本机假上游，跑通一次请求和回复。
2. `go list -deps` 列出的依赖里没有 `llm`、`conv`、业务包。
3. 它只靠导出的接口编得过；用到 `core/internal/` 就编不过，正好证明接口够用。

**模块路径：**别的项目要 `go get`，`go.mod` 的模块名 `rosetta` 要改成一个能下载的地址。地址提交前报给用户（第十四节）。

**第一期的范围：**只支持“整段读请求、整段发上游”的转换（请求体上限 32 MB）。上传大文件、代理下载这类边读边转的场景不在范围。文档和 README 都这样写，不把“通用”说大。

---

## 五、核心的接口

### 5.1 一个请求的阶段

```mermaid
sequenceDiagram
  participant C as 客户端
  participant K as 核心
  participant E as 入口转换器
  participant U as 上游转换器
  participant B as 业务包
  participant Up as 上游
  C->>K: POST /v1/messages
  K->>B: ① 认调用方（业务包实现的接口）
  K->>K: 读全请求体（上限 32 MB）；取当前快照
  K->>E: ② Inspect → 路由键、粘性键、操作、客户端回复方式
  K->>K: ③ 选路由：路由键 → 节点池
  loop 每次尝试（④）
    K->>K: 挑节点（排除、摘除、粘性、权重）
    K->>B: 取凭据
    K->>U: Mode → 请求、回复各自直通还是转换
    K->>E: 需要时 Decode → 中间值（一个请求只解一次）
    K->>U: Build → 请求 + 尝试读者
    K->>K: 填凭据槽、按顺序写头、发上游
    Up->>K: 回复头
    K->>U: 读者.ReadHead(状态码, 回复头) → 计量、分帧器
    alt 2xx
      loop 每个事件（⑤）
        K->>U: 读者.Feed → 中间事件、可写出、失败、计量
        K->>E: Write 或 WriteRaw → 客户端事件
        K->>C: 可写出后写；写成功才算已提交
      end
    else 非 2xx（⑥）
      K->>U: 读者.Classify → 信号 + 给客户端的错误
      K->>B: 有 credential_invalid 时调 Credentials.Invalid
      K->>K: 摘除、换节点或回错
    end
  end
  K->>B: ⑦ 收尾：请求记录、计量、摘除、结局
```

| 阶段 | 核心做什么 | 调哪个方法 | 例子 |
|---|---|---|---|
| ① 收请求 | 让业务包认调用方；读全请求体；取当前快照 | `Callers.Lookup` | 密钥找到调用方 `alice`；读 180 KB 请求体；用第 41 版快照 |
| ② 看请求 | 让入口转换器只读几个字段 | `Entry.Inspect` | 路由键 `gpt-6.1-sol`，粘性键 `1f2e…`，操作为空（对话），客户端要流式 |
| ③ 选路由 | 路由表查键 | 无 | 池 `codex`，属性 `upstream_model=gpt-6.1` |
| ④ 尝试 | 挑节点；问上游转换器这次怎么走；需要时解码一次；生成请求和尝试读者；填凭据；发 | `Upstream.Mode`、`Entry.Decode`、`Upstream.Build` | 挑 `cx01`；生成 Codex 请求体和带工具名还原表的读者 |
| ④a 回复头 | 回复头一到就交给读者，不论状态码 | `UpstreamReader.ReadHead` | 读 `x-codex-primary-used-percent`，交出用量计量；选 SSE 分帧器 |
| ⑤ 回复流 | 按分帧器切事件；每个事件交给读者；可写出前先攒着 | `UpstreamReader.Feed`、`EntryWriter.Write` | 第一个 `content_block_start` 到了，读者报可写出 |
| ⑥ 错误 | 非 2xx 读错误体（上限 1 MB），交给读者；流里失败用 `Feed` 已给的信号，不再调 `Classify` | `UpstreamReader.Classify`、`EntryWriter.Fail` | 429 → `{换节点, 摘除 1 小时}` |
| ⑦ 收尾 | 交给业务包：请求记录、计量、摘除、结局（5.2 末尾） | `Reporter.Record` | `{alice, cx02, 尝试 2 次, 200, 正常完成, 计量 {…}}` |

**一个请求只读一份快照。**路由、节点地址、选项都从请求开始时那份快照读。重试时只换同一节点世代里的新凭据。这一条来自 Rust 版外审（`rust-core-review-openai.md` 第四节）。

**例子：**请求在第 41 版快照下开始。第 2 次尝试前，管理员改了 `cx02` 的选项（第 42 版）。这个请求仍按第 41 版的选项生成请求体；下一个请求用第 42 版。

### 5.2 转换器接口（Go 草稿）

核心对中间格式只有两个类型参数 `M`（中间值）、`E`（中间事件）。大模型应用里它们是 `llm/ir.Request` 和 `llm/ir.Event`。

```go
package core

// Header 是有序的请求头或回复头，保留大小写和重复项。
type Header []Field

type Field struct {
	Name  string   // 例："User-Agent"，原样写出
	Value string
	Slot  SlotKind // 凭据槽：NoSlot、SlotRequired（必填）、SlotOptional（凭据里有才写）
}

// Req 是读全的客户端请求。转换器只读，不改。
type Req struct {
	Method, Path, RawQuery string
	Header Header
	Body   []byte
}

type Inspect struct {
	RouteKey     string // 例：model 字段的值
	StickyKey    string // 例：会话标识；空表示不粘
	Op           string // 操作：空串是对话；例："count_tokens"
	ClientStream bool   // 客户端回复方式
}

// Entry 是入口转换器：读客户端请求，写客户端回复。
type Entry[M, E any] interface {
	Format() string                           // 例："claude"；格式名，和实现名分开
	Inspect(r *Req) (Inspect, error)
	Decode(r *Req) (*M, error)
	Writer(ins Inspect) EntryWriter[E] // 11-26 改：收 Inspect 的结果（含 Reply）
}

// EntryWriter 写客户端回复。每个方法返回写错误：客户端断开时核心停止这次请求。
type EntryWriter[E any] interface {
	Head(o Out, status int, h Header) error
	Write(o Out, evs []E) error          // 回复走转换
	WriteRaw(o Out, ev RawEvent) error   // 回复直通：原始帧照写，含换行和注释
	Fail(o Out, f Failure) error         // 未提交：回本格式的错误体，或照原状态、原文
	StreamError(o Out, f Failure) error  // 已提交：流里写错误事件
	Finish(o Out) error
}

// Upstream 是上游转换器。
type Upstream[M, E any] interface {
	Format() string                 // 例："responses"
	Options() opt.Decl              // 选项声明，见 6.2
	Mode(op, entryFormat string, clientStream bool) Mode
	Build(in Input[M], a *Attempt) (*OutRequest, UpstreamReader[E], error)
}

// Mode 说一次尝试的请求、回复各自直通还是转换。
type Mode struct {
	RawRequest bool // 请求从客户端原文改（Input.Raw），不建中间值
	RawReply   bool // 回复的原始帧照写给客户端（WriteRaw）
}

type Input[M any] struct {
	Mid *M   // 转换：中间值，只读；转换器不改它
	Raw *Req // 请求直通：客户端原文，只读；没改的字段保留原字节
}

// Attempt 是一次尝试里转换器能看到的东西。没有凭据原文。
type Attempt struct {
	Node         string    // 例："cx01"
	NodeAttrs    Attrs     // 节点自己的属性，例：{project: proj-4521}
	RouteAttrs   Attrs     // 路由给的属性，例：{upstream_model: gpt-6.1}；同名时路由的盖节点的
	Opts         any       // 三层合好的选项；转换器用 sdk.Opts[T](a) 取出自己的类型
	Op           string    // 同 Inspect.Op
	ClientStream bool
	StickyKey    string
	N            int       // 第几次尝试，从 1 起
	Marks        []string  // 本转换器上一次信号带回的重试标记
	RequestID    string
	Now          time.Time // 核心给的时刻；转换器自己不读时钟
}

type OutRequest struct {
	Method       string
	Path         string // 含查询串，例："/v1internal:streamGenerateContent?alt=sse"
	Header       Header // 按这个顺序交给核心；凭据槽由核心填
	Body         []byte
	Chunked      bool   // 用分块传输：核心把报文体包成长度未知的读取器，不写 Content-Length（7.3）
	UpstreamStream bool // 上游传输方式：要流式回复
}

// UpstreamReader 是一次尝试专用的读者，由 Build 交出，带着 Build 的私有状态。
type UpstreamReader[E any] interface {
	// ReadHead 在回复头到达时调一次，不论状态码。
	ReadHead(status int, h Header) Head
	Feed(ev RawEvent, out *Step[E])
	Finish(out *Step[E]) (complete bool)
	// Classify 只在非 2xx 时调。流里失败由 Feed 的 Step.Signal 给，核心不再调 Classify。
	Classify(r *ErrReply) Verdict
}

type Head struct {
	Framer Framer  // 怎么切回复，例：sdk/sse.NewFramer()；非流式用 core.WholeBody
	Meter  []Meter // 例：Codex 的用量窗口
	Keep   []string // 要转给客户端的回复头名字，例："x-request-id"
}

type Verdict struct {
	Signal  Signal
	Failure Failure // 给客户端的错误：状态码、允许的头、原文或改写后的错误体
}

type Step[E any] struct {
	Events   []E     // 中间事件；核心复用这块缓冲，每次 Feed 前清空
	Flush    bool    // 可写出：从这个事件起可以写给客户端
	Failure  *Failure
	Signal   Signal  // 流里失败时的信号
	Meter    []Meter
}

type Meter struct {
	Name  string // 例："input_tokens"
	Value int64
	Add   bool   // true 累加；false 替换
	Scope Scope  // PerAttempt（只算这次尝试）、PerRequest（算整个请求）
}
```

**模型清单和本地数 token 不在这个接口里。**它们不发上游，由业务包的应用路由处理，不进尝试循环。数 token 要转上游时，就是一个操作为 `count_tokens` 的普通请求，走尝试循环。

**一次尝试的合同：**

1. **私有状态跟着读者走。**`Build` 产生的东西（中间值的引用、生成的请求、工具名还原表、模型名、操作、签名的归属）放在它交出的读者里。核心不看，只在这次尝试里用。
2. **中间值只读。**`Build` 不改 `Input.Mid`，也不改 `Input.Raw`。每次尝试从中间值或原文重新生成请求，不在上一次的输出上接着改（`docs/host.md` 5.1）。换节点时旧读者丢掉，新尝试从只读输入重建。
3. **回复头只交一次。**核心在读到回复头时调 `ReadHead`，不论状态码。读者在这里取计量（例如 Codex 的用量窗口）、选分帧器、说要转给客户端的头。
4. **上下游的流式方式分开。**`Inspect.ClientStream` 是客户端回复方式；`OutRequest.UpstreamStream` 是上游传输方式。四种组合都能表达：

| 客户端 | 上游 | 谁处理 | 例子 |
|---|---|---|---|
| 流式 | 流式 | 读者逐事件交出，写者逐事件写 | Claude Code → Codex |
| 非流式 | 流式 | 读者逐事件交出，写者攒成一个 JSON | `codex exec` 非流式 → Codex（Codex 只收流式） |
| 非流式 | 非流式 | 分帧器 `WholeBody` 把整个报文体当一个事件 | 非流式 → Anthropic key 号 |
| 流式 | 非流式 | 读者把一个事件拆成几个中间事件，写者按流写 | 现有代码没有这种用法；接口能表达，不实现 |

5. **直通请求和回复分开定。**`Mode` 由转换器按操作、入口格式、客户端回复方式回答。请求直通时从只读原文改，没改的字段保留原字节。回复直通时原始帧照写，含换行和注释；非成功回复也能照原状态、允许的头和原文回。例：Codex 遇到非流式的 Responses 客户端时回 `{RawRequest: false, RawReply: false}`，走转换（现有 `pipeline/call.go:97` 的 `streamOnly`）。
6. **可写出和已提交分开。**读者报 `Flush`，核心才开始写。核心写成功了回复头或第一个字节才记已提交，之后不再重试。可写出前攒的内容有上限：字节数（例：1 MB）、事件数、等待时间（首字节超时）。例：只发心跳的流到了等待上限就按上游失败处理，不无限攒。
7. **结局分清。**请求结束时核心记一种结局：正常完成、上游截断（`Finish` 回 `complete=false`）、上游流里报错、客户端断开（写方法返回错误）。业务包按结局记录。
8. **计量的规则写明。**每个计量说清累加还是替换、按尝试还是按请求。例：Codex 用量窗口按尝试、替换；`output_tokens` 按请求、替换为最后一次的值。
9. **凭据槽分必填和可省。**必填槽凭据里没有就报错，不发请求；可省槽凭据里没有就整行不写。例：Codex 的 `Chatgpt-Account-Id` 现在“知道才写”（`executor/openai/openai.go:165`），新写法是可省槽。凭据里有、请求头里没留槽的项，核心报错，不发请求。
10. **实现名和格式名分开。**`Format()` 只是格式名，用来判断入口和上游是不是同一种格式；实现名由快照里节点的 `Converter` 字段给。

**几条约定（和 Rust 版相同）：**

1. 转换器方法都是同步的纯函数：不读时钟、不做 IO、不开协程。Go 没有 `no_std`，靠 9.2 的导入白名单和静态检查保持整洁；静态检查证明不了纯函数，只挡常见写法。
2. 转换器不改核心的状态，也拿不到可变的全局状态和读文件的能力。它只返回值，核心按返回值做事。
3. `Decode` 一个请求最多调一次。换到另一种格式的节点时，复用第一次的中间值。

### 5.3 核对表：现有行为在新接口里由哪一步表达

逐个核对 `main`（`860a9eb`）的现有代码。左边是现有位置，右边是新接口里由谁做。

| 上游 | 现有行为 | 现有代码位置 | 新接口哪一步 |
|---|---|---|---|
| Codex | 只收流式；非流式客户端走转换 | `executor/openai/openai.go:118`（`StreamOnly`）、`pipeline/call.go:97`、`:115` | `Mode` 回 `{false, false}`；`OutRequest.UpstreamStream=true`；写者攒成 JSON |
| Codex | Responses 入口直通时改原文（`store`、`stream`、`include`、`prompt_cache_key` 等 7 条） | `executor/openai/wire.go:41`（`codexWire`） | `Mode` 回 `{true, true}`；`Build` 从 `Input.Raw` 改，每次尝试重新从原文改 |
| Codex | 工具名超过 64 字符缩短，写反向表；流里还原 | `codec/responses/request.go:31`、`codec/responses/stream.go:31` | `Build` 生成反向表，放进读者；`Feed` 用它还原；中间值不改 |
| Codex | 每次回复先读用量头 `x-codex-*`，在判状态码之前 | `pipeline/attempt.go:51`、`:91`；`executor/openai/usage.go:23` | `ReadHead` 交出计量（按尝试、替换） |
| Codex | 429 看头里的百分比、错误文字含 “you can retry” | `examples/codex/rules/90-error.yaml` | `Classify`（读者在 `ReadHead` 时记下头） |
| Codex | `Chatgpt-Account-Id` 知道才写 | `executor/openai/openai.go:165` | 可省凭据槽 |
| Codex | `strip_thinking` 重试：删思考块再发 | `pipeline/attempt.go`（`stripThinking`） | 信号带重试标记 `strip_thinking`；下次 `Build` 看 `Attempt.Marks`，在自己的副本上删 |
| Anthropic key | 直通，请求体原样，鉴权头 `X-Api-Key` | `executor/anthropic/anthropic.go:6`、`:102` | `Mode` 回 `{true, true}`；必填凭据槽 `X-Api-Key` |
| Anthropic 订阅 | 直通，鉴权头 `Authorization`，功能头不同 | `executor/anthropic/anthropic.go`、`executor/headers.go` | 同上；必填槽 `Authorization`；客户端头的允许清单、合并顺序、功能头组合写在 Go |
| Anthropic 两种 | 数 token 转上游 `count_tokens` | `pipeline/count.go:53`、`executor/anthropic/anthropic.go:165`、`executor/executor.go:66` | `Inspect.Op="count_tokens"`；`Build` 按 `Attempt.Op` 换路径；`Mode` 回 `{true, true}` |
| Anthropic 两种 | 非 2xx 原状态、原文回给客户端 | `pipeline/attempt.go:150`（`httpFailure`） | `Classify` 的 `Verdict.Failure` 带原状态和原文；写者 `Fail` 照写 |
| Antigravity | 签名装进 `rs1`，下一轮还原成 `thoughtSignature` | `codec/antigravity/antigravity.go:12`、`parts.go:119` | `Build` 从中间值还原；`Feed` 把签名放进中间事件；入口写者打包 |
| Antigravity | 工具名按反向表还原 | `codec/antigravity/stream.go:38` | 同 Codex：反向表在读者里 |
| Antigravity | `finishReason` 先记下，用量可能在尾块 | `codec/antigravity/stream.go` 注释第 4 条 | 读者自己的状态；`Finish` 补结束事件 |
| Antigravity | 没有说明的 429 回错 | `examples/antigravity/rules/90-error.yaml`（`ag.429-bare`） | `Classify` |
| DeepSeek | Anthropic 地址：直通，`X-Api-Key` | `executor/compatible/compatible.go:4`、`docs/host.md:2055` | `compatible-claude`：`Mode` 回 `{true, true}` |
| DeepSeek | Responses 地址：经中间格式，`Authorization: Bearer` | `executor/compatible/compatible.go:6`、`docs/host.md:2056` | `compatible-responses`：转换；读者不用 `[DONE]` 判成功，按 `response.completed` 判 |

**还没有覆盖的：**DeepSeek 的 Chat Completions 接口（带工具的多轮要带回 `reasoning_content`）现在没接，本计划也不接。以后接时另写一行。

### 5.4 通用信号

```go
type Signal struct {
	Then              Then          // Return、RetrySame、RetryOther
	Times             int           // RetrySame 时同一节点最多再试几次，例：1
	Wait              time.Duration // 例：Retry-After 给的 2 秒
	EjectUntil        time.Time     // 零值表示不摘除
	CredentialInvalid bool          // 凭据失效：调 Credentials.Invalid，等新凭据
	Marks             []string      // 下一次尝试交给同一个转换器的标记，例："strip_thinking"
	Reason            string        // 只用于日志和记录，例："usage_limit"
}
```

和 Rust 版比，按外审改了两处（`rust-core-review-openai.md` 第二节）：

1. `Reason` 只是诊断文字。同节点重试几次由 `Times` 明说，不再靠“同一个原因最多 1 次”。
2. 重试标记是字符串，归产生它的转换器。换到另一个转换器的节点时，标记丢掉。每次尝试的标记只来自上一次尝试的信号。

| 现有 ⑦ `error` 规则的决定 | 新信号 | 信号预设（6.3） | 例子 |
|---|---|---|---|
| `cooldown` + `switch_account` | `{Then: RetryOther, EjectUntil: 重置时刻}` | `usage_limit` | Codex 429 `usage_limit_reached` |
| `retry_same {times:1, wait_header: Retry-After}` | `{Then: RetrySame, Times: 1, Wait: Retry-After}` | `retry_after` | Codex 429 `rate_limit_exceeded` |
| 冷却有下限 `min: 1m` | `{Then: RetryOther, EjectUntil: max(重置时刻, 现在 + 1 分钟)}` | `usage_window` | Codex `codex.429-window-*` |
| `retry_same {refresh: true}` | `{Then: RetrySame, Times: 1, CredentialInvalid: true}` | `credential_invalid` | 401 |
| `retry_same {fixes: [strip_thinking]}` | `{Then: RetrySame, Times: 1, Marks: [strip_thinking]}` | `strip_thinking` | 400 `invalid_encrypted_content` |
| `return` | `{Then: Return}` | `return` | 413 `context_length_exceeded` |
| 没有规则命中 | 转换器默认 `{Then: Return}` | — | 别的 4xx |

**核心怎么执行信号：**

1. 有 `EjectUntil`：马上摘除这个节点，并交给业务包记库。摘除只延长不缩短，上限 8 天（照 `pool.MaxCooldown`）。
2. 有 `CredentialInvalid`：走 5.6。
3. `RetryOther`：本节点进排除表，挑别的节点。
4. `RetrySame`：同一节点再试，不超过 `Times`。
5. 预算到了，或已提交，一律按 `Return` 处理。已提交时用 `StreamError` 在流里写错误事件。

### 5.5 节点、粘性、重试、摘除的数据模型

```go
type Snapshot struct {
	Version uint64
	Routes  []Route
	Pools   []Pool
	Nodes   []Node
}

type Node struct {
	ID         string    // 例："cx01"
	Gen        uint64    // 节点世代；同一编号删了又建就加 1
	Pool       string    // 例："codex"
	Endpoint   Endpoint  // 例：https://chatgpt.com:443，代理、TLS 档案、协议（只走 HTTP/1.1 或允许 HTTP/2）
	Converter  string    // 实现名，例："codex"
	Opts       any       // 三层合好、校验过的选项（6.4）；不可变
	Weight     uint32    // 例：100；0 表示不参加挑选
	Attrs      Attrs     // 非秘密，转换器能看
	EjectedUntil time.Time // 业务记的冷却，和本地摘除取较晚的
}

type Pool struct {
	Name  string
	Retry RetryPolicy
}

type RetryPolicy struct {
	MaxAttempts    int           // 例：4（照 limits.max_attempts）
	MaxWait        time.Duration // 单次等待上限，例：30 秒（照 limits.max_retry_wait）
	MaxTotal       time.Duration // 一个请求所有重试的总时长上限，例：60 秒
	BudgetRatio    float64       // 重试占比上限，例：0.2（照 Envoy retry budget）
	CredentialWait time.Duration // 一个请求等新凭据的上限，例：10 秒
}

type Route struct {
	EntryPath string   // 例："/v1/messages"
	Key       KeyMatch // 例：精确 "gpt-6.1-sol"，或前缀 "claude-"
	Pool      string
	Attrs     Attrs
}
```

**快照怎么生效：**业务包调 `srv.Apply(snap)`。核心在副本上查全部引用：路由指向的池在不在、节点的转换器有没有编进程序、选项类型对不对。全过才用 `atomic.Pointer` 换上，一次换完。有一处不过，整份不要，返回错误，旧快照照用。

**快照不可变。**`Apply` 收下以后，快照里的映射、列表、字节都不再改。业务包每次拼新快照时复制，不和旧快照共用可变的嵌套值。否则 `atomic.Pointer` 只保证根指针换得整齐，正在跑的旧请求仍可能看到新值。

**例子：**快照里节点 `ag03` 的转换器是 `antigravity`，可是当前程序没编这个转换器。`Apply` 返回“节点 ag03：转换器 antigravity 不在本程序里”，网页显示这条错误，旧配置照用。

**快照按当前在跑的程序拼。**核心把本程序有哪些转换器、每个转换器的选项声明交给业务包。业务包拼快照时，转换器不在本程序里、或选项用了本程序不认识的字段的节点，不放进快照，网页把这些账号标成“本程序不支持”。别的节点照常更新。

**例子：**新程序加了转换器 `foo`，账号 `foo01` 用它。新程序就绪后崩溃，主进程退回上一份程序。业务包按旧程序拼快照：`foo01` 不放进去，标“本程序不支持”；别的账号的选项、凭据更新照常进得来。

Rust 版的推送、确认（ACK）、拒绝（NACK）、断线补报，在一个进程里都变成这一个函数调用和它的返回值。

**挑节点的顺序：**

1. 去掉本请求排除表里的、摘除没到期的、权重为 0 的、正在等新凭据的。
2. 有粘性键：按问题 2 定的做法挑。粘性键先和调用方、池拼在一起再用。例：`alice` 和 `bob` 都用 `s1` 当会话号，不会因此落到同一个节点。
3. 没有粘性键：按权重平滑轮转挑。
4. 一个都没有：没有排除过的节点时回 503；有真实上游错误时回最后一次真实错误（`docs/host.md` 5.5 第 6 条）。

### 5.6 凭据和令牌刷新（同进程）

```go
// Credentials 由业务包实现。核心不知道凭据怎么来。
type Credentials interface {
	Get(ctx context.Context, node string, gen uint64) (Credential, error)
	// Invalid 报告这一版凭据失效。同一节点、同一世代、同一版本只真的刷新一次，别的调用一起等。
	Invalid(ctx context.Context, node string, gen, version uint64) InvalidResult
}

type Credential struct {
	Version uint64 // 例：7；每换一次加 1
	Header  Header // 例：[{authorization, "Bearer eyJ…"}]，按名字填进凭据槽
}

type InvalidResult struct {
	Kind       InvalidKind // Fresh、Later、Relogin、NoRefresh
	Cred       Credential  // Kind == Fresh 时有
	RetryAfter time.Time   // Kind == Later 时有：这个时刻以后再试
}
```

**流程：**

1. `cx01` 回 401，转换器给信号 `{RetrySame, CredentialInvalid}`。
2. 核心先查：这个请求还能不能重试（次数、`MaxTotal`、重试预算）。不能就直接回错，不等刷新。
3. 能重试：核心调 `Credentials.Invalid(ctx, "cx01", gen, 7)`。
4. 业务包先读库：已经是第 8 版，直接返回 `Fresh` + 第 8 版。
5. 否则抢刷新租约（45 秒），刷新，比较并交换写第 8 版，放租约，返回 `Fresh`。
6. 核心用第 8 版重试 `cx01`。

**刷新的四类结果：**

| 结果 | 意思 | 核心做什么 | 例子 |
|---|---|---|---|
| `Fresh` | 拿到新版凭据 | 用新版重试同一节点 | 刷新成功，第 8 版 |
| `Later` | 暂时拿不到，晚些可能好 | 本请求排除这个节点，换节点；节点摘除到 `RetryAfter` | 刷新接口超时；别的进程拿着租约 |
| `Relogin` | 要人工重新登录 | 节点摘除，换节点；业务包在网页标“要重新登录” | 刷新回 `invalid_grant` |
| `NoRefresh` | 这种凭据不刷新 | 节点摘除，换节点 | API key 号回 401 |

结果用类型表示，核心不认错误文字。现有的三种原因（`executor/executor.go` 的 `AuthRelogin`、`AuthNeedsHuman`、`AuthMissing`）对应：`AuthRelogin` → `Relogin`；`AuthNeedsHuman` → `Relogin`（旧 refresh token 可能已作废，不再自动刷）；`AuthMissing` → `Later`。

**两个期限分开：**

1. **请求的等待**：一个请求最多等 `CredentialWait`（10 秒），也不超过它剩下的 `MaxTotal`。到期本请求把节点加进排除表，换节点。
2. **共享的刷新**：刷新本身用 `context.WithoutCancel` 脱离单个请求，自己 30 秒上限（照分支的 `executor/oauth/oauth.go`）。

**例子：**请求甲等了 10 秒退出，换了节点。刷新还在跑，没有被取消；第 12 秒刷新成功，请求乙、丙拿到第 8 版。

**节点世代：**凭据版本、刷新租约、比较并交换、摘除记录，都按“节点 + 世代”记。

**例子：**账号 `cx01` 删掉重建，世代从 3 变 4。旧工作进程拿世代 3 去取凭据，业务包回错误，不给世代 4 的新凭据；它写世代 3 的摘除，也不影响世代 4。

**跨进程摘除多久生效：**摘除写库后，另一个工作进程最多 1 秒内看到（照分支现有的“冷却每 1 秒从库重读”，`merge-fix.md` 第 6 条，测试 `TestCooldownSyncAcrossProcesses`）[实测]。新核心保留这个周期，不改成只在启动时读。

**要点：**

1. **同进程里合并。**100 个请求同时撞 401，业务包用一个按“节点 + 世代 + 版本”的合并调用（`singleflight`），只刷新 1 次。
2. **数据库租约照用。**换进程时新旧两个工作进程同时在跑，各自可能撞 401。租约和比较并交换防它们都去刷新。已在分支实现（`175360a`）：`AcquireRefreshLease` 抢 45 秒租约，抢不到每 50 毫秒重读；`SaveTokens` 比较并交换，版本不对回 `store.ErrConflict`。复现测试 `TestRefreshLeaseAcrossProcesses` [实测，`merge-fix.md`]。
3. **提前刷新在业务包做**，按过期时间提前（照 sub2api `token_refresher.go:52` 的 `NeedsRefresh`），所以 401 这条路平时很少走。

**凭据槽怎么填：**转换器在请求头里写一个 `{Name: "Authorization", Slot: SlotRequired}`。核心按名字（不分大小写）在凭据里找同名项，把值填进这个位置。转换器的 `Build` 拿不到凭据原文。

**例子：**agy 的请求头顺序是 Host、User-Agent、Transfer-Encoding、Authorization、Content-Type、Accept-Encoding（7.3）。Antigravity 转换器在第 4 位留 `Authorization` 槽，凭据填进来以后顺序不变。

**验收要测的：**同节点并发 100 个 401 只刷新 1 次；两个工作进程同时 401 只刷新 1 次；请求等到期但刷新继续；四类结果各一例；世代变了旧进程拿不到新凭据；摘除 1 秒内跨进程可见。

### 5.7 请求头的顺序和大小写

> **第 0 步核实后的更正（11-23，见 `rosetta-experiments/（不在仓库里）step0-report.md` 第五节）：** agy 抓包可信，它的头顺序就是 Go 标准库 HTTP/1.1 写出的样子（`Host`、`User-Agent`、长度头，其余按名字排序，最后是 Transport 补的 `Accept-Encoding`）。mitmproxy 用 HTTP/1.1 转发时逐字节不改头。所以本节下面“agy 不是用 Go 标准库发的”这条更正撤回，Antigravity 不用在线上重排头。Go 用 HTTP/2 时头名全小写、普通头顺序每次不同。

“照官方客户端”要求请求头的顺序、大小写都和官方一样。Go 标准库做不到任意顺序。下表按 go1.26.5 源码核对（OpenAI 外审给了行号）：

| 协议 | Go 标准库怎么写 | 出处 |
|---|---|---|
| HTTP/1.1 | 先写 `Host`、`User-Agent`，再写 `Content-Length` 或 `Transfer-Encoding`，其余头按名字排序；`Header.Set` 会把名字改成首字母大写；传输层可能自己补 `Accept-Encoding: gzip` | `net/http/request.go:679`、`:710`；`net/http/header.go:179` |
| HTTP/2 | 头名按协议必须小写；伪头在前；普通头按映射遍历，顺序不定 | `net/http/internal/httpcommon/httpcommon.go:215`、`:307`、`:398`；RFC 9113 第 8.2、8.3 节 |

**更正：agy 不是用 Go 标准库发的请求。**本文上一版写“agy 抓包的头顺序正好是 Go 标准库的样子，所以推断 agy 用 Go 标准库”，这是错的（DeepSeek 外审指出，本次已核对抓包的头名）。抓包里后三个头是 `Authorization`、`Content-Type`、`Accept-Encoding`；Go 标准库按名字排序会写成 `Accept-Encoding`、`Authorization`、`Content-Type`。所以 agy 也和 Go 标准库的顺序不同。

**两件事已定（两家外审一致）：**

1. 头顺序只有一个来源：官方头的顺序写在转换器 Go 代码里（7.2）。上一版的 `header_order` 选项删掉（6.3）。
2. `Host`、消息长度、分块编码、逐跳头由传输写。转换器不写它们的值，只在 Go 里说它们排第几（例：agy 的 `Transfer-Encoding` 排第 3）。任何配置都不能覆盖这些头和凭据槽。

**要用户定的：**线上头顺序怎么保证、HTTP/2 怎么对待，见问题 3。

### 5.8 无缝换进程

> **第 0 步实测后的更正（11-23）：** 工作进程卡死时，**先强杀卡住的进程，再起上一份程序**。原因：卡住的进程拿着 SQLite 写锁，先起接班进程会等不到锁、起不来。下文表中“卡死”一行以此为准。

照用分支 `worktree-agent-a7fe4abcbb9963583` 里已经实现的 `master` 包（405 行，`merge-fix.md` 第一节第 7 条），搬进 `core`。

1. 主进程只读 `listen` 配置，持有监听套接字，不引用转换器、配置、业务。
2. 工作进程从 fd 3 拿监听套接字，从 fd 4 和主进程说话。消息一行一条：`ready`、`replace`、`drain`、`failed`。
3. 新工作进程自检过了（加载转换器、读配置、拼第一份快照、跑样例），等 `http.Server` 真的开始接连接，才报 `ready`。注意：现在的“就绪”是进入第一次 `Accept`（分支 `app/app.go:475`），不是新进程已经做完一个业务请求。
4. 主进程收到 `ready` 后，让旧工作进程排空。正常换版时新旧两个工作进程会短时共存。“一个进程”指每个请求在一个工作进程里做完，不是全机只有一个进程。

**失败合同：**下面五种情况分开，各有各的结果，各自验收。

| 情况 | 怎么发现 | 结果 | 能保证什么 |
|---|---|---|---|
| 就绪前失败 | 新进程退出，或自检超时 | 主进程杀掉新进程；旧进程照干 | 0 失败、0 断流 [实测] |
| 正常排空 | 旧进程收到 `drain` | 旧进程停止接新连接，做完手上的请求和长流后退出 | 0 失败、0 断流 |
| 排空超时 | 旧进程过了排空上限还没做完（例：80 秒，比 systemd 的 `TimeoutStopSec=90` 短）[推断] | 主进程强杀旧进程；记下被断的请求数 | 只保证上限内的流不断 |
| 就绪后崩溃 | 新进程退出 | 主进程用上一份通过各关的程序重起；连续崩溃时等待翻倍，最多 30 秒 | 崩溃进程手上的请求和流会断，回退救不了它们 |
| 工作进程卡死 | 看门狗：一个请求在转换器里超过 5 秒，或主进程心跳超时 | 工作进程向主进程报 `failed`；报不出来时主进程按心跳超时判定；主进程起上一份程序接班，再强杀卡住的进程 | 卡住的请求会失败 |

现有消息 `ready/replace/drain/failed` 没有心跳。要加一条心跳消息，让主进程能发现“工作进程卡死、自己报不出来”。

**接班实测** [实测，`merge-fix.md` 第五节]：8 个协程发非流式请求、16 个协程拉长流，连续换 5 次（含写坏、编译失败、新进程崩溃各一次）。

| 模式 | 请求成功 | 请求失败 | 断流 |
|---|---|---|---|
| 崩在就绪前 | 228,662 | 0 | 0 |
| 就绪 3 秒后被 `kill -9` | 237,257 | 8 | 5 |

就绪后被杀的那个工作进程手上的请求会失败，单独记数，不算正常换版。验收按上面五种情况分开写，不写一个笼统的“0 失败”。

---

## 六、配置和代码的边界

### 6.1 规矩

1. **YAML 只放值。**不能有条件、循环、表达式。
2. **逻辑放 Go 转换器。**凡是“看到 A 就做 B”的，都是逻辑。
3. **每个选项由 Go 声明。**类型、默认值、说明、校验都在 Go 里。YAML 出现没声明的字段，就拒绝加载。
4. **选项改了马上生效，不编译。**业务包重新合三层，拼新快照，调 `Apply`。
5. **Go 改了要编译，过四关才生效**（第九节）。

**错误表是一张小的决定表，不是“没有逻辑”。**它能做的事在 Go 里写死（6.3）：精确匹配、固定优先级、结果只能是 Go 登记过的信号预设。这样它长不成一门语言。

**例子：**“Codex 回 429、头里 `x-codex-primary-used-percent` 不小于 100 就摘除”是逻辑，写在 Codex 转换器的 `Classify` 里。“401 用信号预设 `credential_invalid`”是错误表里的一行。

### 6.2 选项怎么声明

一个转换器的选项是一个 Go 结构。通用选项嵌在里面：所有转换器嵌 `sdk.Common`，大模型转换器再嵌 `llm.Common`。

```go
package antigravity

type Options struct {
	sdk.Common `yaml:",inline"`
	llm.Common `yaml:",inline"`

	Prompt          string `yaml:"prompt" jsonschema:"description=agy 系统提示原文的资源名，在批准的配置目录里"`
	MaxOutputTokens int    `yaml:"max_output_tokens" jsonschema:"minimum=1"`
	ThinkingLevel   string `yaml:"thinking_level" jsonschema:"enum=LOW,enum=MEDIUM,enum=HIGH"`
	IncludeThoughts bool   `yaml:"include_thoughts"`
}

// Validate 做跨字段的校验。没有就不写。
func (o *Options) Validate() error { … }
```

**一份声明，四处用：**

| 用在哪 | 怎么做 |
|---|---|
| 加载 YAML | `yaml.v3` 的 `Decoder.KnownFields(true)`：没声明的字段报错；重复键报错 |
| 校验 | 从结构生成 JSON Schema，用已有依赖 `santhosh-tekuri/jsonschema` 校验；再调 `Validate()`。三层合并后对整份结果再校验一次 |
| 默认值 | 转换器默认值层（6.4）填进结构；生成 Schema 时写进 `default` |
| 网页表单 | 后端把 Schema 发给网页，网页按类型画控件（6.5） |

表单和校验用同一份 Schema、同一套序列化规则生成。开放的映射（例如 `params`、`model_map`）光靠 `KnownFields` 管不住，要在 Schema 里写明允许的键、值的类型和范围。

**“没写”和“写了零值”不一样。**`false`、`0`、空列表 `[]` 都是写了值，不等于没写。选项结构用指针或专门的“有没有写”标记区分。

**例子：**上游配置写了 `thinking_levle: LOW`（拼错）。加载时报“上游 ag-ultra：字段 thinking_levle 没有声明”，这份配置不生效，旧的照用。

**例子：**账号层写 `params: {max_tokens: 0}`，校验报“max_tokens 最小是 1”；写 `params: {foo: 1}`，报“参数 foo 不在可选清单里”。

从结构生成 Schema 用 `invopop/jsonschema`（读 `jsonschema` 标签）[推断：常用库，版本和许可没核实]；也可以自己写约 300 行的反射代码。第 1 步定。

**长文本的选项不是任意文件路径。**系统提示原文这种长文本，选项里写的是资源名，不是文件路径。资源只从批准的配置目录读，大小有上限（例：256 KB）。读文件在加载配置时做，读到的字节放进不可变的快照；`Build` 不读文件。账号层不能填任意路径。

### 6.3 通用选项

**`sdk.Common`（所有转换器都有）：**

| 选项 | 值的样子 | 做什么 | 例子 |
|---|---|---|---|
| `headers` | 有序列表：`{name, value}` 或 `{name, delete: true}` | 改官方头的值、删官方头、加新头。官方头的位置由 Go 定，新加的头按列表顺序排在官方头后面 | `- {name: Originator, value: codex_cli_rs}` |

`headers` 的界限：

1. 不许写凭据槽的名字（例如 `Authorization`），写了加载就报错。凭据只由核心填。
2. 不许写传输管的头：`Host`、`Content-Length`、`Transfer-Encoding`、`Connection` 等逐跳头。写了加载就报错。
3. 固定身份字段由 Go 生成；版本号、平台、文本片段是值（6.6）。

**`llm.Common`（大模型转换器都有）：**

| 选项 | 值的样子 | 做什么 | 例子 |
|---|---|---|---|
| `system_prompt.prepend` | 文字列表 | 在客户端系统提示前面加几段 | 加一段团队规则 |
| `system_prompt.replace` | 文字 | 整个换掉客户端系统提示 | 换成固定的一段 |
| `system_prompt.remove` | 列表，匹配方式见问题 4 | 删客户端系统提示里匹配的一段 | `{prefix: "x-anthropic-billing-header:"}` |
| `model_map` | 映射：客户端模型名 → 上游模型名 | 换模型名。先找精确项，没有再找最长的 `*` 前缀项 | `claude-*: gemini-4-neon-high` |
| `params` | 映射：参数名 → 值 | 客户端没给时补默认参数；参数名、类型、范围由转换器在 Go 里列出 | `max_tokens: 32000` |
| `client_version` | 字符串 | 官方客户端版本号；转换器用它拼 User-Agent 等 | `0.171.0` |
| `errors` | 有序列表：`{status, code, signal}` | 错误表：状态码 + 错误码 → 信号预设的名字 | 见下 |

**例子：**`model_map: {claude-*: a, claude-opus-*: b, claude-opus-5: c}`。客户端发 `claude-opus-5` 得到 `c`（精确）；发 `claude-opus-4` 得到 `b`（最长前缀）；发 `claude-haiku` 得到 `a`。

**错误表的写法：**

```yaml
errors:
  - {status: 429, code: usage_limit_reached, signal: usage_limit}
  - {status: 429, code: rate_limit_exceeded, signal: retry_after}
  - {status: 401, signal: credential_invalid}
  - {status: 400, code: invalid_encrypted_content, signal: strip_thinking}
  - {code: context_length_exceeded, signal: return}
```

错误表的能力写死，只有这些：

1. **匹配：**`status`、`code` 都是精确匹配；不写表示不限，但两个不能都不写。
2. **优先级固定，和行的先后无关：**状态码 + 错误码都写的先比；然后只写错误码的；最后只写状态码的。
3. **结果：**只能是一个信号预设的名字。信号预设在 Go 里登记（5.4 的表）：每个预设是一个固定的信号，例 `usage_limit` = 换节点 + 摘除到重置时刻，读不到重置时刻就摘除 1 小时。以后要加行为，加的是 Go 里的预设，不是 YAML 字段。
4. **哪些预设能用由 Go 限定。**例：只有转换器声明“这种错误能刷新”时，`credential_invalid` 才能用；`strip_thinking` 只有声明过这个重试标记的转换器能用。
5. **加载时拒绝：**两个键都空、同一组键重复、预设名没登记、预设本转换器不许用。
6. **错误码从哪取、重置时刻怎么读，由转换器 Go 代码定。**例：Codex 取 `error.code`，没有再取 `error.type`，重置时刻读 `error.resets_at`、`error.resets_in_seconds`；Antigravity 取 `error.details[].reason`。
7. **不许加：**请求路径、任意头、正文表达式、动作链。
8. 转换器的 `Classify` 先跑自己的 Go 逻辑（例如按头里的百分比判断），没结论再查表。
9. **分层按行合并（11-25 用户定）：**后一层的行代替前一层“状态码 + 错误码”相同的那一行，新键加在后面，别的行留着；不再整张换掉。想让一行失效就写 `signal: return`，不另加删除写法。同一层里同一组键写两次、行里写了不认识的字段都报错。例：默认表有 401、429 两行，用户只写 `{status: 529, signal: retry_other}`，结果是三行。

> **11-24 用户定：**选项不限于上面这些，转换器在选项结构里想开放多少都行（例：工具名最长字符数、清洗删哪些关键字、签名不认时丢思考块还是用占位签名、思考强度）。但不预先加：第 2 步照官方组装时逐个上游对照抓包，碰到真实要改的值才开放，每加一个列名字、默认值和理由给用户看。


### 6.4 三层配置

| 层 | 在哪 | 谁改 | 例子 |
|---|---|---|---|
| 1 转换器默认值 | 转换器包里：Go 的 `Defaults()` 加一份 `official.yaml`（`go:embed` 编进程序） | 写转换器的人；官方升级时改 | `client_version: 1.5.13`、`max_output_tokens: 262144` |
| 2 上游配置 | `rosetta.yaml` 的 `upstreams[].options` | 运维 | `model_map`、`system_prompt.remove` |
| 3 账号配置 | 数据库，网页编辑 | 管理员 | `thinking_level: LOW` |

**合并规矩：**后面的层盖前面的。标量整个换；映射按键盖；列表整个换。合并完再对整份结果校验一次（6.2）。

**例子：**第 1 层 `headers` 有 3 项，账号层写了 1 项。结果是账号层那 1 项，不是 4 项。要“在默认之外多加一个头”，就把默认的 3 项一起写上。理由：列表合并要定“按什么对齐”，这是逻辑，不放 YAML。

**和现有 6 层请求头的关系**（`executor/headers.go`）：① 默认身份档案 → 第 1 层；③ 上游的头 → 第 2 层；④ 账号的头 → 第 3 层；⑤ 执行器的固定头 → 凭据槽和转换器 Go 代码；⑥ outbound 规则 → 删掉。② 从客户端转来的头（`pass_headers`）的允许清单和合并顺序写在转换器 Go 代码里。

**私有的长文本放哪：**第 1 层只写资源名（例：`prompt: antigravity/1.5.13`），不带原文。原文是官方客户端的文字，不进仓库，由运维放进批准的配置目录。缺文件时加载报错，报出缺哪个资源名，不等到请求时才报。

**官方升级时先改第 2 层，但这只算覆盖：**

1. 先在第 2 层写新值，马上生效。网页把这一项标成“来源：官方跟进”，并列出来；超过 7 天还没删就提示。
2. 第 2 层的新值是运维的覆盖，第四关的官方基线不因此变成新版。
3. 重新抓官方包，把同样的值写回 `official.yaml`，编译、过四关，再删第 2 层那一项。
4. 官方的请求头版本和请求体结构必须一起升级时，不走第 2 层，按一组 Go 改动走四关。

**删掉一个选项时的操作：**加载器拒绝没声明的字段，所以删一个选项以后，所有写了它的配置都加载失败。新程序发布前，先列出写了这个字段的上游和账号，改掉以后再换版。这不是兼容旧路，只是操作步骤。

### 6.5 网页表单

1. 后端提供接口：转换器名 → 它的 JSON Schema 和第 1 层默认值。
2. 网页按 Schema 的类型画控件：字符串画输入框，`enum` 画下拉框，整数画数字框，布尔画开关，有序列表画可拖动的行，映射画两列的表。
3. 每个字段旁边显示它现在的值来自哪一层（默认、上游、账号）。
4. 保存时后端用同一份 Schema 校验，不过就不保存，显示哪个字段错了。
5. 资源名（例如系统提示）画下拉框，只列配置目录里有的资源。

前端控件用 shadcn 原生组件自己画，不引入整套表单库 [推断：按 Schema 类型画的控件只有 6 种，自己写更简单；网页那一步再定]。

### 6.6 什么放 YAML、什么放 Go

| 东西 | 放哪 | 理由 | 例子 |
|---|---|---|---|
| 请求头的值 | YAML | 是值 | `User-Agent` 里的平台字符串 |
| 请求头的顺序、官方头有哪些 | Go | 是结构；只有一个来源 | agy 的 6 个头 |
| 身份句、官方系统提示原文 | YAML 写资源名，原文在配置目录 | 是值，随官方版本变 | agy 的系统提示 |
| 模型名映射 | YAML | 是值 | `claude-*` → `gpt-6.1-sol` |
| 默认参数 | YAML | 是值 | `max_output_tokens: 262144` |
| 客户端版本号 | YAML | 是值 | `0.171.0` |
| 错误表 | YAML 只写匹配键和信号预设名 | 是值组成的表 | 401 → `credential_invalid` |
| 信号预设 | Go | 是行为 | `usage_limit` = 换节点 + 摘除到重置时刻 |
| 消息和角色怎么摆 | Go | 是结构 | 工具结果放进哪个角色的一项 |
| 回复流的状态 | Go | 有状态的逻辑 | 签名挂到下一个块 |
| 工具定义清洗 | Go | 递归逻辑 | 去掉上游不收的 schema 关键字 |
| 工具名缩短 | Go | 逻辑 | 超过 64 字符就缩短，写反向表 |
| User-Agent 怎么拼 | Go | 是结构 | Codex：`codex_cli_rs/` + 版本号 + 平台 + 终端 |
| 按头里的百分比摘除 | Go | 有条件 | `x-codex-primary-used-percent ≥ 100` |
| 客户端头的允许清单、合并顺序 | Go | 是结构 | Anthropic 订阅号转哪些 `anthropic-beta` |

**例子：**现在 Codex 的默认身份是 `codex_cli_rs/{version} (Ubuntu 22.4.0; x86_64) xterm-256color`，`{version}` 是占位符。新写法里没有占位符：Go 代码按官方的格式拼，YAML 只给 `client_version: 0.171.0`、`platform: "Ubuntu 22.4.0; x86_64"`、`terminal: xterm-256color` 三个值。注意：这串默认值来自 sub2api，不是官方抓包，抓到官方包以前不算“照官方”（7.1）。

### 6.7 规则引擎退役：现有规则迁到哪

**警告：删安全提示（“Dual-use security tools”、`<pasted_content>` 这类会让 Antigravity 回假 429 的句子）不写进任何转换器的第 1 层默认值，也不是任何一关的成功条件。**现在它在示例配置 `examples/antigravity/rules/` 里，就迁到示例配置的第 2 层（上游配置），由运维决定开不开。没有说明的 429 用离线错误样例验证：回什么、重试不重试、摘不摘除；不用“删了提示就不 429”来验收。

| 现有规则（文件） | 做什么 | 迁到哪 | 新写法 |
|---|---|---|---|
| `map-claude-models`（`examples/codex/rules/10-inbound.yaml`） | `claude-*` 换成 `gpt-6.1-sol` | 示例配置第 2 层的 `model_map` | `model_map: {claude-*: gpt-6.1-sol}` |
| `drop-billing-header`（同上，Antigravity 也有） | 删系统提示里 `x-anthropic-billing-header:` 开头的那段 | 非 Anthropic 转换器第 1 层的 `system_prompt.remove` | `{prefix: "x-anthropic-billing-header:"}`（匹配写法看问题 4） |
| `ag.strip-429-triggers`（`examples/antigravity/rules/20-request.yaml`）、`cc.strip-429-triggers`（acceptance） | 删两句会让 Antigravity 回假 429 的话 | 示例配置第 2 层的 `system_prompt.remove`；**不进第 1 层默认值** | 匹配写法看问题 4 |
| `codex.originator`（acceptance `20-outbound.yaml`） | 改 `Originator` 头，删 `metadata` | `headers` 选项；删 `metadata` 是“照官方”的结构，写进 Codex 转换器 Go 代码 | `- {name: Originator, value: codex_cli_rs}` |
| Codex ⑦ 规则 13 条（`examples/codex/rules/90-error.yaml`） | 429、401、400 等怎么办 | 能精确匹配的进 `errors` 表；按头里的百分比、按错误文字包含 “you can retry”、冷却下限 `min` 的写进 `Classify` 或信号预设 | 见 6.3 |
| Antigravity ⑦ 规则 4 条（`examples/antigravity/rules/90-error.yaml`） | 没有说明的 429 回错、401 刷新等 | `ag.429-bare`（看 `error.details` 是否为空）写进 `Classify`；其余进 `errors` 表 | |
| `credentials-unreadable`、`auth-broken` | 凭据读不出、要重新登录 → 冷却并换号 | 业务包 `Credentials` 返回的结果（5.6 的四类），不再是规则 | |
| compatible 上游的规则（DeepSeek、Kimi 各家要删的字段、要改的头） | 各家差异 | `headers` 选项；删字段是结构，写进 `conv/compatible` 的 Go 代码，按选项开关 | |
| `stream.model-display`（acceptance `30-client-out.yaml`） | 改回复流里的模型显示名 | 删掉 | 只是规则引擎的验收样例，没有用户要求；删前确认没有别的测试依赖它 |
| `stats.header`（acceptance `40-script.yaml`，JS 脚本） | 数消息条数写进头 | 删掉 | 同上 |

**删的代码：**`internal/chain`、`internal/expr`、`internal/ops`、`internal/plugin`、`internal/path`（规则用的路径语法），以及 `goja`、`expr-lang/expr` 两个依赖。按 `main` 数，非空、非注释的行：chain 1,725、expr 705、ops 1,712、plugin 1,200、path 1,629 [实测，本次数的]。`internal/blocks`（1,104 行）按系统提示切块，问题 4 定了以后看还要不要。

---

## 七、默认照官方客户端组装

### 7.1 每个转换器照谁

> **Codex 的传输方式（用户 11-23 定）：** 照 sub2api，**HTTP 和 WebSocket 两种都支持；默认 HTTP，选项可以打开 WebSocket 模式**。核心要有通用的 WebSocket 能力（帧当事件，上游和入口两边都能用），不认识 Codex。第 0 步离线收到的官方 Codex 0.165.0 请求：订阅号默认走 WebSocket（握手后先发预热，第二轮只发增量、带 `previous_response_id`），服务器回 426 才退回 HTTP POST（请求体 zstd 压缩）；请求体没有 `instructions` 和 `tools`（系统提示进 `developer` 消息，工具进 `input` 第一项 `additional_tools`）；头名全小写。样本在 `~/rosetta/testdata/private/codex-official/0.165.0/`。第四关：HTTP 模式对照官方的 HTTP 退回样本，WebSocket 模式对照 WebSocket 样本。WebSocket 放在第 2 步，和其他“照官方组装”一起做。

> **11-24 用户改定（真实样本推翻 11-23 前提）：**真实 Codex 0.172.0 订阅号 exec 和交互式都只走 WebSocket（服务器回 101，不回 426），只有自定义上游才走 HTTP。所以**核心不设默认传输**：HTTP 和 WebSocket 都是核心的通用能力，由每个转换器包自己指定用哪种（转换器包也可以开放成选项）。

> **第 2 步 Codex 实现说明（分支 `step2-codex`，11-24；名字暂定）：**Codex 已有离线样本 0.165.0（含补收的 `chatgpt-http-bare`：用官方配置关掉 Codex 自带说明，系统提示换成合成文字）。HTTP 退回路径照官方组装，第四关允许清单外 0 差异。新增：`sdk/zstd`（依赖 `klauspost/compress`，11-24 用户批）经核心 `Config.Encoders` 接入，核心仍只用标准库；`OutRequest.Encoding`、`Endpoint.WireOrder`、`SlotTransport`（5.2）；转换器标准库白名单加 `embed`（4.2）。详见 `rosetta-experiments/（不在仓库里）step2-codex-report.md`。

> **第 2 步 Anthropic 实现说明（分支 `step2-anthropic`，11-24；名字暂定）：**anthropic-sub 照 Claude Code 2.1.331 真实样本组装，**形状跟着客户端实际模式走**（用户 11-24 定：billing `cc_entrypoint=cli` → 交互式，`sdk-cli` → `-p`）。核心加通用会话状态 `core.Session`（键 = 调用方 + 粘性键 + 节点；尝试成功才记、失败清掉；`SessionMax`、`SessionTTL`；换进程不迁移），交互式 `thread: continue` 靠它，Codex 交互式以后也用。补回 Claude Code 指向本机时去掉的 7 个头、5 个 beta、billing 各项（cch 按源码 xxHash64）、thread、diagnostics、`scope: global`、advisor。第四关 107 个请求允许清单外 0 差异。anthropic-key 没有官方直连样本，报文不变。详见 `rosetta-experiments/（不在仓库里）step2-anthropic-report.md`。

> **连接层 TLS 指纹（分支 `step2-tlsfp`，11-24；名字暂定）：**用户定只做 TLS 指纹、不做 HTTP/2 指纹（照 sub2api、CPA）。核心加“TLS 档案”能力：用 `refraction-networking/utls` 写 ClientHello（核心白名单加 utls 及其依赖）；带档案时 HTTP/1.1 和 WebSocket 握手由核心自己写头块，直连、经代理头顺序都照官方；谈成 h2 时用 `x/net/http2` 标准实现，HTTP/2 帧和头顺序不保证。档案最初放在 Codex 的 Go 代码里；**11-24 用户改定：档案是值，做成 SDK 通用选项 `tls`（`opt.Base`，和 `headers` 同级，照 sub2api 的字段）**，第 1 层默认写在各转换器的 `official.yaml`：codex（Codex 0.172.0）、anthropic-sub 和 anthropic-key（Claude Code 2.1.331 `/v1/messages`）、antigravity（agy 1.5.16 cloudcode-pa）；两个 compatible 不写（Go 默认）。改 YAML 下一条新连接就生效，不用编译；写错拒绝加载。一份档案用 `alpn_protocols`、`websocket_alpn_protocols` 两个字段区分 HTTP 和 WebSocket 连接；GREASE 写在列表里（`0x0a0a`），不设开关。第四关连接层只守第 1 层档案，第 2、3 层改 `tls` 算覆盖。核心常开 WebSocket 断开原因日志（关闭码、读错误种类、第几条消息，不记内容）。详见 `rosetta-experiments/（不在仓库里）step2-tlsopt-report.md`。第四关加连接层比法：JA4/JA3、扩展、套件、group、ALPN；rustls 每连接打乱扩展顺序，按集合比；随机值不比；`conn.h2` 不比。Claude Code 2.1.331、agy 1.5.16 档案已离线证明能照出；agy 和 Go 1.26.5 默认不完全相同（多 3 个 ML-DSA 签名算法）。新增 `OutRequest.TLS`、`Server.CloseIdle`，删 `Endpoint.WireOrder`。详见 `rosetta-experiments/（不在仓库里）step2-tlsfp-report.md`。

| 转换器 | 照哪个官方客户端 | 官方抓包现状 | 还缺什么 |
|---|---|---|---|
| `antigravity` | agy（Antigravity 命令行） | 有：11-20 抓的 agy 1.5.13，`testdata/private/agy-cap/flows`、`flows2` | 3 个请求证明不了全部 `labels` 的来源、工具结果的角色、签名的时序。只认已见过的对话形状；不把推断的值写成官方规范 |
| `codex` | 固定版本的 Codex 命令行，订阅登录 | **没有。**怎么抓见问题 5 | 先定本期只支持 HTTP 传输（官方配置区分登录地址、自定义上游、WebSocket）；没验证的传输不算通过。现有默认 User-Agent 来自 sub2api，不是官方 |
| `anthropic-sub`（订阅号） | 固定版本的 Claude Code，订阅模式 | 有客户端发给 rosetta 的请求（`testdata/private/cap/`） | 发给网关的请求不等于发给官方的请求。网址、身份头、功能头、辅助请求、压缩要分别核对；没核对的不算相同 |
| `anthropic-key`（API key） | 直通路：Claude Code 发的原文 + key；转换路：固定版本的 Anthropic 官方 Go SDK | 没有 | 直通路的第四关跑“客户端原文 → 加 key → 发出”，不跑 SDK。SDK 大版本可能换 API 版本，先选和现有协议一致的版本 |
| `compatible-claude`、`compatible-responses`（DeepSeek 等） | 该家文档指定的客户端和接口 | 没有 | Anthropic 接口和 Responses 接口分两组。用 OpenAI SDK 打 Chat Completions 的样例证明不了 Responses |

### 7.2 结构在 Go，值在 YAML

| 放 Go（随转换器编译） | 放 YAML（第 1 层默认值，随官方版本改） |
|---|---|
| 请求体有哪些字段、什么顺序、什么类型 | 官方系统提示的资源名 |
| 东西放哪：客户端系统提示放进哪段、用户消息怎么包、工具怎么分项 | User-Agent 里的版本号、平台 |
| 请求头有哪些、什么顺序、凭据槽位置、传输头排第几 | `maxOutputTokens`、`thinkingLevel` 这类默认参数 |
| 请求体用不用分块传输 | 模型名映射 |
| 会话编号、请求编号怎么生成 | 错误表（匹配键和信号预设名） |

### 7.3 完整例子：Antigravity 照 agy 1.5.13

依据：`docs/plan-antigravity.md`（接法），`testdata/private/agy-cap/` 的抓包（只看了字段名、顺序、头的名字；本文不抄任何值、令牌、对话内容），`codec/antigravity`（现有写法）。

**官方报文的结构（从抓包看到的）：**

请求头，按这个顺序（`030-streamGenerateContent.req.headers`）：

| 位置 | 名字 | 谁写 |
|---|---|---|
| 1 | `Host` | 传输（取节点地址）；位置由 Go 定 |
| 2 | `User-Agent` | 转换器 Go 按选项拼 |
| 3 | `Transfer-Encoding` | 传输（`Chunked: true`）；位置由 Go 定 |
| 4 | `Authorization` | 必填凭据槽 |
| 5 | `Content-Type` | 转换器 |
| 6 | `Accept-Encoding` | 转换器 |

后三个不是按名字排序，所以 Go 标准库写不出这个顺序（5.7）。

请求体（`030`、`flows2/023`、`flows2/025` 三个请求结构相同）：

```
project                    字符串
requestId                  字符串，以 "agent/" 开头
request
  contents[]               {role, parts[]}
  systemInstruction        {role: "user", parts: [{text}]}，一段
  tools[]                  14 项，每项 {functionDeclarations: [一个函数]}
  labels                   9 个字段：cascade_id、last_step_index、model_enum、request_id、
                           root_cascade_id、trajectory_id、used_claude、
                           used_claude_conservative、used_non_gemini_model
  generationConfig
    maxOutputTokens        整数
    thinkingConfig         {includeThoughts, thinkingLevel}
  sessionId                字符串
model                      字符串
userAgent                  "antigravity"
requestType                "agent"
```

几处要注意的结构：

1. **没有 `toolConfig`。**
2. **系统提示是 agy 自己的。**分若干段，用 `<identity>`、`<guidelines>`、`<skills>` 等标签包着。客户端的规则放在 `<user_rules>` 里，排在 `<skills>` 和 `<user_information>` 之间（`flows2` 有 `<user_rules>`；`flows` 那次没有规则，就没有这段）。
3. **用户消息**依次是 `<USER_REQUEST>…</USER_REQUEST>`、`<ADDITIONAL_METADATA>…</ADDITIONAL_METADATA>`、`<USER_SETTINGS_CHANGE>…</USER_SETTINGS_CHANGE>`，在一个 `text` 里。
4. **工具调用**是 `{functionCall: {id, name, args}, thoughtSignature}`，签名和调用在同一个 part。
5. **工具结果**是 `{functionResponse: {id, name, response: {output: 文字}}}`。这一次抓包里它放在 `role: "model"` 的一项里（`flows2/025` 的第 3 项）。只见过这一次，以抓包为准，号恢复后再多抓几次核对。

**现有写法和官方的差异（第四关会报出来的）：**

| # | 地方 | 现在（`codec/antigravity`、`executor/google`） | 官方 agy 1.5.13 | 新转换器 |
|---|---|---|---|---|
| 1 | 外层字段顺序 | `project`、`requestId` 插在最前，然后 `model`、`userAgent`、`requestType`、`request` | `project`、`requestId`、`request`、`model`、`userAgent`、`requestType` | 照官方，Go |
| 2 | `requestId` 写法 | `agent-` 加编号 | `agent/` 开头 | 照官方，Go |
| 3 | `toolConfig` | 总写 `VALIDATED` | 不写 | 不写，Go |
| 4 | 工具分项 | 全部函数放进一个 `functionDeclarations` | 每个函数单独一项 | 照官方，Go |
| 5 | `labels` | 不写 | 9 个字段 | 照官方，Go；字段值怎么来 [没核实]，先按会话编号推 |
| 6 | 思考参数 | `thinkingBudget: -1` | `thinkingLevel` 档位 | `thinkingLevel`，值是选项 |
| 7 | `maxOutputTokens` | 按客户端给的 | 固定一个大值 | 选项，第 1 层默认取抓包里的值 |
| 8 | 系统提示 | 客户端的原样放进 `systemInstruction` | agy 自己的；客户端的进 `<user_rules>` | 结构 Go；原文是资源 |
| 9 | 用户消息 | 原样 | 包 `<USER_REQUEST>` 等三段 | 结构 Go；`<ADDITIONAL_METADATA>` 里随时间变的值进允许清单（只登记叶子值） |
| 10 | 工具结果 | `response: {result}`，角色跟着客户端消息（`user`） | `response: {output}`，角色见上第 5 条 | 照官方，Go |
| 11 | 空对象的工具 schema | 补一个必填的 `reason` 属性（为 `VALIDATED` 模式） | 不写 `toolConfig`，推断不用补 | 号恢复后核实；先照官方不补 |
| 12 | 请求体传法 | 有 `Content-Length` | 分块传输 | `Chunked: true`，Go；核心把报文体包成长度未知的读取器 |
| 13 | 请求头顺序 | Go 标准库顺序 | 见上表 | 位置在 Go；线上怎么保证见问题 3 |

这 13 处都是第十一节第 2 步（照官方）的有意变化。第 1 步（行为不变）时它们一处都不改。

**新转换器的第 1 层默认值（`conv/antigravity/official.yaml`，只写值）：**

```yaml
# 照 agy 1.5.13（11-20 抓包）。官方升级时：重新抓包 → 跑第四关 → 改这里。
client_version: 1.5.13
max_output_tokens: 262144
thinking_level: HIGH
include_thoughts: true
prompt: antigravity/1.5.13          # 资源名；原文在配置目录，私有，不进仓库
system_prompt:
  remove:
    - {prefix: "x-anthropic-billing-header:"}   # 匹配写法看问题 4
errors:
  - {status: 401, signal: credential_invalid}
```

删安全提示的两句不在这里（6.7 的警告）。

**注意：agy 的系统提示原文不进仓库。**它是 agy 的文字，放在私有配置目录。抓包里 `<user_information>` 那段带抓包机器的信息，拆文件时要换成中性的值 [推断：官方每台机器不同，上游不会校验具体值]。

**新转换器 Go 代码管的结构（伪代码，只列步骤）：**

1. 取客户端系统提示，先按 `system_prompt` 选项删、加。
2. 拼系统提示：资源的前半 + `<user_rules>` + 客户端系统提示 + `</user_rules>` + 资源的后半。客户端没有系统提示时，不写 `<user_rules>` 这段。
3. 第一条用户消息包成 `<USER_REQUEST>` 等三段。
4. 工具一个一项；不写 `toolConfig`。
5. 工具结果写 `output`，角色照抓包。
6. 外层按官方顺序写：`project`、`requestId`、`request`、`model`、`userAgent`、`requestType`。
7. 请求头按 Go 里定的顺序写，`Authorization` 留必填凭据槽，`Chunked: true`。

**提醒：号恢复前不发任何请求、不抓新包。**上面的结构只来自 11-20 的 3 个请求，第四关对 Antigravity 只跑离线对照。

### 7.4 “对照官方报文”检查（第四关）

**做什么：**同样的对话内容，让转换器生成请求，经真实的传输写出去，拿线上的字节和官方抓包比。

**比线上的字节，不比转换器交出的结构。**`OutRequest.Header` 和官方一样，线上字节也可能不一样：传输会补 `Content-Length`、`Accept-Encoding`，会改头的顺序和大小写。所以第四关把生成的请求经核心的传输发到本机一个只收字节的套接字，用收到的字节去比。第 0 步的本机回环试验正好能复用。

**步骤：**

1. **存官方样例。**每个上游按客户端版本存一份，放私有目录：`testdata/private/official/<上游>/<版本>/`。每份样例记下：客户端版本、端点、登录方式、协议（HTTP/1.1 还是 HTTP/2）、怎么采集的、覆盖哪些对话形状。
2. **输入和答案分开。**优先用固定的文字、工具、编号驱动官方客户端，分别存输入和官方输出。只能从已有抓包反推输入时（例如 agy），反推的结果单独审核，不和被测转换器共用一段组装代码。不把未知字段整段复制回输出再宣布相同。
3. **生成请求。**把输入交给转换器，用第 1 层默认值生成请求，经传输写到本机套接字。
4. **逐项比。**

| 比什么 | 怎么比 | 例子 |
|---|---|---|
| 请求行 | 方法、路径、查询串、协议版本 | 官方 `?alt=sse`，我们没有 → 差异 |
| 消息长度方式 | 分块还是 `Content-Length` | 官方分块，我们 `Content-Length` → 差异 |
| 请求头顺序、大小写 | HTTP/1.1：只在证明抓包保真时逐个比；HTTP/2：比小写的字段名、伪头、必要的重复字段顺序 | 官方第 3 个是 `Transfer-Encoding` → 位置要相同 |
| 重复的请求头 | 逐条比，不先合成映射 | 两条 `anthropic-beta` 不能合成一条 |
| 请求头的值 | 固定的头比值；动态的头按字段登记 | `Content-Type` 要相同 |
| 请求体字段 | 有没有、缺省和 `null` 分开、值的类型、数组顺序 | 官方没有 `request.toolConfig`，我们有 → 差异 |
| 请求体字段顺序 | 样例确实保留了对象键顺序时，同一层的键顺序比 | 外层顺序不同 → 差异 |
| 固定值 | 允许清单外的值都比 | `userAgent` 要是 `antigravity` |
| 空白和转义 | 写明比不比；不混用“逐字节相同”和“按结构相同” | agy 样例按结构比，空白不比 |

5. **动态值怎么比：**允许值不同，但不免检整个字段。

| 动态的东西 | 怎么比 |
|---|---|
| 凭据 | 比字段在不在、方案（例 `Bearer`）、位置；值用假值 |
| 编号（`requestId`、会话号） | 比形状（例：`agent/` 开头）和同一份报文里的引用一致 |
| 时间 | 用固定输入；做不到就只比格式和范围 |
| 分块 | 比编码方式和解码后的内容，不比每块切在哪个字节 |
| 抓包机器的信息、`labels` 里随会话变的值、签名原文 | 只比类型和形状 |

6. **差异分两种：**要么修，要么写进允许清单。允许清单是转换器包里的 `official-allow.yaml`，一行一条：路径 + 原因。

```yaml
- {path: requestId, reason: 每次请求都变，只比开头 agent/}
- {path: request.contents[0].parts[0].text#ADDITIONAL_METADATA, reason: 内容随时间变}
- {path: header.Authorization, reason: 凭据}
```

允许清单的硬规矩：

1. 路径必须指到一个叶子值，不能是 `request`、`request.contents`、整个头块这种整段。
2. 结构差异（字段有没有、顺序、类型）永远不许进允许清单，只有值可以。
3. 默认只许这几类进清单：编号、时间戳、凭据、签名原文、抓包机器的信息、`labels` 里随会话变的值、节点地址和官方不同时的 `Host`。别的要单独写理由。

7. **反例测试：**故意去掉一个字段、写错一个头值、换一下工具顺序，第四关必须报差异。保证检查本身没瞎。
8. **选项只改值不改结构：**同一份输入，用第 1 层默认值和用一组改过值的选项各生成一次，字段集合和字段顺序必须相同，只有值不同。有这条测试，第四关只跑默认值才够（问题 6）。
9. **有没解释的差异，就不生效。**这一关排在编译、对照、性能三关后面，是第四关。
10. **缺样例就报“没验证”。**私有样例缺了，候选程序标“第四关没验证”，网页显示，不能跳过后报“全过”。完全没有官方样例的转换器，可以跑合成回归，但不标“已对齐官方”。
11. **官方升级时：**先存新版本的独立样例，再审结构变化和允许清单。候选程序从同一份配置和程序生成对照结果。例子：官方 1.5.14 加了一个 `labels` 字段，第四关报“官方有 `request.labels.xxx`，我们没有”。

**私有数据的规矩：**对照出错时只报路径、位置、差异类型，不打印内容（照 `codex-template-live.md` 的做法）。允许清单、测试代码提交进仓库；抓包、官方提示原文不提交。

**选项改动和第四关：**账号层改了 `thinking_level`，生成的请求就和官方不一样。怎么对待见问题 6。

---

## 八、SDK 的内容

### 8.1 包怎么分

| 包 | 层 | 内容 |
|---|---|---|
| `core` | 核心 | 第五节的接口和实现、主进程；分帧器接口和整段分帧器 `WholeBody` |
| `sdk/opt` | SDK | 选项声明、三层加载、Schema 生成、通用选项 `sdk.Common`（`headers`） |
| `sdk/jsonv` | SDK | JSON 只读树：一遍扫出位置，字符串不解码，原文干净就照搬字节 |
| `sdk/jsonw` | SDK | JSON 写出器：直接往字节缓冲写，键名预先转义 |
| `sdk/sse` | SDK | SSE 分帧器（实现 `core` 的分帧器接口）和写出；处理 `\r\n`、多行 `data:`、注释行；保留原始帧 |
| `sdk/errtab` | SDK | 错误表的查法：加载、校验、按固定优先级查 |
| `sdk/testkit` | SDK | 测试工具（8.4） |
| `llm` | 应用层 | 大模型通用选项 `llm.Common`、信号预设 |
| `llm/ir` | 应用层 | 中间格式 |
| `llm/ev` | 应用层 | 事件构造器：开块、增量、关块、结束 |
| `llm/schema` | 应用层 | 工具 schema 清洗：去掉上游不收的关键字、展开 `$ref`、按原文缓存 |
| `llm/toolname` | 应用层 | 工具名缩短、还原 |
| `llm/sig` | 应用层 | 签名打包：`rs1.<格式>.<base64url(JSON)>` |
| `llm/session` | 应用层 | 会话值：`sha256(会话键 + ":" + 节点编号)` 的前 32 个十六进制字符 |
| `conv/*` | 转换器 | 一种格式一个包 |
| `cmd/rosetta` | 组装 | `main`：核心 + 当前这批转换器 + 业务 |

SSE 的切法归 `sdk/sse`，不归 `core`。`core` 只定分帧器接口，`sdk` 导入 `core` 来实现它，方向不反。两家外审对放哪说法不同，这个做法两家都接受（DeepSeek 列为可选的做法，OpenAI 的推荐）。

上一版的 `sdk/hdr`（按 `header_order` 排序）删掉；请求头的顺序在转换器 Go 代码里，逐跳头由传输处理。

包名都是暂定，见第十四节。

> **1C 实现说明（转换器自己登记，分支 `step1c`；名字都暂定）：**
>
> 1. **约定。**转换器包在包级用一个导出变量登记每个转换器，写成 `reg.Def[选项]{…}` 字面量（包 `llm/reg`）。必填 `Name`（字符串常量）、`Converter`、`Defaults`、`Executor`（配置 `upstreams[].executor` 的值）、`Auth`（`oauth` 或 `apikey`）；选填 `Fixed`（固定头）、`HTTP1`、`BaseURL`（默认地址）。上游格式取 `Converter.Format()`。版本号来源看 `Defaults()` 的 `client_version`：不空的才用业务包同步到的版本号。一个包能登记几个（`conv/anthropic` 有三个）。约定的类型带中间格式，所以放 `llm/reg`，不放 `sdk`；`sdk/opt` 的包文档指过去。
> 2. **登记表编译时生成。**生成器 `convgen`（`go run ./cmd/convgen`）只读语法树。它扫 `conv/*`，查缺项、`Name` 不是常量、名字重复、变量没导出，写 `app/registry_gen.go`。类型对不对由编译器查。不用 `init()`。
> 3. **生成文件提交进仓库。**测试 `TestRegistryUpToDate` 比对它和 `conv/*`，不一致就失败。
> 4. **后台编译走同一个生成器。**做源码快照时，先复制，再在复制品里跑 `convgen`，然后算哈希、改只读。生成的文件在快照里，也进哈希，快照照旧不可变。转换器不合约定时，快照这一步失败，同一份源码不再试。
> 5. **业务包只认登记表。**`app` 删掉了按名字列的表和分支。执行器的格式、固定头、凭据类型、默认版本号、只用 HTTP/1.1，都从登记表按 `Executor` 汇总。
> 6. **接口。**`GET /admin/api/converters`（要登录）回 `{"converters": [{"name", "schema", "defaults"}]}`，默认值用 JSON，字段名同 YAML。
> 7. **11-24 用户定：**后台编译用正在跑的程序里编进去的生成器，不在快照里另跑 `go run ./cmd/convgen`。新源码改了登记约定时，第一次编译仍按旧规则生成；碰上时手动清一次编译工作区（9.1）。


### 8.2 SDK 必须守的 6 条（来自外审）

两家外审（`converter-arch-ds.md` 第五节、`converter-arch-openai.md` 第三节）对“转换器编进程序”提了 6 条必须改的。Go 版这样落实：

| 号 | 外审要求 | Go 怎么落实 |
|---|---|---|
| 1 | 接口不能在 `internal/`，外部转换器要编得过 | 接口在 `core`、`sdk`、`llm` 三个公开包；核心的实现放 `core/internal/`；仓库外的独立模块证明（4.5） |
| 2 | 别 N 个账号 N 份代码 | 一个转换器一份代码；账号之间的差别只用选项表达（6.4） |
| 3 | 性能责任转给写转换器的人，要护栏 | SDK 只给只读树和直接写字节的写出器；不给“整棵转成 `map[string]any`”的函数；第三关性能检查 |
| 4 | 源码版本要和运行的核心核对 | 构建清单（9.3）记 SDK 版本、IR 版本、源码哈希；工作进程启动时自查；网页显示。不把程序自报的版本字符串当成验证 |
| 5 | 构建要封闭 | `GOPROXY=off`、`GOTOOLCHAIN=local`、`CGO_ENABLED=0`；不跑 `go generate`。分支现在没有 `vendor` 目录，用 `-mod=readonly`（`app/compile.go:250`）；第 0 步准备好依赖（`vendor` 或固定的模块缓存），用空缓存、断网构建验收 |
| 6 | 每个转换器自带对照样例 | `conv/*/testdata/` 放成对的样例；第二关跑它 |

### 8.3 公共工具放哪

公共工具的归属和 Rust 版一样：通用的放 `sdk`，大模型专用的放 `llm`（8.1 的表）。现有代码大多能直接搬：

| 工具 | 现在在哪 | 搬到 |
|---|---|---|
| JSON 只读树 | `internal/doc` | `sdk/jsonv` |
| schema 清洗 | `codec/antigravity/schema.go`（463 行）、`schemacache.go` | `llm/schema`，用选项区分各家上游不收的关键字 |
| 工具名缩短 | `codec/toolname.go` | `llm/toolname` |
| 签名打包 | `codec/claude`、`codec/responses` 里 | `llm/sig` |
| 会话值 | `executor/openai`（`prompt_cache_key`） | `llm/session` |

### 8.4 测试工具

| 工具 | 做什么 | 例子 |
|---|---|---|
| `testkit.Golden` | 读样例目录，跑转换器，逐字节比；不同时打出 JSON 差异和第一个不同字节的位置 | `conv/codex/testdata/req/0042.in.json` → `0042.out.json` |
| `testkit.Stream` | 上游 SSE 文件 → 客户端 SSE 文件，逐事件比 | 40 条流 |
| `testkit.Errors` | 上游错误体 → 信号和给客户端的错误，逐条比 | 288 个错误体 |
| `testkit.Attempt` | 一次尝试的合同：工具短名冲突、换节点重建状态、落空重试、签名分片、回复头只交一次、四种流式组合 | Codex 非流式客户端 → 流式上游 |
| `testkit.Official` | 第四关：经传输写到本机套接字、逐项比、查允许清单、跑反例 | `official/antigravity/1.5.13/` |
| `rosetta replay` | 命令：拿当前程序跑一批抓包，输出结果目录 | `rosetta replay --conv codex --in captures/` |
| `rosetta diff` | 新旧两个程序跑同一批抓包，列出不同 | 改了 schema 清洗，看哪 3 个样例变了 |
| 抓包开关 | 业务包给某个调用方或节点开抓包，核心把每个阶段的字节写进本地目录；凭据由核心抹掉 | 给 `alice` 开 10 分钟 |
| 调试器 | 转换器是普通 Go 代码：`go test` 里打断点，用 Delve 单步 | VS Code + Go 插件 |

抓包格式沿用现有的对照集，不另起格式（`step1-4.md` 第八节）。

### 8.5 示例

1. `examples/echo`（仓库里）：一个入口转换器 + 一个上游转换器，把请求体原样转发。用来教接口。
2. `rosetta-sdk-example`（仓库外的独立 Go 模块）：`json-rename`，把请求体的 `a` 字段改名成 `b`，回复反过来。用来教只读树、写出器和选项声明，同时证明复用（4.5）。

两个示例都不进发布的程序。

---

## 九、转换器的编译和生效

### 9.1 在哪编

用户之前定的是在服务器上编。Go 工具链本机实测 `GOROOT` 269 MB [实测，go1.26.5]；加上依赖的源码和编译缓存，用户估约 1 GB。和独立构建服务的取舍见问题 1。

流程（照现有后台编译，提交 `b69b431`，在分支 `worktree-agent-a7fe4abcbb9963583` 的历史里）：

1. 用户把转换器改动推到 Git，或放进配置指定的源码目录。
2. 工作进程发现源码变了，做一份不可变的源码快照（复制并记哈希）。编译工作区同步时只删自己复制过去的文件（`merge-fix.md` 第 8 条）。
3. 从这份快照做一个产物（9.3），后台 `go build`，跑四关。
4. 四关都过：新程序和它的构建清单放进 `bin/` 目录；告诉主进程 `replace`。
5. 主进程起新工作进程，就绪后换下旧的（5.8）。

**构建的限制：**

1. 限核（例：`-p 2`）、限内存、限时（分支现在是 20 分钟，`app/compile.go:247`）。
2. 编译失败要限频：同一份源码哈希失败过，不重编；源码变了才再编。例：改错一次，后台不会每 10 秒重编一次烧 CPU。
3. 升级到新核心时，手动清一次编译工作区：旧工作区里的旧 `.go` 文件会编不过。

### 9.2 怎么校验

| 检查 | 怎么做 | 拦什么 |
|---|---|---|
| 导入白名单 | `go list -deps -json ./conv/...`：转换器只许导入 `core`、`sdk`、`llm` 和标准库的白名单包；按实际构建标签查所有候选包 | 偷偷引别的包 |
| 标准库白名单 | 只查转换器包自己的直接导入。允许：`bytes`、`strings`、`strconv`、`unicode/*`、`encoding/base64`、`encoding/hex`、`crypto/sha256`、`math`、`slices`、`maps`、`sort`、`errors`、`fmt`、`time`（只用类型）。不许：`os`、`net`、`net/http`、`syscall`、`unsafe`、`reflect`、`os/exec`、`sync`、`runtime` | 读文件、发网络、绕过类型 |
| 静态检查 | 用 `go/analysis` 写一个小分析器：禁 `go` 语句、`time.Now`、`time.Sleep`、`time.After`、写包级变量、cgo | 开协程、读时钟、全局状态 |
| 封闭构建 | 8.2 第 5 条 | 构建时联网下载 |
| 版本核对 | 8.2 第 4 条 | 源码和核心错版本 |

**警告：这些检查是“保持整洁”，不是安全隔离。**转换器和凭据在同一个进程里。检查挡住了直接 IO，挡不住死循环和大量分配，也证明不了纯函数。只接受自己人写的转换器。

**死循环和崩溃怎么办：**

1. 转换器 `panic`：核心在每次调用外面 `recover`，本请求回 500，记一条，进程不退。
2. 死循环：Go 不能杀掉一个协程。核心记每个请求“进转换器的时刻”。一个请求卡在转换器里超过 5 秒，按 5.8 的“工作进程卡死”处理。

### 9.3 四关

**四关用同一份不可变的产物跑。**产物包括：

| 产物里的东西 | 怎么固定 | 例子 |
|---|---|---|
| 源码快照 | 复制进只读目录，记哈希 | 源码哈希 `a91c…` |
| 依赖 | 固定的 `go.sum` 和准备好的依赖（`vendor` 或模块缓存），断网构建 | `GOPROXY=off` |
| 工具链 | 版本写进清单 | go1.26.5 |
| 构建标签 | 写进清单 | 无 |
| 测试材料 | 对照集、官方样例、性能输入都按版本号引用，版本写进清单 | 对照集 v8、`official/codex/0.171.0` |
| 默认配置 | 第 1 层的 `official.yaml` 来自同一份源码快照 | — |
| 固定基线 | 性能对比用的程序，写进清单 | `860a9eb` 的手写链路 |
| 程序 | 从上面这些编出来；四关跑的、上线的都是它 | `bin/rosetta-a91c…` |

现在分支的 `app/compile.go` 做不到这一条：`:121` 只算模板输入的标识，`:304` 同步时跳过测试文件和 `testdata`。第 0 步改。

| 关 | 做什么 | 通过标准 |
|---|---|---|
| 第一关：编译 | 9.2 的检查 + `go build`、`go vet`、`check-layers.sh` | 全过 |
| 第二关：旧行为对照 | 每个转换器跑自带样例，再跑全局抓包集（现有的全部对照集） | 逐字节相同；有意的变化列成具体样例，单独批准（见下） |
| 第三关：性能 | 新程序和固定基线，对同一批输入交替跑：纯转换 + 完整管道 + 分配 + 4 线程吞吐（第十节） | 第十节 10.2 的每一条门槛 |
| 第四关：对照官方报文 | 7.4 | 没有允许清单外的差异；缺样例的标“没验证” |

**第二关和第四关分开验收。**两关不能同时要求“和旧报文逐字节相同”和“和官方报文相同”。做法：

1. 第二关管旧行为。期望值是现有手写链路的输出。
2. 照官方改报文时（第十一节第 2 步），每处有意变化写成一个具体样例：旧输出、新输出、原因。用户单独批准以后，第二关的期望值才换成新的，并在 `step1-4.md` 的计数表里登记差额。
3. 没被列为有意变化的部分，第二关照旧逐字节比。例：照官方改了 Codex 的请求头，但客户端收到的工具参数、事件顺序不许变。
4. 第四关管官方新默认。缺样例或样例来源变了，候选程序的状态在网页上可见。

### 9.4 编译时间

| 情况 | 时间 | 依据 |
|---|---|---|
| 有构建缓存，改了转换器 | 5.4 到 7.6 秒后新进程接班 [实测] | `compiled-handoff-prod.md`：生成代码进正式程序的接班 |
| 空缓存 | 约 41 秒 [实测] | 同上 |
| 加上第二、三、四关 | 再加 30 到 90 秒 [推断] | 对照集约 1,500 个样例；性能 3 轮交替 |

上面的实测是历史数，编的是模板生成的 Go 代码，不含新的四关。手写转换器的包大小和它同一量级，推断编译时间相近。

### 9.5 失败回退

**回退的是一整套能一起启动的东西：程序 + 它的构建清单 + 它认得的配置 + 数据库。**

| 失败在哪 | 结果 |
|---|---|
| 编译失败 | 不换；网页显示错误；旧程序照跑；同一份源码不再重编 |
| 对照不过 | 不换；显示第一个不同的样例和差异 |
| 性能不过 | 不换；显示每个场景的倍数 |
| 对照官方报文不过 | 不换；显示每处差异的路径 |
| 新工作进程自检不过 | 主进程杀掉它；旧的照跑 |
| 新工作进程就绪后崩溃 | 主进程换回上一份通过各关的程序；快照按旧程序拼（5.5） |
| 快照引用了程序里没有的转换器 | 业务包不把这些节点放进快照，网页标“本程序不支持”（5.5） |

**配置：**新字段要等认得它的程序接班后才能保存。业务包按当前在跑程序的选项声明校验。退回旧程序时，用了新字段的节点按 5.5 不放进快照，别的节点照常。

**数据库：**表结构只做新旧程序都能读写的改动。先加，等旧程序全部退出、不会再退回到它以后，再删旧的。每次换版验收时，跑一遍“新旧两个工作进程同时读写同一个库”。

**例子：**新程序给账号表加了一列 `prompt`。旧程序不读这一列，照常工作；退回旧程序时，数据库不用动。

**保留最近 3 份通过各关的程序，每份带构建清单。**

---

## 十、性能目标和验收口径

### 10.1 口径

完全沿用 `step1-4.md` 第二节的测法。

| 项 | 做法 |
|---|---|
| 固定基线 | Go `main`（`860a9eb`）的手写链路。每一版都和它比，不和当前在跑的程序比；和当前程序比只做回归告警 |
| 冷 | 清缓存在计时外；schema 缓存一律不命中 |
| 热 | 每个输入先跑 3 遍 |
| 稳态会话 | 一段对话 20 轮，每轮多一条消息；两种：工具表每段不同、工具表跨会话相同 |
| 线程 | 钉 8 到 11 四个核；1 线程报中位数和 p99；4 线程另报吞吐 |
| 交替 | 两边交替跑，每轮先后对调；3 轮，每边每轮 0.5 秒；噪声盖过 5% 就加轮数 |
| 输入 | 60 个真实抓包；1 MB 合成长对话；1 MB 图片；回复流每个事件（合成 38 条、真实 2 条）；非流式大回复 256 KB |
| 完整管道 | 客户端 → rosetta → 本机假 Codex（走本机回环网络）→ 回复流 → 记录；两边逐字节核对 |
| 分配和内存 | 每请求分配字节、每事件分配次数；每路常驻内存 |

**为什么不和当前在跑的程序比：**每版都允许比上一版慢一点，小的变慢会一版一版攒起来。对固定基线比，攒不起来。

### 10.2 目标

转换代码是从现有手写链路搬过来的，所以目标是“不比现在慢”。下面每一条都是第三关的门槛。

| 场景 | 门槛（相对固定基线） | 依据 |
|---|---|---|
| 纯转换，所有场景中位数 | ≤ 1.05 倍 | 代码搬家，多一层接口调用 [推断] |
| 纯转换，回复流每个事件 | ≤ 1.05 倍（现在约 1.1 微秒） | 同上；`Step` 的缓冲由核心复用 |
| 纯转换，每事件分配次数 | ≤ 1.0 倍 | 每事件多一次分配就可能超 5% |
| 纯转换，p99 | ≤ 1.2 倍 | 噪声大，只看量级 |
| 完整管道，中位数延迟 | ≤ 1.05 倍 | |
| 完整管道，4 线程吞吐 | ≥ 0.95 倍 | |
| 每请求分配字节 | ≤ 1.0 倍 | 规则引擎退役后少了规则阶段的解析，推断会少 |
| `Apply` 一份 1,000 个节点的快照 | ≤ 100 毫秒 | 推断 |

**判定：**先在相同的报文字节下验证 5% 的门槛。量出来超了，重跑一次；还超就拒。噪声盖过 5% 时加轮数再判，不能拿“没超 15%”当作“没超 5%”的证据。上一版第三关的 1.15 倍只是噪声的量级，不再当门槛。

**照官方组装另报。**照官方组装（第七节）会改变请求体的内容，例如 Antigravity 多了约 20 KB 系统提示。这部分在相同字节的门槛之外单独报真实开销，不算进上面的倍数。

**没有 1 MB 真实长对话抓包**，这一项不测（`step1-4.md` 第二节）。

---

## 十一、迁移计划

**从现有 Go 代码改，不重写。**可复用现有转换代码，不等于第 1 步只是改包名：现有尝试循环、流读者、用量、规则阶段都依赖业务，新的快照、凭据、信号合同要重接。所以第 1 步缩小，先只证明“新核心 + 现有手写转换器，行为不变”，照官方的改动放到第 2 步。

**不留兼容旧路。**新核心在新包里搭，旧的 `server`、`pipeline` 在切换提交之前照常服务。切换是一次提交：`cmd/rosetta` 改用新核心，同一批提交删掉旧 `server`、`pipeline` 和规则引擎。配置里没有“走旧路”的开关。

**起点** [推断，第 0 步核实]：主进程、刷新租约、编译工作区三组改动在分支 `worktree-agent-a7fe4abcbb9963583`（和 `main` 的共同起点是 `860a9eb`）。这个分支也带着已否决的模板语言（`templates`、`internal/tl`）。推荐从这个分支出发，先删模板语言，再做第 1 步。理由：后台编译、接班和模板代码交织在一起，挑提交到 `main` 上容易漏。

### 第 0 步：清理起点，补产物

| 做什么 | 验收 |
|---|---|
| 列出分支上的提交：哪些是已否决的模板语言，哪些是要保留的主进程、租约、工作区 | 清单写进报告 |
| 删 `templates`、`internal/tl`、`scripts/check-gen.sh`、`wip-memo-purity` 相关；后台编译改成编普通 Go 源码 | `go test -p 2 ./...` 全过；保留的测试 `TestRefreshLeaseAcrossProcesses`、`TestCooldownSyncAcrossProcesses`、`master.*`、工作区测试全过 |
| 后台编译改成从不可变的源码快照做产物（9.3）；准备依赖 | 空缓存、断网构建成功；构建清单记全 9.3 表里的东西 |
| 接班按 5.8 的五种情况各测一次 | 就绪前失败、正常排空：0 失败、0 断流；就绪后崩溃：记回退时间和被断的请求数 |
| 本机回环实测：Go 标准库 HTTP/1.1 和 HTTP/2 实际写出的头；抓包工具会不会重排头 | 抓字节，写进报告（问题 3 要用） |
| 确认现在没通过的静态代码检查项是否已清 | 报告列出 |

### 第 1 步：新核心 + 现有手写转换器，行为不变

**1A：锁接口，Codex 纵向样例。**

| 做什么 | 验收 |
|---|---|
| 在新包里搭 `core`（5.2 到 5.6）、`sdk`（选项机制、`jsonv`、`jsonw`、`sse`、`errtab`、`testkit`）、`llm`（`ir` 等） | `check-layers.sh` 过 |
| Codex 上游：`codec/responses` 上游部分 + `executor/openai` 的身份和 `codexWire` → `conv/codex`；报文和现在完全一样 | 现有 Codex 对照集逐字节相同：请求 161 个（相同 158，两边都报错 3）；回复流 40 条；错误 105 + 288 个（`step1-4.md` 第八节） |
| Claude 入口、Responses 入口接到新核心 | 用本机假服务验收：Claude → Codex 流式；Responses → Codex 非流式；401 刷新；换节点；上游截断 |
| 一次尝试的合同（5.2） | `testkit.Attempt` 全过 |
| 仓库外的独立模块 `rosetta-sdk-example`（4.5） | 编得过、测试过；依赖里没有 `llm`、`conv`、业务包 |

**1B：其余现有路径全接上，一次切换。**

| 做什么 | 验收 |
|---|---|
| Anthropic 两种登录方式、上游数 token、Antigravity（现有写法）、`compatible` 两种 → 新转换器；报文和现在完全一样 | 各自的现有对照集逐字节相同；按入口、登录方式、流式和非流式分组 |
| 模型清单、本地数 token → 业务包的应用路由 | 回复和现在相同 |
| `sdk/opt`、`llm.Common`、三层合并、错误表和信号预设 | 写错的配置拒绝加载，旧快照继续用；有效的覆盖只影响新请求；6.2、6.3 的拒绝和覆盖例子都有测试 |
| 业务包 `auth` 实现 `Credentials`（5.6） | 5.6 末尾“验收要测的”全过 |
| 现有规则全部迁到选项、错误表、`Classify`（6.7）；示例配置改写 | 示例配置只用选项能跑；Claude → Codex 端到端 278 次逐字节相同；Claude 入口回复 80 个逐字节相同 |
| 切换：`cmd/rosetta` 改用新核心；删旧 `server`、`pipeline`、`internal/chain`、`expr`、`ops`、`plugin`、`path` | `go build ./...` 过；`go.mod` 里没有 `goja`、`expr-lang/expr`；运行配置里没有规则引用 |

**第 1 步验收标准（全过才进第 2 步）：**

1. **旧行为对照**（第二关）：上面的对照集全过，没有有意变化。
2. **性能**：第十节的门槛全部达到。
3. **接班**：按 5.8 的五种情况分开验收；正常排空 0 失败、0 断流；就绪后崩溃记回退时间和被断的数。
4. **真实上游**：要用户亲口批准再发。批准后每种上游至少 5 个请求，含流式、工具调用、连续两轮对话。断言内容：结束事件对、工具名和参数对、第二轮能把上一轮的工具调用和签名带回去、中途换一次版旧流完整。只看“全部 200”不够。Antigravity 号恢复前不发。

### 第 2 步：照官方的默认值 + 第四关

| 做什么 | 验收 |
|---|---|
| `testkit.Official`、`official-allow.yaml`、反例测试、“选项只改值不改结构”测试（7.4） | 反例全部报差异 |
| Codex 官方样例（问题 5 定了以后） | 至少 3 段：纯文字、带工具、两轮对话；样例带 7.4 第 1 步的说明 |
| Codex 改成照官方；每处有意变化写成样例，用户批了才换第二关的期望值 | 第四关没有允许清单外的差异；第二关按批过的新期望值全过 |
| Anthropic 两种照官方：订阅照 Claude Code；key 直通路照“客户端原文 + key”，转换路照官方 SDK | 同上；数 token 和对话分开验 |
| `compatible`（DeepSeek）照官方：Anthropic 接口、Responses 接口分两组 | 分别测正常结束、不完整、错误、工具回放、不支持的参数 |

### 第 3 步：网页表单

| 做什么 | 验收 |
|---|---|
| 按 Schema 画选项表单，显示值来自哪一层；资源名画下拉框 | 用已有的 Codex 或 Anthropic 选项验收：改一个值保存后，下一个请求就用新值；写错的值保存不了 |

### 第 4 步：Antigravity 照 agy 1.5.13

| 做什么 | 验收 |
|---|---|
| `conv/antigravity` 照 agy 1.5.13（7.3 的 13 处有意变化，各写成样例，用户批） | 第四关对 `agy-cap` 的 3 个请求：只认已见过的对话形状，没有允许清单外的差异；现有回复流对照全过。**号恢复前不发请求** |

### 以后再做（不在本计划里）

WebSocket 上游（`docs/plan-generic-layer.md` 的 W 系列）、TLS 指纹档案（同文 T 系列，用 `utls`，在 `core` 的连接层，那时再加进白名单）、DeepSeek 的 Chat Completions 接口。

---

## 十二、风险

| 号 | 风险 | 影响 | 怎么处理 |
|---|---|---|---|
| 1 | 官方抓包少：agy 只有 3 个请求，Codex 还没有 | 第四关只能保证这几种对话形状一样 | 号恢复、问题 5 定了以后补抓；每种对话形状至少一个；没样例的标“没验证” |
| 2 | 官方客户端的值里有机器信息 | 照抄会带上抓包机器的路径等 | 拆文件时换成中性值（7.3 注意） |
| 3 | 转换器死循环拖住请求 | 部分请求卡住 | 9.2 的看门狗；5.8 的“工作进程卡死”；第二关跑样例能拦大部分 |
| 4 | 线上头顺序和 HTTP/2 | 第四关和线上可能两张皮 | 第 0 步实测；问题 3 |
| 5 | 选项和第四关冲突 | 账号层改了值，请求就不再和官方一样 | 问题 6；“选项只改值不改结构”测试 |
| 6 | 照官方组装让请求变大 | Antigravity 每个请求多约 20 KB 系统提示 | 单独报性能；官方本来就这么发 |
| 7 | 删匹配句写原文 | Claude Code 改措辞后删不掉 | 删安全提示不是默认、不是成功条件（6.7）；没有说明的 429 用离线错误样例验证回错、重试、摘除；给 Antigravity 的 429 加告警 |
| 8 | 规则引擎退役后运维不能临时改报文 | 线上遇到新问题要改 Go、编译、过四关（约 1 到 2 分钟） | 用户已定（定 6）；能用选项解决的不用编译 |
| 9 | 回退后新配置旧程序读不了 | 用了新转换器、新字段的账号不可用 | 快照按当前程序拼，这些节点标“本程序不支持”，别的照常（5.5、9.5） |
| 10 | 就绪后崩溃会断流 | 崩溃进程手上的请求失败 | 不宣称回退能救旧流；单独记数（5.8） |

---

## 十三、要用户定的问题

Rust 版的 9 题里，Pingora（1）、启动器（2）、控制面协议（3）、控制面不在能否启动（7）、Go 和 Rust 并行（9）已经不存在；中间格式放哪（4）、规则引擎退役（8）用户已定。剩下的和新出现的重新编号如下。

两家外审（OpenAI、DeepSeek）的表态：

| 题 | OpenAI | DeepSeek | 现在的状态 |
|---|---|---|---|
| 1 转换器在哪编 | 同意推荐 | 同意推荐 | 已定：照推荐 |
| 2 粘性怎么做 | 同意推荐 | 同意推荐 | 已定：照推荐 |
| 3 请求头顺序和大小写 | 另提方案 | 同意推荐，但指出理由错 | 已定：乙 |
| 4 删匹配句怎么匹配 | 另提方案 | 同意推荐 | 已定：乙 |
| 5 Codex 官方包怎么抓 | 另提方案 | 同意推荐 | 已定：乙 |
| 6 选项改了第四关怎么办 | 同意推荐 | 同意推荐 | 已定：照推荐 |

**问题 1：转换器在哪编（已定：照推荐）**
- **推荐：**照用户之前定的，在服务器上编，就在 rosetta 的机器上，由工作进程在后台编。理由：现有后台编译和接班已经实测过（有缓存 5.4 到 7.6 秒）；少一个服务；Go 工具链约 1 GB，比 Rust 小。
- **两家补充：**构建限核、限内存、限时；编译失败限频；不改现有接班方式（已写进 9.1）。
- **备选：**独立的构建服务（一个单独的容器带 Go 工具链）。好处：rosetta 的镜像小约 1 GB；编译不抢请求的 CPU（冷编译约 41 秒占满几个核）。代价：多一个服务，要传源码和程序；构建服务挂了就不能换转换器。
- 可以吗？

**问题 2：粘性怎么做（已定：照推荐）**
- **推荐：**按权重的稳定散列（加权最高随机权重散列，rendezvous hashing），不存表。理由：换工作进程以后，同一个会话仍落在同一个节点，前缀缓存不丢；不用把绑定存库。外审也这样提（`rust-core-review-openai.md` 第一节第 6 题）。
- **两家补充：**
  1. 散列的输入和算法写死，配对照向量测试，覆盖换进程、节点摘除和恢复。例：同一组节点下，`session-17` 两个进程都选 `cx02`。
  2. 粘性键按“调用方 + 池”隔开（5.5）。
  3. 两个进程的摘除记录还没同步时（最多 1 秒），不承诺选中同一节点。
  4. 改权重会让所有键重排一次；运维改权重时网页提示“会话会迁一次”。
  5. 选了这条，就删 `Pool.StickyTTL`，不留粘性表（5.5 的草稿已删）。
- **备选：**内存里一张“粘性键 → 节点”的表，按池设 TTL。代价：每次换工作进程表就清空，每个会话第一轮可能换节点，上游前缀缓存不命中一次。
- 稳定散列的代价：节点摘除恢复以后，会话会迁回原节点，再不命中一次缓存。
- 可以吗？

**问题 3：线上请求头的顺序和大小写怎么保证（已定：乙。第 0 步先核实官方协议和抓包是否保真，再决定要不要重排）**

两个方案都同意：官方头的顺序只在 Go 里定一处（5.7）；第四关比线上字节（7.4）。分歧在“要不要现在就在线上重排、HTTP/2 怎么办”。

- **方案甲（原推荐，DeepSeek 同意）：**核心对 HTTP/1.1 包一层连接，按 Go 里定的顺序在线上重排头的顺序和大小写，照 CPA `internal/httpwire/ordered_conn.go`。所有要头顺序的上游一律只走 HTTP/1.1，沿用 `c5529f6`（TLS 握手也只声明 `http/1.1`）。
  - 理由（已更正）：Go 标准库把普通头按名字排序。Codex 命令行（Rust）、agy 的头顺序都不是这个样子：agy 抓包是 `Authorization`、`Content-Type`、`Accept-Encoding`，不是字典序。上一版说“agy 用 Go 标准库、不受影响”是错的。不重排，Antigravity 和 Codex 的第四关都过不了。
  - 代价：多一层连接包装要维护。CPA 按“方法 + 请求目标”查顺序，同一目标在复用的连接上可能有两种顺序，要证明不串、不改代理、分块、连接复用的语义。官方要是用 HTTP/2，强制 HTTP/1.1 就和官方的协议不同。
- **方案乙（OpenAI 提）：**先在第 0 步核对真实协议和抓包是否保真（抓包工具会不会重排头），再决定要不要在 HTTP/1.1 上重排。HTTP/2 上游比解码后的小写字段，不比顺序。不为了过第四关把官方的 HTTP/2 改成 HTTP/1.1。
  - 理由：只凭 Rust 或 Go 猜官方头顺序不可靠；只凭头列表也推不出抓包工具保留了线上顺序。证据不足就先不加线上重排这一层。
  - 代价：第 0 步出结果以前，第四关的头顺序这一项定不了；如果证实要重排，再做方案甲的包装，晚一步。官方用 HTTP/2 的上游，头顺序不比，只比字段。
- 请定甲或乙。

**问题 4：删匹配句怎么匹配（已定：乙。先按段切开，只认整段完全相同和已识别块的开头匹配）**

两个方案都同意：不用正则（正则是一种表达式，违背定 7）；删安全提示不是默认、不是成功条件（6.7）。分歧在“匹配单位多宽”。

- **方案甲（原推荐，DeepSeek 同意）：**只认两种：`prefix`（这段以它开头）、`contains`（这段包含它）。
  - 理由：YAML 只放值；现有要删的 3 处（计费头、安全工具句、`<pasted_content>`）这两种都能写。
  - DeepSeek 补充：匹配只用在客户端的系统提示里，不用在请求头、不用在用户消息里。
  - 代价：`contains` 宽，可能删掉恰好含同一串字的用户自己写的段落。
- **方案乙（OpenAI 提）：**先定义匹配单位，只支持明确分段的“整段完全相同”和“已识别的块的开头匹配”，不做宽泛的包含匹配。
  - 理由：只删独立的块（例如计费元数据块），不碰含同一串字的用户段落。
  - 代价：要先在 Go 里定“段”和“已识别的块”怎么切；现在的安全工具句如果嵌在一段长文字中间，整段完全相同删不到，要另写切块的 Go 代码。
- 请定甲或乙。

**问题 5：Codex 官方包怎么抓（已定：乙。先用本机假服务离线收官方 Codex 命令行的请求，对照源码核实；不够时再单独申请真实抓包）**

两个方案都同意：样例要带客户端版本、登录方式、协议、采集方法（7.4）；Antigravity 号恢复前只做离线对照。

- **方案甲（原推荐，DeepSeek 同意）：**用户本机的 Codex 命令行，经本机抓包代理连真 `chatgpt.com`，用一个只给测试用的号，发 3 段很短的对话（纯文字、带工具、两轮）。**这是真实的上游请求，要用户亲口批准再做。**
  - 理由：抓到的就是真线上的头和体；本机假服务那条路 Codex 可能换一套头或路径 [推断，`docs/plan-generic-layer.md` 4.10 也没核实]。
  - DeepSeek 补充的准备：先确认 Codex 命令行认不认本机的证书（把本机证书装进系统信任，或给它 `SSL_CERT_FILE`）；只用测试号；抓包代理把 `Authorization` 抹掉，只留长度和前缀；同一次再抓一份连本机假服务的，两份对比，就知道假服务那条路能不能用。
  - 代价：发真实上游请求；要准备证书拦截。
- **方案乙（OpenAI 提）：**先用本机假服务和官方源码离线验证，样例标“本地实测”或“源码验证”；仍有证据缺口时，再单独申请真实抓包。
  - 理由：不发真实请求就能先推进；离线样例的来源写清楚，不冒充真线上。
  - 代价：离线样例证明不了真实订阅链路已经过第四关；Codex 在自定义地址下可能换头或路径，样例可能和真线上不同，第四关要等真实抓包批下来才算真正对齐。
- 请定甲或乙。

**问题 6：选项改了以后，第四关怎么对待（已定：照推荐）**
- **推荐：**第四关只拿第 1 层默认值跑，管 Go 代码和默认值。上游、账号层改的选项校验过就马上生效，不拦；网页在这个账号旁边标“和官方不同的选项：`thinking_level`”。理由：定 4 说选项改了马上生效；改选项的人是故意的。
- **两家补充：**加“选项只改值不改结构”的测试（7.4 第 8 条），有它第四关只跑默认值才够；第 2 层的“官方跟进”值只算覆盖，不改官方基线（6.4）。
- **备选：**每次选项改动都跑一次第四关，有差异就不生效。代价：违背“马上生效”；很多选项（例如模型映射）本来就会让请求和官方不同，要写大量允许清单。
- 可以吗？

---

## 十四、新名字（都是暂定，提交前报给用户）

| 名字 | 是什么 | 为什么这么叫 |
|---|---|---|
| `core` | 核心包 | 用户定的名字。现在的 `core/core.go` 搬走，让出这个名字 |
| `sdk`、`sdk/opt`、`sdk/jsonv`、`sdk/jsonw`、`sdk/sse`、`sdk/errtab`、`sdk/testkit` | SDK 的包 | `jsonv` = JSON 只读视图，`jsonw` = JSON 写出，`errtab` = 错误表 |
| `llm`、`llm/ir`、`llm/ev`、`llm/schema`、`llm/toolname`、`llm/sig`、`llm/session` | 应用层的包 | 说清它只属于大模型应用 |
| `sdk.Common`、`llm.Common` | 两层通用选项 | 第一节的落实办法 |
| `conv/codex` 等 | 转换器包 | `conv` 是 converter（转换器）的缩写 |
| `anthropic-key`、`anthropic-sub` | 两个 Anthropic 转换器 | 不用“样式”这个概念 |
| `compatible-claude`、`compatible-responses` | API key 兼容接口的两个转换器（DeepSeek 等） | 照现有 `executor/compatible` 的名字 |
| `UpstreamReader`、`ReadHead`、`Mode`、`Verdict`、`Framer`、`WholeBody` | 一次尝试的接口 | 5.2 |
| `InvalidResult`（`Fresh`、`Later`、`Relogin`、`NoRefresh`） | 刷新的四类结果 | 5.6 |
| 信号预设名：`usage_limit`、`retry_after`、`usage_window`、`credential_invalid`、`strip_thinking`、`return` | 错误表里写的名字 | 5.4 |
| `auth` | 业务包：登录、刷新、凭据 | 从 `executor/oauth` 来 |
| `official.yaml`、`official-allow.yaml` | 转换器包里的第 1 层默认值、第四关允许清单 | |
| `testdata/private/official/` | 官方抓包目录 | |
| `scripts/check-layers.sh` | 包分层检查 | |
| `rosetta-sdk-example` | 仓库外证明复用的独立模块 | |
| 模块路径 | `go.mod` 的 module 行，现在是 `rosetta` | 别的项目要 `go get`，得换成能下载的地址，地址待用户给 |

---

## 十五、出处

### Go 和库

- `net/http` 客户端写请求头：go1.26.5 `net/http/request.go:679`、`:710`，`net/http/header.go:179`（OpenAI 外审核对的行号）
- HTTP/2 写请求头：go1.26.5 `net/http/internal/httpcommon/httpcommon.go:215`、`:307`、`:398`；RFC 9113 第 8.2、8.3 节：https://www.rfc-editor.org/rfc/rfc9113.html#section-8.2
- `go list -deps -json`：https://pkg.go.dev/cmd/go#hdr-List_packages_or_modules
- `go/analysis`（写静态检查）：https://pkg.go.dev/golang.org/x/tools/go/analysis
- `yaml.v3` 的 `Decoder.KnownFields`：https://pkg.go.dev/go.yaml.in/yaml/v3#Decoder.KnownFields
- `invopop/jsonschema`（从 Go 结构生成 JSON Schema）：https://github.com/invopop/jsonschema
- `santhosh-tekuri/jsonschema`（已在 `go.mod`）：https://github.com/santhosh-tekuri/jsonschema
- `singleflight`：https://pkg.go.dev/golang.org/x/sync/singleflight
- rendezvous hashing：https://en.wikipedia.org/wiki/Rendezvous_hashing

### 官方客户端和接口文档

- Codex 配置（登录地址、自定义上游、WebSocket）：https://learn.chatgpt.com/docs/config-file/config-reference
- Anthropic 官方 Go SDK：https://platform.claude.com/docs/en/api/sdks/go
- DeepSeek 文档首页：https://api-docs.deepseek.com/；Responses 指南：https://api-docs.deepseek.com/guides/responses_api；思考模式：https://api-docs.deepseek.com/guides/thinking_mode

### Envoy（只借语义，不用协议）

- 摘除（outlier detection）：https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/upstream/outlier
- 重试和换主机：https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/http/http_routing#retry-semantics
- 重试预算（`retry_budget`）：https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/cluster/v3/circuit_breaker.proto

### sub2api（`~/sub2api-release-0214/backend/internal/service/`）

| 话题 | 文件和行号 |
|---|---|
| 上游错误总入口 | `ratelimit_service.go:333`（`HandleUpstreamError`） |
| 401 | `ratelimit_service.go:445` |
| 429、529 | `ratelimit_service.go:577`、`:580`；429 细节 `:1240`（`handle429`） |
| 提前刷新的窗口 | `token_refresher.go:52`（`NeedsRefresh`） |
| 粘性会话 | `gateway_service.go:968`（`BindStickySession`） |
| 每个账号的身份指纹 | `identity_service.go:174`（`GetOrCreateFingerprint`） |

### CPA（`~/src-ref/CLIProxyAPI/`）

| 话题 | 文件和行号 |
|---|---|
| HTTP/1.1 线上重排头顺序和大小写 | `internal/httpwire/ordered_conn.go:17-31`（`RequestHeaderOrder`、`NewOrderedRequestConn`） |
| 401 后先刷新再重试 | `sdk/cliproxy/auth/conductor_refresh.go:1188`（`RefreshAfterUnauthorized`） |
| 权重挑选加会话亲和 | `sdk/cliproxy/auth/selector_weighted.go:56` |
| 插件接口的版本演变 | `sdk/pluginabi/types.go:10-40` |

### rosetta 自己的

| 话题 | 位置 |
|---|---|
| 现有阶段、⑦ 错误规则、重试和换号、直通 | `docs/host.md` 5.1、5.4、5.5、5.6 |
| 5.3 核对表用到的现有代码 | `codec/codec.go:88`；`pipeline/call.go:97`、`:115`；`pipeline/attempt.go:51`、`:91`、`:150`；`pipeline/count.go:53`；`executor/executor.go:53`、`:66`；`executor/openai/openai.go:118`、`:165`；`executor/openai/wire.go:41`；`executor/openai/usage.go:23`；`executor/anthropic/anthropic.go:6`、`:102`、`:165`；`executor/compatible/compatible.go:1-10`；`codec/responses/request.go:31`、`stream.go:31`；`codec/antigravity/stream.go:38`、`antigravity.go:12` |
| Antigravity 接法 | `docs/plan-antigravity.md` |
| WebSocket、TLS 指纹 | `docs/plan-generic-layer.md` 第四、五节 |
| 6 层请求头 | `executor/headers.go` |
| 只走 HTTP/1.1 的 TLS 握手 | 提交 `c5529f6`（`executor/transport.go`） |
| 现有规则 | `examples/codex/rules/`、`examples/antigravity/rules/`、`examples/acceptance/rules/` |
| agy 1.5.13 抓包（私有，只看结构） | `testdata/private/agy-cap/flows/030-*`、`flows2/023-*`、`flows2/025-*` |
| 主进程 + 工作进程、刷新租约、编译工作区 | 分支 `worktree-agent-a7fe4abcbb9963583`（`master/master.go`；`175360a`、`7add3d8`、`766dd22`、`3b34741`；`app/compile.go:121`、`:247`、`:250`、`:304`；`app/app.go:475`；`executor/oauth/oauth.go`） |

### 试验报告和外审（不在仓库里）

| 话题 | 报告 |
|---|---|
| 本文的外审 | `core-sdk-review-openai.md`、`core-sdk-review-ds.md`、`core-sdk-review-brief.md` |
| 主进程接班实测、刷新租约测试、冷却同步 | `merge-fix.md` 第一、五节 |
| 后台编译和接班时间 | `compiled-handoff-prod.md` |
| 测法、对照集 | `step1-4.md` 第二、八节 |
| 转换器编进程序的 6 条 | `converter-arch-openai.md`、`converter-arch-ds.md` |
| Rust 版外审（快照、信号、粘性、刷新结果） | `rust-core-review-openai.md` |
| Antigravity 对照数 | `antigravity-template.md` |
| 私有数据只报位置的做法 | `codex-template-live.md` |

报告目录可能被清理；要长期留，先搬进仓库的 `docs/` 或别处。

---

## 十六、按外审改了什么（11-23）

用户批准：两家一致的意见全部落实；有分歧的问题 3、4、5 并列写出，待用户定。

| # | 外审意见（两家一致） | 改了哪里 | 改成什么 |
|---|---|---|---|
| 1 | 转换器接口补一次尝试的合同 | 5.1、5.2、新 5.3 | `Build` 交出尝试读者，带私有状态；`ReadHead` 每次尝试调一次；`ClientStream` 和 `UpstreamStream` 分开，四种组合；`Mode` 分开请求和回复的直通；`Op` 进接口；`Verdict` 带原文错误；`Step.Pass` 删掉；新加核对表（Codex、Anthropic 两种、Antigravity、DeepSeek） |
| 2 | 四关用同一份不可变的产物 | 9.1、9.3、9.5、第 0 步 | 产物 = 源码快照 + 依赖 + 工具链 + 测试材料 + 默认配置 + 固定基线 + 程序；回退时程序、配置、数据库一起可用 |
| 3 | 接班和刷新补失败合同 | 5.6、5.8 | 刷新四类结果用类型；请求等待和共享刷新两个期限；节点世代；跨进程摘除 1 秒内生效；接班分五种情况，加心跳 |
| 4 | 锁住选项边界 | 第一节说明、6.1、6.2、6.3、6.6、6.7、7.3 | 大模型选项移到 `llm.Common`；`header_order` 删掉；错误表只写信号预设名，匹配和优先级写死；`model_map` 先精确后最长前缀；零值不等于没写；长文本用资源名不用任意路径；删安全提示不进默认值、不当成功条件 |
| 5 | 旧行为回归和照官方分开验收；性能用固定基线 | 9.3、10.1、10.2 | 第二关管旧行为，有意变化逐个批；第三关对 `860a9eb` 比，完整管道、分配、4 线程都是门槛；1.15 倍不再当门槛 |
| 6 | 缩小第 1 步；独立模块证明复用 | 第十一节、4.5、8.5 | 第 1 步只接现有手写转换器、行为不变（1A Codex 纵向 + 独立模块；1B 其余全接、一次切换）；照官方放第 2 步 |
| 7 | 第四关比线上字节 | 7.4 | 经传输写到本机套接字比；按协议定比法；允许清单只许叶子值；反例测试；缺样例报“没验证” |
| 8 | 更正 agy 头顺序的推断 | 5.7、7.3、问题 3 | agy 抓包不是 Go 字典序，agy 也受影响 |
| 9 | 依赖白名单和实现对齐；SSE 归属 | 4.2、8.1 | `core` 加 `yaml.v3`、去 `utls`；`sdk` 加 `yaml.v3` 和两个 jsonschema 库；`core` 只定分帧器接口，SSE 切法归 `sdk/sse` |
| 10 | 回退的程序装不下新快照 | 5.5、9.5 | 快照按当前在跑的程序拼，不认识的节点标“本程序不支持” |
| 11 | 粘性键按调用方和池隔开；删 `StickyTTL` | 5.5、问题 2 | 已改 |
| 12 | 官方客户端选法和缺口 | 7.1 | `anthropic-key` 直通路照“客户端原文 + key”；Codex 默认 UA 不是官方；DeepSeek 分两组 |
| 13 | 漏掉的迁移对象 | 4.4、6.7、第十一节 | `executor/compatible` → `conv/compatible`；模型清单、本地数 token 归业务包；删选项的操作步骤 |
| 14 | 问题 1、2、6 的补充 | 第十三节 | 编译限频；散列对照向量；“选项只改值不改结构”测试 |
| 15 | “整段读、整段发”的范围写明 | 4.5 | 已写 |
