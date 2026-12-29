package app

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"rosetta/config"
	"rosetta/core"
	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/store"
)

// clientOptions 按两层合出客户端转换器 e 的选项：转换器默认值（第 1 层，official.yaml）→ 客户端设置（第 2 层，只留 e 声明了的键）。
// 客户端没有号，所以没有第 3 层。
func clientOptions(cfg *config.Config, id string, e *reg.ClientConv) (any, error) {
	layers, err := settingsLayer(cfg.Clients[id], optionKeysOf("client/"+e.Name, e.Schema))
	if err != nil {
		return nil, err
	}
	o, err := e.Load(layers...)
	if err != nil {
		return nil, fmt.Errorf("客户端 %s 的设置（客户端转换器 %s）：%w", id, e.Name, err)
	}
	return o, nil
}

// clientCommon 取出选项里的 llm.ClientCommon；登记的选项结构没嵌它时是 nil。
func clientCommon(o any) *llm.ClientCommon {
	if c, ok := o.(interface{ ClientOptions() *llm.ClientCommon }); ok {
		return c.ClientOptions()
	}
	return nil
}

// 按客户端声明的先后决定共享模型列表地址的默认响应格式。
func orderedClients() []*reg.ClientConv {
	return slices.SortedFunc(maps.Values(clientConvByName), func(a, b *reg.ClientConv) int {
		return cmp.Or(cmp.Compare(a.Order, b.Order), cmp.Compare(a.Name, b.Name))
	})
}

// reservedPaths 是网关自己的地址：客户端的地址不能和它们撞（管理接口、健康检查、状态、同步）。
var reservedPaths = []string{"/api/", "GET /healthz", "GET /status", "POST /sync"}

// entryTable 是一份配置拼出的入口：交给核心的入口，每个入口的操作，模型列表的地址。
type entryTable struct {
	view  core.View
	nodes map[string]nodeInfo
	rules map[string]store.RoutingRule

	entries []core.Entry
	ops     map[string]string        // 入口路径 → 操作（convert.Operator 说的，例 count_tokens）；对话是空串
	models  map[string][]modelClient // 模型列表地址 → 写了它的客户端，按客户端的先后
	// modelsMux 只用来按请求找模型列表地址（Handler 返回的 pattern 是 models 的键），处理不用它的。
	modelsMux *http.ServeMux
}

// modelsAt 是请求 r 对上的模型列表地址的客户端（当前快照的）；不是模型列表地址时是 nil。
func (t *entryTable) modelsAt(r *http.Request) []modelClient {
	if t == nil {
		return nil
	}
	if _, p := t.modelsMux.Handler(r); p != "" {
		return t.models[p]
	}
	return nil
}

// clientConvs 是交给核心的客户端转换器：实现名 → 实现。
func clientConvs() map[string]core.Client[ir.Request, ir.Event] {
	out := make(map[string]core.Client[ir.Request, ir.Event], len(clientRegistry))
	for _, e := range clientRegistry {
		out[e.Name] = e.Client
	}
	return out
}

// clientConvByName 是客户端转换器按实现名查。
var clientConvByName = func() map[string]*reg.ClientConv {
	m := make(map[string]*reg.ClientConv, len(clientRegistry))
	for i := range clientRegistry {
		m[clientRegistry[i].Name] = &clientRegistry[i]
	}
	return m
}()

// modelClient 是写了某个模型列表地址的客户端转换器。
type modelClient struct {
	fallback bool
	name     string
	lister   convert.ModelLister
	common   *llm.ClientCommon
	client   core.Client[ir.Request, ir.Event]
}

// buildEntries 按客户端的选项拼入口：每个客户端转换器的每个地址一个入口，模型列表的地址按地址归拢。
// 查：选项要嵌 llm.ClientCommon；地址不许重复、不许和网关自己的地址撞（http.ServeMux 的写法里撞了也算），不许在 /api/ 下；
// 写了模型列表地址的转换器要实现 convert.ModelLister。冲突时拒绝加载新配置。
func buildEntries(cfg *config.Config) (*entryTable, error) {
	b := &entryBuilder{t: &entryTable{ops: map[string]string{}, models: map[string][]modelClient{},
		modelsMux: http.NewServeMux()},
		mux: http.NewServeMux(), owner: map[string]string{}}
	for _, p := range reservedPaths {
		b.claim(p, rosettaItself)
	}
	for _, e := range orderedClients() {
		b.add(cfg, e.Name, e)
	}
	return b.t, errors.Join(b.errs...)
}

// rosettaItself 是网关自己的地址的占用者（报错用）。
const rosettaItself = "rosetta 自己"

// entryBuilder 是 buildEntries 拼到一半的样子：拼好的表、试登记用的 mux、每个地址被谁占了、攒下的错误。
type entryBuilder struct {
	t     *entryTable
	mux   *http.ServeMux
	owner map[string]string
	errs  []error
}

// claim 占住地址 pattern；在 /api/ 下、和占过的重复或撞了时记错误，返回假。
func (b *entryBuilder) claim(pattern, who string) bool {
	if prev, dup := b.owner[pattern]; dup {
		b.errs = append(b.errs, fmt.Errorf("地址 %s 写了两次：%s 和 %s", pattern, prev, who))
		return false
	}
	if who != rosettaItself && strings.HasPrefix(pathOf(pattern), "/api/") {
		b.errs = append(b.errs, fmt.Errorf("%s 的地址 %s：/api/ 下是管理接口，不能用", who, pattern))
		return false
	}
	if err := tryHandle(b.mux, pattern); err != nil {
		b.errs = append(b.errs, fmt.Errorf("%s 的地址 %s：%w", who, pattern, err))
		return false
	}
	b.owner[pattern] = who
	return true
}

// add 加上客户端 id 的客户端转换器 e 的入口和模型列表地址。
func (b *entryBuilder) add(cfg *config.Config, id string, e *reg.ClientConv) {
	who := fmt.Sprintf("客户端 %s（客户端转换器 %s）", id, e.Name)
	o, err := clientOptions(cfg, id, e)
	if err != nil {
		b.errs = append(b.errs, err)
		return
	}
	c := clientCommon(o)
	if c == nil {
		b.errs = append(b.errs, fmt.Errorf("%s 的选项没有嵌 llm.ClientCommon", who))
		return
	}
	op, _ := e.Client.(convert.Operator)
	for _, p := range c.Paths {
		if !b.claim(p, who) {
			continue
		}
		b.t.entries = append(b.t.entries, core.Entry{Path: p, Client: e.Name, Opts: o})

		if op != nil {
			b.t.ops[p] = op.Op(pathOf(p))
		}
	}
	lister, ok := e.Client.(convert.ModelLister)
	if len(c.ModelsPaths) > 0 && !ok {
		b.errs = append(b.errs, fmt.Errorf("%s 写了模型列表地址，但它不会写模型列表（没实现 convert.ModelLister）", who))
		return
	}
	for _, p := range c.ModelsPaths {
		if len(b.t.models[p]) == 0 {
			if !b.claim(p, who) {
				continue
			}
			b.t.modelsMux.Handle(p, http.NotFoundHandler())
		}
		if e.DefaultModels && slices.ContainsFunc(b.t.models[p], func(m modelClient) bool { return m.fallback }) {
			b.errs = append(b.errs, fmt.Errorf("地址 %s 有多个默认模型列表格式", p))
			continue
		}
		b.t.models[p] = append(b.t.models[p], modelClient{fallback: e.DefaultModels, name: id, lister: lister, common: c, client: e.Client})
	}
}

// pathOf 是“方法 路径”写法里的路径（没写方法时整个是路径）。例：POST /v1/messages → /v1/messages。
func pathOf(pattern string) string {
	if _, p, ok := strings.Cut(pattern, " "); ok {
		return p
	}
	return pattern
}

// tryHandle 在 mux 上试登记 pattern。写法不对、和已有的撞了时 http.ServeMux 会 panic，这里换成错误。
func tryHandle(mux *http.ServeMux, pattern string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	mux.Handle(pattern, http.NotFoundHandler())
	return nil
}

func checkClients(cfg *config.Config) error {
	var errs []error
	for _, e := range orderedClients() {
		if err := unknownKeysOf(cfg.Clients[e.Name], "客户端 "+e.Name, []map[string]bool{optionKeysOf("client/"+e.Name, e.Schema)}); err != nil {
			errs = append(errs, err)
		}
	}
	_, err := buildEntries(cfg)
	return errors.Join(append(errs, err)...)
}

// keyOf 按入口 e 的密钥位置（llm.ClientCommon.KeyFrom）从请求 r 读出 rosetta 的密钥，和这几个请求头（转给上游前要去掉）。
// e 为 nil（网关自己的地址：状态、同步）或没写密钥位置时照以前：X-Api-Key，或 Authorization: Bearer。
func keyOf(r *http.Request, c *llm.ClientCommon) (key string, headers []string) {
	if c == nil || len(c.KeyFrom) == 0 {
		c = defaultKeyFrom
	}
	for _, k := range c.KeyFrom {
		if k.Header != "" {
			headers = append(headers, k.Header)
		}
	}
	return c.Key(r.Header.Get, r.URL.Query().Get), headers
}

// defaultKeyFrom 是网关自己的地址读密钥的位置。
var defaultKeyFrom = &llm.ClientCommon{KeyFrom: []llm.KeySource{{Header: "X-Api-Key"}, {Header: "Authorization", Scheme: "Bearer"}}}

// ClientPaths 返回当前快照实际生效的入口。
func (g *Gateway) ClientPaths() map[string][]string {
	out := map[string][]string{}
	if t := g.entries.Load(); t != nil {
		for _, e := range t.entries {
			out[e.Client] = append(out[e.Client], e.Path)
		}
	}
	return out
}

// 先看各家的明确匹配，再用共享地址的默认格式。只有一个客户端时直接用它。
func modelClientFor(mcs []modelClient, h convert.Header) modelClient {
	fallback := mcs[0]
	for _, mc := range mcs {
		if mc.lister.Match(h) {
			return mc
		}
		if mc.fallback {
			fallback = mc
		}
	}
	return fallback
}
