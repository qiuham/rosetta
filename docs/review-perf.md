# 性能审查的处理记录

写于 2026-11-20（北京时间）。审查对象是第 3 步（格式包改用内核解析器，提交 `3b4628f` 为止）。审查分两份：代码审查 7 条，对抗验证 10 条。

**先说结论：**17 条里 14 条照改，2 条是核对结果、不用改（代码第 7 条、对抗第 10 条只改了报数的做法），1 条换了办法（代码第 4 条：写明约定，并让 `Lazy` 用完整校验，不改成“出错当 null”）。最要紧的是代码第 1 条和对抗第 1 条（同一件事）：坏的 UTF-8、落单的代理对转义原样发给上游，是功能退化，已修好，并补了能查出它的严格比较和 31 个边界请求。修好的代价是热路径慢约 0.02 到 0.03 毫秒，三项目标仍然达到。数字见 [host.md](host.md) 17.11。改完 `scripts/check.sh` 五项全过。

表里“处理”一栏的“照改”：按审查的建议改了，或者用了审查给的几个办法之一。

## 一、代码审查

| # | 问题 | 处理 | 怎么改的 | 测试 |
|---|---|---|---|---|
| 1 | 客户端字符串里落单的代理对（`\ud83d`）、坏的 UTF-8 原样发给上游；改前换成 U+FFFD | 照改（快路之前先查，查到就退回解码再转义） | 内核加 `Node.CleanRaw`：UTF-8 合法、没有落单的代理对转义才返回原文。`ir.Str` 照搬原文前先调它，不干净就走 `AppendQuoted(String())`。内核 `AppendEscaped` 把坏的 UTF-8 换成 `�`（kernel.md 4.1 第 5 条改了）。没照建议“在 `Parse` 校验时顺手记在节点上”：`Parse` 里查 UTF-8 让 1 MB 中文多的请求解析从 0.64 毫秒变成 1.6 毫秒（实测），而大部分请求、大部分字段用不到这个结果。改成照搬时才查，每段字节查一遍 | `ir` `TestStrDirtyRaw`；`doc` `TestCleanRaw`、`TestAppendEscapedInvalidUTF8`、`TestNeedsCleanSameAsUTF8Valid`；边界请求 `lone_surrogate_*`、`bad_utf8_*` 共 12 个 |
| 2 | `maxPipelineAllocs = 32000` 太松；没在 `-race` 下跳过 | 照改 | 上限改成 23600（量到 19670 × 1.2），注释写日期。`-race` 下跳过：内核不引用宿主的 `perfcap`，在 `internal/chain` 用 build tag 自己写 `raceOn` | `TestPipelineAllocs` |
| 3 | 分配闸门只看最多的一个抓包；只测缓存已热；CI 上只有一个 1 MB 合成请求 | 照改（三件都做了） | 每个抓包按自己的大小定上限：1.2 ×（base + perKB × KB），base、perKB 是 60 个抓包的直线拟合（偏差不到 1%）。加 `TestColdConvertAllocs`（每遍先清空缓存）。合成请求分成 4 种形状（`perfcap.Shapes`：小请求、30 个工具、256 KB、1 MB），各定上限 | `TestConvertAllocs`、`TestDecodeAllocs`、`TestEncodeAllocs`、`TestColdConvertAllocs`；故意多分配时报错，核对过 |
| 4 | `Lazy` 的原文不合法时，规则第一次读子节点就 panic；`ParseTrusted` 对不合法内容结果没有定义 | 换了办法（写明约定 + 完整校验） | `codec/ir/ir.go` 开头写明：`Schema`、`Input`、`OutputFormat`、`Ext` 的值必须是合法 JSON，列出允许的来源。`lazyKids` 改用完整校验的 `Parse`，不再用 `ParseTrusted`：不合法时一定报出来，不会得到没有定义的结果。没有改成“出错当 null”：那样会悄悄丢数据，比 panic 更难查。兜底：HTTP 服务的每个连接有 Go 标准库的 recover，panic 只断这一个请求（规则表达式求值另有 recover） | `doc` `TestLazyInvalidContent` |
| 5 | schema 缓存满了整个清空；“不用改”的也复制原文 | 照改（第一个办法：按块淘汰） | 分新旧两代，每代 512 条、4 MB。新的满了丢掉旧的一代；旧的一代里命中的搬回新的一代。没做“不用改的只存哈希”：命中后没有原文可比，只能靠 64 位哈希不撞，正确性要靠概率 | `TestSchemaCacheGenerations`、`TestSchemaCacheCollision`、`TestSchemaCacheConcurrent` |
| 6 | 同一层子节点在一个连续切片里，长期拿着一个节点会拖住整层和整个请求体 | 照改 | kernel.md 4.1 第 10 条写明：长期保存时先复制，例子是 `strings.Clone(n.Str())` | — |
| 7 | 17.10 的数字核对结果；工作区有三个不是审查者建的 `zz_*` 文件 | 不用改 | 数字复现成立。三个 `zz_*` 文件这次开始时已经不在工作区（`git status` 干净）。这次的临时文件都放在临时目录或用完就删，提交前 `git status` 核对过 | — |

## 二、对抗验证

| # | 问题 | 处理 | 怎么改的 | 测试 |
|---|---|---|---|---|
| 1 | 无效 UTF-8 和单个代理码改后原样发给上游 | 照改（同代码第 1 条） | 定为“替换”，不是“拒绝”：和改前行为一样，也和 `encoding/json` 一样。写进 host.md 17.3 第 5 条 | 同代码第 1 条 |
| 2 | `TestSameAsBefore` 用 `encoding/json` 比，看不出第 1、3 条这类差异 | 照改 | 测试里自己写严格的解析器：字符串按原始字节解码（坏的字节、落单的代理原样留），同名键都留着，数字按原文比。把 `ir.Str` 改回不查干不干净，8 个边界请求报错，核对过 | `TestStrictSameJSON`、`TestSameAsBefore` |
| 3 | schema 里的重复键原样发给上游 | 照改（缓存没命中时去重） | 缓存没命中时用内核新加的 `AppendCompact` 写：重复键只留最后一个，值和改前相同。命中时直接用缓存，不多花时间 | `doc` `TestAppendCompact`、`TestHasDupKeys`；边界请求 `dup_keys_schema`、`dup_keys_schema_deep` |
| 4 | schema 保留客户端的空白，上游请求体变大 | 照改 | 同第 3 条，`AppendCompact` 去掉空白。实测带缩进的请求改后 780 字节，和改前相同（审查时 707 对 516 那种差距没有了） | 边界请求 `indented`、`indented_dialect_schema`、`nested_200`、`nested_500`、`tools_300` |
| 5 | 和 CPA 对比时 rosetta 测的是缓存已热 | 照改 | `scripts/bench-cpa.sh` 同时报“缓存已热”“缓存是冷的”两行，并在开头和结尾写明两边做的事不完全一样 | `TestColdConvertSpeed`；脚本跑过 2 次 |
| 6 | 分配次数闸门只测缓存已热 | 照改（同代码第 3 条） | `TestColdConvertAllocs` | 同左 |
| 7 | `TestPipelineAllocs` 不在 `-race` 下跳过，上限没重量 | 照改（同代码第 2 条） | 同代码第 2 条 | 同左 |
| 8 | 抓包那部分闸门只在本机跑 | 照改 | `scripts/check.sh` 开头的说明写明；另加 4 种合成形状，CI 也跑 | — |
| 9 | `TestOverhead` 用 Go 重写过的请求体，不是抓包原文；第二种配置接近 0.6 毫秒 | 照改 | 改成只用内核改 `model`，其余字节照抓包原文。两种配置都报多次的范围（host.md 17.11） | `TestOverhead` |
| 10 | 单次跑基准测试波动很大 | 照改（报数的做法） | 这次的基准测试都跑 5 次（`-count 5`），报范围；速度测试跑 3 次。代码不用改 | — |

## 三、仍有的问题

1. **热路径慢了约 0.02 到 0.03 毫秒。**原因是照搬文字前查干不干净，一个抓包约 15 微秒。离 0.3 毫秒的目标还远，先不优化。要再快，办法是在 `Parse` 时只记“有没有非 ASCII 字节、有没有 `\uD8` 这类转义”这两个便宜的标记，全是 ASCII 的文档就不用查（推断能省下大部分；60 个抓包里有非 ASCII 字节，省不下来，没做）。
2. **冷缓存慢了约 0.05 毫秒**（中位数 0.15 到 0.17 毫秒变成 0.21 到 0.24 毫秒）。只在第一次见到一个 schema 时花。
3. **结构化输出的 schema（`output_format`）没走 `AppendCompact`**，仍是去空白后照搬：重复键、坏的 UTF-8 照旧原样。改前用 `encoding/json` 写 `json.RawMessage`，推断也不去重、不换坏字节（没核实，边界请求里没有这一项），所以推断和改前一致。
4. **规则阶段改过的字符串**由内核 `AppendQuoted` 写，坏的 UTF-8 也换成 `�`（kernel.md 4.1 第 5 条改了）。没改过的原文照旧原样写回（透传流量保真不变）。
