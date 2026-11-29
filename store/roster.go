package store

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"sync"
	"sync/atomic"

	"rosetta/account"
)

// Roster 是某个修订号时的账号、key 和用户的启用状态，读进内存的一份。读出来以后不再改，并发读安全。
// 一个请求从头到尾用同一份。
type Roster struct {
	Revision int64
	accounts []account.Account // 启用的和暂停的（Account.Paused），按加入的先后
	keys     []Key
	enabled  map[string]bool // 用户名 → 启用没有
}

// Accounts 是启用的号和暂停的号（account.Account.Paused 为真），按加入的先后。上游停用的号不在里面。地址（BaseURL）是号自己写的，不是生效的（组装根按配置补）。
// 返回的切片是共用的，调用方不能改。nil 的 Roster 没有号。
func (r *Roster) Accounts() []account.Account {
	if r == nil {
		return nil
	}
	return r.accounts
}

// KeyBySHA256 按 sha256 找客户端 key。比较用固定时间（crypto/subtle），每个 key 都比一遍。
func (r *Roster) KeyBySHA256(sum [32]byte) (Key, bool) {
	var found Key
	ok := false
	for _, k := range r.keys {
		if subtle.ConstantTimeCompare(k.SHA256[:], sum[:]) == 1 && !ok {
			found, ok = k, true
		}
	}
	return found, ok
}

// UserEnabled 报告用户 name 是不是启用的。不认识的名字算停用。nil 的 Roster 没有用户。
func (r *Roster) UserEnabled(name string) bool {
	if r == nil {
		return false
	}
	return r.enabled[name]
}

// RosterLoader 管当前的 Roster：每次 Current 查一次修订号（一个很小的查询），变了才重读账号和 key。
// 所以服务在跑时用命令行加号、删号、加 key，下一个请求就看到。并发安全。
type RosterLoader struct {
	st  Store
	log *slog.Logger
	cur atomic.Pointer[Roster]

	mu      sync.Mutex // 同一时刻只重读一次
	lastErr string     // 上次查数据库的错误；同样的错误只记一次日志
}

// NewRosterLoader 读第一份 Roster。读不了返回错误。log 为 nil 时不写日志。
func NewRosterLoader(ctx context.Context, st Store, log *slog.Logger) (*RosterLoader, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	l := &RosterLoader{st: st, log: log}
	rev, err := st.Revision(ctx)
	if err != nil {
		return nil, err
	}
	r, err := loadRoster(ctx, st, rev)
	if err != nil {
		return nil, err
	}
	l.cur.Store(r)
	return l, nil
}

// Current 返回当前的 Roster。查数据库出错时继续用上一份，记一条 Warn（同样的错误只记一次）。
func (l *RosterLoader) Current(ctx context.Context) *Roster {
	cur := l.cur.Load()
	rev, err := l.st.Revision(ctx)
	if err == nil && rev == cur.Revision {
		return cur
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		if cur = l.cur.Load(); rev == cur.Revision {
			return cur
		}
		var r *Roster
		if r, err = loadRoster(ctx, l.st, rev); err == nil {
			l.cur.Store(r)
			l.lastErr = ""
			return r
		}
	}
	if ctx.Err() == nil && err.Error() != l.lastErr {
		l.lastErr = err.Error()
		l.log.Warn("读不了数据库里的账号和 key，继续用上一份", "err", err)
	}
	return cur
}

func loadRoster(ctx context.Context, st Store, rev int64) (*Roster, error) {
	accts, err := st.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := st.Keys(ctx)
	if err != nil {
		return nil, err
	}
	users, err := st.Users(ctx)
	if err != nil {
		return nil, err
	}
	r := &Roster{Revision: rev, keys: keys, enabled: map[string]bool{}}
	for _, u := range users {
		r.enabled[u.Name] = u.Enabled
	}
	for _, a := range accts {
		if a.Enabled || a.Paused() {
			r.accounts = append(r.accounts, a.Business())
		}
	}
	return r, nil
}
