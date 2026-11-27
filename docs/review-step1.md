# 第一轮审查的处理记录

写于 2026-11-20（北京时间）。审查对象是内核第一步（提交 `f6efa49` 为止）。审查分两份：代码审查 19 条，用户视角审查 16 条。

**先说结论：**35 条里 33 条照改（其中代码审查第 2 条换了办法），1 条部分照改（用户视角第 13 条，写明了没改的部分和理由），1 条是核实结果、不用改。改完 `scripts/check.sh` 四项全过，验收测试全过。结果和数字见 [kernel.md](kernel.md) 第十节。

表里“处理”一栏的写法：

- **照改**：按审查的建议改了，或者用了审查给的两个办法之一。
- **部分照改**：改了一部分，没改的部分写了理由。
- **不用改**：审查本身说没问题，或者只是核实结果。

## 一、代码审查

| # | 问题 | 处理 | 怎么改的 | 测试 |
|---|---|---|---|---|
| 1 | `block.keep` 之后做了非块操作，块树重建，钉住失效 | 照改（第一个办法） | `Run` 记下 `block.keep` 用过的挑块写法（`Ctx.Pin`），重新分块后按同样的写法再钉一遍。同一条规则里、跨规则都有效 | `TestKeepSurvivesReclassify` |
| 2 | 后切的段盖住先切的块，两者成了兄弟，钉住查不到 | 照改，换了办法 | 两个建议都会改块名或丢块，会让规则里的挑块写法失效。改成钉住**按区间查**：同一字符串里有钉住的块和要删、要换的块区间重叠，就跳过。插入点落在钉住的块内部也跳过。审查的例子现在保住了 `KEEPME` | `TestKeepOverlappingSiblings` |
| 3 | 重复键只认第一个，上游取最后一个，规则能被绕过 | 照改（第一个办法，并改读法） | 读取最后一个（和常见解析器一致）。写先删掉前面的同名键再写。删时同名键全删。`doc.SetKey`、`RenameKey` 同样处理 | `path`、`doc` 的重复键测试 |
| 4 | `json.move` 写不上时数据丢了；`from` 挑中多处只搬第一个 | 照改 | `to` 一处也没写上时报错，整条规则不生效。`from` 挑中多处时报错，提示用 `#0` 或下标挑一个。`json.copy` 同样 | `TestMoveFailsWhole`、`TestRuntimeErrors` |
| 5 | `event[0]` 报错；`$ref`、`@type` 不能当第一段 | 照改 | `event` 和 `req`、`resp` 一样，后面是 `.` 或结尾才算保留字。`$`、`@` 后面紧跟裸键字符时，整个是键名 | `TestPickAndSpecialKeys` |
| 6 | 报文体是原始字节时 `Delete("$")` 不清空 | 照改 | 判断移到“非 JSON”判断之前 | `TestDeleteRootRawBody` |
| 7 | 同一个头有几种大小写写法时，顺序随机，发出的字节不稳定 | 照改 | `path.HeaderKeys` 排序：规范写法在前，其余按字节序。`header.add`、JS 的 `headers` 也用它 | `TestHeaderKeysOrder` |
| 8 | 头的值、事件名里能写进回车换行 | 照改 | 写头、事件名、方法、URL 部分时，值里有 `\r`、`\n` 就报 `path.ErrCRLF`，这条规则不生效。声明式操作和 JS 都查 | `TestHTTPWrite`、`TestCRLFRejected`、`TestRuntimeErrors` |
| 9 | 路径缓存不限大小，运行时拼的路径会一直涨 | 照改 | 条件里写死的路径加载时就进缓存。运行时的路径只缓存前 4096 条，满了每次现编 | `TestPathCacheBounded` |
| 10 | 顶层代码的超时固定 50 毫秒，`script_ms` 不起作用 | 照改（第一个办法） | `Cache.Load` 接收 `Options`，超时来自 `script_ms`；缓存按内容和超时一起比。规则里的 `timeout` 只管每次调用（同一脚本可能被几条规则共用），文档写明 | `TestTopLevelTimeout` |
| 11 | 池子空了时在请求路径上现建运行时；`sync.Pool` 会被 GC 清空 | 照改 | 每个脚本常驻 1 个运行时（一个容量为 1 的 `chan`），多的放 `sync.Pool`。补了基准：现建一个 49 到 67 微秒 | `BenchmarkColdStart` |
| 12 | 脚本存下 `flow.event`，下次没有事件时 Go 空指针崩溃；模块变量跨请求共用 | 照改 | 访问器先查报文在不在，不在就抛 JS 异常。文档和包注释写明“模块级变量在请求之间共用，不要存请求数据” | `TestStaleFlowAndModuleState` |
| 13 | 正则替换里表达式结果的 `$1` 被当成分组；正则扫两遍 | 照改 | 加 `Template.RenderEsc`：只有 `${…}` 算出来的文字转义 `$`，字面写的 `$1` 仍是分组。替换改成一遍 `FindAllStringSubmatchIndex` 加 `ExpandString`，边计数边替换 | `TestReplaceDollarInTemplate` |
| 14 | 改头、URL、方法也丢块树；没改到东西也通知 | 照改 | `Ctx` 分开两种通知：`Touched`（报文体改了）和 `TouchedMeta`（头、URL、方法改了）。分类规则没有 `when` 时，`TouchedMeta` 不丢块树。没改到东西不通知 | `TestTouchKinds` |
| 15 | 几条通配挑中同一个文件时编译两次；顺序不是按文件名 | 照改 | 全部通配的结果合并、去重，再统一按路径排序 | `TestGlobUnion` |
| 16 | 通配写错时哈希是空串，轮询每 10 秒重编一次坏配置 | 照改 | 列文件出错时用错误文字算哈希 | `TestLoaderBadGlobNotRetried` |
| 17 | 数字按 float64 比，超过 2^53 的整数误判相等 | 照改 | float64 相等而原文超过 15 个字符时，再用 `big.Rat` 精确比。超出 float64 范围的（`1e400`）也能比 | `TestInterfaceAndEqual` |
| 18 | 注释里有特定格式的例子 | 照改 | 换成中性的：`^<note>`、`header.X-Client`、`items[?kind=="a"]`、`doc/client-a/main` 等。`grep` 查厂商名仍无输出 | `grep -rniE "claude\|codex\|gemini\|anthropic\|openai" internal cmd` |
| 19 | 性能表的负载条件没写；两个验收基准步骤不同；没有稳定的回归检查 | 照改 | 两个验收基准改用同一个函数 `benchPipeline`（都序列化流事件）。性能表写明时间、负载、`-cpu`，并加分配次数一栏。加 `TestPipelineAllocs`：20 条规则那一版每次分配不超过 32000 次 | `TestPipelineAllocs` |

## 二、用户视角审查

| # | 问题 | 处理 | 怎么改的 | 测试或核实 |
|---|---|---|---|---|
| 1 | 负载高时 JS 按墙钟超时，热加载测试 14 次里 9 次失败；失败时不打原因 | 照改 | 超时改成只算脚本自己的 CPU 时间（`plugin/js/watchdog.go`），墙钟到 20 倍超时才强制打断。测试失败时打出版本、头和出错的规则。文档写明“超时就跳过这条规则”。复测：另开 24 个死循环把负载压到约 40，改前的代码 4 次全失败，改后 4 次全过 | `TestA2HotReloadUnderLoad`、`TestWatchdogCPUTime` |
| 2 | 挑块写法写错字，`rules check` 照样通过；没有分类规则却用 `block.*` 也通过 | 照改 | 编规则时用 `Covers` 查每个挑块写法，挑不中就报错，行号指到那个操作。没有分类规则却用了块操作也报错。实测：`dual_use` 报 `rules/10-inbound.yaml:9 cc.strip-429-triggers 第 1 个操作：挑块 system/**/dual_use 挑不中任何块` | `TestCompileErrors` |
| 3 | 只写 YAML 做不到“第一个 user 消息”；`content` 有两种样子 | 照改（第一个办法） | 路径加 `#N`：跟在 `[*]`、`.*`、`[?…]` 后面，从这一段挑中的元素里只取第 N 个。例：`messages[?role=="user"]#0.content`。kernel.md 5.3 写明 `#0` 和 `[0]` 的区别，以及 `content` 两种样子要在 JS 里处理 | `TestPickAndSpecialKeys` |
| 4 | 样例的 `input.file` 相对规则文件，`script.file` 相对配置目录 | 照改 | 两种都相对配置目录。例子和测试配置里的 `../samples/` 都改成 `samples/` | 验收配置 `rules check` 通过 |
| 5 | `select` 有两个意思；“新内容”用了三个词 | 照改（第一个办法） | 路径一律叫 `path`（分类规则的 `select` 改成 `path`）；挑块写法一律叫 `blocks`；新内容一律叫 `value`（`block.replace` 的 `with`、`block.insert_*` 的 `text` 都改成 `value`）。`replace` 列表里的 `text`、`pattern`、`with` 不变，现在 `text` 只指“要找的文字”。没留旧写法（不加兼容路） | 全部测试 |
| 6 | 报错里有 Go 的内部写法；只报第一处错；行号指规则开头 | 照改 | 一项写了几个操作名时报“写了 2 个操作名（header.set、json.del），每项只能写一个”。规则和样例的错误一次全部报出。行号指到出错的那个操作、`stage`、`when`、样例 | `TestCompileErrors`、`TestCompileErrorsAllAtOnce` |
| 7 | `rules test` 的差异：插入元素打错；删整行时错位一个字符；两种字节数没说明 | 照改 | 数组按元素做最短编辑，认出插入和删除。只去掉或只加的一段文字能挪动时对齐到行首（JSON 字节里的 `\n` 转义也算行首）。截断时注明“解码后”或“JSON 写法”，输出最后加一行说明两种口径 | `TestDiffArrayInsert`、`TestHunkSlidesToLineStart` |
| 8 | `.http` 样本的头名被改成规范写法 | 照改 | 载入样本时保留原写法；样例内联的 `header` 也一样 | 手动跑 `rules test` 核对 |
| 9 | 验收声明：过线的数是合成配置测的；热加载耗时没说防抖 | 照改 | kernel.md 第十节分开写“验收线测的是 20 条合成规则”和“验收配置含 JS 超线”。热加载写明“测试防抖 20 毫秒，默认 200 毫秒” | 文档 |
| 10 | 验收声明里的 `rules test` 摘录是拼接的 | 照改 | 本轮报告里的输出按原来的分节贴，或注明“节选” | 报告 |
| 11 | `msg-stats.js` 注释写 73，实际 78；README 的“4 件事”和表格对不上 | 照改 | 注释改成 78 并注明来自哪个样本。README 写成“1a、1b、1c 和脚本统计”，表格加一列“验收项” | 文档 |
| 12 | README：LLM 没写全称；sub2api 没说明；没写怎么编出程序 | 照改 | 写成“大模型（LLM，大语言模型）网关”；sub2api 说明是“我们现在用的多账号转发服务”；补上 `go build -o rosetta ./cmd/rosetta` | 文档 |
| 13 | kernel.md：词表例子过时；长句；“Accept 步”是英文 | 部分照改 | 词表例子换成现在的名字，加了“挑块写法”一行。“Accept 步”改成“验收步”。这次改动碰到的长句都拆了（4.1 第 1、3 条，4.2 第 10 条，4.5 第 8 条，4.6 第 5、6 条等）。没碰到的旧段落里还有超过 40 字的句子，没有逐句拆：全文约 900 行，逐句改的工作量大，留到下一步顺手改 | 文档 |
| 14 | 例子的 `rosetta.yaml` 把内置 7 个阶段抄了一遍 | 照改 | 例子里删掉 `stages`。kernel.md 6.1 的例子也不再抄阶段表，写明“不另加阶段就别写 `stages`”。`internal/chain/testdata/conf` 那份要另加 `audit` 阶段，只能写全，保留 | 文档 |
| 15 | JS 超时有两种报错写法 | 照改 | 统一成“脚本 X 超过 50ms（CPU 时间），已打断”。顶层代码超时前面加“顶层代码：” | `TestErrorsAndTimeout`、`TestTopLevelTimeout` |
| 16 | 其他声明的核实结果 | 不用改 | 审查核实属实；`scripts/check.sh` 本轮跑过，四项全过 | 本轮报告 |

## 三、没改的和换了办法的

1. 没改：用户视角第 13 条里，没碰到的旧段落还有超过 40 字的句子。理由见上表。
2. 换了办法：代码审查第 2 条，没有按建议“把旧块收成新段的子块”或“跳过重叠的段”。理由：前者要给旧块改名，规则里的挑块写法会失效；后者会让 `paragraph` 这类通用切法在有 `extract` 的地方切不出块。改成钉住按区间查，审查给的失败场景已修好。
