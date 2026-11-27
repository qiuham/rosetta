// Package pool 管上游账号的选择和冷却。冷却在内存里查；给了存储（Persist）时每次冷却也写进数据库，
// 启动时读回没到期的，以后每隔 syncEvery 重读一次（交班时新旧两个进程共用一个库，互相看得到对方定的、撤的冷却）。
// 不做粘性会话、并发上限。
package pool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"rosetta/account"
	"rosetta/store"
)

// MaxCooldown 是冷却的上限：8 天（待定问题第 11 条的推荐）。
const MaxCooldown = 8 * 24 * time.Hour

// syncEvery：挑号时离上次从存储重读冷却超过这么久，就再读一次（一次查询，只有一个请求去读，别的照用内存里的）。
// 存储里每个号只留最后写的那条冷却，所以它是几个进程共同的结果：别的进程定的冷却、撤的冷却（到期时刻写成现在）
// 最多晚这么久生效。
const syncEvery = time.Second

// Reason 是冷却原因。
type Reason string

// 冷却原因。
const (
	ReasonWindowExhausted Reason = "window_exhausted" // 额度窗口用完，例如 usage_limit_reached
	ReasonRateLimited     Reason = "rate_limited"
	ReasonAuth            Reason = "auth" // 令牌不可用，要重新登录或人工看
	ReasonCapacity        Reason = "capacity"
	ReasonManual          Reason = "manual"
	ReasonDisabled        Reason = "disabled" // 上游说号被停用（封号）：号已停用，等人工启用
)

// reasons 是认识的冷却原因。
var reasons = map[Reason]bool{
	ReasonWindowExhausted: true, ReasonRateLimited: true, ReasonAuth: true,
	ReasonCapacity: true, ReasonManual: true, ReasonDisabled: true,
}

// ParseReason 检查规则里写的冷却原因。不认识的返回 false。
// 例子：ParseReason("window_exhausted") 返回 ReasonWindowExhausted, true。
func ParseReason(s string) (Reason, bool) {
	r := Reason(s)
	return r, reasons[r]
}

// Cooldown 是一条冷却记录。
type Cooldown struct {
	Account string
	Until   time.Time
	Reason  Reason
	Rule    string // 哪条 error 规则定的
}

// Pool 是账号池。并发安全。账号表不存在这里：每个请求从数据库读进内存的那份（store.Roster）传进来。
type Pool struct {
	now   func() time.Time
	probe func(account.Account) bool // 见 SetProbe；nil 表示不查
	saved CooldownStore              // 见 Persist；nil 表示只在内存里
	log   *slog.Logger
	mu    sync.Mutex
	cool  map[string]Cooldown // 按账号名
	next  map[string]int      // 每个上游轮到第几个账号

	// 和存储同步（见 syncEvery）。seq 是本进程改冷却的次数；mod 记每个号最后一次在本进程改时的 seq：
	// 重读开始以后本进程又改过的号不拿读到的盖（读的时候本进程的新冷却可能还没写进存储）。
	seq     uint64
	mod     map[string]uint64
	synced  time.Time
	syncing bool
}

// New 建一个账号池。now 为 nil 时用 time.Now。
func New(now func() time.Time) *Pool {
	if now == nil {
		now = time.Now
	}
	return &Pool{now: now, cool: map[string]Cooldown{}, next: map[string]int{}, mod: map[string]uint64{}}
}

// SetProbe 设一个检查函数：挑号时碰上因“令牌不可用”（ReasonAuth）在冷却的账号，先问它一次，
// 它说能用就撤掉冷却、挑这个号。组装根把它接到执行器的 Check 上：人工改好凭据文件以后不用重启。
// 例子：cx02 的凭据文件写错路径被冷却 8 天，改好文件后下一个请求就能挑到 cx02。
// 要在开始处理请求之前调用。
func (p *Pool) SetProbe(f func(account.Account) bool) { p.probe = f }

// CooldownStore 存冷却。store.Store 满足它。
type CooldownStore interface {
	SaveCooldown(ctx context.Context, c store.Cooldown) error
	Cooldowns(ctx context.Context, now time.Time) ([]store.Cooldown, error)
}

// Persist 读回 st 里没到期的冷却，以后每次冷却都写进 st（写失败只记 Warn，内存里照样冷却）。
// 要在开始处理请求之前调用。log 为 nil 时不写日志。
func (p *Pool) Persist(ctx context.Context, st CooldownStore, log *slog.Logger) error {
	cs, err := st.Cooldowns(ctx, p.now())
	if err != nil {
		return fmt.Errorf("读回冷却：%w", err)
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	p.saved, p.log = st, log
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range cs {
		p.cool[c.Account] = fromStore(c)
	}
	p.synced = p.now()
	return nil
}

func fromStore(c store.Cooldown) Cooldown {
	return Cooldown{Account: c.Account, Until: c.Until, Reason: Reason(c.Reason), Rule: c.Rule}
}

// touch 记本进程改了 id 的冷却（拿着 mu 调用）。
func (p *Pool) touch(id string) {
	p.seq++
	p.mod[id] = p.seq
}

// sync 离上次重读超过 syncEvery 时从存储重读冷却：存储里有的按存储的，存储里没有（已到期、被撤掉）的删掉；
// 重读开始以后本进程改过的号不动。同时只有一个调用方去读。读失败只记 Warn，内存里的照用。
func (p *Pool) sync(now time.Time) {
	if p.saved == nil {
		return
	}
	p.mu.Lock()
	if p.syncing || now.Sub(p.synced) < syncEvery {
		p.mu.Unlock()
		return
	}
	p.syncing = true
	from := p.seq
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	cs, err := p.saved.Cooldowns(ctx, now)
	cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.syncing, p.synced = false, now
	if err != nil {
		p.log.Warn("从数据库重读冷却失败", "err", err)
		return
	}
	fresh := make(map[string]bool, len(cs))
	for _, c := range cs {
		fresh[c.Account] = true
		if p.mod[c.Account] <= from {
			p.cool[c.Account] = fromStore(c)
		}
	}
	for id := range p.cool {
		if !fresh[id] && p.mod[id] <= from {
			delete(p.cool, id)
		}
	}
}

// Now 返回账号池的当前时刻。pipeline 算冷却时刻时用它，测试能换时钟。
func (p *Pool) Now() time.Time { return p.now() }

// ErrNoAccount：这个上游在配置里一个账号都没有。
var ErrNoAccount = errors.New("没有可用的账号")

// ErrAllExcluded：账号都在本请求里失败过（被排除）。pipeline 这时回最后一次真实的上游错误。
var ErrAllExcluded = errors.New("账号都在本请求里失败过")

// AllCoolingError：没被排除的账号都在冷却。Until 是最早结束冷却的时刻。
type AllCoolingError struct {
	Until  time.Time
	Reason Reason
}

func (e *AllCoolingError) Error() string {
	return fmt.Sprintf("账号都在冷却，最早 %s 恢复（%s）", e.Until.Format(time.RFC3339), e.Reason)
}

// Pick 从 accts（同一个插件的号，按加入的先后）里轮流挑一个：跳过 exclude 里的、跳过在冷却的。
// 失败时返回 ErrNoAccount、ErrAllExcluded 或 *AllCoolingError。
// 没被排除的账号一个都没有时返回 ErrAllExcluded（本请求里已经有真实错误可回）。
// 例子：cx01、cx02 两个号，cx01 在冷却，就挑 cx02。
func (p *Pool) Pick(accts []account.Account, exclude map[string]bool) (account.Account, error) {
	n := len(accts)
	if n == 0 {
		return account.Account{}, ErrNoAccount
	}
	now := p.now()
	p.sync(now)
	up := accts[0].Plugin
	var lifted *Cooldown // 查过凭据提前撤掉的冷却：放开锁以后在存储里也撤掉
	defer func() {
		if lifted != nil {
			p.save(Cooldown{Account: lifted.Account, Until: now, Reason: lifted.Reason, Rule: lifted.Rule})
		}
	}()
	p.mu.Lock()
	defer p.mu.Unlock()
	start := p.next[up] % n
	var earliest *Cooldown
	for i := range n {
		a := accts[(start+i)%n]
		if exclude[a.ID] {
			continue
		}
		if c, ok := p.cool[a.ID]; ok {
			if now.Before(c.Until) && !(c.Reason == ReasonAuth && p.probe != nil && p.probe(a)) {
				if earliest == nil || c.Until.Before(earliest.Until) {
					earliest = &c
				}
				continue
			}
			if now.Before(c.Until) {
				lifted = &c
				p.touch(a.ID)
			}
			delete(p.cool, a.ID)
		}
		p.next[up] = (start + i + 1) % n
		return a, nil
	}
	if earliest == nil {
		return account.Account{}, ErrAllExcluded
	}
	return account.Account{}, &AllCoolingError{Until: earliest.Until, Reason: earliest.Reason}
}

// Cool 冷却一个账号。同一个账号只延长不缩短；超过 MaxCooldown 截到 MaxCooldown。
// Until 不晚于现在的记录不生效。生效的冷却写进存储（Persist 给了的话）。
func (p *Pool) Cool(c Cooldown) {
	now := p.now()
	if !c.Until.After(now) {
		return
	}
	if limit := now.Add(MaxCooldown); c.Until.After(limit) {
		c.Until = limit
	}
	p.mu.Lock()
	if old, ok := p.cool[c.Account]; ok && !c.Until.After(old.Until) {
		p.mu.Unlock()
		return
	}
	p.cool[c.Account] = c
	p.touch(c.Account)
	p.mu.Unlock()
	p.save(c)
}

// save 把冷却写进存储（Persist 给了的话）。Until 不晚于现在的记录在存储里等于撤掉。写失败只记 Warn。
func (p *Pool) save(c Cooldown) {
	if p.saved == nil {
		return
	}
	err := p.saved.SaveCooldown(context.Background(), store.Cooldown{Account: c.Account, Until: c.Until, Reason: string(c.Reason), Rule: c.Rule})
	if err != nil {
		p.log.Warn("冷却没写进数据库", "account", c.Account, "err", err)
	}
}

// Active 返回还没结束的冷却，按账号名排序。给 /healthz 和测试看。
func (p *Pool) Active() []Cooldown {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Cooldown, 0, len(p.cool))
	for id, c := range p.cool {
		if !now.Before(c.Until) {
			delete(p.cool, id)
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Account < out[j].Account })
	return out
}

// Sync 离上次从存储重读冷却超过 1 秒时重读一次（别的工作进程定的、撤的冷却 1 秒内看到）。新核心每秒拼快照前调。
func (p *Pool) Sync() { p.sync(p.now()) }

// Relieve 提前撤掉一个账号的冷却（例：令牌不可用的号重新登录过，查过凭据能用了），存储里也撤掉。没在冷却就什么都不做。
func (p *Pool) Relieve(id string) {
	now := p.now()
	p.mu.Lock()
	c, ok := p.cool[id]
	if ok {
		delete(p.cool, id)
		p.touch(id)
	}
	p.mu.Unlock()
	if ok && now.Before(c.Until) {
		p.save(Cooldown{Account: id, Until: now, Reason: c.Reason, Rule: c.Rule})
	}
}
