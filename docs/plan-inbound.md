# 客户端插件（用户 11-30 批）

写于 2026-11-30（北京时间），分支 `v4-integ`。新名字都是暂定：客户端插件、`reg.Client`、`paths`、`key_from`、`models_paths`。

## 一、为什么做

客户端连进来的地址以前写死在 `app/gateway.go`：换个地址、接一种新客户端都要改 rosetta、发新版本。
上游那一侧早就是插件：装一个插件包，rosetta 在后台编译、换工作进程；地址这类东西在插件设置里改。
现在客户端那一侧照着做，两边对称：

| | 客户端插件 | 上游插件 |
|---|---|---|
| 对应什么 | 一种客户端（harness），例 Claude Code、Codex、agy、pi | 一种上游号的连法（provider），例 Anthropic、OpenAI、DeepSeek |
| 转换器接口 | `plugin.Client`：读客户端请求成中间格式，把中间格式写回客户端 | `plugin.Upstream`：把中间格式写成上游请求，把上游回复读回中间格式 |
| 登记 | `reg.Client[O]` | `reg.Upstream[O]`（以前叫 `reg.Def`） |
| 公共选项 | `llm.ClientCommon`：地址、密钥位置、模型列表地址 | `llm.Common`：模型白名单、映射、错误表…… |
| 快照里 | 入口 `core.Entry`：地址 + 客户端转换器 + 选项 | 节点 `core.Node`：号 + 上游转换器 + 选项 |

一个插件只做一种：只登记 `reg.Client` 的是客户端插件，只登记 `reg.Upstream` 的是上游插件（convgen 查）。号只属于上游插件。
叫“上游”不叫“供应商”：“平台”已经指 Anthropic、OpenAI 这些公司；插件说的是 rosetta 往外连的那一头，不是哪家公司。

以后：
- 用已有格式、只是地址或密钥位置不同的客户端：改客户端插件的设置，不写代码。
- 用新格式的客户端（例 Gemini 格式 `/v1beta/models/{模型}:generateContent`）：写一个客户端插件，装上就能用，不发 rosetta 新版本。
- 工具转换（例 Codex 的 `apply_patch` 和 Claude Code 的 `Edit` 互换）放在客户端插件里：只有它知道它的客户端有哪些工具。这次不做。

## 二、设计

### 1. 内置的三个客户端插件（`conv/` 下，预置装好）

| 插件 | 显示名 | 格式 | 默认地址 | 模型列表 |
|---|---|---|---|---|
| `claude_code`（`conv/claudecode`） | Claude Code | Claude | `POST /v1/messages`、`POST /v1/messages/count_tokens` | `GET /v1/models` |
| `codex_cli`（`conv/codexcli`） | Codex | Responses | `POST /v1/responses`、`POST /responses` | `GET /v1/models`、`GET /models` |
| `openai_compatible`（`conv/openaicompat`） | OpenAI 兼容 | Chat | `POST /v1/chat/completions`、`POST /chat/completions` | `GET /v1/models`、`GET /models` |

- 不带 `/v1` 的地址照 sub2api（`routes/gateway.go` 第 378 行）、LiteLLM：用户 `base_url` 填根地址时 Codex、OpenAI SDK 发这些。
  Claude 这边不加：Claude Code 自己补 `/v1/messages`。
- 插件名不和转换器名重复（插件管理的规矩）：上游转换器已有 `codex`，所以 Codex 的客户端插件叫 `codex_cli`（插件名只用小写字母、数字、下划线）。

### 2. 客户端插件的设置（`llm.ClientCommon`，网页插件页能改）

```yaml
paths:          # 客户端从哪些地址进来，写法“方法 路径”
  - POST /v1/responses
  - POST /responses
key_from:       # rosetta 的密钥从哪里读，按先后找；例 Gemini 客户端写 {header: x-goog-api-key} 或 {query: key}
  - header: Authorization
    scheme: Bearer
  - header: X-Api-Key
models_paths:   # 模型列表的地址（只认 GET）
  - GET /v1/models
  - GET /models
```

- 插件设置写在 `rosetta.yaml` 的 `plugin_settings` 里，和上游插件一样按插件编号；改了下一次拼快照就生效，不用重启。
- 检查（不过就整份配置不生效，旧的照用）：地址写法；地址不重复；不占网关自己的地址（`/api/` 下、`/healthz`、`/status`、`/sync`）；
  客户端插件不能写 `base_url`、`count_tokens`；没声明的键。
- 两个可选接口（`sdk/plugin`）：
  - `Operator`：按路径说是哪种操作。Claude 的 `…/count_tokens` 是数 token，网关先看能不能本地估。
  - `ModelLister`：把模型清单写成本客户端的写法；`Match` 认请求是不是本客户端发的。几个插件写了同一个模型列表地址时用第一个认的。

### 3. 网关怎么分请求（`app/gateway.go` 的 `site`）

1. 当前快照的入口：交给核心（数 token 的入口先看能不能本地估）；
2. 模型列表的地址：按客户端写；
3. 网关自己的地址；
4. 别的不是 GET 的请求、`/v1/` 开头的：404；
5. 其余 GET 是管理网页。

### 4. 客户端目录（用户 11-30 定，和平台目录对称）

| | 上游插件 | 客户端插件 |
|---|---|---|
| 目录 | 平台目录（`platform.Catalog`） | 客户端目录（`harness.Catalog`：Claude Code、Codex、Gemini CLI、agy、Cursor、OpenCode、pi） |
| 插件声明 | `reg.Plugin.Platforms`、`NewPlatforms` | `reg.Plugin.Harnesses`、`NewHarnesses` |
| 插件页改 | 适用平台 | 适用客户端（state.json 记改过的，改了马上重拼快照） |
| 用在哪里 | 加号选平台、账号页 | 插件页显示；请求记录的“客户端”一栏；“使用密钥”按客户端给配置 |

- 认客户端：入口的插件适用的客户端里，按 `User-Agent` 前缀找（客户端目录里写的，例 Claude Code 是 `claude-cli/`）；
  都对不上时，插件只适用一个客户端就是它，否则空着。Cursor、agy、pi 的 User-Agent 不知道，没写；Gemini CLI、OpenCode 的是推断。
- `GET /api/harnesses`（登录就能看）：客户端目录，每个带上接它的客户端插件吃的格式；“使用密钥”只列有插件接的。
- 上传插件不用先选种类：种类、适用平台、适用客户端都写在插件包里，装好以后能改。

## 三、步骤（每步一个提交，最后一起发 v0.1.8）

1. 改名（`Entry` → `Client`、`reg.Def` → `reg.Upstream`）；核心的入口进快照；`reg.Client`、convgen；三个内置客户端插件；
   网关按客户端插件拼入口、分请求、读密钥、写模型列表。
2. 管理接口和网页：插件页分“客户端”“上游”两栏；客户端插件的详情页改设置（地址、密钥位置、模型列表地址）；“使用密钥”给根地址。
3. 上传客户端插件（插件包检查认 `reg.Client`）、`rosetta plugin new --kind client` 的客户端插件骨架（嵌 SDK 的客户端转换器，
   “继承再改写”）、文档（`docs/plugin-dev.md`、`docs/sdk.md`）。
4. 客户端目录：适用客户端、请求记录的“客户端”、“使用密钥”按客户端给配置。

上游插件改成“继承再改写”（嵌 SDK 的上游转换器，删掉重复的逻辑）放到 v0.1.9。

每步跑 `scripts/check.sh`；第 2 步后跑网页的端到端测试（`scripts/e2e-web.sh`；“账号卡片批量选择”一步在 v0.1.6 就失败，另修）。
