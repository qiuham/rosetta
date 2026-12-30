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
	ReasonModelMissing    Reason = "model_missing"
)

// reasons 是认识的冷却原因。
var reasons = map[Reason]bool{
	ReasonWindowExhausted: true, ReasonRateLimited: true, ReasonAuth: true,
	ReasonCapacity: true, ReasonManual: true, ReasonDisabled: true, ReasonModelMissing: true,
}

// ParseReason 检查规则里写的冷却原因。不认识的返回 false。
// 例子：ParseReason("window_exhausted") 返回 ReasonWindowExhausted, true。
func ParseReason(s string) (Reason, bool) {
	r := Reason(s)
	return r, reasons[r]
}

// Cooldown 是一条冷却记录。Model 为空是整个账号；非空只冷却这个路由键（模型）。
type Cooldown struct {
	Account string
	Gen     uint64 // 账号的世代（account.Account.Gen）：同名重建的号不沿用旧号的冷却；0 表示不知道
	Model   string
	Until   time.Time
	Reason  Reason
	Rule    string // 哪条 error 规则定的
	Level   int    // 连续退避级数（0 表示不是退避）
}

type coolKey struct {
	account string
	gen     uint64
	model   string
}

func keyOf(c Cooldown) coolKey { return coolKey{c.Account, c.Gen, c.Model} }

// Pool 是账号池。并发安全。账号表不存在这里：每个请求从数据库读进内存的那份（store.Roster）传进来。
type Pool struct {
	now   func() time.Time
	probe func(account.Account) bool // 见 SetProbe；nil 表示不查
	saved CooldownStore              // 见 Persist；nil 表示只在内存里
	log   *slog.Logger
	mu    sync.Mutex
	cool  map[coolKey]Cooldown // 按（账号，世代，模型）记；model 空是整个账号
	next  map[string]int       // 每个平台轮到第几个账号

	// 和存储同步（见 syncEvery）。seq 是本进程改冷却的次数；mod 记每条冷却最后一次在本进程改时的 seq：
	// 重读开始以后本进程又改过的条目不拿读到的盖（读的时候本进程的新冷却可能还没写进存储）。
	seq    uint64
	mod    map[coolKey]uint64
	levels map[coolKey]int // 连续退避级数；成功后清零，冷却暂时到期也保留

	persistMu sync.Mutex // 同一时刻只写一条冷却到存储；写入时总是取内存里的最新状态，避免旧请求把新级数/时刻覆盖回去
	synced    time.Time
	syncing   bool
}

// New 建一个账号池。now 为 nil 时用 time.Now。
func New(now func() time.Time) *Pool {
	if now == nil {
		now = time.Now
	}
	return &Pool{now: now, cool: map[coolKey]Cooldown{}, next: map[string]int{}, mod: map[coolKey]uint64{}, levels: map[coolKey]int{}}
}

// SetProbe 设一个检查函数：挑号时碰上因“令牌不可用”（ReasonAuth）在冷却的账号，先问它一次，
// 它说能用就撤掉冷却、挑这个号。组装根把它接到执行器的 Check 上：人工改好凭据文件以后不用重启。
// 例子：cx02 的凭据文件写错路径被冷却 8 天，改好文件后下一个请求就能挑到 cx02。
// 要在开始处理请求之前调用。
func (p *Pool) SetProbe(f func(account.Account) bool) { p.probe = f }

// CooldownStore 存冷却。store.Store 满足它。
type CooldownStore interface {
	SaveCooldown(ctx context.Context, c store.Cooldown) error
	ClearCooldowns(ctx context.Context, account string, gen uint64) error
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
		k := coolKey{c.Account, c.Gen, c.Model}
		p.cool[k] = fromStore(c)
		if c.Level > 0 {
			p.levels[k] = c.Level
		}
	}
	p.synced = p.now()
	return nil
}

func fromStore(c store.Cooldown) Cooldown {
	return Cooldown{Account: c.Account, Gen: c.Gen, Model: c.Model, Until: c.Until, Reason: Reason(c.Reason), Rule: c.Rule, Level: c.Level}
}

// touch 记本进程改了 key 的冷却（拿着 mu 调用）。
func (p *Pool) touch(k coolKey) {
	p.seq++
	p.mod[k] = p.seq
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
	fresh := make(map[coolKey]bool, len(cs))
	for _, c := range cs {
		k := coolKey{c.Account, c.Gen, c.Model}
		fresh[k] = true
		if p.mod[k] <= from {
			p.cool[k] = fromStore(c)
			if c.Level > 0 {
				p.levels[k] = c.Level
			} else {
				delete(p.levels, k)
			}
		}
	}
	for k := range p.cool {
		if !fresh[k] && p.mod[k] <= from {
			delete(p.cool, k)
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

// Pick 从 accts（同一个平台的号，按加入的先后）里轮流挑一个：跳过 exclude 里的、跳过在冷却的。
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
	up := accts[0].Platform
	var lifted *Cooldown // 查过凭据提前撤掉的冷却：放开锁以后在存储里也撤掉
	defer func() {
		if lifted != nil {
			p.persist(keyOf(*lifted), &Cooldown{Account: lifted.Account, Gen: lifted.Gen, Until: now, Reason: lifted.Reason, Rule: lifted.Rule})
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
		k := coolKey{a.ID, a.Gen, ""}
		if c, ok := p.cool[k]; ok {
			if now.Before(c.Until) && !(c.Reason == ReasonAuth && p.probe != nil && p.probe(a)) {
				if earliest == nil || c.Until.Before(earliest.Until) {
					earliest = &c
				}
				continue
			}
			if now.Before(c.Until) {
				lifted = &c
				p.touch(k)
			}
			delete(p.cool, k)
		}
		p.next[up] = (start + i + 1) % n
		return a, nil
	}
	if earliest == nil {
		return account.Account{}, ErrAllExcluded
	}
	return account.Account{}, &AllCoolingError{Until: earliest.Until, Reason: earliest.Reason}
}

// Cool 冷却一个账号或这个账号的一个模型。同一条只延长不缩短；超过 MaxCooldown 截到 MaxCooldown。
// Until 不晚于现在的记录不生效。生效的冷却写进存储（Persist 给了的话）。
func (p *Pool) Cool(c Cooldown) {
	now := p.now()
	if !c.Until.After(now) {
		return
	}
	if limit := now.Add(MaxCooldown); c.Until.After(limit) {
		c.Until = limit
	}
	k := keyOf(c)
	p.mu.Lock()
	if old, ok := p.cool[k]; ok && !c.Until.After(old.Until) {
		p.mu.Unlock()
		return
	}
	p.cool[k] = c
	p.touch(k)
	p.mu.Unlock()
	p.persist(k, nil)
}

// CoolBackoff 按这个账号/模型连续失败的次数做指数退避：base × 2^(次数-1)，不超过 max 和 MaxCooldown。
// 已经在这条冷却里（并发失败）不重复升级。级数存在内存里，也随生效的冷却写进 store；成功后 ResetLevel 清零并落库，
// 重启时从没到期冷却的 level 恢复。
func (p *Pool) CoolBackoff(c Cooldown, base, max time.Duration) {
	if base <= 0 {
		base = time.Second
	}
	if max <= 0 {
		max = 30 * time.Minute
	}
	now := p.now()
	k := keyOf(c)
	p.mu.Lock()
	if old, ok := p.cool[k]; ok && old.Until.After(now) {
		p.mu.Unlock()
		return
	}
	p.levels[k]++
	level := p.levels[k]
	d := base
	for i := 1; i < level && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	c.Until = now.Add(d)
	if limit := now.Add(MaxCooldown); c.Until.After(limit) {
		c.Until = limit
	}
	c.Level = level
	// 和 Cool 一样：同一条只延长不缩短；这里已持有锁，直接写内存，解锁后落库。
	if old, ok := p.cool[k]; ok && !c.Until.After(old.Until) {
		p.mu.Unlock()
		return
	}
	p.cool[k] = c
	p.touch(k)
	p.mu.Unlock()
	p.persist(k, nil)
}

// ResetLevel 清掉这个账号（世代 gen）和这个模型的连续退避级数（这次请求成功后调用）。
func (p *Pool) ResetLevel(account string, gen uint64, model string) {
	if account == "" {
		return
	}
	keys := []coolKey{{account, gen, ""}}
	if model != "" {
		keys = append(keys, coolKey{account, gen, model})
	}
	var changed []Cooldown
	p.mu.Lock()
	for _, k := range keys {
		delete(p.levels, k)
		p.touch(k)
		if c, ok := p.cool[k]; ok && c.Level != 0 {
			c.Level = 0
			p.cool[k] = c
			changed = append(changed, c)
		}
	}
	p.mu.Unlock()
	if len(changed) > 0 {
		for _, c := range changed {
			p.persist(keyOf(c), nil)
		}
	}
}

// persist 把 key 当前的最新状态写进存储（Persist 给了的话）：先串行拿 persistMu，再读内存最新值，避免并发保存乱序
// 把数据库覆盖回旧级数/旧时刻。内存里没有这条时用 fallback（例：提前撤掉冷却时写一条已到期的记录）。
// 存储说没有这一代的号（删了，或删了又加）时内存里的也删掉；别的写失败只记 Warn。
func (p *Pool) persist(k coolKey, fallback *Cooldown) {
	if p.saved == nil {
		return
	}
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	p.mu.Lock()
	c, ok := p.cool[k]
	if !ok && fallback != nil {
		c, ok = *fallback, true
	}
	p.mu.Unlock()
	if !ok {
		return
	}
	err := p.saved.SaveCooldown(context.Background(), store.Cooldown{Account: c.Account, Gen: c.Gen, Model: c.Model, Until: c.Until,
		Reason: string(c.Reason), Rule: c.Rule, Level: c.Level})
	if errors.Is(err, store.ErrNotFound) {
		p.mu.Lock()
		delete(p.cool, k)
		delete(p.levels, k)
		p.mu.Unlock()
		p.log.Info("号已删或已重建，旧号的冷却不算", "account", c.Account, "gen", c.Gen, "model", c.Model)
		return
	}
	if err != nil {
		p.log.Warn("冷却没写进数据库", "account", c.Account, "model", c.Model, "err", err)
	}
}

// Active 返回还没结束的冷却，按账号名、模型排序。给 /healthz 和测试看。
func (p *Pool) Active() []Cooldown {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Cooldown, 0, len(p.cool))
	for k, c := range p.cool {
		if !now.Before(c.Until) {
			delete(p.cool, k)
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Account != out[j].Account {
			return out[i].Account < out[j].Account
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// Sync 离上次从存储重读冷却超过 1 秒时重读一次（别的工作进程定的、撤的冷却 1 秒内看到）。新核心每秒拼快照前调。
func (p *Pool) Sync() { p.sync(p.now()) }

// RenameAccount 把内存里号 from 的冷却和退避级数挪到 to 下（账号改名后网关调用；数据库里的行由 store.UpdateAccount 一起改）。
// 没来得及挪的旧条目会在每秒从数据库重读冷却时清掉。
func (p *Pool) RenameAccount(from, to string) {
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	move := func(k coolKey) coolKey { return coolKey{account: to, gen: k.gen, model: k.model} }
	for k, c := range p.cool {
		if k.account != from {
			continue
		}
		delete(p.cool, k)
		c.Account = to
		p.cool[move(k)] = c
	}
	for k, v := range p.levels {
		if k.account == from {
			delete(p.levels, k)
			p.levels[move(k)] = v
		}
	}
	for k, v := range p.mod {
		if k.account == from {
			delete(p.mod, k)
			p.mod[move(k)] = v
		}
	}
}

// Relieve 提前撤掉一个账号的全部冷却（账号级和按模型的）并清零它的退避级数；例：重新登录或人工启用后。
// 存储里也一起删掉（ClearCooldowns）。没在冷却就什么都不做。
func (p *Pool) Relieve(id string, gen uint64) {
	now := p.now()
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	p.mu.Lock()
	had := false
	for k, c := range p.cool {
		if k.account != id || k.gen != gen {
			continue
		}
		if now.Before(c.Until) {
			had = true
		}
		delete(p.cool, k)
		p.touch(k)
	}
	for k := range p.levels {
		if k.account == id && k.gen == gen {
			delete(p.levels, k)
		}
	}
	p.mu.Unlock()
	if had && p.saved != nil {
		if err := p.saved.ClearCooldowns(context.Background(), id, gen); err != nil {
			p.log.Warn("撤掉账号冷却没写进数据库", "account", id, "err", err)
		}
	}
}

// ForgetGeneration 只清理已重建账号的旧世代，不按名字清掉同名新号的冷却。
func (p *Pool) ForgetGeneration(id string, gen uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	stale := func(k coolKey) bool { return k.account == id && k.gen == gen }
	for k := range p.cool {
		if stale(k) {
			delete(p.cool, k)
		}
	}
	for k := range p.levels {
		if stale(k) {
			delete(p.levels, k)
		}
	}
	for k := range p.mod {
		if stale(k) {
			delete(p.mod, k)
		}
	}
}
