# 完整例子配置（目录名暂定 all）

这个目录是一份完整的配置：4 个插件的插件设置（`plugin_settings`）都写好了，号在管理网页上登录加进来，Claude Code 指到 rosetta 就能用。

| 插件 | 是什么 | 号怎么加 | 客户端写的模型名 |
|---|---|---|---|
| `anthropic` | Claude 订阅号 Pro、Max | 网页“登录加号” | `claude-*`（Claude Code 默认就是） |
| `openai` | Codex，ChatGPT 账号 | 网页“登录加号” | `gpt-*`，例 `gpt-6.1-sol` |
| `google` | Antigravity，Google 账号 | 网页“登录加号” | `gemini-*`，例 `gemini-4-neon-high` |
| `deepseek` | DeepSeek；格式 claude、responses 或 chat（地址按格式有默认值） | 命令行加 api key，号上写格式 | `deepseek-*` |

同一个模型名几个号都接时，按号的优先级挑：数小的先用，同一优先级的号轮流用（照 CPA）。
插件默认值不放模型名映射（用户 11-26 定，照 CPA）：不写 `model_map` 时模型名原样发，google 的号只接它清单里的名字。
要让 google 的号也接 `claude-*`，在插件设置或号的设置里写映射，例 `model_map: {"claude-*": gemini-4-neon-high}`
（网页加号时按号的模型清单推荐一份）。写了以后它和 anthropic 的号都接 `claude-*`；想让它只在 anthropic 的号都不能用时顶上，
加 google 号时写大一点的优先级（例 `--priority 10`，网页上同理）。

下面的命令都在仓库根目录执行。`$DIR` 指 `examples/all`。

## 1. 编译

```
scripts/build.sh
```

它先构建管理网页（`web/` → `admin/dist/app`，依赖没装时先 `npm ci`），再编出 `./rosetta`。管理网页编进程序里，`rosetta serve` 起来就有，地址是 `/admin/`。

## 2. 建管理员

```
./rosetta user add examples/all ham --admin
```

要输两次密码。第一次用命令时自动建数据库 `examples/all/data/rosetta.db`（`data/` 不进 git，文件权限 0600）。

## 3. 放官方原文的资源

两个插件要官方客户端的原文（提示、工具说明）。原文不进仓库，用自己录的官方样本生成，放进本目录的 `resources/`（`resources/` 不进 git）：

1. Claude 订阅号（插件 `anthropic`）：

   ```
   scripts/cc-subscriber-extras.py <样本>/tui-unset/two-turn/023-v1_messages.req.body \
     <样本>/p-unset/plain/027-v1_messages.req.body \
     > examples/all/resources/claude-code/2.1.331/subscriber-extras.json
   ```

2. Antigravity（插件 `google`），同 `examples/antigravity/README.md` 第 5 步：

   ```
   scripts/agy-prompt.py <样本>/p-unset/plain/023-v1internal:streamGenerateContent.req.body \
     <样本>/p-unset/two-turn/run-2/020-v1internal:streamGenerateContent.req.body \
     <样本>/tui-unset/two-turn/026-v1internal:streamGenerateContent.req.body \
     > examples/all/resources/agy/1.5.18/prompt.json
   ```

缺文件时加载配置就报错，报出缺的资源名（写了这个插件的插件设置时）。没写插件设置、也没有号用的插件，它的资源不用放；有号用它而缺资源时，这个号先不用，`rosetta check` 和加号时报出缺哪个资源。

放好以后查一遍配置：

```
./rosetta check examples/all
```

打印“通过（写了插件设置的插件 4 个）”就对了。

## 4. 起服务

```
./rosetta serve examples/all
```

监听 `127.0.0.1:3000`（`rosetta.yaml` 的 `listen`）。Ctrl+C 退出。

## 5. 浏览器登录管理网页，登录加号

1. 打开 `http://127.0.0.1:3000/admin/`，用第 2 步的名字和密码登录。
2. 到“账号”页，点“登录加号”，选插件（Anthropic、OpenAI 或 Google），填名字（例 `cc01`、`cx01`、`ag01`），点“开始”。
3. 点“打开登录页”，在新标签页里登录 Claude、ChatGPT 或 Google 的账号。
4. 登录完，浏览器跳到一个打不开的 `localhost` 地址。这是正常的：把地址栏里整段地址复制下来。
   - Claude：`http://localhost:54545/callback?code=…&state=…`
   - Codex：`http://localhost:1455/auth/callback?code=…&state=…`
   - Antigravity：`http://localhost:51121/oauth-callback?code=…&state=…`
5. 粘贴回弹窗，点“完成”。号就加进数据库了，不用重启。

注意：

- 从点“开始”到点“完成”要在 10 分钟以内，过期了重新开始。
- 同一个账号再登录一次，不会多出一个号：rosetta 认出是同一个账号（邮箱相同），换掉原来那个号的令牌。
- 号的令牌作废了（账号页显示要重新登录）：点那个号的“重新登录”，登录同一个账号。登进去的是别的账号时，rosetta 拒绝，原来的令牌不动。
- Antigravity 的号第一次登录时，rosetta 顺便开通 Cloud Code 的项目。开通不成功也能加号，第一个请求时再开通。

## 6. 加 DeepSeek 的 api key 号

DeepSeek 不用 OAuth 登录，号是 DeepSeek 发的 api key。写一个 JSON 文件，例 `secrets/ds01.json`（`secrets/` 不进 git）：

```json
{"api_key": "<DeepSeek 的 api key>"}
```

```
./rosetta account add examples/all ds01 --plugin deepseek --format claude --credentials secrets/ds01.json
```

加进数据库以后删掉这个文件。

不写 `--base-url` 时用插件的默认地址：格式 `claude` 是 `https://api.deepseek.com/anthropic`，`chat`、`responses` 是
`https://api.deepseek.com`（DeepSeek 官方文档）。格式 `chat`：rosetta 发 `POST {地址}/chat/completions`，鉴权头 `Authorization: Bearer`，
模型清单 `GET {地址}/models`：

```
./rosetta account add examples/all ds02 --plugin deepseek --format chat --credentials secrets/ds02.json
```

- Claude Code、Codex 发来的请求经中间格式换成 chat 请求；用 chat 格式的客户端（`POST /v1/chat/completions`）发来的原样转发。
- 号的设置里写别名（例 `model_map: {"claude-*": deepseek-v4}`）时，三种格式都真的换模型名，原样转发时也换。
- Kimi、智谱这些平台暂无插件（v5-deepseek 去掉了“兼容接口”插件）：管理网页的添加账号里灰掉；要用就写一个插件上传（docs/plugin-dev.md）。

## 7. 建 key，让 Claude Code 指过来

1. 管理网页的“Key”页，给自己建一个 key。key 只显示这一次，记下来，下面叫 `$KEY`。命令行也行：`./rosetta key add examples/all ham-laptop --user ham`。
2. 用 Claude 订阅号（模型名不用改）：

   ```
   ANTHROPIC_BASE_URL=http://127.0.0.1:3000 ANTHROPIC_API_KEY="$KEY" claude
   ```

3. 用 Antigravity：模型名直接写 gemini 的，rosetta 不做映射。三档默认模型都换掉，再把一个模型加进 `/model` 的选单：

   ```
   ANTHROPIC_BASE_URL=http://127.0.0.1:3000 ANTHROPIC_API_KEY="$KEY" \
   ANTHROPIC_DEFAULT_OPUS_MODEL=gemini-4-neon-high \
   ANTHROPIC_DEFAULT_SONNET_MODEL=gemini-4-neon-medium \
   ANTHROPIC_DEFAULT_HAIKU_MODEL=gemini-4-neon-low \
   ANTHROPIC_CUSTOM_MODEL_OPTION=gemini-4-neon-xhigh \
   claude
   ```

   能用哪些模型名，看管理网页的插件页（每个号的模型清单）。haiku 档不换的话，Claude Code 的后台请求（起标题等）会走接 `claude-*` 的号（优先级最小的那层）。

4. 用 Codex：同上，把模型名换成 `gpt-*` 的，例 `ANTHROPIC_DEFAULT_OPUS_MODEL=gpt-6.1-sol`。
5. 用 DeepSeek：同上，模型名写 `deepseek-*` 的，例 `ANTHROPIC_DEFAULT_OPUS_MODEL=deepseek-chat`（推断，没核实 DeepSeek 的 Anthropic 地址收哪些模型名）。
6. 用 chat 格式的客户端（例 OpenAI SDK）：地址写 `http://127.0.0.1:3000/v1`，key 写 `$KEY`。rosetta 收 `POST /v1/chat/completions`
   （流式、非流式；写了 `stream_options.include_usage` 时流尾带用量块）。

## 8. 网页看记录

管理网页的“请求记录”页列出每个请求：时刻、key、模型、号、状态码、耗时。仪表盘看今天的请求数、失败数和每个号的用量。

## 文件

| 文件 | 内容 |
|---|---|
| `rosetta.yaml` | 监听地址、数据库、4 个插件的插件设置、限制 |
| `resources/` | 官方原文的资源（第 3 步）；不进 git |
| `data/` | 数据库：号（每个号的完整配置）、凭据、用户、key、冷却、版本号和模型清单、用量、请求记录；不进 git |

各插件更细的说明：Codex 见 `examples/codex/README.md`，Antigravity 见 `examples/antigravity/README.md`。
