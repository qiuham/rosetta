package auth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/auth"
	"rosetta/core"
	"rosetta/executor/anthropic"
	"rosetta/executor/oauth"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// 设计稿 5.6 末尾“验收要测的”：同节点并发 100 个 401 只刷新 1 次；两个工作进程同时 401 只刷新 1 次；
// 请求等到期但刷新继续；四类结果各一例；世代变了旧进程拿不到新凭据。（摘除 1 秒内跨进程可见在 app 的测试里。）

// tokenServer 是假的令牌接口：每次刷新换一个新的 refresh token，旧的用过就作废。
type tokenServer struct {
	mu    sync.Mutex
	valid string
	n     int
	calls atomic.Int32
	delay time.Duration
	fail  error // 不为空时刷新回这个错
	why   cred.AuthReason
	used  atomic.Pointer[http.Client] // 刷新请求用的客户端
}

func (s *tokenServer) exchange(_ context.Context, client *http.Client, _ cred.Account, c store.Credential) (store.Credential, cred.AuthReason, error) {
	s.calls.Add(1)
	s.used.Store(client)
	time.Sleep(s.delay)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return store.Credential{}, s.why, s.fail
	}
	if c.RefreshToken != s.valid {
		return store.Credential{}, cred.AuthRelogin, errors.New("invalid_grant: refresh_token_reused")
	}
	s.n++
	s.valid = fmt.Sprintf("test-refresh-%d", s.n)
	return store.Credential{AccessToken: fmt.Sprintf("test-access-%d", s.n), RefreshToken: s.valid,
		ExpiresAt: time.Now().Add(time.Hour)}, "", nil
}

// tokens 是一个“进程”里的 OAuth 号凭据来源（同执行器的做法：oauth.Tokens）。
type tokens struct{ t *oauth.Tokens }

func (p tokens) Credential(ctx context.Context, a cred.Account, client *http.Client) (core.Credential, error) {
	c, err := p.t.Token(ctx, a, client)
	if err != nil {
		return core.Credential{}, err
	}
	return core.Credential{Version: cred.VersionOf(c.AccessToken), Header: core.Header{{Name: "Authorization", Value: "Bearer " + c.AccessToken}}}, nil
}

func (p tokens) RefreshVersion(ctx context.Context, a cred.Account, v uint64, client *http.Client) error {
	return p.t.RefreshVersion(ctx, a, v, client)
}

var cx01 = account.Account{ID: "cx01", Platform: "openai", InferenceSlot: "oauth", Auth: account.AuthOAuth, Gen: 7}

// cl01 是 cx01 所在节点自己的客户端（网关里是 core.Server.NodeClient 给的）。
var cl01 = &http.Client{}

// env 是一个数据库文件，开 n 次（交班时新旧两个进程各开一次），每个“进程”一份 auth.Credentials。
type env struct {
	srv   *tokenServer
	procs []*auth.Credentials
}

func newEnv(t *testing.T, n int, srv *tokenServer) *env {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rosetta.db")
	e := &env{srv: srv}
	for i := range n {
		db, err := sqlite.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if i == 0 {
			if err := db.AddAccount(ctx, store.Account{ID: cx01.ID, Platform: cx01.Platform, Auth: cx01.Auth, Enabled: true},
				store.Credential{AccessToken: "test-access-0", RefreshToken: "test-refresh-0", ExpiresAt: time.Now().Add(time.Hour),
					State: store.StateOK}); err != nil {
				t.Fatal(err)
			}
		}
		p := tokens{oauth.New(oauth.Options{Creds: db, TokenRules: cred.TokenRules{Exchange: srv.exchange, Skew: func(cred.Account) time.Duration { return time.Minute }}})}
		e.procs = append(e.procs, auth.New(func(node string) (account.Account, auth.Provider, *http.Client, bool) {
			return cx01, p, cl01, node == cx01.ID
		}, nil))
	}
	return e
}

var v0 = cred.VersionOf("test-access-0")

// 同一节点并发 100 个 401：只刷新 1 次，大家都拿到新的一版。
func TestConcurrent401(t *testing.T) {
	e := newEnv(t, 1, &tokenServer{valid: "test-refresh-0", delay: 50 * time.Millisecond})
	var wg sync.WaitGroup
	res := make([]core.InvalidResult, 100)
	for i := range res {
		wg.Go(func() { res[i] = e.procs[0].Invalid(context.Background(), "cx01", cx01.Gen, v0) })
	}
	wg.Wait()
	for i, r := range res {
		if r.Kind != core.Fresh || r.Cred.Version != cred.VersionOf("test-access-1") {
			t.Fatalf("第 %d 个：%+v", i, r.Kind)
		}
	}
	if n := e.srv.calls.Load(); n != 1 {
		t.Fatalf("刷新了 %d 次，要 1 次", n)
	}
	if e.srv.used.Load() != cl01 {
		t.Fatal("刷新没用 Lookup 给的这个节点的客户端")
	}
	// 刷新以后才到的 401（还拿着旧版本）：直接给新的，不再刷新。
	if r := e.procs[0].Invalid(context.Background(), "cx01", cx01.Gen, v0); r.Kind != core.Fresh || e.srv.calls.Load() != 1 {
		t.Fatalf("迟到的 401：%v，刷新 %d 次", r.Kind, e.srv.calls.Load())
	}
}

// 两个工作进程（各开一次数据库）同时 401：数据库租约保证只刷新 1 次，两边都拿到新的一版。
func TestTwoProcesses401(t *testing.T) {
	e := newEnv(t, 2, &tokenServer{valid: "test-refresh-0", delay: 100 * time.Millisecond})
	var wg sync.WaitGroup
	res := make([]core.InvalidResult, 2)
	for i, c := range e.procs {
		wg.Go(func() { res[i] = c.Invalid(context.Background(), "cx01", cx01.Gen, v0) })
	}
	wg.Wait()
	for i, r := range res {
		if r.Kind != core.Fresh || r.Cred.Version != cred.VersionOf("test-access-1") {
			t.Errorf("进程 %d：%v", i, r.Kind)
		}
	}
	if n := e.srv.calls.Load(); n != 1 {
		t.Fatalf("刷新了 %d 次，要 1 次", n)
	}
}

// 请求只等到自己的期限（核心给的 CredentialWait）就走；刷新本身不跟着取消，做完以后下一个请求拿到新的一版。
func TestWaitExpiresRefreshContinues(t *testing.T) {
	e := newEnv(t, 1, &tokenServer{valid: "test-refresh-0", delay: 400 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	r := e.procs[0].Invalid(ctx, "cx01", cx01.Gen, v0)
	if r.Kind != core.Later || time.Since(t0) > 300*time.Millisecond {
		t.Fatalf("要按时放弃等（Later）：%v，等了 %v", r.Kind, time.Since(t0))
	}
	time.Sleep(600 * time.Millisecond)
	c, err := e.procs[0].Get(context.Background(), "cx01", cx01.Gen)
	if err != nil || c.Version != cred.VersionOf("test-access-1") {
		t.Fatalf("刷新要照常做完：%v", err)
	}
	if n := e.srv.calls.Load(); n != 1 {
		t.Fatalf("刷新了 %d 次，要 1 次", n)
	}
}

// 四类结果各一例：Fresh、Later（网络错，refresh token 还能再用：摘除到下次刷新的时刻）、Relogin（invalid_grant）、NoRefresh（api key）。
func TestFourKinds(t *testing.T) {
	ctx := context.Background()
	fresh := newEnv(t, 1, &tokenServer{valid: "test-refresh-0"})
	if r := fresh.procs[0].Invalid(ctx, "cx01", cx01.Gen, v0); r.Kind != core.Fresh {
		t.Errorf("Fresh：%v", r.Kind)
	}
	later := newEnv(t, 1, &tokenServer{valid: "test-refresh-0", fail: fmt.Errorf("%w：连不上", cred.ErrReusable)})
	if r := later.procs[0].Invalid(ctx, "cx01", cx01.Gen, v0); r.Kind != core.Later ||
		time.Until(r.RetryAfter) < oauth.RetryLater-time.Minute || time.Until(r.RetryAfter) > oauth.RetryLater {
		t.Errorf("Later（换节点，摘除到 %v 后再刷）：%v %v", oauth.RetryLater, r.Kind, r.RetryAfter)
	}
	if _, err := later.procs[0].Get(ctx, "cx01", cx01.Gen); err != nil {
		t.Errorf("旧令牌还没过期，Get 应先用旧令牌：%v", err)
	}
	relogin := newEnv(t, 1, &tokenServer{valid: "test-refresh-0", fail: errors.New("invalid_grant"), why: cred.AuthRelogin})
	if r := relogin.procs[0].Invalid(ctx, "cx01", cx01.Gen, v0); r.Kind != core.Relogin || time.Until(r.RetryAfter) < 7*24*time.Hour {
		t.Errorf("Relogin（摘除 8 天）：%v %v", r.Kind, r.RetryAfter)
	}
	// api key 号：用真的 anthropic 执行器（凭据从数据库读）。
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	key := account.Account{ID: "an01", Platform: "anthropic", InferenceSlot: "api_key", Auth: account.AuthAPIKey, Gen: 1}
	if err := db.AddAccount(ctx, store.Account{ID: key.ID, Platform: key.Platform, Auth: key.Auth, Enabled: true},
		store.Credential{AccessToken: "sk-test", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	ex := anthropic.New(anthropic.Options{Creds: db, NewTokens: oauth.Maker(db, nil)})
	c := auth.New(func(string) (account.Account, auth.Provider, *http.Client, bool) { return key, ex, nil, true }, nil)
	cr, err := c.Get(ctx, "an01", 1)
	if err != nil || len(cr.Header) != 1 || cr.Header[0].Name != "X-Api-Key" {
		t.Fatalf("api key 号的凭据：%v %v", cr.Header, err)
	}
	if r := c.Invalid(ctx, "an01", 1, cr.Version); r.Kind != core.NoRefresh || r.RetryAfter.IsZero() {
		t.Errorf("NoRefresh：%v %v", r.Kind, r.RetryAfter)
	}
}

// 世代变了（账号删了又加）：拿旧世代来取的旧工作进程拿不到新凭据，摘除也只记在旧世代上。
func TestGenerationChanged(t *testing.T) {
	e := newEnv(t, 1, &tokenServer{valid: "test-refresh-0"})
	ctx := context.Background()
	if _, err := e.procs[0].Get(ctx, "cx01", cx01.Gen); err != nil {
		t.Fatal(err)
	}
	_, err := e.procs[0].Get(ctx, "cx01", cx01.Gen-1)
	var ce *core.CredError
	if !errors.As(err, &ce) || ce.Kind != core.Later {
		t.Fatalf("旧世代要拿不到：%v", err)
	}
	if r := e.procs[0].Invalid(ctx, "cx01", cx01.Gen-1, v0); r.Kind == core.Fresh || e.srv.calls.Load() != 0 {
		t.Fatalf("旧世代不该刷新：%v", r.Kind)
	}
	if _, err := e.procs[0].Get(ctx, "nope", 1); !errors.As(err, &ce) {
		t.Fatalf("没有的账号：%v", err)
	}
}

// 凭据读不了、令牌不可用：Get 返回的错误分成摘除 10 分钟（Later）和 8 天（Relogin）（以前示例配置的两条规则）。
func TestGetErrors(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	srv := &tokenServer{}
	p := tokens{oauth.New(oauth.Options{Creds: db, TokenRules: cred.TokenRules{Exchange: srv.exchange, Skew: func(cred.Account) time.Duration { return time.Minute }}})}
	c := auth.New(func(string) (account.Account, auth.Provider, *http.Client, bool) { return cx01, p, cl01, true }, nil)
	_, err = c.Get(ctx, "cx01", cx01.Gen) // 数据库里没有凭据
	var ce *core.CredError
	if !errors.As(err, &ce) || ce.Kind != core.Later || time.Until(ce.Until) > auth.MissingFor {
		t.Fatalf("凭据读不了：%v", err)
	}
	if err := db.AddAccount(ctx, store.Account{ID: cx01.ID, Platform: cx01.Platform, Auth: cx01.Auth, Enabled: true},
		store.Credential{AccessToken: "a", RefreshToken: "r", State: store.StateRelogin}); err != nil {
		t.Fatal(err)
	}
	_, err = c.Get(ctx, "cx01", cx01.Gen)
	if !errors.As(err, &ce) || ce.Kind != core.Relogin || time.Until(ce.Until) < 7*24*time.Hour {
		t.Fatalf("要重新登录：%v", err)
	}
}

// bgProv 是能后台刷新的假 Provider：Refresh 卡住等测试放行，记下拿到的 ctx。
type bgProv struct {
	started chan struct{}
	release chan struct{}
	done    chan struct{}
	ctx     context.Context
}

func (p *bgProv) Credential(context.Context, cred.Account, *http.Client) (core.Credential, error) {
	return core.Credential{}, nil
}
func (p *bgProv) RefreshVersion(context.Context, cred.Account, uint64, *http.Client) error {
	return nil
}
func (p *bgProv) NextRefresh(context.Context, cred.Account) (time.Time, bool) {
	return time.Now().Add(-time.Hour), true
}
func (p *bgProv) Refresh(ctx context.Context, _ cred.Account, _ *http.Client, _ bool) error {
	p.ctx = ctx
	close(p.started)
	<-p.release
	close(p.done)
	return nil
}

// 后台刷新开始以后，调用方的 ctx 取消（进程退出、交班）不能把刷新一起取消：刷新要自己做完。
func TestRefreshDueDetachedContext(t *testing.T) {
	p := &bgProv{started: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	a := account.Account{ID: "bg01", Platform: "p", InferenceSlot: "oauth", Auth: account.AuthOAuth, Gen: 1}
	c := auth.New(func(string) (account.Account, auth.Provider, *http.Client, bool) { return a, p, cl01, true }, nil)
	ctx, cancel := context.WithCancel(context.Background())
	c.RefreshDue(ctx, []string{"bg01"})
	<-p.started
	cancel()
	select {
	case <-p.done:
		t.Fatal("调用方取消后刷新不该跟着结束")
	case <-time.After(50 * time.Millisecond):
	}
	close(p.release)
	<-p.done
	if p.ctx.Err() != nil {
		t.Fatalf("刷新的 ctx 被调用方取消了：%v", p.ctx.Err())
	}
}
