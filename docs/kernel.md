# rosetta 内核：通用 HTTP 报文构造器

写于 2026-11-19（北京时间），2026-11-20 按第一轮审查改过（处理记录见 [review-step1.md](review-step1.md)）。本文是内核的约定。后面每一步都按它写代码；要改约定，先改本文。

## 一、结论

1. 内核是一个通用的 HTTP 报文构造器。它不知道 Claude、Codex、Gemini，也不知道用户、账号、额度。
2. 内核只做一件事：按阶段名取一条规则链，对一份报文执行，交回改动记录。
3. 整个报文都能改：方法、URL、请求头、请求体，回复头、回复体、每条流事件。改规则和脚本不用编译，保存就生效。
4. 规则只有一种写法：`name`、`stage`、`when`、`do`，加可选的 `tests`（内嵌样例）。
5. 场景层（以后的网关代码）只通过两样东西和内核打交道：
   - **事实（facts）**：宿主传进来的一个 map，规则的条件能读。例子：`facts.client == "claude-code"`。
   - **通知**：内核报给宿主的消息，例如“规则 X 命中了”“新配置加载失败”。代码里叫 `Observer`。
   本文不把它叫“事件”。“事件”只指 SSE 流里的一条事件（`doc.Event`）。

## 二、词表

| 叫法 | 意思 | 例子 |
|---|---|---|
| 报文 | 一份 HTTP 请求或回复，含头和体 | 一个 `POST /v1/messages` 请求 |
| 事件 | SSE 流里的一条，`event:` 名加 `data:` 内容 | `event: message_start` 那一条 |
| Flow | 一次处理时内核看到的全部报文：请求、回复、当前事件 | 回复阶段的 Flow 有请求、回复和一条事件 |
| 阶段 | 一条规则链的名字，是配置里的字符串 | `outbound` |
| 规则 | 一条 `name/stage/when/do` | 见第六节 |
| 操作（op） | `do` 里的一项，例如 `json.del` | `{json.del: [metadata]}` |
| 路径 | 统一的定位写法，能指到头、URL、JSON 节点 | `header.Originator`、`messages[*].content` |
| 块 | 某个 JSON 字符串里一段有名字的区间 | `system/claude-code/main/harness` |
| 分类规则 | 把文档切成块、给块起名的规则 | `cc.main.sections` |
| 挑块写法 | 按块名挑块的写法，`*`、`**` 是通配；配置里的键叫 `blocks` | `system/**/dual-use` |
| 事实（facts） | 宿主传入的 map，条件能读，内核不解释 | `{client: claude-code, upstream: antigravity}` |
| 通知 | 内核报给宿主的消息（命中、出错、重新加载） | `RuleHit("outbound", "codex.originator", …)` |
| 快照（Snapshot） | 一次完整加载的结果，不可变 | 第 3 次加载出的快照 |

## 三、包和依赖方向

依赖只往一个方向走。下层不 import 上层。

```mermaid
graph TD
  cmd[cmd/rosetta] --> chain
  chain[internal/chain] --> js[internal/plugin/js]
  chain --> ops
  chain --> blocks
  js --> ops
  ops[internal/ops] --> blocks
  ops --> expr
  ops --> path
  blocks[internal/blocks] --> expr
  blocks --> path
  expr[internal/expr] --> path
  path[internal/path] --> doc[internal/doc]
  expr --> doc
```

| 包 | 负责什么 | 对外给什么 |
|---|---|---|
| `internal/doc` | 文档模型：请求、回复、事件、JSON 树、SSE 切分 | `Request`、`Response`、`Event`、`Flow`、`Body`、`Node`、`SSEReader` |
| `internal/path` | 定位写法：编译、展开、读、写、删 | `Path`、`Loc`、`Parse` |
| `internal/expr` | `when` 条件和 `${…}` 模板，底层 expr-lang/expr | `Env`、`Program`、`Template`、`Compile` |
| `internal/blocks` | 分类规则、块树、块编辑 | `Classifier`、`Tree`、`Block`、`Pattern` |
| `internal/ops` | 操作注册表和全部内置操作 | `Op`、`Factory`、`Registry`、`Builder`、`Ctx` |
| `internal/plugin/js` | JS 脚本插件（goja） | `Script`、`Factory`、`Cache` |
| `internal/chain` | 规则编译成每阶段一条链；快照；热加载 | `Snapshot`、`Loader`、`Run`、`Status`、`Observer` |
| `cmd/rosetta` | 命令行：`rules check`、`rules test` | 无 |

规矩：

1. `ops` 不 import `plugin/js`。`script` 操作由 `chain.DefaultRegistry` 注册。以后的 WASM、外部进程也这样接：写一个包，给出一个 `ops.Factory`，在 `chain` 里注册一个名字。
2. 内核包里不出现任何厂商名、客户端名。厂商相关的东西只出现在配置目录和 `testdata` 里。
3. 只有 `chain` 读文件、开 goroutine（文件监听）。其余包都是纯计算。

## 四、对外接口（签名）

### 4.1 doc：文档模型

（Foundation 步已实现，2026-11-19。）

```go
type Request  struct { Method string; URL url.URL; Header http.Header; Body Body }
type Response struct { Status int; Header http.Header; Body Body }
type Event    struct { Name string; Data Body; Extra []string } // Extra：id:、retry:、注释行，原样保留
type Flow     struct { Request *Request; Response *Response; Event *Event }
type Body     struct { JSON *Node; Raw []byte } // 能解析成 JSON 就是 JSON 树，否则是原始字节

func ParseBody(b []byte) Body
func ParseBodyTrusted(b []byte) Body // 同上，用 ParseTrusted；只给自己写出的字节用（宿主第 3 步加）
func JSONBody(n *Node) Body
func (b Body) Bytes() []byte; IsJSON() bool; IsEmpty() bool
func (f *Flow) Clone() *Flow // 头复制一层；JSON 树共享，O(1)

func Parse(b []byte) (*Node, error)          // 出错时是 *SyntaxError{Offset, Msg}
func ParseTrusted(b []byte) (*Node, error)   // 已知合法的字节：只认括号、引号、逗号，不校验；对不上时退回 Parse（宿主第 3 步加）
func Lazy(b []byte) *Node                     // 已知合法的一段原文直接当节点，不扫描；容器第一次读子节点时才解析（宿主第 3 步加）
func (n *Node) Encode(dst []byte) []byte
func (n *Node) String() string                 // = string(Encode(nil))，调试用
func (n *Node) Kind() Kind; Raw() []byte; Str() string; Num() string; Bool() bool
func (n *Node) StrHead(size int) (head string, whole bool) // 只解码开头至少 size 字节（不切断一个字）；验收步加
func (n *Node) Len() int; Key(i int) string; Index(i int) *Node; Get(key string) *Node; Lookup(key string) int
func (n *Node) KeyIndexes(key string) []int    // 全部同名键的下标
func (n *Node) Interface() any
func (n *Node) Equal(m *Node) bool             // 按值比：数字比数值，字符串比文字，对象比键顺序
// 修改都返回新节点，原节点不变：
func (n *Node) SetKey(k string, v *Node) *Node; DelKey(k string) *Node; RenameKey(old, new string) *Node
func (n *Node) SetIndex(i int, v *Node) *Node; SetIndexes(map[int]*Node) *Node
func (n *Node) InsertAt(i int, v ...*Node) *Node; RemoveAt(i int) *Node; RemoveIndexes([]int) *Node
func NewString(s string) *Node; NewNumber(lit string) *Node; NewBool(bool) *Node; Null() *Node
func NewObject(keys []string, vals []*Node) *Node; NewArray(vals []*Node) *Node; FromValue(v any) (*Node, error)
func AppendQuoted(dst []byte, s string) []byte // 把文字写成 JSON 字符串
func AppendEscaped(dst []byte, s string) []byte // 同上，不加引号；几段拼成一个 JSON 字符串时用（宿主第 3 步加）
func (n *Node) CleanRaw() []byte               // 原文“干净”时返回去掉首尾空白的原文，否则 nil（第 11 条，性能审查后加）
func (n *Node) AppendCompact(dst []byte) []byte // 写成紧凑、规范的 JSON（第 12 条，性能审查后加）
func (n *Node) IsCompact() bool                  // 原文本来就是 AppendCompact 的结果（第 12 条）

type SSEReader struct{ … }
func NewSSEReader(r io.Reader) *SSEReader
func (s *SSEReader) Next() (*Event, error)
func EncodeEvent(dst []byte, e *Event) []byte
```

JSON 树的 4 条约定：

1. **键保持原顺序。**重复键原样保留，直到有规则改这个键。
   - 读（`Get`、`Lookup`）取最后一个同名键。理由：Go encoding/json、JS `JSON.parse`、Python 都取最后一个，上游看到的就是它。
   - 写（`SetKey`、`RenameKey`）改最后一个，并删掉前面的同名键。`DelKey` 删全部同名键。
   - 例子：`{"m":1,"m":2}` 读 `m` 得 2；设 `m` 为 3 得 `{"m":3}`。客户端用重复键绕不过 `json.del`、`json.set`。
2. **数字存原文。**例子：`1.0e3` 写回去还是 `1.0e3`，不变成 `1000`。
3. **没改过的子树写回原始字节。**根节点的原始字节含首尾空白。所以一份没改过的文档，解析再序列化，字节完全相同。
   改过的容器用紧凑写法（没有空白）。它里面没改过的子节点仍写原始字节。
   例子：`{ "a" : {"x" : 1}, "b":2 }` 把 `b` 改成 3，得到 `{"a":{"x" : 1},"b":3}`。
4. **树不可变。**改一个节点，只复制从根到它的那一条路径，其余共享。所以 `Clone` 只复制指针，多个 goroutine 能同时读一棵树。子节点第一次被访问时才解析，结果用 `atomic.Pointer` 缓存；并发第一次访问拿到的是同一批子节点指针。

实现上的几条约定（后面各包要知道）：

1. **字节归树所有。**`Parse(b)`、`ParseBody(b)` 之后，调用方不能再改 `b`。没有转义的字符串和键直接指向 `b`，不复制。`Body.Raw` 也当不可变用：要改就换一个新切片。
2. **解析分两步。**`Parse` 只扫一遍做校验，同时记下每个容器的结束位置（一张表，整棵树共用）。容器第一次被访问时只扫这一层；跳过子容器查表，O(1)。
3. **改写的方法在参数不对时 panic**（例如对数组调 `SetKey`、下标越界）。调用方先查 `Kind` 和 `Len`。`path` 包已经做了这些检查，规则里的操作走 `path` 就不会 panic。
4. **批量改一层用 `SetIndexes`、`RemoveIndexes`**：只复制这一层一次。逐个调 `SetIndex` 改 n 个元素是 O(n²)。
5. **新写的字符串只转义必须转义的**：`"`、`\`、控制字符。不转义 `<`、`>`、`&`，也不转义 U+2028。坏的 UTF-8 字节换成 `\ufffd`（U+FFFD），和 encoding/json 一样，所以写出的 JSON 一定是合法的 UTF-8。（性能审查后改，2026-11-20；以前是原样保留。）没改过的原文照旧原样写回（第 3 条），`Parse` 也照旧不校验 UTF-8。
6. **`FromValue`**：`map` 按键排序；要保序传 `[]KV`；`*Node` 原样放进去；浮点数和 encoding/json 写法一样（`1e+21`、`1e-07`）；NaN、无穷、函数报错。
7. **`Str()` 的解码和 encoding/json 一样**：坏的代理对换成 U+FFFD。60 个抓包里每个字符串都和标准库对过。
8. **`Equal` 比数字先比 float64。**相等而原文超过 15 个字符时，再用 `big.Rat` 精确比。所以超过 2^53 的整数不会误判相等。例子：`12345678901234567891` 不等于 `12345678901234567890`。
9. **两种不校验的入口（宿主第 3 步加，2026-11-20）。**只给调用方自己写出、或从已校验的树上切出的字节用：
   - `ParseTrusted(b)`：只建容器表，不查转义、控制字符、数字写法。括号、引号对不上或越界时退回 `Parse`，返回它的错误。字节不合法但结构对得上时，结果没有定义。1 MB 合成请求：`Parse` 0.64 毫秒，`ParseTrusted` 0.30 毫秒。
   - `Lazy(b)`：不扫描、不复制，`Raw()` 就是 `b`。容器第一次读子节点时用完整校验的 `Parse` 解析这一段（性能审查后改：以前用 `ParseTrusted`，结构对得上、内容不合法时结果没有定义）；原文不合法就 panic（调用方违反约定）。空的 `b` 得 null。
   - 例子：宿主的规则阶段把工具 schema 的原文用 `Lazy` 包成节点，规则不碰它就一直不解析。
10. **一次分配。**`Parse` 把根节点和容器表放在一次分配里；小的 JSON（1 KB 以下）容器表用内嵌的 8 项，所以解析一个流事件只分配 1 次。扫一层时先把子节点的位置记在栈上，数清个数后再分配。子节点 8 个以内的层（请求、流事件里绝大多数）连同容器、键、值两个切片放进一个结构体，一次分配（按 1、2、4、8 取整，多占约 6% 到 10% 的字节）；更多的分 4 次：容器、子节点、两个切片。以前是每个子节点 1 次再加切片扩容（2026-11-20 改成一次分配，见 host.md 22.5）。
    - **代价：长期保存时先复制。**同一层的子节点在一个连续切片里，字符串直接指向原文。只要还有一个指针指着某个子节点（或它的 `Str()`、`Raw()`），整层子节点和整份原文都释放不了。例子：按会话缓存 system 文字时，存 `strings.Clone(n.Str())`，不要存节点。现在宿主的中间格式和请求同生同死，不受影响。
11. **`CleanRaw`：原文能不能原样发给别人（性能审查后加，2026-11-20）。**“干净”指 UTF-8 合法、没有落单的代理对转义（例如 `"\ud800"`、`"\udc00x"`；成对的 `"\ud83d\ude00"` 算干净）。
    - 干净时返回去掉首尾空白的原文；不干净、或节点新建过改过时返回 nil。调用方改用 `Str()` 再 `AppendQuoted`，不合法的地方换成 U+FFFD。
    - `Parse` 不校验 UTF-8（校验会让 1 MB 中文多的请求慢 2.5 倍，审查时实测），所以 `CleanRaw` 每次查这个节点自己的字节：一次扫 8 个字节，只在反斜杠和非 ASCII 字节上停下。一个 47 KB 的抓包整个扫一遍约 16 微秒。
    - 用处：宿主格式包把客户端的文字照搬给上游之前查一遍（`ir.Str`），和改前 encoding/json 的结果一样。
12. **`AppendCompact`、`IsCompact`：规范的紧凑写法（性能审查后加，2026-11-20）。**
    - `AppendCompact` 写出：没有空白；对象的重复键只留最后一个，放在它最后出现的位置（值和 `Get` 读到的相同）；字符串干净的照搬原始写法（`\/` 不变），不干净的解码后重写；数字照原文。
    - 原文本来就规范时（`IsCompact` 为真）直接复制，不建子节点。`IsCompact` 看三件事：`Parse` 时记下的“值里面有没有空白”（`ParseTrusted` 不知道，当有）、`CleanRaw`、有没有重复键（扫一遍原文，键多的对象用 map）。
    - 改过的树：没改的子树先试 `IsCompact`，不行就一路写到底，不再逐层试。每段原文最多扫一遍，耗时和大小成正比，很深的嵌套也不会变成平方。
    - 和 `Encode` 的区别：`Encode` 保真（第 3 条），`AppendCompact` 给“要发给别人、要规范”的地方用。例子：宿主把工具 schema 发给上游前整理一次，结果按原文缓存。

SSE（流事件）的约定：

1. 一个空行结束一条事件；行尾可以是 `\n`、`\r\n`、`\r`。
2. 为了字节保真，这几种也各算一条事件，原样交出：只有注释行（`: ping`）的、多余的空行（什么都没有的事件）、流结束时没有空行收尾的最后一段。读出错时，先交出已经收到的尾巴，下一次再报错。
3. 多行 `data:` 拼成一个，用 `\n` 连接。能解析成 JSON 就是 JSON 树，否则是原始字节（例如 `[DONE]`）。
4. **没改过的事件，`EncodeEvent` 写出的字节和原文相同。**判断“改没改过”：`Name`、`Extra` 和原来相等，`Data` 还是原来那棵树（比指针）。
5. 改过的事件按原来的行顺序、行尾写法、冒号后有没有空格重写。新建的事件用 `\n` 和 `: `，`event:` 在前，`data:` 在后。数据里有换行就拆成多行 `data:`。

### 4.2 path：定位写法

（Foundation 步已实现，2026-11-19。）

```go
func Parse(s string) (*Path, error)                    // 出错时报“第几个字符”
func (p *Path) Resolve(f *doc.Flow) []Loc               // 展开成具体位置（只对 JSON 路径）
func (p *Path) Get(f *doc.Flow) []*doc.Node
func (p *Path) First(f *doc.Flow) *doc.Node
func (p *Path) Set(f *doc.Flow, v *doc.Node) (int, error)
func (p *Path) Delete(f *doc.Flow) (int, error)
func (p *Path) Update(f *doc.Flow, fn func(Loc, *doc.Node) (*doc.Node, error)) (int, error)
func (p *Path) Bind(base Loc) *Path                     // @ 开头的相对路径接在 base 后面
func Join(base Loc, rel *Path, f *doc.Flow) []Loc       // = rel.Bind(base).Resolve(f)
func GetAt(f, l) *doc.Node; SetAt(f, l, v) error; DeleteAt(f, l) error; InsertAt(f, l, v...) error
type Loc  struct { Msg Msg; Steps []Step }              // 具体位置；String() 得到 system[2].text
type Step struct { Index int; Key string; Obj bool }    // Obj：这一步走的是对象；定位只用 Index
var ErrNotJSON error                                     // 往非 JSON 体上设值
var ErrCRLF error                                        // 往头、事件名、方法、URL 部分写了回车或换行
func CheckLine(s string) error                           // 含 \r 或 \n 时返回 ErrCRLF
func HeaderKeys(h http.Header, name string) []string     // 同名（不分大小写）的全部键，顺序固定
```

读写的约定：

1. **挑空不算出错。**`Get` 返回空，`Set`、`Delete`、`Update` 返回 0。
2. **`Set` 会新建。**最后一段是键且不存在时新建，追加在对象末尾；中间缺的对象一并新建。报文体是空的时，先建一个空对象。例子：空体上 `Set("a.b", 1)` 得到 `{"a":{"b":1}}`。下标、通配、过滤不会新建。
3. **`Set` 出错，报文不变。**往不是对象的值上设键会出错，例如 `model.x`（`model` 是字符串）。报文体不是 JSON 时报 `ErrNotJSON`。对应的报文不存在（例如请求阶段写 `status`）也报错。
4. **`Update` 的 fn 出错，报文不变。**fn 返回 nil 当 `null`。
5. **一次写只换一次报文体。**同一层挑中多处时，这一层只复制一次。
6. **`Delete("$")` 清空报文体**，报文体是原始字节（不是 JSON）时也清空。`Set("$", v)` 换掉整个报文体。
7. **重复键**：读取最后一个；写先删掉前面的同名键再写；删最后一段时同名键全删，算一处。见 4.1 第 1 条。
8. **按位置读写**（`GetAt` 等）用 `Step.Index`，所以重复键的第二个也能指到。`SetAt`、`DeleteAt` 位置不存在时报错。`InsertAt` 的最后一步是数组下标；下标等于长度表示追加。
9. **`Loc.String()` 的写法**：请求不加前缀，回复加 `resp.`，事件写成 `event.data…`。第一步是下标、保留字或要加引号的键时，前面加 `$`。例子：`messages[0].content[0].text`、`$.header`、`$["a.b"]`、`resp.id`、`event.data.message.model`。在有回复的 Flow 里要把请求的位置再 `Parse`，前面加 `req.`。
10. **HTTP 部分**：
   - `Get` 一律返回字符串节点（`status` 返回数字节点）。一个头有几个值、一个查询参数出现几次，就返回几个。
   - 写进去的值：字符串取文字，数字取原文，其余取 JSON 写法。
   - `header.名` 不写前缀时：有回复用回复头，否则用请求头（事件阶段也是回复头）。
   - 头名不分大小写。已有的键沿用原写法（例如宿主塞的小写键），没有的用规范写法。
   - 同一个头有几种写法的键时（例如 `x-a` 和 `X-A`），顺序固定：规范写法在前，其余按字节序。`Get` 按这个顺序给值，`Set` 留第一个键的写法。同样的输入，发出的字节每次一样。
   - `Set` 把同名的几个值换成一个；`Delete` 删全部，返回删了几个值。
   - **回车、换行不能写进去。**写头、事件名、方法、`url.scheme`、`url.host`、`url.path`、`url.rawquery` 时，值里有 `\r` 或 `\n` 就报 `ErrCRLF`，这条规则不生效。理由：原样写出会多出伪造的头或 SSE 的 `data:` 行。整个 `url` 由 `url.Parse` 查；查询参数会转义，不用查。
   - `url.query.名`：`Set` 换掉第一次出现的那个、删掉其余的；没有就追加在末尾。其余参数的次序和原写法不变。`Delete` 删全部。
   - `url.rawquery` 和 `event.name` 能删（清空）；`method`、`url`、`url.host` 等不能删，删会报错。
   - `Update` 对多值头逐个换，个数不变；其余只换第一个值。

### 4.3 expr：条件和模板

（Ops 步已实现，2026-11-19 北京时间。）

```go
func Compile(src string) (*Program, error)        // when 条件，必须返回布尔值；空串返回 nil（总为真）
func CompileValue(src string) (*Program, error)   // 模板里的表达式，结果任意类型
func CompileTemplate(s string) (*Template, error) // "model=${facts.model}"
func NewEnv(stage string, f *doc.Flow, facts map[string]any) *Env
func (e *Env) SetFlow(f *doc.Flow)                // 换成另一份报文（规则层的复制品）
func (e *Env) Invalidate()                        // 报文改过了，视图下次读时重建
func (e *Env) SetIt(it any, base *path.Loc) (restore func()) // each 用
func (p *Program) Bool(env *Env) (bool, error); Eval(env *Env) (any, error); UsesIt() bool
func (t *Template) Render(env *Env) (string, error) // 结果转成文字
func (t *Template) Value(env *Env) (any, error)     // 整段就是一个 ${…} 时保留类型
func ToValue(n *doc.Node) any                       // JSON 节点 → 条件里的值
func (t *Template) RenderEsc(env *Env, esc func(string) string) (string, error) // 表达式结果先过 esc
func ParsePath(s string) (*path.Path, error)        // 编译路径并缓存（有上限）；ops、js 共用
func Glob(s, pat string) bool; Semver(s string) string; Text(v any) (string, error)
```

条件能读的变量：

| 变量 | 意思 | 例子 |
|---|---|---|
| `stage` | 当前阶段名 | `stage == "outbound"` |
| `req.method`、`req.url`、`req.path` | 请求方法、完整 URL、路径 | `req.path == "/v1/messages"` |
| `req.query["名"]`、`req.header["名"]` | 查询参数、请求头的第一个值；没有是 `""` | `req.header["user-agent"] matches "^claude-cli/"` |
| `resp.status`、`resp.header["名"]` | 回复状态码和头；没有回复时状态码是 0 | `resp.status == 429` |
| `event.name` | 当前流事件名；不是流式时是 `""` | `event.name == "message_start"` |
| `facts` | 宿主传入的 map；内核不检查里面有什么 | `facts.upstream == "codex"` |
| `it` | `each` 里当前元素的值 | `it.type == "text"` |

另加 4 个函数：

| 函数 | 意思 | 例子 |
|---|---|---|
| `get("路径")` | 按内核路径取第一个值；没有就是 `nil` | `get("model") == "claude-sonnet-4-5"` |
| `exists("路径")` | 路径至少挑中一个值，且不是 `null` | `!exists("metadata.user_id")` |
| `glob(值, "通配")` | 文件名式通配：`*` 配任意多个字，`?` 配一个字；值不是字符串时为假 | `glob(get("model"), "claude-*")` |
| `semver(值)` | 把版本号转成能直接比大小的字符串 | `semver(facts.version) >= semver("2.1.326")` |

约定：

1. **值的样子。**JSON 对象是 map，数组是列表，整数是 int，其余数字是 float64。所以 `get("max_tokens") > 1000` 能直接比。
2. **头名不分大小写。**`req.header` 里小写、规范写法、原写法三种键都放。`req.header["User-Agent"]` 和 `req.header["user-agent"]` 读到同一个值。
3. **视图按需建。**`req`、`resp`、`event` 三个视图在条件第一次读到时才建。只读 `facts` 的条件不碰报文，约 0.8 微秒。
4. **报文改了要说一声。**操作改了头、URL 后调 `Env.Invalidate()`；规则层换复制品时调 `SetFlow`。`get`、`exists` 每次直接读 Flow，不受影响。
5. **编译时检查。**变量名、函数名写错，加载就失败。`get("…")`、`exists("…")` 里的字面量路径也在编译时检查。`facts` 里的键不检查，读不存在的键得 `nil`。
6. **运行时错误不 panic。**例如 `get(facts.p)` 拼出坏路径，`Bool` 返回错误，规则层把这条规则当出错处理。
   路径缓存：条件里写死的路径加载时就进缓存。运行时拼出来的路径（`get(facts.p)`、JS 里 `'messages[' + i + ']'`）只缓存前 4096 条，满了就每次现编。进程常驻也不会一直涨。
7. **`it` 和 `@` 路径只能在 each 里用。**编译器记下表达式用没用它们（`UsesIt`），还记下怎么读 `it`（`It() ItUse`：读了哪些 `it.键`，或整个用）。each 按 `ItUse` 转换元素（`ItValue`）：只读 `it.role` 就只转 `role` 这个键，不读 `it` 就不转。`@` 路径直接读报文，不需要转换。
8. **改名：**设计稿里叫 `json("路径")`，本稿叫 `get`。理由：内核路径也能指请求头和 URL，叫 `json` 名不副实。
9. 正则用表达式库自带的 `matches`，不另加函数。
10. `semver` 去掉开头的 `v`，丢掉 `-`、`+` 后面的部分，每段数字补零到 9 位。例：`v2.1.327-rc.1` 变成 `000000002.000000001.000000327`。

模板：

1. 值里写 `${表达式}`，运行时求值后拼进字符串。写 `$${` 得到字面的 `${`。没有 `${` 的字符串编译成常量，不求值。
2. 表达式在第一个不在引号里、配对的 `}` 处结束。所以 `${ {"a": "}"}.a }` 也能写。
3. 值转文字：字符串原样，`nil` 是空串，数字、布尔按常规写法，对象、数组写成 JSON。
4. **整段就是一个 `${…}` 时保留类型。**例：`value: '${get("max_tokens") * 2}'` 设进去的是数字 `200`，不是字符串 `"200"`。

### 4.4 blocks：分块

（Blocks 步已实现，2026-11-19 北京时间。）

```go
func Compile(specs []RuleSpec) (*Classifier, error)   // 编译分类规则，并跑它们的 tests；错误以“分类规则 名字：”开头
func (c *Classifier) Classify(f *doc.Flow, env *expr.Env) *Tree // env 为 nil 时跳过带 when 的规则
func (c *Classifier) Names() []string                  // 可能产生的块名写法，给人看
func (c *Classifier) Covers(p Pattern) bool            // 粗查挑块写法有没有可能挑中块；chain 加载时用它查错字
func (c *Classifier) UsesWhen() bool                   // 有没有分类规则写了 when
func ParsePattern(s string) (Pattern, error)
func (p Pattern) Match(name string) bool
func (t *Tree) Select(ps []Pattern) []*Block           // 先父后子、按出现顺序；跳过已删的
func (t *Tree) Walk(fn func(b *Block, depth int))      // 先序，含已删的
func (t *Tree) Print(w io.Writer, f *doc.Flow)
func (t *Tree) Delete(f *doc.Flow, b *Block) error
func (t *Tree) Replace(f *doc.Flow, b *Block, s string) error
func (t *Tree) InsertBefore(f *doc.Flow, b *Block, s string) error
func (t *Tree) InsertAfter(f *doc.Flow, b *Block, s string) error
func (t *Tree) Keep(b *Block)
func (t *Tree) Clone() *Tree
func (b *Block) Text(f *doc.Flow) string
type Tree  struct { Roots []*Block; Errors []error }   // Errors：when 求值出的错，那条分类规则当没命中
type Block struct { Name, Rule string; Loc path.Loc; Start, End int; Parent *Block; Children []*Block; Kept, Removed bool }
var ErrKept, ErrRemoved, ErrStale error
```

块的约定：

1. **块是视图。**块记“哪个字符串节点、第几个字节到第几个字节”（解码后的字节），不复制文字。
2. **名字就是位置。**用 `/` 分隔，大类在前。子块的名字以父块的名字开头。
3. **挑块写法**：`*` 配一级，`**` 配任意多级（含零级），一级里也能写通配（`harness*`）。例子：`system/**/dual-use`。
4. **块树懒建。**一次 `Run` 里第一个块操作要用时才分块。
   - 非块操作改过报文体（例如 `json.set`）后，下一个块操作前重新分块。
   - 只改了头、URL、方法时，块树不丢。例外：有分类规则写了 `when`（它可能读头），这时也重新分块。
5. **顶层块按文档里的位置排**：先请求、回复、事件，再按 JSON 里的先后。子块按 `Start` 排。

编辑的约定（ops 的块操作照这个用）：

| 操作 | 底层字符串 | 块自己 | 子孙 | 祖先 | 同一字符串里别的块 |
|---|---|---|---|---|---|
| `Delete` | 删掉 `[Start,End)` | 标 `Removed` | 标 `Removed` | `End` 缩短 | 后面的平移 |
| `Replace` | 换成新文字 | 区间变成新文字 | 标 `Removed` | `End` 变 | 后面的平移 |
| `InsertBefore` | 在 `Start` 插入 | 整体后移，新文字不算它的 | 后移 | 新文字算在里面 | 后面的平移 |
| `InsertAfter` | 在 `End` 插入 | 不变，新文字不算它的 | 不变 | 新文字算在里面 | 后面的平移 |

1. **钉住（`Keep`）。**下面几种编辑报 `ErrKept`：
   - `Delete`、`Replace`：块自己、子孙、祖先钉住了；或者同一字符串里有钉住的块和它的区间重叠。
   - 插入：祖先钉住了；或者插入点落在某个钉住的块内部（不含两端）。
   - 块自己被钉住时，在它前后插入可以。
   - 为什么按区间查：后切的段可能盖住先切的块，两者是兄弟，区间重叠（见 6.3 第 3 条）。只看父子会漏掉。
2. **删过的块再编辑**报 `ErrRemoved`。`Select` 同时挑中父块和子块时，ops 逐个处理前先查 `Removed`，跳过已删的，不算出错。
3. **文档在分块后被别的操作改过、区间对不上**时报 `ErrStale`，不 panic。ops 应该在非块操作之后重新分块（第 4 条），所以正常不会遇到。
4. **一条规则全做或全不做。**ops 在 Flow 副本上做时，块树也要 `Clone()` 一份；成功才两样一起换回。`Clone` 复制全部块，父指针指向副本自己的块。
5. **编辑只改一个字符串节点**，用 `path.SetAt` 换掉它；别的节点不动，报文体照旧结构共享。

打印：每块一行，两个空格一级缩进，写块名、`[分类规则名]`、`位置[Start:End]`、字节数、开头 40 个字（Go 字符串写法），已删的标 `(已删)`，钉住的标 `(钉住)`。例：

```
system/claude-code/main  [cc.main]  system[2].text[0:2029]  2029B  "\nYou are an agent working with the user …"
  system/claude-code/main/harness  [cc.main.sections]  system[2].text[561:2029]  1468B  "# Harness\n - Text you output outside of …"
    system/claude-code/main/harness/pasted-content  [cc.harness.pasted]  system[2].text[1032:1828]  796B  " - Text inside <pasted_content> tags was…"
```

实测（2026-11-19 北京时间，本机平均负载 35 到 50，数字偏大）：

| 测什么 | 耗时 | 说明 |
|---|---|---|
| 解析 + 分块 1 MB（例子规则 23 条，约 100 条消息） | 2.2 到 3.7 毫秒 | 含解析约 0.7 毫秒、第一次展开消息节点 |
| 同一份文档再分块（节点已展开） | 0.8 到 1.3 毫秒 | 负载高时超 1 毫秒的预算一点。大头是路径展开（`path.Resolve`）和 `Node.Str` 每次扫一遍找反斜杠 |

改进办法（没做，推断）：`doc` 给没有转义的字符串记一个标记，`Str` 就不用每次扫；`path` 给一个“展开并带回节点”的接口，省掉再取一次。

### 4.5 ops：操作注册表

（Ops 步已实现，2026-11-19 北京时间。）

```go
type Op interface { Apply(c *Ctx) error }
type Factory func(spec Spec, b *Builder) (Op, error) // Spec 是 YAML 解码后的 Go 值
type Ctx struct {
    Stage      string
    Flow       *doc.Flow
    Env        *expr.Env           // 必须和 Flow 指同一份报文；nil 时 Expr() 现建
    Blocks     func() *blocks.Tree // 懒建；nil 表示没有分类规则
    Invalidate func()              // 非块操作改了报文体后调用，规则层用它丢掉块树；可以是 nil
    InvalidateMeta func()          // 改了头、URL、方法后调用；分类规则不读这些时是 nil
    Pin        func([]blocks.Pattern) // block.keep 记下挑块写法，重新分块后规则层再钉一遍
    Base       *path.Loc           // each 里当前元素
    Changes    *[]Change
}
type Change struct { Op, Where, What string; Miss bool } // Miss：挑空了，什么也没改
func (c *Ctx) Log(op, where, what string); Miss(op, where string)
func (c *Ctx) Touched()                                   // 报文体被改过：条件视图过期、块树作废
func (c *Ctx) TouchedMeta()                               // 头、URL、方法等改过：条件视图过期；块树看 InvalidateMeta
func (c *Ctx) TouchedPath(p *path.Path)                   // 按路径指的部分调上面两个之一
func (c *Ctx) Expr() *expr.Env; Bind(p *path.Path) (*path.Path, error)

type Builder struct { Reg *Registry; Dir string; Files []string; Timeout time.Duration; Patterns []blocks.Pattern; … }
func (b *Builder) Build(item any) (Op, error)       // item 是 {操作名: 配置}
func (b *Builder) BuildList(items []any) (Op, error)
func Seq(list []Op) Op                              // 几个操作按顺序做；chain 逐项编译后合起来
func (b *Builder) Path(s string) (*path.Path, error)  // 插件写工厂时用：检查 @ 只在 each 里
func (b *Builder) Template(s string) (*expr.Template, error); When(s string) (*expr.Program, error)

func NewRegistry() *Registry; Builtin() *Registry
func (r *Registry) Register(name string, f Factory) error; Lookup(name string) (Factory, bool); Names() []string
func Redact(name, val string) string; IsSecretHeader(name string) bool // 令牌类的头打码 ***
```

内置操作：

| 操作 | 配置写法 | 例子 |
|---|---|---|
| `json.set` | `{path, value, if_missing}`；路径不存在就建；`if_missing: true` 时已有就不动 | `{json.set: {path: service_tier, value: flex}}` |
| `json.del` | 路径列表，或一个路径 | `{json.del: [metadata, temperature]}` |
| `json.replace` | `{path, replace: [{text 或 pattern, with}]}`；`pattern` 是 RE2，`with` 里 `$1` 是分组；只改字符串值 | `{json.replace: {path: 'system[*].text', replace: [{pattern: 'cch=[0-9a-f]+', with: 'cch=0'}]}}` |
| `json.insert` | `{path, index, value}`；`path` 指数组；`index` 缺省或 -1 表示追加，-2 是倒数第一个前面 | `{json.insert: {path: messages, index: 0, value: {role: user, content: hi}}}` |
| `json.move` | `{from, to}`；取 `from` 的值，去掉 `from`，设到 `to`。`from` 只能挑中一处，挑中多处报错；`to` 一处也没写上（例如越界下标）报错，整条规则不生效 | `{json.move: {from: system, to: metadata.old_system}}` |
| `json.copy` | `{from, to}`；`from` 的要求同上 | `{json.copy: {from: model, to: header.X-Model}}` |
| `json.rename` | `{path, to}`；只改键名，位置不变；`to` 已有就报错 | `{json.rename: {path: max_tokens, to: max_output_tokens}}` |
| `header.set` | `{名: 值}`；已有就覆盖；值写 `null` 表示删 | `{header.set: {Originator: codex_cli_rs}}` |
| `header.del` | 名字列表，可以用通配，不分大小写 | `{header.del: ["x-stainless-*"]}` |
| `header.add` | `{名: 值}`；已有同名的也再加一个，键沿用已有写法 | `{header.add: {Via: rosetta}}` |
| `url.set` | `{url, scheme, host, path, query: {名: 值 或 null}}`；`null` 表示删这个参数 | `{url.set: {host: up.example.com, query: {beta: "true"}}}` |
| `method.set` | 方法名 | `{method.set: POST}` |
| `block.delete` | 挑块写法列表，或一个 | `{block.delete: [system/**/dual-use]}` |
| `block.replace` | `{blocks, value}` 整块换掉；或 `{blocks, replace: [...]}` 块内替换（写法同 `json.replace`） | `{block.replace: {blocks: [system/**/identity], value: "You are a helpful agent."}}` |
| `block.insert_before` | `{blocks, value}`；插入的文字不成为新块 | `{block.insert_before: {blocks: [system/**/env], value: "# Note\n"}}` |
| `block.insert_after` | `{blocks, value}` | 同上 |
| `block.keep` | 挑块写法列表；同一次 `Run` 里后面的块操作跳过这些块 | `{block.keep: [system/**/identity]}` |

键名的约定（一个词一个意思）：`path` 只指内核路径；`blocks` 只指挑块写法；`value` 只指写进去的新内容；`replace` 里的 `text`、`pattern` 是要找的文字、正则，`with` 是换成什么。
| `seq` | 操作列表，按顺序做 | `{seq: [...]}` |
| `each` | `{path, do}`；对路径挑中的每个元素按顺序做 `do`；里面用 `@` 开头的相对路径，条件里用 `it` | `{each: {path: 'messages[*]', do: [{if: {when: 'it.role == "user"', then: [{json.del: ['@.cache_control']}]}}]}}` |
| `if` | `{when, then, else}`；`then`、`else` 至少写一个 | 见上 |
| `script` | 文件名，或 `{file, timeout, args}`（在 plugin/js，由 chain 注册） | `{script: scripts/upper.js}` |

约定：

1. **字符串值都是模板**，能写 `${…}`。路径、挑块写法、正则不是模板。
   正则替换的 `with` 里，字面写的 `$1`、`$name` 是分组；要写 `${1}` 就写成 `$${1}`。`${…}` 算出来的文字里的 `$` 原样出现，不当分组。例子：`with: '$1-${facts.label}'`，`label` 是 `cost $1` 时，结果里就是 `cost $1`。
2. **json.\* 的路径也能指 HTTP 部分**，例如 `json.set` 写 `header.X-A`，`json.copy` 从 `model` 抄到 `header.X-Model`。
3. **改头的操作在回复阶段改回复头**，和路径 `header.名` 一样。
4. **挑空不算出错。**操作什么也不做，记一条 `Miss` 的改动（“挑空了”），`rules test` 标出来。非 JSON 体上的 `json.del`、`json.replace` 也算挑空；`json.set` 报错。
5. **出错这条规则整条不生效**（规则层丢掉复制品）。例子：往字符串上设键、`json.insert` 下标越界、`json.rename` 的新名字已有。
6. **配置错在加载时报。**不认识的键、缺键、路径写错、正则写错、条件写错、`@` 用在 each 外面，都在 `Build` 时报，带“第几个操作”。
   一项写了两个操作名时报：“写了 2 个操作名（header.set、json.del），每项只能写一个”。报错里不出现 Go 的类型名。
7. **映射可以是 `map[string]any` 或 `[]doc.KV`。**`json.set` 的 `value` 是对象时，只有 `[]doc.KV` 能保住键的书写顺序；`map` 按键排序。规则层解 YAML 时应该给 `[]doc.KV`（Chain 步定）。
8. **each 的位置在开始时一次展开。**`do` 里让正在遍历的数组变长或变短会错位，检测到就报错。要去掉元素，用 `json.del` 加过滤条件。
   - `each` 只转换条件里读到的 `it.键`。例如只读 `it.role` 就只转 `role`；不读 `it` 就不转换。
   - **大数组上优先用带过滤条件的路径**，不用 `each` 逐个改。理由：`each` 里每改一个元素，都要复制一次整个数组（结构共享的代价）。
   - 实测：1024 个元素、改一半时，比过滤路径慢约 5 毫秒（见第九节）。例：`{json.del: ['messages[?role=="user"].content[*].cache_control']}`。
9. **块操作跳过钉住的块**（规则见 4.4 编辑约定第 1 条）。跳过的记一条“已钉住，跳过”。块已经没了（父块被整块去掉时连带）也跳过。
   钉住在整个 `Run` 里有效：`block.keep` 之后做了非块操作、块树重新分块，规则层按同样的挑块写法再钉一遍。同一条规则里、跨规则都一样。
10. **改动记录不出令牌。**`header.set`、`header.add`、`json.set` 写令牌类的头（`authorization`、`proxy-authorization`、`x-api-key`、`cookie`、`set-cookie`、名字含 `token`、`secret`、`api-key`）时，值记成 `***`。
11. **注册表开放。**插件写一个 `ops.Factory`，在 `chain.DefaultRegistry` 里 `Register` 一个名字。工厂里用 `b.Path`、`b.Template`、`b.When` 编译配置。`Apply` 里改了报文体调 `c.Touched()`，只改了头、URL、方法调 `c.TouchedMeta()`；什么也没改不用调。
12. **头、事件名、方法里不许有回车换行**（见 4.2 第 10 条）。`header.set`、`header.add`、`method.set` 遇到就报错，这条规则不生效。

### 4.6 plugin/js：脚本插件

（Ops 步已实现，2026-11-19 北京时间。）

```go
func Compile(name string, src []byte, opt Options) (*Script, error) // 跑一遍顶层代码，查 module.exports 是函数
func (s *Script) Run(c *ops.Ctx, args map[string]any) error
func Factory(cache *Cache) ops.Factory
func NewCache() *Cache
func (c *Cache) Load(name string, src []byte, opt Options) (*Script, error) // 内容和超时都没变就用缓存
const DefaultTimeout = 50 * time.Millisecond
var ErrTimeout error
```

脚本写法（CommonJS）：

```js
// scripts/shout.js：把第一条用户消息里的文字改成大写，并把字数写进请求头
module.exports = function (flow) {
  const p = 'messages[0].content[?type=="text"].text'
  const t = flow.get(p)
  if (t == null) return
  flow.set(p, t.toUpperCase())
  flow.request.headers.set('x-shout-len', String(t.length))
  flow.log('大写了 ' + t.length + ' 个字')
}
```

规则里这样用：

```yaml
do:
  - script: scripts/shout.js
  - script: {file: scripts/tag.js, timeout: 20ms, args: {words: 3}}
```

`flow` 的样子（照 mitmproxy）：

| 字段 | 意思 |
|---|---|
| `flow.stage` | 阶段名；只读 |
| `flow.facts`、`flow.args` | 事实、规则里给的参数；每次调用复制一份，脚本改了不影响宿主 |
| `flow.request.method`、`flow.request.url` | 可读可写；`url` 是完整字符串 |
| `flow.request.headers` | `get(名)`（没有是 `null`）、`getAll(名)`、`set(名, 值)`、`add(名, 值)`、`delete(名)`、`names()`；名字不分大小写 |
| `flow.request.body` | JS 对象（懒视图）；可读可写，也可以整个赋值 |
| `flow.request.text` | 报文体字符串；可读可写 |
| `flow.response.status`、`.headers`、`.body`、`.text` | 同上；没有回复时 `flow.response` 是 `null` |
| `flow.event.name`、`.data`、`.text` | 当前流事件；`data` 同 `body`；没有事件时 `flow.event` 是 `null` |
| `flow.get(路径)`、`flow.getAll(路径)` | 按内核路径读第一个值、全部值；对象和数组也是懒视图 |
| `flow.set(路径, 值)`、`flow.del(路径)` | 按内核路径写、删，返回改了几处；在 each 里 `@` 路径接当前元素 |
| `flow.log(文字)` | 记一条改动说明 |

约定：

1. **body 是懒视图。**JSON 树包成 goja 的动态对象，读到哪一层才转换哪一层。所以读 `flow.request.body.model` 和报文多大无关（1 MB 请求约 5 微秒）。
2. **写回保字节。**脚本结束时写回读过的 body。没改的层用原来的树节点，字节不变；改过的层重建，里面没碰过的子节点仍用原节点。赋的值和原来按值相等（例如把 `1.0e3` 赋成 `1000`）也保留原字节。
3. **两种写法混用时**：`flow.get/set/del` 和 `text` 之前，先把读过的 body 写回。之后再读 `body` 拿到的是新视图，旧的引用不再生效。
4. **视图的限制。**对象有重复键时，JS 只看得到第一个；这一层改过就只留第一个。数组里的 `undefined` 写成 `null`，对象里的 `undefined` 当去掉这个键，和 `JSON.stringify` 一样。（这一条和 4.1 不一致：路径按最后一个读。要处理重复键，在脚本里用 `flow.get`、`flow.set`。）
5. **超时按 CPU 时间算。**
   - 一次调用默认 50 毫秒。`rosetta.yaml` 的 `script_ms` 改默认，规则里的 `timeout` 再改单条。
   - 只算脚本自己占 CPU 的时间，不算排队等核、GC 停顿。理由：机器负载高时，平时 15 微秒的脚本按墙钟可能等几十毫秒，会被误杀，规则就被跳过。
   - 做法（Linux）：调用期间把 goroutine 钉在一个系统线程上。墙钟到了超时，读这个线程用了多少 CPU：够了就打断，不够按差额再等。墙钟到了 20 倍超时，不管 CPU 用了多少都打断。读不到线程 CPU 时间的系统按墙钟算。代码在 `watchdog.go`。
   - 超时就打断，这个运行时丢掉，不放回池子。这条规则当出错，不生效，请求照常往下走。
   - 报错写法统一：`脚本 scripts/x.js 超过 50ms（CPU 时间），已打断`。
   - 顶层代码用 `script_ms`。规则里的 `timeout` 只管每次调用，因为同一个脚本可能被几条规则共用。
6. **运行时池。**每个脚本常驻 1 个运行时，并发多时多出来的放 `sync.Pool`。运行时已经跑过顶层代码、搭好 `flow` 对象。
   - 常驻那 1 个不会被 GC 清掉。少用的脚本隔很久来一个请求，也不用现建。现建一个约 50 微秒（`BenchmarkColdStart`），不算进本次调用的超时。
   - `flow` 对象每个运行时只搭一次，所有方法读“本次调用的状态”，并且冻结了，脚本不能在上面存东西。
   - **模块级变量（顶层 `let`、`var`）在前后请求之间共用。**不要在里面存请求的数据。
   - 脚本存下 `flow.event` 这样的引用，下次调用时本次没有事件，读它会抛 JS 异常（“这次调用没有流事件”），不会让 Go 崩。
7. **出错。**脚本抛异常、超时、路径写错，`Run` 都返回错误。这时报文可能改了一半，规则层丢掉复制品。
8. **改动记录。**`flow.log` 每条记一笔；另外按“改了请求头、请求体”这样记一笔。改头、方法、URL 在写的地方记，报文体比指针，不做整份比较。
9. **没有 require、网络、文件。**goja 默认就没有，我们也不加。
10. **缓存。**`Cache` 按文件路径存最新的一份，内容的 sha256 对上才算命中。改了 `.js` 文件，热加载时重编；没改的不重编。旧快照的操作拿着旧脚本，不受影响，旧快照丢掉后一起回收。

**WASM 插件**：用户 11-19 说“如果好用也可以有”。位置已留好：写一个 `internal/plugin/wasm` 包，给出 `ops.Factory`，在 `chain.DefaultRegistry` 里注册 `wasm` 这个名字就行。好不好用按 3 条判断（推断的标准，没和用户定）：单次调用在 100 微秒内、热换不漏实例、写插件不比写 JS 难太多。JS 单次调用的实测见第九节，可以拿来对比。

### 4.7 chain：规则链和热加载

（Chain 步已实现，2026-11-19 北京时间。）

```go
var DefaultStages []StageSpec // 7 个内置阶段
type StageSpec struct { Name string; On On; Mode Mode } // On：request/response，默认 request；Mode：all/first，默认 all
type Snapshot struct { Version int64; Hash string; LoadedAt time.Time; Dir string; Stages []StageSpec
    Chains map[string]*Chain; Classifier *blocks.Classifier; Files []string; Tests int }
func (s *Snapshot) Run(stage string, f *doc.Flow, facts map[string]any) Result
func (s *Snapshot) Has(stage string) bool
func (s *Snapshot) Stage(name string) (StageSpec, bool)
func (s *Snapshot) Blocks(stage string, f *doc.Flow, facts map[string]any) *blocks.Tree // 给 rules test 打印
type Result struct { Hits []Hit; Errors []RuleError }; func (r Result) Hit(rule string) bool
type Hit struct { Rule string; Changes []ops.Change }

func Compile(dir string, opt Options) (*Snapshot, error)
func NewLoader(dir string, opt Options) (*Loader, error)
func (l *Loader) Current() *Snapshot
func (l *Loader) Reload() error
func (l *Loader) Watch(ctx context.Context) error
func (l *Loader) Status() Status
type Status struct { Version int64; Hash string; LoadedAt time.Time; LastError string; LastErrorAt time.Time; Attempts, Failures int64; Recovered bool }
type Options struct { Registry *ops.Registry; Observer Observer; Debounce, Poll time.Duration; Host *HostConfig }
type HostConfig struct { Keys []string; Parse func(dir string, nodes map[string]*yaml.Node) (any, error) } // 第 2 步加
// Snapshot 另有 Host any：Host.Parse 的结果
type Observer interface { RuleHit(stage, rule string, ch []ops.Change); RuleError(stage, rule string, err error); Reloaded(Status) }
func DefaultRegistry(cache *js.Cache) *ops.Registry // 内置操作 + script

type Sample struct { Request *doc.Request; Response *doc.Response; Events []*doc.Event }
func LoadSample(file string) (*Sample, error)          // .json / .http / .sse
func ParseSample(ext string, b []byte) (*Sample, error)
type Value struct { V any; Set bool; Line int } // YAML 里任意的值；映射解成 []doc.KV，保住键的顺序；Line 报错用
```

宿主配置段（第 2 步加，见 [host.md](host.md) 第十三节）：`Options.Host` 列出宿主占用的 `rosetta.yaml` 顶层键。内核把这些键的 YAML 节点交给 `Parse`，结果放进 `Snapshot.Host`；其余键照旧严格检查。`Parse` 出错时整个配置不生效。没给 `Host` 时这些键算不认识的键。内核不知道这些键的意思。

`Run` 的做法（执行顺序只在 `chain.go` 的 `Run` 注释里写，这里是摘要）：

1. 一次 `Run` 建一个表达式环境，所有规则共用。
2. 规则按书写顺序。`when` 为假跳过；`when` 求值出错算这条规则出错。
3. 命中的规则在 `Flow.Clone()` 上做。块树也用副本：用到时才复制上一条规则留下的块树，没有就现分块。
4. 出错：丢掉副本，记进 `Errors`，发 `RuleError`，接着下一条。
5. 成功：副本成为当前报文，记进 `Hits`，发 `RuleHit`。`mode: first` 的阶段到此为止。
6. 块树跨规则复用：块操作就地平移区间，块树留给下一条规则。改了报文体的非块操作（`Touched`）让块树作废，下一次用到时重新分块。重新分块后，本次 `Run` 里 `block.keep` 用过的挑块写法再钉一遍。
7. 结束时把 `f` 的三个指针换成最后的报文。原来的 `Request` 等对象不改，所以宿主留着的原件不受影响。

分块时 `when` 出的错（`Tree.Errors`）记在触发分块的那条规则名下，进 `Result.Errors`，但不让这条规则失败。

YAML 的解法：

1. 操作配置、样例的报文体、`equals` 都解成 `Value`：映射是 `[]doc.KV`，保住键的书写顺序；标量按 YAML 类型。
2. 规则、样例、分类规则、`rosetta.yaml` 都查键名：写了不认识的键就报错，带行号。例：`rules/a.yaml:4 不认识的键 "dO"`。
3. 报错一律写成“文件:行 规则名 原因”，文件相对配置目录。行号指到出错的那一项：操作、`stage`、`when`、样例；找不到更细的位置时指规则开头。
4. **一次报出全部错误。**一条规则出错不停，接着编后面的；样例也全部跑完再报。几处错用换行隔开。例：拼错的阶段名和拼错的操作名在同一次 `rules check` 里都报出来。
5. **加载时查挑块写法。**块操作的每个挑块写法都对照分类规则查。没有分类规则，或者分类规则产生不了这个名字（只粗查最后一级，`blocks.Classifier.Covers`），就报错。例：`rules/10-inbound.yaml:6 cc.strip-429-triggers 第 1 个操作：挑块 system/**/dual_use 挑不中任何块`。

### 4.8 cmd/rosetta：规则工具

```
rosetta rules check <配置目录>
rosetta rules test <配置目录> <样本.json|.http|.sse> [--facts k=v,k2=v2] [--stages a,b] [--response 回复样本]
```

1. `check` 编译配置、跑全部内嵌样例，打印每个阶段的规则、样例个数、分类规则可能产生的块名。失败返回 1。
2. `test` 用样本走一遍阶段。请求样本跑 `on: request` 的阶段，回复样本跑 `on: response` 的阶段，流事件逐条跑。`--stages` 只跑选中的阶段。
3. `--facts` 的值按 YAML 标量解：`n=3` 是数字，`b=true` 是布尔，其余是字符串。
4. 输出 4 部分：
   - 块树：改写前的样子。
   - 命中的规则：每条规则的每处改动；挑空了的标“挑空了”；出错的规则写原因。
   - 改写前后差异：按结构比，一行一处。例：`~ header.Originator  client_a → client_b`、`- metadata  {...}`。字符串只打改动的那段，用 `⟦⟧` 标出，前后带 20 个字。
     数组按元素做最短编辑：前面插一个元素只打一行 `+`，不会把后面的元素都当成改了。
     只去掉或只加的一段文字，能挪动时对齐到行首。例：去掉一整行时，打成“去掉了这一行”，不打成“从上一行的句号到这一行”。
   - 最终发出的字节：请求行和头按行比；体切成词（JSON 的标点、字符串、数字）做最短编辑，每处改动打一行，带字节位置。没改就写“字节完全相同”。
5. 令牌类的头一律打成 `***`。令牌换了也能看出这一行改了（按原值比，按打码后的值打印）。
6. **字节数的两种口径。**命中记录和改写前后差异按解码后的文字算；最终发出的字节按 JSON 写法算（`\n` 算 2 个字节）。所以同一处改动可能差几个字节，例如“删了 227 字节”和“共 228 字节，JSON 写法”。输出最后有一行注明。
7. `.http` 样本里的头名保留原写法（例如 `x-stainless-retry-count` 不改成 `X-Stainless-Retry-Count`），样例内联的 `header` 也一样。

## 五、路径语法

**先说结论：**一个字符串，前面几个保留字指 HTTP 部分，其余都是 JSON 路径。

### 5.1 HTTP 部分

| 写法 | 指什么 | 例子 |
|---|---|---|
| `method` | 请求方法 | `POST` |
| `url` | 完整 URL | `https://api.example.com/v1/messages?beta=true` |
| `url.scheme`、`url.host`、`url.path`、`url.rawquery` | URL 的一部分 | `url.path` 是 `/v1/messages` |
| `url.query.名` | 一个查询参数 | `url.query.beta` |
| `header.名` | 一个头；名字不分大小写；名字里可以有 `-` | `header.Originator`、`header.x-api-key` |
| `status` | 回复状态码 | `200` |
| `event.name` | 当前流事件名 | `message_start` |

### 5.2 落在哪份报文上

| 前缀 | 意思 |
|---|---|
| 不写 | “当前报文”：有事件用事件，否则有回复用回复，否则用请求 |
| `req.` | 请求，例如回复阶段读 `req.header.Originator` |
| `resp.` | 回复，例如 `resp.header.Content-Type` |
| `event.` | 当前事件，例如 `event.data.message.model`；不写前缀时 `message.model` 也指它 |

事件没有头。所以 `header.名` 不写前缀时：有回复用回复头，否则用请求头。`method`、`url` 总是指请求，`status` 总是指回复。

### 5.3 JSON 部分

| 写法 | 意思 | 例子 |
|---|---|---|
| `a.b` | 对象的键；有重复键时读最后一个（见 4.2 第 7 条） | `metadata.user_id` |
| `["a.b"]`、`['a.b']` | 键里有点、空格、括号时用；双引号按 JSON 转义，单引号只认 `\'` 和 `\\` | `["anthropic-beta"]` |
| `[3]`、`[-1]` | 数组下标，从 0 数；负数从末尾数；只对数组 | `messages[-1]` 是最后一条 |
| `[*]` 或 `.*` | 数组全部元素，或对象全部值 | `messages[*].role` |
| `[?条件]` | 数组里满足条件的元素；只对数组 | `content[?type=="text"]` |
| `#N` | 跟在 `[*]`、`.*`、`[?条件]` 后面：这一段挑中的元素里只取第 N 个，从 0 数，负数从末尾数 | `messages[?role=="user"]#0` 是第一条 user 消息，`#-1` 是最后一条 |
| `$` | 明确表示从 JSON 根开始 | `$.header` 是 JSON 里名叫 `header` 的键，不是请求头 |
| `@` | `each` 里当前元素 | `@.content` |

裸键（不带引号的键）遇到这些字符就结束：`. [ ] = ! ~ ? < > " '`、空格、制表符。其余字符都能写，包括 `-` 和中文。例子：`中文键.值`、`x-api-key`。

`$`、`@` 后面紧跟裸键字符时，整个是一个键名，不是前缀。例子：`$ref`（JSON Schema 的键）、`@type`。`$`、`@` 单独写，或后面是 `.`、`[` 时，才是“根”和“each 当前元素”。

`#N` 和 `[N]` 不一样：`[0]` 作用在挑中的每个元素上，`#0` 作用在“挑中的这一组”上。例子：`messages[?role=="user"][0]` 是“每条 user 消息的第 0 个元素”（消息是对象，挑空）；`messages[?role=="user"]#0` 是“第一条 user 消息”。

过滤条件只有 4 种：

| 写法 | 意思 | 相对路径不存在时 |
|---|---|---|
| `[?a.b=="值"]` | 相对路径的值等于这个字面量 | 假 |
| `[?a!="值"]` | 不等于 | 真 |
| `[?a=~"正则"]` | 字符串匹配 RE2 正则 | 假 |
| `[?a]` | 相对路径存在且不是 `null` | 假 |

过滤条件的细节：

1. 相对路径只能有键和下标，例如 `[?content[0].type=="text"]`。不能用通配，不能嵌套过滤。
2. 相对路径可以写 `@.` 开头，也可以不写。`[?@=="x"]` 比较元素本身，例子：`tags[?@=="x"]`。
3. 字面量：带引号的字符串、数字、`true`、`false`、`null`；别的裸词当字符串。所以 `[?name==Bash]` 等于 `[?name=="Bash"]`。
4. 比较按值：数字比数值（`2` 等于 `2.0`），数字和字符串不相等（`2` 不等于 `"2"`）。

完整例子：`messages[*].content[?type=="text"].text` 挑出每条消息里每个文字块的文字。

注意：同一个字段可能有几种样子，声明式规则只按一种写。例子：Anthropic 格式的 `content` 可以是字符串，也可以是内容块数组。`json.insert: {path: 'messages[?role=="user"]#0.content', …}` 遇到字符串会报“不是数组”，整条规则不生效。要兼顾两种样子，在 JS 脚本里判断类型再改。

保留字：第一段是 `method`、`url`、`header`、`status`、`event`、`req`、`resp`，而且后面是 `.` 或结尾时，按 5.1、5.2 解释。后面是别的（例如 `event[0]`）时是普通的 JSON 键。JSON 里真有这些键又要接 `.`，用 `$.` 开头。`req.`、`resp.` 后面也能接 `$`，例如 `resp.$.status`。

## 六、规则 YAML

### 6.1 配置目录

```
config/
  rosetta.yaml        # 阶段表和全局选项；可以没有
  classify/*.yaml     # 分类规则
  rules/*.yaml        # 规则
  scripts/*.js        # 脚本
```

`rosetta.yaml`：

```yaml
script_ms: 50           # 脚本默认超时（毫秒，CPU 时间）；也是顶层代码的超时
rules: [rules/*.yaml]   # 规则文件的通配，默认就是这个；可以写几条，结果合并去重
classify: [classify/*.yaml]
# stages: 不写就用内置 7 个（chain.DefaultStages，只在代码里定义一处；rules check 会打印出来）
```

规则的 `stage` 不在阶段表里，加载失败。阶段名可以另加，例如 `audit`；另加时 `stages` 要写全（写了就整张替换内置的）。不另加阶段就别写 `stages`，免得和代码里的阶段表不一致。

### 6.2 规则

```yaml
rules:
  - name: codex.originator              # 唯一名字
    stage: outbound                     # 阶段名
    when: 'facts.upstream == "codex"'   # 不写就总执行
    do:                                 # 操作列表，按顺序做
      - header.set: {Originator: codex_cli_rs}
      - json.del: [metadata]
    tests:                              # 内嵌样例；加载时跑，不过就整个配置不生效
      - name: 改头并删字段
        facts: {upstream: codex}
        input:
          request:
            method: POST
            url: https://example.com/v1/responses
            header: {Originator: claude-cli}
            body: {model: m1, metadata: {a: 1}, input: []}
        hit: true
        expect:
          - {path: header.Originator, equals: codex_cli_rs}
          - {path: metadata, absent: true}
      - name: 别的上游不动
        facts: {upstream: other}
        input: {file: samples/req-min.json}
        hit: false
```

规则的约定：

1. 同一阶段内，规则按书写顺序执行。规则文件按路径排序后依次读；几条通配挑中同一个文件只读一次。
2. 一条规则的几个操作要么全做，要么全不做。做法：先复制 Flow（O(1)），在副本上做，成功才换回。
3. 出错的规则跳过，记进 `Result.Errors`，发 `RuleError` 通知，接着跑下一条。
4. 阶段是 `mode: first` 时，第一条命中且成功的规则做完就停。
5. `tests` 跑的是整条链（这条规则所在阶段的全部规则），不是只跑这一条；`hit` 查这条规则命不命中。
6. 样例的 `input` 可以写 `request`、`response`、`event` 的任意组合，也可以写 `file`（扩展名 `.json`、`.http`、`.sse`）。`file` 相对配置目录，和 `script` 的 `file` 一样。例：`samples/cc-request.http`。
7. `expect` 的每项是 `{path, 检查}`。检查有 4 种：`equals`、`absent: true`、`contains`、`not_contains`。路径挑中几个值，每个都要满足。`equals` 按值比；实际值是字符串、期望是数字或布尔时按文字比（头的值都是字符串，`equals: 7` 能配 `"7"`）。
8. 样例里链上任何一条规则出错，样例都算不过。
9. 样例的 `input` 有几条流事件时（`.sse` 样本），整条链逐条事件跑：`hit` 是任何一条命中就算；`equals`、`contains` 至少一条满足；`absent`、`not_contains` 每条都满足。
10. 内联报文的默认值：方法 `POST`，URL `http://localhost/`，状态码 200。`body`、`data` 写 YAML 结构时转成 JSON，写字符串时原样当报文体。

### 6.3 分类规则

**先说结论：**分类规则只有两种。顶层规则把一个 JSON 字符串整个认成一块；子块规则在已有的块里面切。完整的例子在 `examples/acceptance/classify/claude-code.yaml`，它的测试在 `examples/acceptance/classify_test.go`（厂商名只出现在 `examples/`）。

```yaml
classify:
  # 顶层块：按路径挑字符串节点，按正则认，起完整块名
  - name: cc.main
    when: 'facts.client == "claude-code"'  # 可选
    path: 'system[*].text'               # 内核路径，挑中的每个字符串是候选；挑中的不是字符串就跳过
    match: '(?m)^# Harness[ \t]*$'       # RE2；先去掉开头空白再匹配；不写就全要
    block: system/claude-code/main

  # 子块：在已有块里面切
  - name: cc.main.sections
    within: [system/claude-code/main]
    split: {by: heading, level: 1}
    preamble: intro                      # 第一个标题前的文字叫 intro；不写就不成块
    children: {"Harness": harness}       # 标题文字 → 相对名字
    other_children: section              # 没列出的标题都叫 section；不写就不成块

  - name: cc.dual-use
    within: [system/claude-code/**]
    split: {by: extract, pattern: ' ?Dual-use security tools \(C2 frameworks[^.\n]*\.'}
    child: dual-use
    tests:
      - input: "for malicious purposes. Dual-use security tools (C2 frameworks, x) require y.\n"
        expect_blocks: [dual-use]
```

切法 5 种：

| 切法 | 一块是什么 | `pattern` |
|---|---|---|
| `heading` | 从标题行行首到下一个同级或更高级标题的行首。`level` 定几级，默认 1。更高级的标题只用来收尾。` ``` ` 代码块里的行不算标题 | 不用 |
| `line` | 一行，含行尾换行。空白行不成块 | 可选：只要匹配的行 |
| `sentence` | 一句：从第一个非空白字开始，到 `. ! ?`（后面是空白或结尾）或 `。！？` 为止，再带上后面的空格、制表符。换行也断句 | 可选：只要匹配的句 |
| `paragraph` | 一段：几行连续的非空白行，含最后一行的换行。空白行不进块 | 可选：只要匹配的段 |
| `extract` | 正则匹配到的整段文字。空匹配不算 | 必填 |

`pattern` 拿去掉首尾空白的片段去配（`extract` 除外，它直接在块里找）。所以 `line` 的 `^- ` 能配 `" - item"` 这行。

起名的约定：

1. **按书写顺序执行。**一个字符串节点被顶层规则命名后，后面的顶层规则不再给它改名。所以“兜底”规则（不写 `match`）写在最后。
2. **区间相同不重名。**子块规则切出的一段，和已有的块区间完全相同时跳过。所以先写要单独起名的（`pasted-content`），再写起通用名的（`item`）。
3. **挂在最深的块下面。**切出的一段挂到包住它的最深的块下面，名字是那个块的名字加相对名字。例子：`within: [system/claude-code/**]` 切出的 `dual-use` 落在 `main/intro` 里，名字是 `system/claude-code/main/intro/dual-use`。
   后切的段包住或部分盖住先切的块时，两者是兄弟，区间重叠，先切的块不改名（改名会让规则里的挑块写法失效）。钉住按区间查（4.4 编辑约定第 1 条），所以钉住先切的块后，去掉包住它的段会被跳过。
4. **同名的块允许有几个**，挑块时都挑中。不自动加编号。理由：编号随内容变，规则不稳。
5. `block` 写完整块名，只给顶层规则用。子块用 `child`（全部同名），或者 `heading` 专用的 `children`、`other_children`、`preamble`。名字每级非空，不含通配字符。
6. 正则必须能被 RE2 编译。
7. 顶层写法（`path`/`match`/`block`）和子块写法（`within`/`split`）不能混用。

内嵌样例（`tests`）：加载时跑，不过就整个配置不生效。

- 子块规则：把 `input` 当成一个父块的文字，只跑这一条规则。`expect_blocks` 按出现顺序写相对名字。
- 顶层规则：只看 `match` 认不认 `input`。认就写 `[block 的全名]`，不认就写 `[]`。
- 样例不求 `when`。

## 七、阶段的执行顺序

**先说结论：**内核不排阶段的先后，宿主按自己的流程调 `Run(阶段名, …)`。下面是 rosetta 网关用的顺序，写在这里是为了只有一处写明。

| # | 阶段 | 作用在 | 跑几次 | 起点 |
|---|---|---|---|---|
| 1 | `inbound` | 客户端原始请求 | 每个请求 1 次 | 客户端原件的副本 |
| 2 | `request` | 请求（以后是中间格式生成前的请求） | 每个请求 1 次 | `inbound` 的结果 |
| 3 | `upstream` | 请求，选号后 | 每次尝试 1 次 | `request` 结果的副本 |
| 4 | `outbound` | 真正发出的请求 | 每次尝试 1 次 | `upstream` 的结果 |
| 5 | `response_raw` | 上游原始回复，逐条事件 | 每条上游事件 1 次 | 上游原文 |
| 6 | `client_out` | 写给客户端的回复，逐条事件 | 每条写出事件 1 次 | 编码后的事件 |
| 7 | `error` | 失败的回复（`mode: first`） | 每次失败 1 次 | `response_raw` 改过的回复 |

规矩（照学第 1、3 条）：

1. **每次尝试从原始文档重新跑。**第 3、4 阶段每次都从第 2 阶段结果的 `Clone()` 开始。不在上一次尝试改过的文档上接着改。
2. **原件不改。**客户端原件留着，给 `rules test` 对比和抓样本用。
3. 某个阶段没有规则，`Has` 返回假，宿主整段跳过。
4. 一个阶段内：规则按书写顺序；规则内操作按书写顺序；`each` 按元素顺序；`if` 先求条件。

## 八、热加载

1. `Loader` 用 fsnotify 监听目录，不监听单个文件：配置目录、它下面的 `classify/`、`rules/`、`scripts/`，以及快照读过的文件（例如样例引用的样本）所在的目录。理由：编辑器常用“写临时文件再改名”保存，监听文件会丢。防抖 200 毫秒（`Options.Debounce`）。另每 10 秒轮询一次兜底（`Options.Poll`；负数不轮询）。每次加载后补上新出现的目录。
2. 读全部文件，算 sha256。文件 = `rosetta.yaml` + 分类规则 + 规则 + `scripts/*.js` + 上一份快照读过的文件。和当前快照相同就跳过，不算一次尝试。和上次失败的内容相同也跳过，返回上次的错（轮询不会反复编译坏配置）。通配写错、列不出文件时，用错误文字算哈希，同样不反复编译。
3. 编译：解析 YAML → 编分类规则 → 跑分类规则的 tests → 编规则（条件、操作、脚本）→ 查阶段名 → 跑规则的 tests。
4. **任何一步失败，整个新配置不生效。**旧快照继续用。`Status().LastError` 写“文件:行 规则名 原因”（几处错用换行隔开），发 `Reloaded` 通知。
5. 全部通过，用 `atomic.Pointer` 换上新快照，`Version` 加 1，清空 `LastError`。
6. **改坏以后又改回了和当前快照一样的内容**（哈希等于当前快照的）：不重编、不换快照，清空 `LastError`，发一次 `Reloaded` 通知，`Status.Recovered` 为真（宿主第二轮审查加的，测试 `TestLoaderRecoversToCurrent`）。以前这种情况什么也不做，`LastError` 一直留着旧错，用户会以为配置还是坏的。
7. 宿主在每个请求开头取一次 `Current()`，整个请求都用这一份。换快照时，正在跑的请求继续用旧的，不受影响。
8. 同一时间只有一次加载（互斥锁）。
9. 脚本按内容和超时缓存：没改的脚本不重编，改了的重编；`script_ms` 改了也重编（顶层代码按新的超时跑）。
10. 改文件到新快照生效要多久：防抖时间加编译时间。默认防抖 200 毫秒，所以至少 200 毫秒。验收测试把防抖设成 20 毫秒，测到 40 到 70 毫秒。

## 九、性能预算

验收标准：1 MB 请求、7 个阶段、20 条规则（含分块），`go test -bench` 实测总耗时不超过 5 毫秒。

预算分配（推断，没测，实现时按实测改）：

| 部分 | 预算 | 做法 |
|---|---|---|
| 解析 1 MB JSON | 1.5 毫秒 | 只扫一遍校验；子节点用到才建 |
| 序列化 | 0.5 毫秒 | 没改的子树直接复制原始字节 |
| 分块 | 1 毫秒 | 每次 `Run` 最多一次；编辑后平移区间，不重切 |
| 20 条规则的条件 | 0.1 毫秒 | 环境每次 `Run` 只建一次 |
| 20 条规则的操作 | 1.5 毫秒 | 结构共享，只复制改动的那条路径 |
| 余量 | 0.4 毫秒 | |

JS 插件单次调用的耗时单独测、单独报，不算在 5 毫秒里。

实测（Foundation 步，2026-11-19 北京时间，`go test -bench -cpu 1 -count 6` 取最好的一次）：

注意：测的时候本机负载很高（16 核，平均负载 31），数字有噪声。同一轮里 encoding/json 只校验 1 MB 要 3.1 毫秒，空闲时测过 3.5 毫秒左右。

| 测什么 | 耗时 | 说明 |
|---|---|---|
| 解析 1 MB（合成样本） | 0.69 毫秒 | 1520 MB/s；样本每 20 字节左右一个转义，偏难。encoding/json 只校验要 3.1 毫秒 |
| 解析 + 改两处 + 序列化 1 MB | 1.66 毫秒 | 改最后一条消息的文字、删 `metadata` |
| 没改动的序列化 1 MB | 0.06 毫秒 | 直接复制原始字节 |
| 解析 + 展开全部节点 + 读全部字符串 1 MB | 7.3 毫秒 | 最坏情况，正常规则不会碰全部节点 |
| `Flow.Clone`（1 MB 体、6 个头） | 1.3 微秒 | 和体的大小无关，只复制头 |
| 60 个抓包解析 + 序列化 | 3.2 毫秒合计 | 共 4.2 MB |
| 最大抓包（94 KB）上展开带过滤的路径、改写全部挑中的文字、序列化 | 49 微秒 | |
| 编译一条路径 | 1.3 微秒 | 加载配置时做，不在请求路径上 |

实测（Ops 步，2026-11-19 北京时间，`go test -bench -cpu 1 -count 6` 取最好的一次）：

注意：本机负载仍然很高（平均负载 16 到 40），数字有噪声。操作和 JS 的数字含一次 `Flow.Clone`（约 1 微秒）。

| 测什么 | 耗时 | 说明 |
|---|---|---|
| 条件只读 `facts` | 0.77 微秒 | 两个比较；环境复用 |
| 条件 `get("model") startsWith …` | 0.75 微秒 | 按路径读体 |
| 条件读请求头（`matches`） | 1.0 微秒 | 视图已建；第一次读要建视图，连建环境共 2.4 微秒 |
| 5 个操作（set、del、带过滤的 replace、header.set、each+if）作用在小请求上 | 34 微秒 | 含复制；同一时段 CPU 采样约一半时间在等核 |
| JS 空脚本 | 1.9 微秒 | 池子里取运行时、定时器、调用 |
| JS 读改一个头 | 3.1 微秒 | |
| JS `shout.js`（按路径读、改成大写、写回、设头、记日志），小请求 | 8.0 微秒 | |
| 同上，1 MB 请求 | 18.7 微秒 | 只碰第一条消息 |
| JS 读 `flow.request.body.model`，1 MB 请求 | 4.8 微秒 | 懒视图只转根这一层。改成懒视图前用 `JSON.parse` 整个转换要 80 到 170 毫秒，会超时 |
| JS 改 1 MB 请求最后一条消息的文字（经 `body`） | 78 微秒 | 重建两层：根和 messages 数组（约 900 项） |

实测（Chain 步，2026-11-19 23:33 北京时间，`go test -bench Pipeline -cpu 1 -count 5`，本机平均负载约 4 到 6）：

基准在 `internal/chain/bench_test.go`。一次 = 解析 1 MB 请求 → 跑 4 个请求阶段 → 序列化发出的请求 → 对一个小回复跑 3 个回复阶段。20 条规则：6 条块操作（分块规则 7 条）、`json.*`、`header.*`、`url.set`、`method.set`、带条件的规则。

| 测什么 | 耗时（最好 / 中位） | 说明 |
|---|---|---|
| 1 MB、7 个阶段、20 条规则 | 2.72 / 2.84 毫秒 | 验收线 5 毫秒以内 |
| 同上，再加 1 条 JS 规则（按路径读写第一条消息、设头） | 2.75 / 3.24 毫秒 | |
| 同上，但删 `cache_control` 写成 `each` + `if`（1024 条消息，改一半） | 7.8 / 7.9 毫秒 | 超线。每改一个元素复制一次整个数组。大数组用过滤路径，见 4.5 第 8 条 |

为了达到上面的数，这一步改了两处：

1. `doc.Body.Bytes` 预先按估计的大小分配（`Node.sizeHint`，只走改过的路径）。1 MB 的体不再反复扩容：总耗时从 4.3 毫秒降到 2.7 毫秒。
2. `each` 只转换条件里读到的 `it.键`（`expr.ItUse`）。原来每个元素整个转成 Go 值，1 MB 里的长文字全要解码：`each` 那一版从 13.6 毫秒降到 7.8 毫秒。

JS 单次调用（同一时段，`internal/plugin/js`，`-cpu 1 -count 3` 取最好的一次）：空脚本 1.2 微秒；改一个头 2.3 微秒；`shout.js` 5.9 微秒；1 MB 请求里按路径读写 14 微秒；读 `body` 的一个字段 2.1 微秒；经 `body` 改最后一条消息 26 微秒。

## 十、验收

**先说结论：**验收 1 到 5 实测都过了。性能线（5 毫秒）测的是 `internal/chain` 里 20 条合成规则那一版。验收配置本身（含 JS 统计 1 MB 里全部消息）超线，按第九节“JS 不算在 5 毫秒里”不算进验收线，单独列在下面。

验收配置在 `examples/acceptance/`（只有 YAML 和 JS），测试也在那里。私有样本在 `testdata/private/accept/`，不提交，来历写在那里的 `README.txt`。

| 验收 | 怎么验 | 测试 |
|---|---|---|
| 1a 删两句触发句 | 分类规则切出 `dual-use`、`pasted-content` 两块，`block.delete` 按块名删。真实请求（各有一句）、合成样本（两句都有）删完和“原始字节删掉这几句”逐字节相同 | `TestA1StripTriggers*` |
| 1b 改 Originator、删 metadata | `outbound` 阶段，`facts.upstream == "codex"` 时 | `TestA1Outbound` |
| 1c 改流里的模型名 | `client_out` 阶段，只改 `message_start` 的 `message.model`；其余 6 条事件字节不变 | `TestA1ClientOutModel` |
| 1 脚本插件 | `scripts/msg-stats.js` 数各角色条数、用户文字字数，写进 `X-Rosetta-Stats`。60 个抓包上和 Go 独立算的一致 | `TestA1Script` |
| 1、2 热加载 | Watch 下改 JS 生效；JS 语法错、YAML 语法错、内嵌样例不过都保留旧快照并报原因；改好后换上；全程 8 个 goroutine 跑完整 7 个阶段 | `TestA2HotReloadUnderLoad` |
| 3 往返 | 空配置，60 个抓包走 7 个阶段，字节完全相同 | `TestA3RoundTripCaptures` |
| 4 性能 | 见下 | `BenchmarkA4*`、`internal/chain` 的 `BenchmarkPipeline1MB` |

热加载的耗时：测试把防抖设成 20 毫秒，改 JS 到新快照生效测到 40 到 70 毫秒。线上默认防抖 200 毫秒，所以实际要等 200 毫秒以上。

**机器负载高时的热加载测试。**第一轮审查发现：平均负载 23 到 42 时，`TestA2HotReloadUnderLoad` 14 次里 9 次失败，原因全是 JS 按墙钟超时（脚本平时 15 微秒）。改成按 CPU 时间算（4.6 第 5 条）后复测：另开 24 个死循环把负载压到约 40，改前的代码 4 次全失败（不一致 1 到 9 个），改后 4 次全过（不一致 0 个）。测试失败时会打出版本、头和出错的规则。

性能。测量条件：2026-11-20 00:29 到 00:33（北京时间），`go test -bench -cpu 1 -count 5`，本机 16 核，平均负载 13 到 28（别的任务在跑）。负载高，墙钟数字噪声大，同一个基准两次能差 3 倍。所以每项写范围，并另报分配次数（不受负载影响）。

| 测什么 | 耗时（范围） | 每次分配 | 说明 |
|---|---|---|---|
| **验收线**：1 MB、7 个阶段、20 条合成规则（含 6 条块操作），含解析和序列化（`internal/chain` 的 `BenchmarkPipeline1MB`） | 3.1 到 14.6 毫秒 | 2.4 MB，26887 次 | 负载 4 到 9 时测过 2.67 到 2.85 毫秒。负载约 12 时和改前的代码交替跑：改前 3.37 到 11.7 毫秒，改后 3.13 到 8.6 毫秒，没有变慢 |
| 验收配置、1 MB、7 个阶段，**不含** JS 规则 | 4.2 到 5.3 毫秒 | 3.9 MB，22551 次 | 负载 6 到 9 时测过 2.93 到 3.02 毫秒 |
| 验收配置、1 MB、7 个阶段，**含** JS 统计全部消息 | 9.7 到 10.5 毫秒 | 5.7 MB，53632 次 | **超线**。JS 读遍约 1000 条消息要 2.4 到 4.6 毫秒，见“没解决的”第 1 条 |
| 60 个真实抓包逐个走验收配置（平均 71 KB） | 每个 0.53 到 0.62 毫秒 | 257 KB，1266 次 | |
| JS 单次调用：空脚本 / 改一个头 / `shout.js` | 2.0 到 3.0 / 3.4 / 7.8 到 8.1 微秒 | | `internal/plugin/js` 的 `BenchmarkScript`，`-count 3` |
| JS `msg-stats.js`（含一次 Flow 复制）：合成小样本 / 最大抓包 94 KB / 1 MB（约 1000 条消息） | 20 到 27 微秒 / 16 到 17 微秒 / 2.4 到 4.6 毫秒 | | |
| JS 现建一个运行时（池子空了时） | 49 到 67 微秒 | 48 KB，751 次 | `BenchmarkColdStart`；常驻 1 个以后，正常不会走到这里 |

两个验收配置的基准用同一个函数（`benchPipeline`）：解析、请求 4 个阶段、序列化请求、每条流事件跑 3 个回复阶段并序列化。所以两行可以直接比，差值就是 JS 规则的代价。

分配次数的回归检查：`internal/chain` 的 `TestPipelineAllocs` 用 `testing.AllocsPerRun` 量 20 条规则那一版，上限 32000 次（实测 26887 次，留约 20% 余量）。它跟着 `go test` 一起跑，不受负载影响。

验收步为性能改了两处（推断：只影响速度；全部测试通过）：

1. 分类规则的 `match` 是 `^字面量` 开头时（例如 `^<system-reminder>`），先用 `Node.StrHead` 只解码开头比字面量，不像就跳过，不解码整段。验收配置不含 JS 从 3.4 毫秒降到 2.9 毫秒（负载 6 到 9 时）。
2. JS 懒视图的对象在 8 个键以内不建 map，顺序找。1 MB 统计脚本的内存分配从 1.25 MB 降到 0.8 MB。

没解决、如实记下的：

1. **JS 读遍 1 MB 要 2 到 5 毫秒。**每条消息要建 3 个懒视图，还要把全部文字转成 JS 字符串。这是“脚本真的读了全部内容”的代价，按第九节不算在 5 毫秒里。要快就别在脚本里遍历大数组，或者用声明式规则。
2. **大数组上的 `each`** 仍是 9 毫秒以上（1024 条消息改一半），原因见 Chain 步。写法上用带过滤条件的路径。
3. **改过的那一层用紧凑写法。**原文带空格（例如 Python `json.dumps` 默认写法）时，改过的那几层会丢空格；没改的子树字节不变。根前后的空白（例如结尾的换行）也会丢。Claude Code 发的请求本来就是紧凑写法，不受影响。
4. 60 个抓包里没有带两句触发句的（2.1.326、2.1.327 两个版本都没有）。所以 1a 用了 3 个另外的样本：两个真实请求各有一句，一个合成的两句都有。
5. **负载高时没法核对墙钟数字。**本轮负载 17 到 28 时，验收线那一项 5 次里 4 次超过 5 毫秒（4.98 到 14.6 毫秒）。负载约 12 时和改前的代码交替跑，改前改后都有超线的，两者差不多。负载 4 到 9 时测的数都在线内（2.67 到 2.85 毫秒）。要拿到干净的数，得在空闲机器上重测。

## 十一、后面各步的约定

1. **代码名英文，注释和文档中文**，按项目的写作规范（AGENTS.md，不在仓库里）写：短句、先结论、术语给大白话。
2. **内核包里不出现厂商名**（Claude、Codex、Gemini、Anthropic、OpenAI），注释也不出现。厂商相关的只在配置、样本、docs 里。检查：`grep -rniE "claude|codex|gemini|anthropic|openai" internal cmd` 应该没有输出。宿主包放在仓库根下（`codec/`、`executor/` 等），不放 `internal/`，见 host.md 第三节。
3. **私有样本只放 `testdata/private/`**，它在 `.gitignore` 里。提交的样本自己合成，或从抓包截结构、换掉文字。
4. **不打印令牌。**`authorization`、`x-api-key`、`cookie`、`proxy-authorization`、名字含 `token` 或 `secret` 的头，一律显示 `***`。
5. **每个包有表驱动测试**；`doc` 有 60 个抓包的往返测试（文件不存在时跳过）。
6. **每次提交前跑 `scripts/check.sh`，全过才提交。**它跑 5 项：`gofmt -l` 没有输出、`go vet ./...`、`golangci-lint run ./...`（本机 `~/go/bin/golangci-lint` v1.64.8，配置在 `.golangci.yml`）、`go test -race ./...`、不带 `-race` 的分配次数闸门 `go test -count=1 -run 'Allocs$' ./...`（宿主第 3 步加，见 host.md 17.8）。任何一项失败返回非 0。
   - 提交前钩子：`.githooks/pre-commit` 调 `check.sh`。新克隆的仓库要装一次：`git config core.hooksPath .githooks`。
   - lint 开的检查：errcheck、govet、staticcheck、gosimple、unused、ineffassign、revive、gocritic、gocyclo（阈值 15）、funlen（80 行 / 50 句）、misspell、gofmt、goimports、nolintlint。测试文件也查。
   - 不加 `//nolint`。实在要加，必须写明是哪个检查、为什么（nolintlint 会查）。
7. **小步提交**，提交信息中文，结尾一行 `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`。不加远端，不推送。
8. **依赖**：只用下面 4 个，加新依赖要在本文写理由。

| 依赖 | 版本 | 用来做什么 |
|---|---|---|
| github.com/expr-lang/expr | v1.17.8 | `when` 条件 |
| github.com/dop251/goja | 2026-11-03 的提交 `f5d1d00` | JS 插件。故意没用最新：最新提交是 11-18 的，不到两周 |
| github.com/fsnotify/fsnotify | v1.10.1 | 文件监听 |
| go.yaml.in/yaml/v3 | v3.0.6 | YAML。原来的 `gopkg.in/yaml.v3` 已归档不维护；这是 YAML 组织接手的版本，接口相同，能拿到行号（报错写“文件:行”） |
