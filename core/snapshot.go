package core

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"
)

// Snapshot 是业务包拼好、交给核心的一整份配置（设计稿 5.5）。Apply 收下以后不再改。
type Snapshot struct {
	Version uint64
	// Taken 是业务包读拼快照的输入（摘除记录等）的时刻。核心换上这份快照时，只清掉这以前的本地摘除。零值清掉全部。
	Taken time.Time
	// Entries 是入口：客户端从哪个地址进来、交给哪个客户端转换器。和 Nodes 对称：节点是“上游转换器 + 选项”，入口是“客户端转换器 + 选项”。
	Entries []Entry
	Routes  []Route
	Pools   []Pool
	Nodes   []Node
}

// Entry 是一个入口。业务里来自客户端插件的设置（paths）：一个地址一个入口。
type Entry struct {
	Path   string // http.ServeMux 的写法，例："POST /v1/responses"；同一份快照里不许重复
	Client string // 客户端转换器的实现名，例："codex_cli"
	Opts   any    // 合好、校验过的选项；不可变。转换器从 Req.Opts 读，业务包的 Callers 从 Entry 读（例：从哪个头读密钥）
}

// Endpoint 是节点的地址和连接方式。
type Endpoint struct {
	BaseURL   string // 例："https://chatgpt.com/backend-api/codex"；OutRequest.Path 接在后面
	HTTP1Only bool   // 只走 HTTP/1.1，TLS 握手也只声明 http/1.1（不带档案的请求；带档案时照档案）
	// Proxy 是这个节点连上游走的代理（例 socks5://127.0.0.1:1080、http://127.0.0.1:8080）；空表示照 Config.Client 给的
	// （没给 Config.Client 时照环境变量）。带档案的请求也走它（档案只管 TLS 握手）。
	Proxy string
}

// Node 是一个上游目标。业务里一个账号对应一个节点。
type Node struct {
	ID           string
	Gen          uint64 // 节点世代；同一编号删了又建就加 1
	Pool         string
	Endpoint     Endpoint
	Converter    string    // 上游转换器的实现名，例："codex"
	Opts         any       // 三层合好、校验过的选项；不可变
	Weight       uint32    // 0 表示不参加挑选
	Attrs        Attrs     // 非秘密，转换器能看
	EjectedUntil time.Time // 业务记的摘除（整个节点），和核心本地的取较晚的
	// Ejections 是业务记的按路由键（模型）的摘除；key 匹配当前请求的路由键时只挡这个键，别的模型照常挑。
	Ejections []Ejection
	// NoCooldown 为真时这个节点的冷却开关关着：失败照样换号/重试，但不记冷却、不本地摘除。
	NoCooldown bool
	// Keys 是这个节点接哪些路由键（不透明的键，业务里是模型名）；nil 表示都接。Except 里匹配的不接（盖过 Keys）。
	// 例：Keys [{Glob: "gpt-*"}]、Except [{Exact: "gpt-5-mini"}] 接 gpt-5.5，不接 gpt-5-mini。
	Keys   []KeyMatch
	Except []KeyMatch
	// Group 是粘性挑选（加权最高随机权重散列）时代替池名的散列输入；空时用池名。业务里是号的转换器名（例 codex）：
	// 号挪进同一个池以后，同一个会话还落在原来的号上（以前一个上游一个池，池名就是上游名）；
	// 转换器名是内部名，插件改显示用的名字（11-26 codex → openai）不挪会话。
	Group string
	// Tier 是挑选的层：同一个请求能用的节点里，只在 Tier 最小的那些里挑（层内轮流或按粘性键）；这一层都排除、
	// 摘除了才用下一层。默认 0。
	Tier int
}

// Accepts 报告节点接不接路由键 key（见 Keys、Except）。
func (n *Node) Accepts(key string) bool { return n.AcceptsFor(key, "") }

// AcceptsFor 同 Accepts，并且只认适用于这个客户端（Caller.Harness）的键：KeyMatch.Harness 非空时只给那个客户端用
// （例：Antigravity 的 agy 网关 base 模型名只给 harness=agy 的请求）。
func (n *Node) AcceptsFor(key, harness string) bool {
	for _, k := range n.Except {
		if k.matchHarness(key, harness) {
			return false
		}
	}
	if n.Keys == nil {
		return true
	}
	for _, k := range n.Keys {
		if k.matchHarness(key, harness) {
			return true
		}
	}
	return false
}

// has 报告节点的 Attrs 含不含 need 的每一对键值。
func (n *Node) has(need Attrs) bool {
	for k, v := range need {
		if n.Attrs[k] != v {
			return false
		}
	}
	return true
}

// serves 报告节点在路由 r 下能不能接路由键 key：参加挑选、接这个键、有路由要的属性。
func (n *Node) serves(r *Route, key, harness string) bool {
	return n.Weight > 0 && n.has(r.Need) && n.AcceptsFor(key, harness)
}

// Ejection 是一条按路由键的摘除：key 匹配当前请求的路由键时，这个节点到这个时刻都不能用。
type Ejection struct {
	Key   string
	Until time.Time
}

// Pool 是一组可以互相替换的节点。
type Pool struct {
	Name     string
	Retry    RetryPolicy
	Timeouts Timeouts
}

// RetryPolicy 是一个池的重试规矩。
type RetryPolicy struct {
	MaxAttempts    int           // 一个请求最多发几次，例：4
	MaxWait        time.Duration // 单次等待上限，例：30 秒
	MaxTotal       time.Duration // 一个请求所有重试的总时长上限；0 表示不限
	BudgetRatio    float64       // 重试占比上限（照 Envoy retry budget）；0 表示不限
	MaxWaitTotal   time.Duration // 所有候选都在冷却、且最早恢复在这么久以内时，等一次再挑；0 表示不等
	CredentialWait time.Duration // 一个请求等新凭据的上限；0 表示 10 秒
}

// Timeouts 是一次尝试的看门狗。
type Timeouts struct {
	FirstByte time.Duration // 发出到可写出不超过它；0 表示不限
	Idle      time.Duration // 两个事件之间不超过它；0 表示不限
}

// KeyMatch 是路由键的匹配：精确、通配或前缀，只写一个。
type KeyMatch struct {
	Exact  string
	Glob   string // 文件名式通配（path.Match 的写法），例："gpt-5*"
	Prefix string // Exact、Glob 都空时用；空前缀匹配所有键
	// Harness 非空时只给这个客户端（Caller.Harness）用；空表示不限客户端。路由、挑选时按请求的 harness 过滤。
	Harness string
}

func (k KeyMatch) match(key string) bool {
	switch {
	case k.Exact != "":
		return key == k.Exact
	case k.Glob != "":
		ok, err := path.Match(k.Glob, key)
		return err == nil && ok
	}
	return strings.HasPrefix(key, k.Prefix)
}

func (k KeyMatch) matchHarness(key, harness string) bool {
	return (k.Harness == "" || k.Harness == harness) && k.match(key)
}

// Route 是入口路径 + 路由键 → 节点池。池里至少有一个节点能接这个键（Node.serves）时路由才算匹配，否则看下一条。
type Route struct {
	EntryPath string // 例："POST /v1/messages"（http.ServeMux 的写法）
	Key       KeyMatch
	Pool      string
	Attrs     Attrs
	Need      Attrs // 只挑 Attrs 含这些键值的节点；nil 表示不限
	// Tiers 不为 nil 时，只在这些节点里挑，值是这条路由给节点的层（小的先用），不再看 Node.Tier。
	// 业务里来自模型路由规则：同一规则内的目标账号按层回退，链外账号不在表里（fallback_rest 才加进来）。
	Tiers map[string]int
	// Weights 不为 nil 时给这些节点这条路由自己的权重（同层轮流、粘性散列用）；不在表里的节点用 Node.Weight。
	Weights map[string]uint32
	// Restrict 为真时，Key 已经命中但 Tiers 里没有能接这个键的节点，这条路由也算匹配（挑号时报没有节点），
	// 不再往后找通配的路由，保证显式模型规则不会掉到链外账号。
	Restrict bool
}

// tierOf 是节点 n 在这条路由下的层；false 表示这条路由不收 n。
func (r *Route) tierOf(n *Node) (int, bool) {
	if r.Tiers == nil {
		return n.Tier, true
	}
	t, ok := r.Tiers[n.ID]
	return t, ok
}

// weightOf 是节点 n 在这条路由下的权重。
func (r *Route) weightOf(n *Node) uint32 {
	if r != nil && r.Weights != nil {
		if w, ok := r.Weights[n.ID]; ok {
			return w
		}
	}
	return n.Weight
}

// 快照编好的样子：按池分好节点，按入口路径分好路由，按地址分好入口。
type compiled struct {
	snap    *Snapshot
	pools   map[string]*poolState
	nodes   map[string]*Node // 按节点编号
	routes  map[string][]Route
	entries map[string]*Entry // 按入口路径
	mux     *http.ServeMux    // 入口路径 → 处理（Server.Apply 建，compile 不建：它不知道转换器的类型）
}

type poolState struct {
	pool  Pool
	nodes []*Node
}

// compile 查快照里的全部引用。有一处不过就返回错误。
func compile(s *Snapshot, upstreams, clients map[string]bool) (*compiled, error) {
	c := &compiled{snap: s, pools: map[string]*poolState{}, nodes: map[string]*Node{}, routes: map[string][]Route{}, entries: map[string]*Entry{}}
	errs := c.addEntries(s.Entries, clients)
	for _, p := range s.Pools {
		if _, dup := c.pools[p.Name]; dup {
			errs = append(errs, fmt.Errorf("池 %s 写了两次", p.Name))
			continue
		}
		c.pools[p.Name] = &poolState{pool: p}
	}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		switch {
		case c.nodes[n.ID] != nil:
			errs = append(errs, fmt.Errorf("节点 %s 写了两次", n.ID))
			continue
		case !upstreams[n.Converter]:
			errs = append(errs, fmt.Errorf("节点 %s：转换器 %s 不在本程序里", n.ID, n.Converter))
			continue
		case c.pools[n.Pool] == nil:
			errs = append(errs, fmt.Errorf("节点 %s：池 %s 不存在", n.ID, n.Pool))
			continue
		}
		c.nodes[n.ID] = n
		c.pools[n.Pool].nodes = append(c.pools[n.Pool].nodes, n)
	}
	for i := range s.Nodes {
		for _, k := range append(append([]KeyMatch{}, s.Nodes[i].Keys...), s.Nodes[i].Except...) {
			if _, err := path.Match(k.Glob, ""); err != nil {
				errs = append(errs, fmt.Errorf("节点 %s：通配 %q 写法不对", s.Nodes[i].ID, k.Glob))
			}
		}
	}
	for _, r := range s.Routes {
		if _, err := path.Match(r.Key.Glob, ""); err != nil {
			errs = append(errs, fmt.Errorf("路由 %s：通配 %q 写法不对", r.EntryPath, r.Key.Glob))
			continue
		}
		switch {
		case c.entries[r.EntryPath] == nil:
			errs = append(errs, fmt.Errorf("路由 %s：本程序没有这个入口", r.EntryPath))
		case c.pools[r.Pool] == nil:
			errs = append(errs, fmt.Errorf("路由 %s：池 %s 不存在", r.EntryPath, r.Pool))
		default:
			c.routes[r.EntryPath] = append(c.routes[r.EntryPath], r)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return c, nil
}

// matchRoute 按入口路径和路由键找路由：第一条键匹配、池里有节点能接这个键的。strict 表示命中了 Restrict 路由但
// 目标里没有能接这个键的节点（仍算匹配，挑号时报没有号接）。
func (c *compiled) matchRoute(path, key, harness string) (r Route, ok, strict bool) {
	for _, r := range c.routes[path] {
		if !r.Key.matchHarness(key, harness) {
			continue
		}
		for _, n := range c.pools[r.Pool].nodes {
			if _, ok := r.tierOf(n); ok && n.serves(&r, key, harness) {
				return r, true, false
			}
		}
		if r.Restrict {
			return r, true, true
		}
	}
	return Route{}, false, false
}

// route 按入口路径和路由键找路由。
func (c *compiled) route(path, key, harness string) (Route, bool) {
	r, ok, _ := c.matchRoute(path, key, harness)
	return r, ok
}

// matchKeys 按候选路由键（例 agy 的目标模型、退回 base 模型）依次找路由：优先进能用节点的非 strict 路由，
// 都没有时才用命中的第一条 Restrict 路由。
func (c *compiled) matchKeys(path string, keys []string, harness string) (Route, string, bool) {
	var fallback Route
	var fbKey string
	hasFB := false
	for _, key := range keys {
		r, ok, strict := c.matchRoute(path, key, harness)
		if !ok {
			continue
		}
		if !strict {
			return r, key, true
		}
		if !hasFB {
			fallback, fbKey, hasFB = r, key, true
		}
	}
	if hasFB {
		return fallback, fbKey, true
	}
	return Route{}, "", false
}

// addEntries 查入口：客户端转换器在本程序里、地址的写法对、地址不重复（两个写法在 http.ServeMux 里撞了也算重复，
// 例："POST /v1/x" 和 "/v1/x"）。
func (c *compiled) addEntries(es []Entry, clients map[string]bool) []error {
	var errs []error
	mux := http.NewServeMux()
	for i := range es {
		e := &es[i]
		switch {
		case !clients[e.Client]:
			errs = append(errs, fmt.Errorf("入口 %s：客户端转换器 %s 不在本程序里", e.Path, e.Client))
		case c.entries[e.Path] != nil:
			errs = append(errs, fmt.Errorf("入口 %s 写了两次（%s 和 %s）", e.Path, c.entries[e.Path].Client, e.Client))
		default:
			if err := register(mux, e.Path); err != nil {
				errs = append(errs, fmt.Errorf("入口 %s：%w", e.Path, err))
				continue
			}
			c.entries[e.Path] = e
		}
	}
	return errs
}

// register 在 mux 上试登记 pattern。写法不对、和已有的撞了时 http.ServeMux 会 panic，这里换成错误。
func register(mux *http.ServeMux, pattern string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	mux.Handle(pattern, http.NotFoundHandler())
	return nil
}
