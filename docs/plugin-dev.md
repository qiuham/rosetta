# 插件开发（rosetta plugin new、调试宿主、打包）

写于 2026-11-27（北京时间），分支 `v4-devkit`。新名字都是暂定：`rosetta plugin new`、`rosetta plugin pack`、`sdk/devhost`（调试宿主）、optlint（选项检查）。

插件只依赖 SDK（`rosetta/sdk`，见 `docs/sdk.md`）。日常开发不需要 rosetta 的框架主体：写代码、跑测试、接客户端调试都在插件自己的目录里做。
最后用发布好的 rosetta 上传、联调。

插件分两种，两边对称（docs/plan-inbound.md）：

| | 客户端插件 | 上游插件 |
|---|---|---|
| 对应什么 | 一种客户端（harness），例 Claude Code、Codex、pi | 一种上游号的连法，例 Anthropic、OpenAI、DeepSeek |
| 登记 | `reg.Client`：客户端转换器 | `reg.Upstream`：上游转换器 |
| 设置 | 地址、密钥位置、模型列表地址（`llm.ClientCommon`） | 模型、请求头、错误表……（`llm.Common`、`opt.Base`） |
| 生成骨架 | `rosetta plugin new <名字> --kind client` | `rosetta plugin new <名字>` |

一个插件包只放一种。下面一到八节讲上游插件；客户端插件见第九节。

## 一、快速上手

下面用插件 `echo` 做例子。全程只连本机的假上游，不发真实请求。

1. 生成骨架：`rosetta plugin new echo`。
   - 生成目录 `echo/`。SDK 目录不写时，命令从当前目录往上找 `sdk/go.mod`；找不到就用 `--sdk <rosetta 源码>/sdk` 或环境变量 `ROSETTA_SDK`。
   - 骨架接的是 OpenAI Chat Completions 格式的上游，能直接跑通。
2. 改代码：`plugin.go`（元数据、登记、选项）、`conv.go`（组装请求、读回复、认错误）、`official.yaml`（选项的默认值）。
3. 跑测试：`cd echo && go test ./...`。
   - `plugin_test.go` 对照官方样本（第五节）。
   - `dev/main_test.go` 让调试宿主和假上游走一圈：三种客户端格式，流式和非流式。
4. 接客户端调试：
   1. `go run ./dev fake`：起假上游 `127.0.0.1:8791`。
   2. `go run ./dev -base-url http://127.0.0.1:8791`：起调试宿主 `127.0.0.1:8790`。
   3. Claude Code：`ANTHROPIC_BASE_URL=http://127.0.0.1:8790 claude`。
   4. Codex：在 `~/.codex/config.toml` 加一个自定义 provider，`base_url = "http://127.0.0.1:8790/v1"`，`wire_api = "responses"`（没核实各版本 Codex 的写法，照它的文档改）。
5. 打包：`rosetta plugin pack echo`，得到 `echo.zip`（第七节）。
6. 上传：管理网页“插件”页点“安装插件”，选 `echo.zip`。rosetta 在后台编译、换工作进程，然后就能给这个插件加号。

骨架里的文件：

| 文件 | 内容 | 打进包 |
|---|---|---|
| `plugin.go` | 插件元数据 `reg.Plugin`、转换器登记 `reg.Upstream`、选项结构 `Options`、`Defaults`、`Validate` | 是 |
| `conv.go` | 转换器：`Build`（组装上游请求）、读者（`ReadHead`、`Feed`、`Finish`、`Classify`） | 是 |
| `official.yaml` | 选项的默认值：照官方客户端的值都写在这里 | 是 |
| `plugin_test.go`、`testdata/` | 对照官方样本的测试、样本 | 是 |
| `README.md` | 说明 | 是 |
| `dev/main.go`、`dev/fake.go`、`dev/main_test.go` | 调试宿主入口、假上游、走一圈的测试 | 否 |
| `dev/cred.json`、`dev/options.yaml` | 调试用的凭据（假 key）、叠在默认值上的选项 | 否 |
| `go.mod`、`go.sum` | 开发用：`require rosetta/sdk`，`replace` 到本机 SDK 目录 | 否 |

注意：上传的包不许带 `go.mod`、`go.sum`。rosetta 用自己的依赖断网编译插件。`rosetta plugin pack` 自动去掉它们和 `dev/`。

## 二、SDK 接口一览

完整清单见 `docs/sdk.md`。插件常用的：

| 要做的事 | 用什么 |
|---|---|
| 登记转换器、插件 | `sdk/llm/reg`：`reg.Upstream[O]`、`reg.Plugin` |
| 转换器的接口 | `sdk/plugin`：`Upstream`、`UpstreamReader`、`OutRequest`、`Header`、`Field`（凭据槽 `SlotRequired`）、`Signal`；`Input.Request()` 懒解析中间值，`Head.Raw` 定原始帧直通 |
| 中间格式 | `sdk/llm/ir`：`ir.Request`、`ir.Event`、`ApplySystem`、`HasContent`、`UsageMeters` |
| 选项 | `sdk/opt`（`opt.Base`、`opt.Load`、`opt.Of`）、`sdk/llm`（`llm.Common`、错误表的信号 `llm.Presets`） |
| 现成的格式编解码 | `sdk/format/claude`、`sdk/format/responses`、`sdk/format/chat`（骨架用 chat 的 `Codec.EncodeRequest`、`Codec.DecodeStream`、`ParseError`） |
| SSE 分帧 | `sdk/sse`：`sse.Framer`、`sse.Of` |
| 调试、测试 | `sdk/devhost`（第四节）、`sdk/testkit`（对照样本） |

插件的元数据 `reg.Plugin` 里有两个版本相关的字段（用户 11-27 定）：

| 字段 | 意思 | 例子 |
|---|---|---|
| `Version` | 插件自己的版本，必填（`rosetta plugin pack` 查）。改了插件就加。插件目录的 `state.json` 记下装的是哪个版本 | `1.0.0` |
| `Client` | 插件模拟的官方客户端名。不模拟官方客户端的不写 | `Claude Code`、`Codex`、`agy` |

插件页分两栏显示：“版本”是 `Version`；“模拟客户端”是 `Client` 加选项 `client_version` 现在的值（默认值加插件设置），例 `Claude Code 2.1.358`。
`rosetta official check --save` 查到官方有新版时，“模拟客户端”旁边写“官方已到 x”。没有 `Client` 的插件不显示“模拟客户端”。

插件的执行器（号的凭据、模型清单）现在用 rosetta 已有的 4 种：`anthropic`、`openai`、`google`、`deepseek`，写在 `reg.Upstream.Executor`。
api key 号用 `deepseek`（现在唯一的 API key 执行器：凭据、按格式拉模型清单、余额）。上传的插件还不能带自己的执行器。

适用平台（`reg.Plugin.Platforms`）写平台目录里的平台名（框架预置：anthropic、openai、antigravity、deepseek、kimi、zhipu、minimax、openrouter）；
目录里没有的平台写进 `reg.Plugin.NewPlatforms`（名称、图标、颜色），装上以后加进目录。格式通用的转换器直接登记 SDK 的
`claude.Upstream`、`chat.Upstream`、`responses.Upstream`（例 `conv/deepseek`），插件只写选项默认值。

## 三、选项怎么写

1. **嵌公共选项。** 选项结构嵌 `llm.Common` 和 `opt.Base`（都写 `yaml:",inline"`），网页上就自动有模型映射、模型白名单、系统提示、错误表、默认参数、请求头、TLS 档案。不用另写网页。
2. **自己的字段写两个标签。** `yaml:"名字"` 是配置里的键；`jsonschema:"title=…,description=…"` 是网页上显示的名字和一句说明。
   例：`UserAgent string \`yaml:"user_agent" jsonschema:"title=User-Agent,description=照官方客户端填写,section=header,order=40"\``。
3. **分组。** `section=组` 决定插件详情页里放在哪一组（连接、模型、请求头、身份、请求体、系统提示、错误处理、登录与刷新、额度、其他，见 `opt.Sections`），`order=数` 是组内先后；同一个选项在所有插件里放同一组。结构字段写了 `section` 整个放进那一组，没写时它的字段各自写。不写的放进“其他”。别的标签：`enum=值:中文`、`minimum`、`maximum`、`unit=秒`、`multiline`（多行框）、`ordered`（有先后的列表，网页用编号行）、`catalog`（模型目录，插件页拿它提示新模型）。写法见 `sdk/opt/schema.go` 的注释。
4. **默认值放 `official.yaml`。** `//go:embed official.yaml`，`Defaults` 返回 `opt.Load(Options{}, officialYAML)` 的结果。官方客户端升级了改这个文件，不改 Go 代码。
5. **大文本（官方原文）。** 照官方客户端的长文字（例：官方自带的系统提示）写成 `original` 字段（同 rosetta 内置插件 v4-options 的写法）：
   字段空着表示用官方原文，原文放在同目录的 `.txt` 或 `.md` 里，用 `//go:embed` 读进来；选项结构实现 `opt.Originals`，交出原文，
   网页上显示“使用官方原文”，点“载入原文”填进框里再改。骨架的 `default_system` 就是这样写的（`plugin.go`、`default_system.txt`）。
   只是长、不是官方原文的文字用 `multiline`。包里允许顶层的 `.txt`、`.md`。
6. **模板里的值。** 带版本号的值写成模板，例 `user_agent: echo-cli/{version}`，组装时把 `{version}` 换成 `client_version`。
7. **执行器的值也是选项。** 刷新令牌、拉模型清单用的地址、client_id、scope、提前刷新时长（`refresh_skew`）……是转换器选项里的字段。
   rosetta 的执行器每次读“这个号合并后的选项”（默认值 → 插件设置 → 号的设置；框架按号编号找回整个号，见 `docs/sdk.md` 第三节 `Settings`），
   改了马上生效。上传的插件现在只能用已有的执行器；api key 号用 `deepseek`，没有这类值。
8. **校验。** 实现 `Validate() error`：调 `o.Base.Validate()`、`o.Common.Validate(presets)`、`o.CheckFixed(fixed)`，再查自己的字段。
9. **注意初始化顺序。** 默认值在包级变量里算时，要在函数里先写 `_ = presets`。原因：`Validate` 经接口调用，Go 看不出它用到 `presets`，可能先算默认值。

选项分 3 层叠：插件默认（`official.yaml`）→ 插件设置（`rosetta.yaml` 的 `plugin_settings`，网页“插件设置”）→ 号的设置。调试宿主只叠前两层：默认值加 `dev/options.yaml`。

## 四、调试宿主（`sdk/devhost`）

调试宿主把一个转换器接到本机端口上。一个请求只走一圈：

1. 收客户端请求：`POST /v1/messages`、`/v1/messages/count_tokens`、`/v1/responses`、`/v1/chat/completions`，用 `sdk/format/*` 读成中间格式。
2. 调插件的 `Build` 组装上游请求。凭据槽按凭据文件填：`Authorization` 写 `Bearer <key>`，别的槽写 key 原文（`Config.Slot` 能改）。
3. 用 Go 标准库的 HTTP 客户端发出去。
4. 用插件的读者读回复，写回客户端。流式边读边写。

日志每个请求打几行：发出的请求（方法、地址、按顺序的请求头）、回复的状态、插件给的信号。
凭据和名字像密钥的头（含 key、token、cookie、secret 等词）只打长度。例：`Authorization: <已隐去 22 字节>`。
上游回错误时，日志写出插件的信号会让 rosetta 怎么做，例：“换号再试（原因 test）”。

和 rosetta 的核心比，调试宿主故意少做这些：

| 不做的 | 原因或替代 |
|---|---|
| 挑号、重试、冷却、连接池 | 核心留在框架（用户 11-27 定）。只有一个号；失败了把错误回给客户端，日志打出信号 |
| 刷新令牌 | 凭据从 `dev/cred.json` 读一次（格式同 `rosetta account add --credentials`，`cred.Parse`） |
| WebSocket 传输 | 回 500。要用发布好的 rosetta 调 |
| 按 TLS 档案握手 | SDK 里没有按档案写 ClientHello 的拨号工具（在框架的 core，用 utls）。插件写了 TLS 档案时，日志提醒一次，照样用标准库的 TLS |
| 照插件给的顺序写请求头 | 标准库自己排。对照线上头顺序要用 rosetta 的核心（第五节） |
| 解 br 压缩的回复 | SDK 不带 brotli。gzip、zstd 照解 |

`Host.Prepare(路径, 请求)` 只让插件生成上游请求、填好凭据，不发出去。对照样本的测试用它。

## 五、对照官方样本（第四关）

目的：同一个对话，插件发出的请求和官方客户端发的一样。比请求行、请求头的名字、顺序、值，请求体的字段、类型、顺序、值。

1. 抓官方客户端的一个请求，存成两个文件：头文件（第一行是请求行，之后一行一个头，照原样的顺序和大小写）、请求体（JSON）。
   放进 `testdata/official/`。
2. 把同一个对话写成客户端请求，放进 `testdata/client/`。
3. 测试里用 `devhost.Prepare` 生成我们的请求，用 `testkit.ParseHeaderFile`、`testkit.Compare` 和样本比。骨架的 `plugin_test.go` 就是这样写的。
4. 每次都不同的值（例：key、请求编号、时刻）写进允许清单 `testdata/official/allow.yaml`，每行写原因。默认比形状；`compare: type` 只比类型。

注意：骨架里的样本是照格式造的示例，要换成你抓的真报文。`Prepare` 比的是插件交出的请求，不是线上的字节。
线上的字节（头的顺序、长度方式）和 TLS 握手，要经 rosetta 的核心比：插件进了 rosetta 源码目录以后，用 `core/coretest.Official` 写测试（例：`conv/codex/official_test.go`）。

## 六、什么算“值”，什么算“结构”

用户 11-27 定：插件里每一个“值”都做成选项，默认照官方，网页能改；只有请求的“结构”留在代码里。

| 是值（做成选项） | 是结构（留代码） |
|---|---|
| 地址、路径（例 `/chat/completions`） | 请求体的字段名、嵌套方式 |
| 请求头的值（User-Agent、版本号、beta 标志） | 请求头的名字和先后、凭据槽 |
| 客户端版本号、时长（超时、冷却、提前刷新） | `Content-Type: application/json`、`Accept: text/event-stream` 这类“换了请求就坏”的值 |
| 提示词、工具说明这类文本 | 事件类型、错误体的读法 |

检查：`devkit/optlint.go`（测试 `TestPluginValuesInOptions`，`scripts/check.sh` 的 `go test` 一步会跑）扫 `conv/*` 和插件执行器 `executor/{anthropic,openai,google,deepseek}`、SDK 格式包 `sdk/format/{claude,chat,responses}` 的非测试代码。查 4 种字面量：

| 种类 | 例子 |
|---|---|
| `url` | 字符串里有 `http://`、`https://`、`ws://`、`wss://` |
| `header` | `plugin.Field{Value: "…"}`、`opt.Set(h, 名字, "…")` |
| `path` | `plugin.OutRequest{Path: "…"}` |
| `duration` | `5 * time.Minute`、`time.Second`、`time.Duration(30)`；变量乘、除时长常量是换单位，不算 |

不在白名单 `devkit/optlint-allow.yaml` 里就失败，提示“改成选项，或加进白名单并写明为什么是结构”。白名单里没用上的行也失败（值改成选项了，白名单要跟着删）。
重新生成白名单（已有的理由留着）：`OPTLINT_UPDATE=1 go test ./devkit -run TestPluginValuesInOptions`。

现状（v4-integ 合并 v4-options 后，11-27）：白名单 33 行。18 行是结构，理由以“结构：”开头；15 行是还没做成选项的值，理由以“值（暂留，未做成选项）：”开头（默认地址、兼容平台目录的地址、codex 的两个兜底时长）。以后改成选项就删掉对应的行。

## 七、打包（`rosetta plugin pack`）

`rosetta plugin pack <插件目录> [-o 输出的 zip]`：

1. 收文件：去掉开发用的 `go.mod`、`go.sum`、`go.work`、`dev/`，和点开头的文件、目录。
2. 照上传的规矩查（和管理网页上传是同一套函数）：只许一个包（顶层 `.go`）、说明文件、`.svg` 和 `testdata/`；导入白名单（标准库只许没有 IO 的几个，本仓库只许 `core`、`llm`、`sdk`）；
   正好一个 `reg.Plugin`，写了 `Version`（只有打包查；网页上传没写也收，版本显示空）；转换器都属于它、写了 `BaseURL`；转换器名不和这个程序里别的插件的撞。
3. 写成 zip：文件按路径排好，修改时刻固定。同样的内容打出同样的字节，版本号和上传后一致。
4. 打印插件名、转换器、版本号、去掉了哪些文件。这个程序里已经有同类型的插件时，提醒“上传时网页会问要不要替换”。

第三方依赖按正在跑的 rosetta 程序带的模块查。上传时按源码目录的 `go.mod` 查，正常是同一套。

## 八、用发布好的 rosetta 联调

1. `rosetta.yaml` 打开后台编译：`compile: {enabled: true, source: <rosetta 源码目录>}`。插件目录 `compile.plugins` 默认是 `<配置目录>/plugins`，上传的插件存在这里（见 `docs/compile.md` 第七节）。
2. 管理网页“插件”页上传 `echo.zip`。也可以用接口：登录后 `POST /api/plugins`，multipart 字段 `file`。
3. 看 `GET /api/compile`：`state` 回到 `idle`、`manifest.plugins` 里有 `echo`，就是新程序在跑了。
4. 加号：网页上加，或用新程序的命令行 `rosetta account add <配置目录> ec01 --plugin echo --format chat --credentials ec01.json --base-url <上游地址>`。
   注意：命令行要用编出的新程序（`<work>/bin/rosetta-*`），旧程序不认识新插件。几种格式的插件的号要写 `--format`。
5. 用客户端 key 发请求。

`scripts/e2e-plugin.sh` 把第一节和这一节自动走一遍（假上游、合成数据，端口默认 18972、18973）。

## 九、客户端插件

客户端插件是一种客户端（harness）的接法：客户端从哪些地址进来、rosetta 的密钥从哪里读、模型列表在哪个地址，
以后还有工具转换（例 Codex 的 `apply_patch` 和 Claude Code 的 `Edit` 互换）。rosetta 内置三个：Claude Code、Codex、OpenAI 兼容。

1. 生成骨架：`rosetta plugin new pi --kind client`。生成 `plugin.go`、`official.yaml`、`plugin_test.go`、`README.md`、`go.mod`、`go.sum`。
2. 选格式：`plugin.go` 的 `Client` 嵌 SDK 里这个客户端用的格式的客户端转换器（`responses.Client`、`claude.Client`、`chat.Client`），
   哪里和标准格式不同就改写那个方法（`docs/sdk.md` 2.1“继承再改写”）。
3. 写默认值：`official.yaml` 的 `paths`（写法“方法 路径”）、`key_from`、`models_paths`。
   地址不能和别的客户端插件重复，不能在 `/api/` 下，不能是 `/healthz`、`/status`、`/sync`。撞了的地址先不用，插件页能改。
4. `go test ./...`，`rosetta plugin pack .`，在插件页“安装插件”上传。装好以后在“客户端”一栏，详情页能改设置，改了不用重启。

客户端插件不写 `Platforms`（平台是上游插件的），没有号，不能带执行器。
