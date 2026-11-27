# rosetta

rosetta 是自用的大模型（LLM，大语言模型）网关。它用来替代 sub2api，也就是我们现在用的多账号转发服务。

现在能做的：Claude Code 把请求发给 rosetta（`POST /v1/messages`），rosetta 转成 responses 格式（OpenAI Responses 格式），发给 Codex 订阅号，再把回复转回来。工具调用、思考块、换号、冷却、令牌刷新都有。全部测试只连假的 Codex 服务，还没连过真的（推断能用，没核实）。

rosetta 分五层包（设计稿 [docs/plan-core-sdk.md](docs/plan-core-sdk.md)）：

- `core`：通用的 HTTP 转换核心（收请求、挑节点、填凭据、重试、换节点、摘除、写回复），不懂任何上游。
- `sdk`：写转换器用的工具（选项声明和加载、JSON 读写、SSE、错误表）。
- `llm`：大模型共用的中间格式和通用选项。
- `conv/*`：插件的转换器，一个插件一个包（Anthropic、Codex、Antigravity、DeepSeek）；格式通用的上游转换器和入口在 SDK 的 `sdk/format/*`。
- `platform`：平台目录（框架预置的 8 个平台：名称、图标、颜色）。
- 业务：号、凭据、用户、key、模型清单、管理网页（`app`、`auth`、`store`、`catalog`、`admin` 等）。

配置只放值：`rosetta.yaml` 的 `plugin_settings`（插件设置：模型白名单、模型别名、删系统提示、请求头、错误表；键是插件编号，写插件类型例 `openai` 也认）由转换器在 Go 里声明，写错就拒绝加载，改了马上生效。以前的规则引擎已退役。

插件和号（11-26 概念改造，细节见 [docs/host.md](docs/host.md) 第二十五节）：插件是 Go 写的出站转换器（anthropic、openai、google、deepseek；11-27 起没有“兼容接口”插件，见 docs/host.md 第二十九节）；号存在数据库里，一个号一份完整配置，记用哪个插件、地址、代理、优先级和号自己的设置。旧配置写 `upstreams` 的，先跑 `rosetta migrate <配置目录>`。插件编号、名称和“插件以外按平台”见第二十七节（11-27）。

文档：

- 宿主层的约定、验收结果、连真 Codex 要做的事：[docs/host.md](docs/host.md)
- 审查处理记录：[第一轮](docs/review-step1.md)、[第二轮](docs/review-step2.md)、[性能审查](docs/review-perf.md)

## 编出程序

```
scripts/build.sh
```

它先构建管理网页（`web/`，要 Node.js 和 npm），再 `go build`。编出的程序叫 `rosetta`，放在当前目录。
只要命令行、不要网页，也可以直接 `go build -o rosetta ./cmd/rosetta`：这时 `/admin/` 回一页说明，接口照常能用。不想编，也可以把下面命令里的 `./rosetta` 换成 `go run ./cmd/rosetta`。

- 检查配置：`./rosetta check <配置目录>`（查配置和选项，也查数据库里每个号的设置和凭据）
- 加号、用户、key：`./rosetta account add|list|del <配置目录> …`、`./rosetta user add|set|passwd|list|del <配置目录> …`、`./rosetta key add|set|list|del <配置目录> …`
- 起网关：`./rosetta serve <配置目录>`

## 起网关

能跑的配置在 [examples/codex](examples/codex/README.md)。步骤：

1. 按 `examples/codex/README.md` 用 `rosetta key add` 加客户端 key，用 `rosetta account add <配置目录> <名字> --plugin openai --credentials <文件>` 加号。
2. `./rosetta check examples/codex`，没有报错再往下。
3. `./rosetta serve examples/codex`，默认只听 `127.0.0.1:3000`。
4. Claude Code 这边：`ANTHROPIC_BASE_URL=http://127.0.0.1:3000 ANTHROPIC_API_KEY=<key> claude`。

管理网页：`rosetta user add <配置目录> <名字> --admin` 建一个管理员（输两次密码），浏览器打开 `http://127.0.0.1:3000/admin/`，用这个名字和密码登录。
能看总览、账号（导入、删除）、请求记录、插件和模型清单（立即同步）、用户（建改删、改密码）、key（新建、改归、删除）。细节见 [docs/host.md](docs/host.md) 第二十节。

用 Docker 部署（GitHub Actions 构建的镜像 + docker compose）：见 [docs/docker.md](docs/docker.md)。

出了错，看 rosetta 的日志，或者 `curl -s -H "x-api-key: <key>" http://127.0.0.1:3000/status`。细节见 [docs/host.md](docs/host.md) 16.4。

## 开发

提交前跑检查（gofmt、go vet、golangci-lint、go test -race、网页的 oxlint 和构建）：`scripts/check.sh`。

装提交前钩子：`git config core.hooksPath .githooks`。

真实抓包放在 `testdata/private/`。它含对话内容，不提交。
