# codex 例子配置

这个目录是一份能跑的配置：Claude Code 发 `POST /v1/messages` 给 rosetta，rosetta 转成 responses 格式发给 Codex 订阅号。

## 准备

号（每个号一份完整配置：插件名、地址、代理、优先级、号的设置）、凭据、客户端 key 都存在数据库里，不写在 `rosetta.yaml`。数据库是 `rosetta.yaml` 的 `database`（例子是 `data/rosetta.db`，相对本目录，`data/` 不进 git）。第一次用命令时自动建，文件权限 0600。下面的命令在 `rosetta serve` 跑着时也能用，服务在下一个请求就看到。

1. 加一个用户和他的 key（key 必须属于一个用户）：

   ```
   rosetta user add examples/codex ann
   rosetta key add examples/codex ann-laptop --user ann
   ```

   `key add` 生成一个随机 key，只打印这一次，记下来（下面叫 `$KEY`）。数据库只存它的 sha256。`rosetta key list examples/codex` 列名字和用户，`rosetta key del examples/codex ann-laptop` 删。

   要用管理网页（`http://127.0.0.1:3000/admin/`），把用户设成管理员：`rosetta user set examples/codex ann --admin true`（输两次密码），或者建用户时就加 `--admin`。之后用名字和密码登录网页。

2. 每个号准备一个凭据 JSON 文件，例如放在 `secrets/cx01.json`（`secrets/` 不进 git），再加进数据库：

   ```json
   {
     "access_token": "<访问令牌>",
     "refresh_token": "<刷新令牌>",
     "id_token": "<可选>",
     "account_id": "<可选，空时从 id_token 读>",
     "expires_at": "<可选，空时从 access_token 读>",
     "state": "ok"
   }
   ```

   ```
   rosetta account add examples/codex cx01 --plugin openai --credentials secrets/cx01.json
   ```

   - 字段的意思见 `docs/host.md` 第七节。从 Codex 命令行的登录结果怎么填，见 `docs/host.md` 16.4 的对照表。
   - 加进数据库以后，JSON 文件就用不到了，可以删。rosetta 刷新令牌后改写的是数据库，不是这个文件。
   - 只给这个号加请求头：`--header X-Who=cx01`，可以写几次；值为空表示不发这个头。
   - 号的别的设置（加号时写，之后用 `rosetta account set` 改）：`--priority 1`（优先级，数小的先用，默认 0）、`--proxy socks5://127.0.0.1:1080`（这个号的全部请求都走它：对话、刷新令牌、拉模型清单）、`--note 张三的 Pro 号`、`--options 文件`（号的设置，YAML 或 JSON，写法同插件设置）。插件和认证方式建号后不能改。
   - `rosetta account list examples/codex` 看每个号的凭据状态、过期时刻、冷却、5 小时和每周用量（不打印令牌）。
   - `rosetta account del examples/codex cx01` 删号，连同它的凭据、冷却、模型清单、用量。

3. 按自己的号能用的模型，改 `rosetta.yaml` 里 `plugin_settings.openai.model_map` 的值（例子是 `gpt-6.1-sol`）。能用哪些模型，看 `rosetta sync` 打印的清单。

## 运行

```
rosetta check examples/codex   # 查配置、插件设置、数据库里每个号的设置和凭据
rosetta serve examples/codex         # 起网关，Ctrl+C 退出
```

Claude Code 这边：

```
ANTHROPIC_BASE_URL=http://127.0.0.1:3000 ANTHROPIC_API_KEY="$KEY" claude
```

先用 curl 试一下（流式）：

```
curl -sN http://127.0.0.1:3000/v1/messages \
  -H "x-api-key: $KEY" -H 'content-type: application/json' \
  -d '{"model":"claude-sonnet-4-5","max_tokens":1000,"stream":true,"messages":[{"role":"user","content":"你好"}]}'
```

## 客户端版本号和模型清单

Codex 按请求头里的客户端版本号决定能用哪些模型：版本号太旧，新模型回 400 `model_not_found`。rosetta 用的版本号是 Codex 转换器照的官方版本（`conv/codex/official.yaml` 的 `client_version`，现在是 0.172.0），发对话和拉模型清单都用它。rosetta 不在后台查、不同步版本号。

- 官方 Codex 出新版时，手动查一下（只报告，不改东西；不要配置目录，不要 rosetta 在跑）：

  ```
  rosetta official check
  ```

  状态写“落后：要重录样本”时，重录官方样本、跑第四关、改 `official.yaml`（`docs/host.md` 18.11）。
  急用时也能在 `plugin_settings.openai` 里写 `client_version: x.y.z` 临时盖掉，但请求的其余部分还是照旧版本组装的。
- 模型清单：新加的号（命令行、管理网页加的都算），rosetta 自动拉一次；以前没拉成的号重启后也补拉。拉失败等 2、4、8、16、30 分钟再试。已有清单的号不定时重拉。
- 没写模型白名单 `models`（默认）：每个号只接自己清单里有的模型（和 `model_map` 换名后接得住的名字）。清单还没拉到的号不接任何模型；没有号接时，客户端会收到“没有号接模型 …；号 cx01 的模型清单还没拉到”的提示。
- 想重拉全部号的清单（例如号的套餐变了），手动触发。rosetta 要先在跑：

  ```
  ROSETTA_KEY="$KEY" rosetta sync examples/codex
  ```

  打印每个号的模型清单（模型名、visibility、priority、最低版本）。
- 同步结果存在数据库里，重启后先用它。
- `curl -s -H "x-api-key: $KEY" http://127.0.0.1:3000/status` 的 `plugins` 里有每个号的清单数、拉成功的时刻和错误。

## 请求头

发给 Codex 的对话请求头分几层，后面的盖前面的：转换器的默认身份 → 客户端转来的头（`pass_headers` 挑的）→ 选项 `headers`（插件设置，再叠号的设置）→ 号的 `--header` → 固定头（令牌等，设置盖不掉）。

- `headers: [{name: OpenAI-Beta, value: responses=experimental}]`：改、加官方头；`{name: Version, delete: true}` 删掉一个。写在 `plugin_settings.openai` 下（全部 openai 号）或号的设置里（只这个号）。
- `replace_headers: true`：不用默认身份，只发 `headers` 里写的。
- `pass_headers: ["x-trace-*"]`：客户端请求里名字匹配的头原样转给 Codex（不分大小写）。默认一个都不转。
- `rosetta account add … --header 名字=值`：只给这个号加的头。值里能写 `{version}`，换成当前的客户端版本号。
- 写固定头（`Authorization`、`Chatgpt-Account-Id`、`Content-Type`、`Accept`、`Session_id` 等）：写在插件设置里，加载配置就报错（转换器校验选项时查）；`--header` 写了，加号就报错。详见 `docs/host.md` 第十八节。

出错时：

- 客户端的错误文字带请求编号，到 rosetta 日志里搜它，看 `detail`。
- `curl -s -H "x-api-key: $KEY" http://127.0.0.1:3000/status` 看冷却的号、每个号的用量和配置加载错误。
- 令牌作废了（`account list` 里凭据是 `relogin`）：重新登录，`rosetta account del` 再 `rosetta account add`，不用重启：下一个请求会先查一次凭据。

## 文件

| 文件 | 内容 |
|---|---|
| `rosetta.yaml` | 监听地址、数据库、插件设置、限制 |
| `rosetta.yaml` 的 `plugin_settings.openai` | 模型别名（`model_map`）。删计费头、错误表（13 条以前的规则：能精确匹配的进 `errors`，看头、看文字的在 Codex 转换器的 Go 代码里）是转换器的默认值 |
| `data/` | 数据库：号、凭据、key、冷却、模型清单、用量、请求记录；不进 git |

`app` 包的端到端测试用的就是这里的写法。
