// Package catalog 管每个号的模型清单：什么时候拉、存进数据库、上游现在能用哪些模型。
//
// 它不认识任何格式和厂商。怎么拉模型清单由执行器实现（cred.ModelLister），这里只做调度、存取和状态。
//
// 模型清单按号拉（每个号用自己的令牌、自己的客户端），按平台分组（一个平台一个执行器拉）。路由按每个号自己的清单
// （AccountModels）。某个号拉失败不影响别的号，保留它上次的清单。
//
// 什么时候拉（11-25 用户定，照 CPA 加号后自动拉 Antigravity 清单，不做 CPA 的定时重拉）：
//   - 自动补拉（Run）：还没有清单的号（新加的、以前没拉成的，重启后也算）自动拉一次；拉失败按 retryFirst、retryMax 退避。
//   - 手动（Sync：rosetta sync、POST /sync、管理网页“立即同步”）：全部号都拉。
//
// 已有清单的号不定时重拉。客户端版本号不在这里管：照各转换器 official.yaml 的 client_version，官方升级用 rosetta official check 查。
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/store"
)

// callTimeout 是一次拉清单的上限：30 秒（照 sub2api）。
const callTimeout = 30 * time.Second

// 自动补拉的节奏（名字暂定）。退避照 CPA 拉 Antigravity 清单失败的普通退避
// （sdk/cliproxy/antigravity_models.go 第 27、28 行，第 78 到 112 行）：第 1 次失败等 2 分钟，之后每次翻倍，最多 30 分钟
// （2、4、8、16、30 分钟）。CPA 在这个窗口里再随机取后一半（equal jitter），我们不取随机，直接等满窗口：号少，不怕扎堆（推断）。
// 值对每家执行器都一样，所以放在这里，不放执行器、不进配置。
const (
	fillEvery  = time.Second      // 多久看一次有没有还没清单的号：同网关每秒重拼快照，加号 1 到 2 秒内开始拉
	retryFirst = 2 * time.Minute  // 第 1 次拉失败后等多久
	retryMax   = 30 * time.Minute // 退避的上限
)

// Catalog 是全部号的模型清单。并发安全。
type Catalog struct {
	st       store.Store
	accounts func() []account.Account // 当前启用的号（数据库里的，加号删号跟着变；地址是生效的）
	client   Client                   // 号自己的客户端
	log      *slog.Logger
	now      func() time.Time

	plats map[string]*plat // 按平台名；只在 Add 时写，Add 在开始服务以前做完
	gen   atomic.Uint64    // 清单每变一次加 1：用它的人看到变了就重读
}

// Gen 是清单变了几次。网关拼快照时用它判断要不要重拼。
func (c *Catalog) Gen() uint64 { return c.gen.Load() }

// plat 是一个平台的状态（一个执行器拉这个平台的号的清单）。
type plat struct {
	name   string
	lister cred.ModelLister

	run sync.Mutex // 同一时刻只拉一处：自动补拉和手动同步不重叠

	mu       sync.RWMutex
	accounts map[string]*acctModels // 按账号编号
	slugs    map[string]bool        // 各账号清单的并集
	retry    map[string]backoff     // 还没有清单、拉失败了的号：什么时候再自动拉。只在内存里，重启清空（重启后马上补拉）
}

// acctModels 是一个账号的模型清单。
type acctModels struct {
	Gen       uint64 // 同名重建的账号不能沿用旧号的清单。
	Models    []cred.ModelEntry
	FetchedAt time.Time // 上次拉成功的时刻；零值表示从没拉成过（没有清单）
	Error     string    // 上次拉的错误；成功时清空
}

// backoff 是一个号自动补拉的退避。
type backoff struct {
	failures int       // 连着失败了几次
	next     time.Time // 这个时刻以后才再自动拉
}

// Client 给一个号自己的客户端（拉清单、顺带的刷新都用它，所以不同的号不共用上游连接）。号现在没在用时返回 false。
type Client func(acct account.Account) (*http.Client, bool)

// New 建一个 Catalog。清单存在 st 里。accounts 每次取当前启用的号；client 取号自己的客户端。
func New(st store.Store, accounts func() []account.Account, client Client, log *slog.Logger, now func() time.Time) *Catalog {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if now == nil {
		now = time.Now
	}
	return &Catalog{st: st, accounts: accounts, client: client, log: log, now: now, plats: map[string]*plat{}}
}

// Add 登记一个平台：s 是它的执行器。先读数据库里这个平台的号以前拉到的清单；读不了只写日志。只在开始服务以前调。
func (c *Catalog) Add(ctx context.Context, platform string, s cred.ModelLister) {
	u := &plat{name: platform, lister: s, accounts: map[string]*acctModels{}, retry: map[string]backoff{}}
	c.plats[platform] = u
	ms, err := c.st.AccountModels(ctx)
	if err != nil {
		c.log.Warn("读不了数据库里的模型清单，当作没有", "platform", platform, "err", err)
	}
	mine := map[string]uint64{}
	for _, a := range c.accounts() {
		if a.Platform == platform {
			mine[a.ID] = a.Gen
		}
	}
	for _, m := range ms {
		if _, ok := mine[m.Account]; !ok {
			continue
		}
		a := &acctModels{Gen: mine[m.Account], FetchedAt: m.FetchedAt, Error: m.Error}
		if err := json.Unmarshal(m.Models, &a.Models); err != nil {
			c.log.Warn("数据库里的模型清单写坏了，当作没有", "platform", platform, "account", m.Account, "err", err)
			continue
		}
		u.accounts[m.Account] = a
	}
	u.slugs = union(u.accounts)
}

// AccountModels 是号 a 的模型清单（含 hide 的），按清单里的先后；at 是上次拉成功的时刻，零值表示还没拉到过（没有清单）。
// 路由用它（照 CPA：号的模型清单）。
func (c *Catalog) AccountModels(a account.Account) (slugs []string, at time.Time) {
	u, ok := c.plats[a.Platform]
	if !ok {
		return nil, time.Time{}
	}
	u.mu.RLock()
	defer u.mu.RUnlock()
	st := u.accounts[a.ID]
	if st == nil || a.Gen != 0 && st.Gen != a.Gen {
		return nil, time.Time{}
	}
	for _, m := range st.Models {
		slugs = append(slugs, m.Slug)
	}
	return slugs, st.FetchedAt
}

// RenameAccount 把内存里号 from 的清单挪到名字 to 下（账号改名后网关调用；数据库里的行由 store.UpdateAccount 一起改）。
// 没拉过清单的号不用管；别的进程改的名由自动补拉兜底。
func (c *Catalog) RenameAccount(from, to string) {
	for _, u := range c.plats {
		u.mu.Lock()
		if a, ok := u.accounts[from]; ok {
			delete(u.accounts, from)
			u.accounts[to] = a
			if b, ok := u.retry[from]; ok {
				delete(u.retry, from)
				u.retry[to] = b
			}
			u.slugs = union(u.accounts)
			u.mu.Unlock()
			c.gen.Add(1)
			continue
		}
		if _, ok := u.retry[from]; ok {
			u.retry[to] = u.retry[from]
			delete(u.retry, from)
		}
		u.mu.Unlock()
	}
}

// accountsOf 是平台 name 当前启用的号，按加入的先后。
func (c *Catalog) accountsOf(name string) []account.Account {
	var out []account.Account
	for _, a := range c.accounts() {
		if a.Platform == name {
			out = append(out, a)
		}
	}
	return out
}

// union 是各账号清单的并集。
func union(accts map[string]*acctModels) map[string]bool {
	out := map[string]bool{}
	for _, a := range accts {
		for _, m := range a.Models {
			out[m.Slug] = true
		}
	}
	return out
}

// ErrUnknownPlatform 是手动同步时点名的平台不存在，或它没有能拉模型清单的执行器。
var ErrUnknownPlatform = errors.New("没有这个平台，或它不能拉模型清单")

// Sync 马上给每个号拉一次清单（有清单的也拉）。name 为空时同步全部平台，否则只同步这一个。
// 同步完返回报告（含每个号的模型清单），按平台名排序。
func (c *Catalog) Sync(ctx context.Context, name string) ([]Report, error) {
	if name != "" {
		u, ok := c.plats[name]
		if !ok {
			return nil, fmt.Errorf("%w：%s", ErrUnknownPlatform, name)
		}
		c.syncOne(ctx, u)
		return []Report{c.report(u, true)}, nil
	}
	for _, u := range c.ordered() {
		c.syncOne(ctx, u)
	}
	return c.Reports(true), nil
}

// ErrUnknownAccount 是手动拉一个号的清单时号不在用：没有这个号、停用着，或它的平台不能拉清单。
var ErrUnknownAccount = errors.New("没有这个号在用（没有、停用着，或它的平台不能拉模型清单）")

// SyncAccount 马上给号 id 拉一次清单（有清单的也拉；管理网页“重新拉清单”、加号后自动拉）。返回这个号的报告（含清单）。
func (c *Catalog) SyncAccount(ctx context.Context, id string) (AccountReport, error) {
	for _, a := range c.accounts() {
		u, ok := c.plats[a.Platform]
		if a.ID != id || !ok {
			continue
		}
		u.run.Lock()
		c.record(ctx, u, a.ID, c.fetch(ctx, u, a))
		u.run.Unlock()
		for _, ar := range c.report(u, true).Accounts {
			if ar.Account == id {
				return ar, nil
			}
		}
	}
	return AccountReport{}, fmt.Errorf("%w：%s", ErrUnknownAccount, id)
}

// ordered 是登记的平台，按名字排。
func (c *Catalog) ordered() []*plat {
	names := make([]string, 0, len(c.plats))
	for name := range c.plats {
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]*plat, 0, len(names))
	for _, name := range names {
		out = append(out, c.plats[name])
	}
	return out
}

// syncOne 给平台当前的每个号拉一次清单（手动同步）。删掉的号的清单一起去掉。
func (c *Catalog) syncOne(ctx context.Context, u *plat) {
	u.run.Lock()
	defer u.run.Unlock()
	accts := c.accountsOf(u.name)
	live := map[string]bool{}
	for _, a := range accts {
		live[a.ID] = true
		c.record(ctx, u, a.ID, c.fetch(ctx, u, a))
	}
	u.mu.Lock()
	for id := range u.accounts {
		if !live[id] {
			delete(u.accounts, id) // 删掉的号
		}
	}
	for id := range u.retry {
		if !live[id] {
			delete(u.retry, id)
		}
	}
	u.slugs = union(u.accounts)
	u.mu.Unlock()
	c.gen.Add(1)
}

// Run 自动补拉，阻塞到 ctx 结束：每个登记的平台一个循环，每 fillEvery 看一次（fill）。
func (c *Catalog) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, u := range c.plats {
		wg.Go(func() {
			t := time.NewTicker(fillEvery)
			defer t.Stop()
			for {
				c.fill(ctx, u)
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		})
	}
	wg.Wait()
}

// fill 给平台还没有清单的号各拉一次：从没拉成过、也不在退避里的。
// 号还没进快照（刚加的号，最多等 1 秒）时这次跳过，不算失败，下一轮再看。
func (c *Catalog) fill(ctx context.Context, u *plat) {
	for _, a := range c.accountsOf(u.name) {
		if ctx.Err() != nil {
			return
		}
		if !c.due(u, a) {
			continue
		}
		if _, ok := c.client(a); !ok {
			continue
		}
		u.run.Lock()
		if c.due(u, a) { // 等锁时手动同步可能已经拉过
			c.record(ctx, u, a.ID, c.fetch(ctx, u, a))
		}
		u.run.Unlock()
	}
}

// due 报告号 id 现在该不该自动拉：还没有清单，也不在退避里。
func (c *Catalog) due(u *plat, acct account.Account) bool {
	id := acct.ID
	u.mu.RLock()
	defer u.mu.RUnlock()
	if a := u.accounts[id]; a != nil && a.Gen != acct.Gen {
		return true
	}
	if a := u.accounts[id]; a != nil && !a.FetchedAt.IsZero() {
		return false
	}
	b, ok := u.retry[id]
	return !ok || !c.now().Before(b.next)
}

// record 记下一个号这次拉的结果，写进数据库。失败时保留上次的清单；这个号还没有清单时退避（见 retryFirst）。
func (c *Catalog) record(ctx context.Context, u *plat, id string, a *acctModels) {
	u.mu.Lock()
	if old := u.accounts[id]; old != nil && old.Gen != a.Gen {
		delete(u.retry, id)
	} else if a.Error != "" && old != nil {
		a.Models, a.FetchedAt = old.Models, old.FetchedAt
	}
	u.accounts[id] = a
	switch {
	case !a.FetchedAt.IsZero():
		delete(u.retry, id)
	default:
		b := u.retry[id]
		b.failures++
		b.next = c.now().Add(retryWait(b.failures))
		u.retry[id] = b
	}
	u.slugs = union(u.accounts)
	u.mu.Unlock()
	c.gen.Add(1)
	c.saveModels(ctx, u.name, id, a)
}

// retryWait 是连着失败 n 次后等多久：retryFirst 起每次翻倍，最多 retryMax。例子：2、4、8、16、30、30 分钟。
func retryWait(n int) time.Duration {
	w := retryFirst
	for i := 1; i < n && w < retryMax; i++ {
		w *= 2
	}
	return min(w, retryMax)
}

// saveModels 把一个号的清单写进数据库。写不了只记 Warn：内存里的照样用。
func (c *Catalog) saveModels(ctx context.Context, platform, id string, a *acctModels) {
	b, err := json.Marshal(a.Models)
	if err == nil {
		err = c.st.SaveAccountModels(ctx, store.AccountModels{Account: id, Gen: a.Gen, Models: b, FetchedAt: a.FetchedAt, Error: a.Error})
	}
	if err != nil {
		c.log.Warn("模型清单没写进数据库", "platform", platform, "account", id, "err", err)
	}
}

// fetch 拉一个账号的模型清单。号现在没在用（取不到它的客户端）时这次不拉，记成失败（保留上次的清单）。
func (c *Catalog) fetch(ctx context.Context, u *plat, a account.Account) *acctModels {
	ms, err := c.list(ctx, u, a)
	if err != nil {
		c.log.Warn("拉模型清单失败，保留这个号上次的清单", "platform", u.name, "account", a.ID, "err", err)
		return &acctModels{Gen: a.Gen, Error: err.Error()}
	}
	slices.SortStableFunc(ms, func(x, y cred.ModelEntry) int { return x.Priority - y.Priority })
	return &acctModels{Gen: a.Gen, Models: ms, FetchedAt: c.now()}
}

// list 用号自己的客户端拉清单，最多 callTimeout。
func (c *Catalog) list(ctx context.Context, u *plat, a account.Account) ([]cred.ModelEntry, error) {
	cl, ok := c.client(a)
	if !ok {
		return nil, fmt.Errorf("账号 %s 不可用", a.ID)
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return u.lister.Models(ctx, a.View(), cl)
}
