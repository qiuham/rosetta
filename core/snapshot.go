package core

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"rosetta/sdk/convert"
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

// Entry 是一个入口。业务里来自客户端的设置（paths）：一个地址一个入口。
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
	ID        string
	Gen       uint64 // 节点世代；同一编号删了又建就加 1
	Pool      string
	Endpoint  Endpoint
	Converter string // 上游转换器的实现名，例："codex"
	Opts      any    // 三层合好、校验过的选项；不可变
	Attrs     Attrs  // 非秘密，转换器能看
	// Ejections 是业务记的摘除，和核心本地的一起看。
	Ejections []Ejection
	// NoCooldown 为真时这个节点的冷却开关关着：失败照样换号/重试，但不记冷却、不本地摘除。
	NoCooldown bool
	Scope      convert.KeyScope // 接哪些路由键；nil 表示都接。实现了 convert.KeyResolver 时，还给出路由键发给上游的名字（Attempt.Model）
	Paused     bool             // 暂停：不参加挑选，会话绑定也作废；节点还在快照里（Send、NodeClient 照用）
}

// Accepts 报告节点接不接路由键 key。只看 Scope，不看暂停、摘除。
func (n *Node) Accepts(key string) bool { return n.Scope == nil || n.Scope.Accepts(key) }

// has 报告节点的 Attrs 含不含 need 的每一对键值。
func (n *Node) has(need Attrs) bool {
	for k, v := range need {
		if n.Attrs[k] != v {
			return false
		}
	}
	return true
}

// skip 是节点在路由 r 下不接路由键 key 的原因（Skip 常量，不看摘除）；空表示接。
func (n *Node) skip(r *Route, key string) string {
	switch {
	case n.Paused:
		return SkipPaused
	case !r.accepts(n, key):
		return SkipKey
	case !n.has(r.Need):
		return SkipNeed
	}
	return ""
}

// Ejection 是一条摘除：到 Until 以前节点不能用。Key 为空摘整个节点，非空只挡这个路由键。
// Kind 决定绑定在这个节点上的会话要改绑还是临时借用别的节点（SessionPolicy.RebindOn）。
type Ejection struct {
	Key    string
	Until  time.Time
	Kind   convert.Kind
	Reason string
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

// 快照编好的样子：按池分好节点，按入口路径分好路由，按地址分好入口。
type compiled struct {
	snap    *Snapshot
	pools   map[string]*poolState
	nodes   map[string]*Node // 按节点编号
	routes  map[string][]Route
	byID    map[routeID]Route // 用于校验路由和清理失效的轮转状态
	entries map[string]*Entry // 按入口路径
	mux     *http.ServeMux    // 入口路径 → 处理（Server.Apply 建，compile 不建：它不知道转换器的类型）
}

type poolState struct {
	pool  Pool
	nodes []*Node
	all   []Stage // 见 whole
}

type routeID struct{ entry, id string }

// compile 查快照里的全部引用。有一处不过就返回错误。
func compile(s *Snapshot, upstreams, clients map[string]bool) (*compiled, error) {
	c := &compiled{snap: s, pools: map[string]*poolState{}, nodes: map[string]*Node{}, routes: map[string][]Route{}, byID: map[routeID]Route{}, entries: map[string]*Entry{}}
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
	for _, r := range s.Routes {
		nr, err := c.normalize(r)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		c.routes[r.EntryPath] = append(c.routes[r.EntryPath], nr)
		c.byID[routeID{r.EntryPath, r.ID}] = nr
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return c, nil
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
