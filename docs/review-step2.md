# 第二轮审查的处理记录

写于 2026-11-20（北京时间）。审查对象是宿主层第 2 步（提交 `4f99ede` 为止）。审查分两份：代码审查 14 条，用户视角审查 14 条。

**先说结论：**28 条全部照改。其中 3 条换了办法或只用了建议之一：代码第 7 条（规则放 `inbound`，不放 `request`）、代码第 12 条（账号池去问执行器，不是执行器通知账号池）、用户视角第 8 条（只警告，不拒用）。理由写在表里。改完 `scripts/check.sh` 四项全过，`test/accept` 10 个测试全过。结果和数字见 [host.md](host.md) 第十六节。

表里“处理”一栏的“照改”：按审查的建议改了，或者用了审查给的几个办法之一。

## 一、代码审查

| # | 问题 | 处理 | 怎么改的 | 测试 |
|---|---|---|---|---|
| 1 | 轮流挑号，换号后带回别的号的加密推理内容，推断上游回 400 | 照改（第 1、2、3、4 个办法都做了） | 签名包里加账号标记 `acct`（`sha256("rosetta-acct:"+账号名)` 前 16 个十六进制字符，不写原名）。生成请求时标记和这次的账号不同，就丢掉这个思考块，记进丢弃清单。另补 `retry_same` 的 `fixes: [strip_thinking]` 和规则 `codex.400-encrypted-content` 兜底。`prompt_cache_key` 每轮不命中是没有粘性会话的代价，写进 host.md 6.2，粘性留给后面 | `TestAlternatingAccounts`、`TestEncryptedContentStripRetry`、`TestEncodeReasoningRestore`、`TestStripThinking` |
| 2 | 推理项 `output_item.added` 就开块，推理一开始就算“写过内容”，流里失败不能换号 | 照改（第一个办法） | reasoning 项不在 `added` 时开块，等第一个摘要增量或 `output_item.done` 再开 | `TestReasoningAddedThenFailedHasNoContent` |
| 3 | 计时器在 `feed` 之前重设，第一个内容块晚到时只剩一点时间 | 照改 | `feed` 之后再 `tick` | `TestWatchdogIdleAfterLateFirstContent`（改回旧顺序会失败，核对过） |
| 4 | 强制刷新只合并正在进行的那次，晚到的 401 又刷一次 | 照改 | `Refresh` 多一个参数：回 401 的那次请求。凭据里的令牌已经和它的 `Authorization` 不同，就不发刷新请求 | `TestRefreshSkipsWhenTokenAlreadyNew` |
| 5 | DNS 失败、连接被拒也写成 `needs_human`，冷却 8 天 | 照改 | 认出 `*net.DNSError` 和 `Op` 是 `dial`、`proxyconnect` 的 `*net.OpError`：不写 `state`、不拦，只算网络错。旧令牌还没过期就先用旧令牌 | `TestRefreshNotSent`、`TestRefreshSentNoReply` |
| 6 | 全部 429 冷却 1 分钟换号；缺设计稿 5.5 的多条规则 | 照改 | `90-error.yaml` 按设计稿 5.5 重写成 13 条：额度用完、两个窗口头、临时限流（不冷却，按 `Retry-After` 同号再试 1 次）、过载、可重试的 500、401、加密内容、上下文太长、找不到上一轮、内容策略、凭据读不了、令牌不可用。和设计稿的差异（窗口时长的算法、两条合一条、没规则命中的 429 回错）写进 host.md 第十二节第 22 到 29 条 | 规则的内嵌样例 14 个；`TestTransient429RetriesSame` |
| 7 | 计费头原样拼进 `instructions` 开头 | 照改（换了阶段） | 在 `examples/codex/rules/10-inbound.yaml` 加 `drop-billing-header`，用 `json.del` 加过滤路径删掉 `x-anthropic-billing-header:` 开头的系统块。放 `inbound` 不放 `request`：`request` 阶段要把中间格式转一圈 JSON，1 MB 约 40 毫秒（host.md 5.3） | 规则的内嵌样例；`TestCaptures` 查 `instructions` 里没有计费头 |
| 8 | `Retry-After` 不认 HTTP 日期 | 照改 | `headerWait` 先按秒数读，读不出再 `http.ParseTime`，算还要等多久 | `TestHeaderWait` |
| 9 | `is_error` 只进丢弃清单，模型看不出失败 | 照改 | 第一段文字前加 `Error: `（没有文字就补一段），丢弃清单记一条改写 | `TestEncodeReasoningRestore`、`TestEncodePhaseFromExtAndBareError` |
| 10 | 回客户端的错误带账号名和 `err.Error()` 原文 | 照改 | 客户端只看到种类和请求编号，例如“连不上上游（详情看 rosetta 日志，请求编号 X）”。细节进日志“上游尝试失败”的 `detail` | `TestMissingCredentialsRecoverWithoutRestart` |
| 11 | `/healthz` 不鉴权却给账号名、冷却原因、加载错误 | 照改 | `/healthz` 只回 `{"ok","version"}`；新加 `GET /status`，要 key，给冷却明细（北京时间）和加载错误 | `TestHealthzAndStatus` |
| 12 | 重新登录后账号池的 8 天冷却还在，要重启 | 照改（换了方向） | 账号池加 `SetProbe`：挑号时碰上 `auth` 原因的冷却，先问执行器 `Check`（读凭据、看状态和内存拦截，不发请求），能用就撤掉冷却。没有让执行器反过来通知账号池：两个包不互相依赖，由组装根接起来 | `TestProbeLiftsAuthCooldown`、`TestMissingCredentialsRecoverWithoutRestart` |
| 13 | 每次 `Build` 都读盘、解析 JWT | 照改 | `NewFileStore` 按修改时刻和大小缓存；rosetta 自己写文件后清缓存 | `TestFileStoreErrorsAndCache` |
| 14 | commentary 文字丢了 `phase`，下一轮和最终回答混成一条 | 照改（第二个办法） | codex 格式包给 commentary 文字块的 `Ext[codex]` 放 `phase`；`codec/claude` 已有的“只有签名的块”把它带给客户端；下一轮挂回文字块，codex 格式包按它单独写一条 `phase: commentary` 消息。代价：客户端多一个文字为空的思考块（host.md 16.2 第 5 条） | `TestDecodeAccountTagAndPhaseExt`、`TestEncodePhaseFromExtAndBareError` |

## 二、用户视角审查

| # | 问题 | 处理 | 怎么改的 | 测试 |
|---|---|---|---|---|
| 1 | 凭据文件写错就冷却 8 天，日志不说原因，改好要重启 | 照改 | 读文件的报错写清路径和原因（不存在、第几行 JSON 坏了、缺哪个字段）。文件读不了单独成一种失败 `credentials`，规则冷却 10 分钟；配合代码第 12 条，改好文件后下一个请求就恢复。`serve` 启动时、`rules check` 都先查一遍凭据：`rules check` 查不过返回 1，`serve` 记 Error 日志照常起（别的账号还能用） | `TestFileStoreErrorsAndCache`、`TestMissingCredentialsRecoverWithoutRestart`；手动跑 `serve` 看过日志 |
| 2 | 照 README 改模型名，热加载失败（样例写死 gpt-5.5） | 照改（两个办法都做了） | 样例改成查 `contains: gpt-` 和 `not_contains: claude`；README 写明换成不是 `gpt-` 开头的名字时要一起改样例 | `rules check examples/codex` |
| 3 | 例子配置列着 cx02，只有 cx01 时 429 会换到没文件的 cx02 | 照改 | 例子配置默认只有 cx01，cx02 那行注释掉，README 写明“只写真有凭据文件的账号” | — |
| 4 | 16.4 缺字段对照、curl 命令、出错看哪里 | 照改 | 16.4 加 `auth.json` 字段对照表和 `jq` 命令（标“推断，没核实”：rosetta 不许读那个文件）、完整的 curl 命令、出错时看日志的请求编号和 `/status` | — |
| 5 | README 还写“只有内核” | 照改 | 重写第一段，加“起网关”一节，链接 `examples/codex` 和 `docs/host.md` | — |
| 6 | 改坏再改回，`last_error` 不清 | 照改 | 内核 `Loader.Reload`：内容等于当前快照、而上次加载失败过时，清空 `LastError`，通知一次，`Status.Recovered` 为真；日志记“配置已恢复”。kernel.md 第八节第 6 条 | `TestLoaderRecoversToCurrent` |
| 7 | 键名写错的报错混英文、Go 类型名、两套行号 | 照改 | 宿主配置先按结构的 `yaml` 标签查不认识的键，用文件里的真实行号，给拼写建议；类型错误改写成“要写整数”这类说法。例子：“rosetta.yaml 第 8 行：accounts 里不认识的键 credentals（是不是 credentials？）” | `TestParseErrorText` |
| 8 | 凭据文件 0644 也照用，没提示 | 照改（警告，不拒用） | 权限不是 0600 时记一条 Warn，同样的权限只记一次。不拒用：一次 `cp` 忘了 `chmod` 就断服务，代价太大 | `TestFileStoreErrorsAndCache` |
| 9 | 每个请求都打 max_tokens 的 Warn；成功的请求没日志 | 照改 | `ir.Drop` 加 `Routine`：按设计每次都丢的（`max_tokens`、采样参数、中途的 system 消息、`is_error` 改写）只记 Debug。每个请求结束记一行 Info：模型、账号、发了几次、状态码、耗时 | 手动跑 `serve` 看过日志 |
| 10 | 16 节第一段和验收声明说法不一 | 照改 | 统一成“第 1 到 5 条通过；第 6 条只报数字，没定上限” | — |
| 11 | 16.1 表格一个格子塞 8 件事 | 照改 | 表格只写结论，细节改成表格下面的编号列表 | — |
| 12 | `message_start` 的 `model` 是上游的；没开 thinking 也有思考块 | 照改（审查建议只改文档） | 写进 16.2 第 3、4 条和 16.4 要核实的第 6 条。代码没改：model 写哪个、要不要藏思考块，要先看真 Claude Code 怎么显示 | — |
| 13 | 冷却时刻是 UTC 写法 | 照改 | 错误文字改成“最早 2026-11-28 02:17（北京时间）恢复，约 7 天 23 小时后”；`/status` 的 `until` 也用北京时间，另给 `left`（还要等多久） | `TestCoolingMessage`、`TestHealthzAndStatus` |
| 14 | 占位 key 能直接用，对外监听时就是公开的 key | 照改 | `listen` 不是本机地址（`127.0.0.1`、`::1`、`localhost` 以外，包括 `:3000`）时，`keys` 里有 `change-me` 的 sha256 就加载失败 | `TestPlaceholderKeyOnPublicListen` |

## 三、改动的范围

1. **内核只改了一处**：`internal/chain/loader.go` 的 `Reload` 和 `Status.Recovered`（用户视角第 6 条）。没有格式名，kernel.md 已改。
2. **公开签名改了三处**，host.md 第十节已改：
   - `executor.Executor.Refresh` 多一个参数 `sent *doc.Request`，另加 `Check(acct) error`。
   - `ir.Request` 加 `Account`，`ir.Drop` 加 `Routine`。
   - `pool.Pool` 加 `SetProbe`，`pipeline.Decision` 加 `Fixes`。
3. **没放宽 `.golangci.yml`，没加 `//nolint`。**

## 四、还没做的

1. 粘性会话：两个账号时缓存每轮不命中（host.md 6.2）。
2. 1 MB 请求的转换要 30 到 45 毫秒（推断），超过设计稿的 5 毫秒（host.md 16.3）。
3. 全部没连过真 Codex。事件格式、请求头、429 的真实写法、加密内容是不是按账号绑定，都没核实（host.md 16.4）。
