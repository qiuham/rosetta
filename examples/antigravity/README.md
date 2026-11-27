# antigravity 例子配置

这个目录是一份能跑的配置：Claude Code（`POST /v1/messages`）或 pi 这类 OpenAI 入口的客户端（`POST /v1/responses`）发给 rosetta，rosetta 经中间格式转成 Antigravity 的请求（插件 `google`）。计划见 `docs/plan-antigravity.md`，实现见 `docs/host.md` 第二十三节。

**注意：**Antigravity 那边的样子全照 CPA、sub2api 的源码推断，还没用真请求核实（`docs/plan-antigravity.md` 第十节）。

## 准备

1. 加用户和 key，同 `examples/codex/README.md` 第 1 步（把目录换成 `examples/antigravity`）。

2. 每个号准备一个凭据 JSON，例如 `secrets/ag01.json`（`secrets/` 不进 git）。从 sub2api 导出的办法见 `docs/plan-antigravity.md` 4.8：

   ```json
   {
     "access_token": "<访问令牌>",
     "refresh_token": "<刷新令牌>",
     "expires_at": "<可选，RFC 3339；没有就当已过期，第一次用时刷新>",
     "project_id": "<可选；没有就第一次用时开通>",
     "email": "<可选，只给人看>"
   }
   ```

   ```
   rosetta account add examples/antigravity ag01 --plugin google --credentials secrets/ag01.json
   ```

   加进数据库以后马上删掉 JSON 文件。没有项目编号的号，第一个请求会先调 `loadCodeAssist`（必要时 `onboardUser`）开通，项目编号写回数据库。开通被拒（例如 403）时凭据标成 `needs_human`，这个号不再被挑，要人工看。

3. 号加进去以后，rosetta 自动拉一次这个号的模型清单（拉失败等 2、4、8、16、30 分钟再试）。看清单：管理网页的插件页，或 `ROSETTA_KEY=<key> rosetta sync examples/antigravity`（会把全部号重拉一次）。按清单改 `rosetta.yaml` 里 `plugin_settings.google.model_map` 的值（例子是 `gemini-4-neon-high`），或者不写映射、让客户端直接发 Antigravity 的模型名（见下面“模型名”一节）。

4. 免费号要写地址 `https://cloudcode-pa.googleapis.com`（默认 daily，sub2api 说免费号发到 daily 会回 401）：全部号都是免费号时写在 `plugin_settings.google.base_url`；只有个别号是时，加号时写 `--base-url`（写在号上）。

5. 放官方原文的资源（第 2 步照官方 agy 1.5.18 组装，转换器选项 `agy.prompt`，第 1 层默认 `agy/1.5.18/prompt.json`）：
   原文是 agy 的系统提示等，不进仓库。用自己录的 agy 样本生成，放进本目录的 `resources/`：

   ```
   scripts/agy-prompt.py <样本>/p-unset/plain/023-v1internal:streamGenerateContent.req.body \
     <样本>/p-unset/two-turn/run-2/020-v1internal:streamGenerateContent.req.body \
     <样本>/tui-unset/two-turn/026-v1internal:streamGenerateContent.req.body \
     > examples/antigravity/resources/agy/1.5.18/prompt.json
   ```

   缺这个文件时加载配置就报错（写了 google 的插件设置），报出资源名。没用的插件（例：Claude 订阅号）的资源不用放。

## 选项

选项写在 `rosetta.yaml` 的 `plugin_settings.google` 下面（插件设置，第 2 层），全部 google 号都用；只给一个号改的，写在号的设置里（第 3 层，`rosetta account set … --options 文件`）。

| 选项 | 内容 |
|---|---|
| `model_map` | 模型别名（模型名映射） |
| `system_prompt.remove` | 删计费头；删两句假 429 触发句（按句、按行删） |
| 转换器默认值 | 没有说明的 429 回错不冷却（Go 代码）、401 刷新再试（错误表）；凭据读不了、令牌不可用由业务包摘除换号 |

## 模型名

rosetta 按客户端发的模型名找能接它的号，再按 `model_map` 换成发给 Antigravity 的名字。下面几条 11-26 核实过（测试 `app/modelmap_test.go`、读代码 `llm/common.go` 的 `MapModel`、`sdk/opt` 的分层加载）。

转换器第 1 层默认（`conv/antigravity/official.yaml`）不放映射（用户 11-26 定，照 CPA）：不写 `model_map` 时模型名原样发。网页加号时按号的模型清单推荐一份映射，可改可删。

1. **映射能写多条。**名字同时对上几条带 `*` 的，最长的前缀先用。插件设置和号的设置两层按键合在一起（号的盖插件的）。例子：

   ```yaml
   plugin_settings:
     antigravity:
       model_map:
         "claude-*": gemini-4-neon-high
         "claude-haiku-*": gemini-3.5-flash-lite
   ```

   这样 `claude-haiku-4-5` → `gemini-3.5-flash-lite`（`claude-haiku-*` 比 `claude-*` 长，先用），`claude-opus-4-6`、`claude-sonnet-4-5` → `gemini-4-neon-high`。

2. **不在映射里的名字原样发。**例子：`models: ["*"]`、不写 `model_map` 时，客户端发 `gemini-3.5-flash-lite`，Antigravity 收到的也是 `gemini-3.5-flash-lite`；发 `claude-opus-5-5` 时收到的也是 `claude-opus-5-5`。

3. **号的设置里的 `model_map: {}` 清不掉插件设置的映射。**分层加载时，后一层的表是往前一层的表里添条目，空表什么也不添。要清掉上一层的整张表，写 `model_map: null`（YAML 的空值）。要换掉某一条，就写同一个键盖掉它，例如 `"claude-*": gemini-3.5-flash-lite`。

4. **Claude Code 直接写 Antigravity 的模型名时，不需要映射。**例子：

   ```
   ANTHROPIC_DEFAULT_OPUS_MODEL=gemini-4-neon-high \
   ANTHROPIC_DEFAULT_SONNET_MODEL=gemini-4-neon-high \
   ANTHROPIC_DEFAULT_HAIKU_MODEL=gemini-3.5-flash-lite \
   ANTHROPIC_CUSTOM_MODEL_OPTION=gemini-4-neon-high \
   ANTHROPIC_BASE_URL=http://127.0.0.1:3000 ANTHROPIC_API_KEY="$KEY" claude
   ```

   这些名字原样发给 Antigravity。条件是有号接这个名字：没写模型白名单 `models` 时名字要在号的清单里，写 `models: ["*"]` 时都接。没设 `ANTHROPIC_DEFAULT_HAIKU_MODEL` 时，Claude Code 的后台小请求还发 `claude-haiku-*`（推断，没抓包核实），要写映射（例 `"claude-*": gemini-4-neon-high`）才有号接。

## 运行

```
rosetta check examples/antigravity
rosetta serve examples/antigravity
```
