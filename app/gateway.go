package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/auth"
	"rosetta/buildinfo"
	"rosetta/catalog"
	"rosetta/config"
	"rosetta/core"
	"rosetta/executor"
	"rosetta/pool"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/zstd"
	"rosetta/selfupdate"
	"rosetta/store"
)

// Gateway 是组装好的网关。用完调 Close。
type Gateway struct {
	clients func(core.Endpoint) *http.Client // 发上游用的客户端（newClients，按代理和 HTTP/1.1 分）；网页登录从它复制（loginClient）
	Loader  *config.Loader
	Store   store.Store
	Rosters *store.RosterLoader
	Pool    *pool.Pool // 冷却记录（摘除写进数据库，别的工作进程 1 秒内看到）
	Catalog *catalog.Catalog
	Core    *core.Server[ir.Request, ir.Event]
	Handler http.Handler
	Listen  string

	log       *slog.Logger
	now       func() time.Time
	poll      time.Duration                                     // 配置热加载的兜底轮询间隔
	compile   *builder                                          // 后台编译（rosetta serve 的工作进程里才跑）
	stuck     atomic.Pointer[func(req string, d time.Duration)] // 转换器卡死时报主进程（工作进程里才有）
	update    *selfupdate.Updater                               // 查新版本、换程序（管理网页的版本号和更新）
	restart   chan built                                        // 网页上点重启：工作进程的循环交给主进程换（serve.go）
	worker    atomic.Bool                                       // 是主进程起的工作进程、已报就绪：能在网页上重启
	executors map[string]cred.Executor                          // 插件名 → 执行器（凭据、模型清单、版本号）；启动时建
	recorder  *store.Recorder
	creds     *auth.Credentials
	version   atomic.Uint64 // 快照版本

	refreshMu sync.Mutex
	inputs    atomic.Pointer[inputs] // 拼上一份快照时的输入版本
	nodes     atomic.Pointer[map[string]nodeInfo]
	entries   atomic.Pointer[entryTable] // 当前快照的入口（clients.go）：哪个地址是什么操作、模型列表的地址
	probes    probeTimes                 // 每个号最近一次额度探测的时刻（probe.go）
	slots     *limiter                   // 每个号正在用的并发名额（limit.go）
	probeMu   sync.Map                   // 每个号的自动探测串行锁
	cardUses  cardUses                   // 结果不明的用卡（credits.go）：同一张卡 10 分钟内再用时拿同一个编号
}

// inputs 是拼快照的输入的版本：配置、账号和 key、模型清单和版本号。有一个变了，下一个请求先重拼快照
// （同以前：加号、删号、改配置、同步清单以后的下一个请求就用新的）。冷却每秒重拼一次（Run）。
type inputs struct {
	config, roster int64
	catalog        uint64
}

// New 加载配置目录，打开数据库，一个插件建一个执行器，连好 catalog、冷却记录、凭据、新核心和应用路由。
// 执行器只在这里建：插件设置的 base_url（执行器自己发的请求的默认地址）改了要重启；令牌地址等插件选项不用；database 也只在这里读。
// 不发请求：后台同步在 Run 里起。
func New(dir string, o Options) (*Gateway, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if registryErr != nil {
		return nil, registryErr
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	g := &Gateway{log: o.Log, now: o.Now, poll: o.Poll}
	l, err := config.NewLoader(dir, Wiring, checkOptions, loadLogger(o.Log))
	if err != nil {
		return nil, err
	}
	if err := migrateSettings(l, o.Log); err != nil {
		return nil, err
	}
	cfg := l.Current()
	st, err := OpenStore(cfg)
	if err != nil {
		return nil, err
	}
	if err := g.assemble(l, st, cfg, o); err != nil {
		_ = st.Close()
		return nil, err
	}
	return g, nil
}

func (g *Gateway) assemble(l *config.Loader, st store.Store, cfg *config.Config, o Options) error {
	ctx := context.Background()
	rosters, err := store.NewRosterLoader(ctx, st, o.Log)
	if err != nil {
		return fmt.Errorf("读数据库里的账号和 key：%w", err)
	}
	cat := catalog.New(st, func() []account.Account { return migrated(l.Current(), rosters.Current(ctx)) }, g.accountClient, o.Log, o.Now)
	exs, err := newExecutors(cfg, l.Current, g.accountByID, st, o, func(us []store.Usage) { g.recorder.RecordUsage(us) })
	if err != nil {
		return err
	}
	for _, name := range pluginIDs(cfg) {
		if s, ok := exs[name].(cred.ModelLister); ok {
			cat.Add(ctx, name, s)
		}
	}
	p := pool.New(o.Now)
	if err := p.Persist(ctx, st, o.Log); err != nil {
		return err
	}
	g.Loader, g.Store, g.Rosters, g.Pool, g.Catalog, g.Listen = l, st, rosters, p, cat, cfg.Listen
	g.executors, g.recorder = exs, store.NewRecorder(st, o.Log)
	g.creds = auth.New(g.lookup, o.Now)
	g.slots = newLimiter()
	clients := newClients(cfg, o.Client)
	g.clients = clients
	g.Core = core.New(core.Config[ir.Request, ir.Event]{
		Clients:       clientConvs(),
		Upstreams:     upstreams(),
		Callers:       callers{g},
		Credentials:   limitedCreds{Credentials: g.creds, g: g},
		Reporter:      reporter{g: g, log: o.Log},
		Explainer:     explainer{g},
		HTTPClient:    clients,
		Decoders:      map[string]func(io.Reader) (io.Reader, error){zstd.Name: zstd.Reader},
		MaxBody:       cfg.Limits.MaxBodyBytes,
		Now:           o.Now,
		Stuck:         g.converterStuck,
		BeforeAttempt: g.beforeAttempt,
		RouteKeys:     g.routeKeys,
	})
	if err := g.Refresh(); err != nil {
		return err
	}
	pd := g.newCompile(l, o)
	g.update, g.restart = selfupdate.New(buildinfo.Version(), selfupdate.Options{}), make(chan built)
	docs, err := converterDocs(cfg)
	if err != nil {
		return err
	}
	adm := admin.New(admin.Deps{Converters: docs, ClientPaths: g.ClientPaths, Harnesses: harnessDocs(l.Current), Plugins: gatewayDocs(l, pd, o.Log), Platforms: platformDocs, Loader: l, Store: st, Catalog: cat, Now: o.Now, Log: o.Log,
		Files: o.AdminFiles, Updater: g.update, Restart: g.Restart, Compile: func() any { return g.compile.Status() }, Manage: pd, Probe: g.Probe, BalanceQuery: g.BalanceQuery, UseCard: g.UseCard, Login: g.login, Relogin: g.Relogin,
		AddAccount: func(ctx context.Context, a store.Account, c store.Credential) error {
			return AddAccount(ctx, st, l.Current(), a, c)
		},
		UpdateAccount: func(ctx context.Context, id string, ch store.AccountChange) error {
			return UpdateAccount(ctx, st, l.Current(), id, ch)
		},
		CheckNew: func(ctx context.Context, a store.Account) ([]admin.Problem, error) {
			return CheckNew(ctx, st, l.Current(), a)
		},
		CheckChange: func(ctx context.Context, id string, ch store.AccountChange) ([]admin.Problem, error) {
			return CheckChange(ctx, st, l.Current(), id, ch)
		},
		SyncAccount: func(ctx context.Context, id string) (catalog.AccountReport, error) {
			g.catchUp(g.Rosters.Current(ctx)) // 刚加的号先进快照（拉清单用它节点的客户端）
			return cat.SyncAccount(ctx, id)
		},
		SuggestMap: g.SuggestMap, Test: g.TestAccount, Refresh: g.RefreshToken, NextRefresh: g.creds.NextRefresh,
		SimulateRouting: g.SimulateRouting, Updates: updateDeps(l.Current, o.Now)})
	mux, ah := http.NewServeMux(), adm.Handler()
	mux.Handle("/api/", ah)
	mux.Handle("/", g.fresh(g.site(ah)))
	g.Handler = mux
	return nil
}

// site 分开模型入口和管理网页（照 sub2api 的 shouldBypassEmbeddedFrontend，internal/web/embed_on.go 第 355 行），按这个先后：
//  1. 当前快照的入口（客户端插件设置的地址）：交给核心；数 token 的入口先看能不能本地估（count）；
//  2. 模型列表的地址（客户端插件设置的 models_paths）：models；
//  3. 网关自己的地址（healthz、status、sync）；
//  4. 别的不是 GET、HEAD 的请求，和 /v1/ 开头的地址：回 404；
//  5. 其余的 GET 是网页，交给 page（admin.Handler 里没有对应文件的地址给 index.html）。
//
// 例：POST /responses 是 Codex 的入口，GET /models 是模型列表，GET /accounts 是网页。
func (g *Gateway) site(page http.Handler) http.Handler {
	coreH, own := g.Core.Handler(), g.routes()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e, ok := g.Core.Entry(r); ok {
			if t := g.entries.Load(); t != nil && t.ops[e.Path] == llm.OpCountTokens {
				g.count(w, r, e, coreH)
				return
			}
			coreH.ServeHTTP(w, r)
			return
		}
		if mcs := g.modelsAt(r); mcs != nil {
			g.models(w, r, mcs)
			return
		}
		if _, pattern := own.Handler(r); pattern != "" || strings.HasPrefix(r.URL.Path, "/v1/") || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			own.ServeHTTP(w, r)
			return
		}
		page.ServeHTTP(w, r)
	})
}

// newCompile 起后台编译（g.compile）和插件目录：编完的结果记进插件目录的操作日志。
func (g *Gateway) newCompile(l *config.Loader, o Options) *pluginDir {
	g.compile = newBuilder(l.Current, l.Dir(), o.Log)
	now := o.Now
	if now == nil {
		now = time.Now
	}
	pd := &pluginDir{cfg: l.Current, builder: g.compile, now: now, changed: func() { _ = g.Refresh() }}
	g.compile.onBuilt = func(tag string, err error) {
		e := logEntry{Action: "build", By: "后台编译", Version: tag[:16], OK: err == nil, Result: "编好了，自检通过，换工作进程"}
		if err != nil {
			e.Result = "没编成，旧程序照跑：" + err.Error()
		}
		pd.log(e)
	}
	return pd
}

// Restart 请主进程用程序文件（网页上更新、退回换上的）起新工作进程，新的就绪后旧的交班（core/master），连接不断。
// 新的没起来时旧的接着干（日志里有原因）。不是主进程起的工作进程、上一次重启还在等时返回错误。
func (g *Gateway) Restart() error {
	if !g.worker.Load() {
		return errors.New("这个进程不是 rosetta serve 起的工作进程，请手动重启")
	}
	bin, err := g.update.Program()
	if err != nil {
		return fmt.Errorf("找不到程序文件：%w", err)
	}
	select {
	case g.restart <- built{bin: bin, tag: "restart-" + strconv.FormatInt(g.now().UnixMilli(), 10), restart: true}:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("正在换工作进程，稍后再试")
	}
}

// CompileStatus 是后台编译的状态。
func (g *Gateway) CompileStatus() CompileStatus { return g.compile.Status() }

// converterStuck 是核心的转换器看门狗报的：一个请求卡在转换器里超过 5 秒（设计稿 5.8 的“工作进程卡死”）。
// 工作进程里报给主进程（主进程强杀这个进程、退回上一份程序）；不是工作进程时只记日志。
func (g *Gateway) converterStuck(req string, d time.Duration) {
	g.log.Error("请求卡在转换器里，工作进程算卡死", "req", req, "in_converter", d)
	if f := g.stuck.Load(); f != nil {
		(*f)(req, d)
	}
}

// fresh 在每个请求开头查一次快照的输入变没变，变了先重拼（账号和 key 的版本号查一次数据库，同以前每个请求查一次）。
func (g *Gateway) fresh(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ros := g.Rosters.Current(r.Context())
		ctx, slots := withSlotHolder(context.WithValue(r.Context(), rosterKey{}, ros))
		defer slots.done(g.slots)
		r = r.WithContext(ctx)
		g.catchUp(ros)
		h.ServeHTTP(w, r)
	})
}

// catchUp 查一次快照的输入（配置、账号和 key 的版本 ros、模型清单）变没变，变了先重拼。
func (g *Gateway) catchUp(ros *store.Roster) {
	if in := (&inputs{config: g.Loader.Status().Version, roster: ros.Revision, catalog: g.Catalog.Gen()}); *in != *g.inputs.Load() {
		g.refreshMu.Lock()
		if *in != *g.inputs.Load() {
			if err := g.refresh(in); err != nil {
				g.log.Warn("快照拼不成，旧的照用", "err", err)
			}
		}
		g.refreshMu.Unlock()
	}
}

// rosterKey 是请求上下文里这个请求用的账号和 key（store.Roster）：一个请求只查一次数据库。
type rosterKey struct{}

// roster 取这个请求的账号和 key：上下文里有就用，没有就查。
func (g *Gateway) roster(ctx context.Context) *store.Roster {
	if r, ok := ctx.Value(rosterKey{}).(*store.Roster); ok {
		return r
	}
	return g.Rosters.Current(ctx)
}

func (g *Gateway) currentInputs(ctx context.Context) *inputs {
	return &inputs{config: g.Loader.Status().Version, roster: g.Rosters.Current(ctx).Revision, catalog: g.Catalog.Gen()}
}

// newClients 是发上游用的连接池：按配置 transport 建，按（代理、只走 HTTP/1.1）分开，第一次用到时建、之后共用这一个
// （核心再按节点各复制一份连接池，core.Server.client）。代理写在号上（Endpoint.Proxy），空表示照环境变量。
// 测试注入 c 时：没有代理的都用它；有代理的复制它的 Transport（*http.Transport）换上代理。
// 带 TLS 档案的请求（core.OutRequest.TLS）只从这里取代理、拨号和根证书，连接池在核心里。
func newClients(cfg *config.Config, c *http.Client) func(core.Endpoint) *http.Client {
	var mu sync.Mutex
	made := map[[2]string]*http.Client{}
	return func(e core.Endpoint) *http.Client {
		k := [2]string{e.Proxy, fmt.Sprint(e.HTTP1Only)}
		mu.Lock()
		defer mu.Unlock()
		if cl := made[k]; cl != nil {
			return cl
		}
		cl := c
		switch {
		case c != nil:
		case e.HTTP1Only:
			cl = executor.NewHTTP1Client(cfg.Transport)
		default:
			cl = executor.NewClient(cfg.Transport)
		}
		if e.Proxy != "" {
			cl = withProxy(cl, e.Proxy)
		}
		made[k] = cl
		return cl
	}
}

// withProxy 复制客户端 c，连接池（*http.Transport）换成走代理 p 的一份。
func withProxy(c *http.Client, p string) *http.Client {
	out := &http.Client{Transport: c.Transport, CheckRedirect: c.CheckRedirect, Jar: c.Jar, Timeout: c.Timeout}
	if t, ok := c.Transport.(*http.Transport); ok {
		t = t.Clone()
		t.Proxy = proxyFunc(p)
		out.Transport = t
	}
	return out
}

// proxyFunc 是代理 p 的 http.Transport.Proxy。p 写错时每个请求都报错（不悄悄不走代理）；加号、改号时已经查过写法（checkProxy）。
func proxyFunc(p string) func(*http.Request) (*url.URL, error) {
	u, err := url.Parse(p)
	if err != nil {
		return func(*http.Request) (*url.URL, error) { return nil, fmt.Errorf("代理 %q 写法不对：%w", p, err) }
	}
	return http.ProxyURL(u)
}

// lookup 给 auth：节点编号 → 账号、它的凭据来源（执行器）和这个节点自己的客户端。按当前快照里的节点找（拼快照时记下）。
// 核心的快照里已经没有这个节点（拼快照时先换核心的、再换这里的，中间那一下）时也算找不到：号刚删掉，和不在快照里一样。
func (g *Gateway) lookup(node string) (account.Account, auth.Provider, *http.Client, bool) {
	m := g.nodes.Load()
	if m == nil {
		return account.Account{}, nil, nil, false
	}
	n, ok := (*m)[node]
	if !ok || n.prov == nil {
		return n.acct, nil, nil, false
	}
	cl, ok := g.Core.NodeClient(node)
	return n.acct, n.prov, cl, ok
}

// accountByID 给执行器的号设置（accountSettings）：按编号在当前快照里找号（一个号一个节点，节点编号就是账号编号）。
// 不在快照里（还没拼快照、号被上游停用了）时找不到。
func (g *Gateway) accountByID(id string) (account.Account, bool) {
	m := g.nodes.Load()
	if m == nil {
		return account.Account{}, false
	}
	n, ok := (*m)[id]
	return n.acct, ok
}

// migrated 给 catalog：当前启用和暂停的、已迁移的号，地址补成生效的（暂停的号也拉清单）。
func migrated(cfg *config.Config, ros *store.Roster) []account.Account {
	var out []account.Account
	for _, a := range ros.Accounts() {
		if a.Plugin != "" {
			out = append(out, resolved(cfg, a))
		}
	}
	return out
}

// accountClient 给 catalog：号自己的客户端，就是它的节点的（一个号一个节点，节点编号就是账号编号，见 snapshot）。
func (g *Gateway) accountClient(a account.Account) (*http.Client, bool) {
	return g.Core.NodeClient(a.ID)
}

// nodeInfo 是快照里一个节点在业务里的东西：号（地址是生效的）、它的凭据来源、交给核心的节点。
type nodeInfo struct {
	acct account.Account
	prov auth.Provider
	node core.Node
}

// Close 写完还没写的请求记录和用量，关掉数据库。
func (g *Gateway) Close() error {
	if g.Core != nil {
		g.Core.CloseHeld()
	}
	g.recorder.Close()
	return g.Store.Close()
}

// Run 起后台的事，直到 ctx 结束：配置热加载、给还没有模型清单的号自动补拉（catalog.Run）、主动刷新令牌（refresh.go）、定时查余额（balance.go）、每秒重拼一次快照
// （冷却、账号、配置、模型清单的变化 1 秒内生效，设计稿 5.6）。
func (g *Gateway) Run(ctx context.Context) {
	go func() { _ = g.Loader.Watch(ctx, g.poll) }()
	go g.Catalog.Run(ctx)
	go g.refreshTokens(ctx)
	go g.checkBalances(ctx)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := g.Refresh(); err != nil {
				g.log.Warn("快照拼不成，旧的照用", "err", err)
			}
		}
	}
}

// CheckCredentials 不发请求，查数据库里每个启用的号：插件和设置对不对、凭据在不在、状态是不是正常。
func (g *Gateway) CheckCredentials() []error {
	return checkCredentials(g.Store, g.Loader.Current(), g.executors)
}

// loadLogger 把配置热加载的结果写进日志。
func loadLogger(log *slog.Logger) func(config.Status) {
	return func(st config.Status) {
		switch {
		case st.Recovered:
			log.Info("配置已恢复：文件改回了当前生效的版本，上次的加载错误已清除", "version", st.Version)
		case st.LastError != "":
			log.Error("配置加载失败，继续用旧配置", "version", st.Version, "err", st.LastError)
		default:
			log.Info("配置已加载", "version", st.Version, "hash", st.Hash)
		}
	}
}
