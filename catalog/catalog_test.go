package catalog

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// stub 是假的执行器拉清单能力（ModelLister）：每个号的清单都能改，失败也能指定。
type stub struct {
	mu      sync.Mutex
	models  map[string][]cred.ModelEntry
	failing map[string]bool
	calls   map[string]int          // 每个号拉了几次
	clients map[string]*http.Client // Models 收到的客户端，按号
}

func (s *stub) Models(_ context.Context, a cred.Account, client *http.Client) ([]cred.ModelEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clients == nil {
		s.clients = map[string]*http.Client{}
	}
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.clients[a.ID] = client
	s.calls[a.ID]++
	if s.failing[a.ID] {
		return nil, errors.New("回 401")
	}
	return s.models[a.ID], nil
}

func (s *stub) set(f func(*stub)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

var t0 = time.Date(2026, 11, 19, 14, 0, 0, 0, time.UTC)

// listed 报告平台 platform 的号的清单并集里有没有 model；known 是并集不空。
func listed(c *Catalog, platform, model string) (has, known bool) {
	u := c.plats[platform]
	u.mu.RLock()
	defer u.mu.RUnlock()
	return u.slugs[model], len(u.slugs) > 0
}

// models 是平台 platform 的号的清单并集，按名字排。
func models(c *Catalog, platform string) []string {
	u := c.plats[platform]
	u.mu.RLock()
	defer u.mu.RUnlock()
	var out []string
	for m := range u.slugs {
		out = append(out, m)
	}
	slices.Sort(out)
	return out
}

// newStore 建一个临时的 SQLite 库，加好 cx01、cx02 两个号。
func newStore(t *testing.T) store.Store {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, id := range []string{"cx01", "cx02"} {
		err := st.AddAccount(context.Background(), store.Account{ID: id, Platform: "openai", Enabled: true},
			store.Credential{AccessToken: "test-access", RefreshToken: "test-refresh", State: store.StateOK})
		if err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func twoAccounts() []account.Account {
	return []account.Account{{ID: "cx01", Platform: "openai"}, {ID: "cx02", Platform: "openai"}}
}

// accountClients 是每个号自己的客户端（网关里是号所在节点的，core.Server.NodeClient）。
var accountClients = map[string]*http.Client{"cx01": {}, "cx02": {}}

func clientOf(a account.Account) (*http.Client, bool) {
	c, ok := accountClients[a.ID]
	return c, ok
}

func newCatalog(st store.Store, now func() time.Time) *Catalog {
	return New(st, twoAccounts, clientOf, nil, now)
}

func entry(slug string) cred.ModelEntry {
	return cred.ModelEntry{Slug: slug, Visibility: "list", Priority: 1, MinVersion: "0.1.0"}
}

func newTwoAccounts(t *testing.T) (*Catalog, *stub) {
	s := &stub{models: map[string][]cred.ModelEntry{
		"cx01": {entry("gpt-6.1-sol")}, "cx02": {entry("gpt-6.2-sol"), entry("codex-auto-review")}}}
	c := newCatalog(newStore(t), func() time.Time { return t0 })
	c.Add(context.Background(), "openai", s)
	return c, s
}

// 手动同步给每个号拉清单，并集含 hide 的；报告带每个号的清单。
func TestSyncModels(t *testing.T) {
	c, _ := newTwoAccounts(t)
	if _, known := listed(c, "openai", "gpt-6.1-sol"); known {
		t.Fatal("还没拉清单，known 应该是假")
	}
	reps, err := c.Sync(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if r := reps[0]; r.Models != 3 || len(r.Accounts) != 2 || r.Accounts[1].Count != 2 || len(r.Accounts[1].Models) != 2 ||
		r.Accounts[0].FetchedAt != "2026-11-19 22:00:00" {
		t.Fatalf("报告：%+v", r)
	}
	for _, m := range []string{"gpt-6.1-sol", "gpt-6.2-sol", "codex-auto-review"} {
		if has, known := listed(c, "openai", m); !has || !known {
			t.Fatalf("并集里应该有 %s", m)
		}
	}
	if ms, at := c.AccountModels(account.Account{ID: "cx02", Platform: "openai"}); strings.Join(ms, ",") != "gpt-6.2-sol,codex-auto-review" || at.IsZero() {
		t.Fatalf("号自己的清单（路由用）：%v %v", ms, at)
	}
	if ms, at := c.AccountModels(account.Account{ID: "cx09", Platform: "openai"}); ms != nil || !at.IsZero() {
		t.Fatalf("没有清单的号：%v %v", ms, at)
	}
}

// 改名：内存里号自己的清单挪到新名字下，并集不变。
func TestRenameAccount(t *testing.T) {
	c, _ := newTwoAccounts(t)
	if _, err := c.Sync(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	c.RenameAccount("cx02", "cx02-new")
	if ms, at := c.AccountModels(account.Account{ID: "cx02-new", Platform: "openai"}); strings.Join(ms, ",") != "gpt-6.2-sol,codex-auto-review" || at.IsZero() {
		t.Fatalf("改名后的清单：%v %v", ms, at)
	}
	if ms, at := c.AccountModels(account.Account{ID: "cx02", Platform: "openai"}); ms != nil || !at.IsZero() {
		t.Fatalf("旧名字不该还有清单：%v %v", ms, at)
	}
	if !slices.Contains(models(c, "openai"), "gpt-6.2-sol") {
		t.Fatalf("并集不该丢：%v", models(c, "openai"))
	}
}

// 某个号拉失败保留上次的清单；点名不存在的平台报错。
func TestSyncFailures(t *testing.T) {
	c, s := newTwoAccounts(t)
	if _, err := c.Sync(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	s.set(func(s *stub) { s.failing = map[string]bool{"cx02": true} })
	if _, err := c.Sync(context.Background(), "openai"); err != nil {
		t.Fatal(err)
	}
	r := c.Reports(false)[0]
	if r.Accounts[1].Count != 2 || r.Accounts[1].Error != "回 401" || r.Accounts[1].Models != nil {
		t.Fatalf("报告：%+v", r)
	}
	if has, _ := listed(c, "openai", "gpt-6.2-sol"); !has {
		t.Fatal("拉失败的号应该保留上次的清单")
	}
	if _, err := c.Sync(context.Background(), "nope"); !errors.Is(err, ErrUnknownPlatform) {
		t.Fatalf("点名不存在的平台应该报错：%v", err)
	}
}

// 数据库：清单写进去；新的 Catalog（相当于重启）读回清单和拉取时刻。
func TestStored(t *testing.T) {
	st := newStore(t)
	s := &stub{models: map[string][]cred.ModelEntry{"cx01": {entry("gpt-6.1-sol")}}}
	ctx := context.Background()
	c := newCatalog(st, func() time.Time { return t0 })
	c.Add(ctx, "openai", s)
	_, _ = c.Sync(ctx, "")
	ms, err := st.AccountModels(ctx)
	if err != nil || len(ms) != 2 || !strings.Contains(string(ms[0].Models), `"slug":"gpt-6.1-sol"`) {
		t.Fatalf("数据库里：%+v（%v）", ms, err)
	}
	c2 := newCatalog(st, nil)
	c2.Add(ctx, "openai", s)
	if has, _ := listed(c2, "openai", "gpt-6.1-sol"); !has {
		t.Fatal("数据库里的清单应该读回来")
	}
	if r := c2.Reports(false)[0]; r.Accounts[0].FetchedAt != "2026-11-19 22:00:00" {
		t.Fatalf("拉取时刻应该读回来：%+v", r)
	}
}

// 自动补拉：没有清单的号拉一次；拉到了以后不再拉（有清单的号不重拉）；新加的号下一轮补上。
func TestFillNewAccounts(t *testing.T) {
	c, s := newTwoAccounts(t)
	u := c.plats["openai"]
	ids := []string{"cx01"}
	c.accounts = func() []account.Account {
		var out []account.Account
		for _, id := range ids {
			out = append(out, account.Account{ID: id, Platform: "openai"})
		}
		return out
	}
	c.fill(context.Background(), u)
	c.fill(context.Background(), u)
	if s.calls["cx01"] != 1 {
		t.Fatalf("没有清单的号应该只拉 1 次：%d", s.calls["cx01"])
	}
	if has, _ := listed(c, "openai", "gpt-6.1-sol"); !has {
		t.Fatal("补拉的清单应该进并集")
	}
	ids = append(ids, "cx02") // 加号（命令行、管理网页加的号，都是数据库里多一个号）
	for range 3 {
		c.fill(context.Background(), u)
	}
	if s.calls["cx01"] != 1 || s.calls["cx02"] != 1 {
		t.Fatalf("新号补拉 1 次，旧号不重拉：%v", s.calls)
	}
}

// 自动补拉失败退避：2、4、8、16、30、30 分钟；没到点不拉；拉成功以后不再拉。手动同步照样拉。
func TestFillBackoff(t *testing.T) {
	now := t0
	c, s := newTwoAccounts(t)
	c.now = func() time.Time { return now }
	s.set(func(s *stub) { s.failing = map[string]bool{"cx01": true} })
	u := c.plats["openai"]
	c.fill(context.Background(), u)
	if s.calls["cx01"] != 1 || s.calls["cx02"] != 1 {
		t.Fatalf("第一轮两个号都拉：%v", s.calls)
	}
	for i, wait := range []time.Duration{2, 4, 8, 16, 30, 30} {
		wait *= time.Minute
		now = now.Add(wait - time.Second)
		c.fill(context.Background(), u)
		if s.calls["cx01"] != i+1 {
			t.Fatalf("第 %d 次失败后等 %s，没到点不该拉：%d 次", i+1, wait, s.calls["cx01"])
		}
		now = now.Add(time.Second)
		c.fill(context.Background(), u)
		if s.calls["cx01"] != i+2 {
			t.Fatalf("第 %d 次失败后等满 %s 该拉：%d 次", i+1, wait, s.calls["cx01"])
		}
	}
	if s.calls["cx02"] != 1 {
		t.Fatalf("拉成功的号不重拉：%d", s.calls["cx02"])
	}
	if _, err := c.Sync(context.Background(), "openai"); err != nil || s.calls["cx01"] != 8 || s.calls["cx02"] != 2 {
		t.Fatalf("手动同步不管退避，全部号都拉：%v %v", s.calls, err)
	}
	s.set(func(s *stub) { s.failing = nil })
	now = now.Add(retryMax)
	c.fill(context.Background(), u)
	now = now.Add(retryMax)
	c.fill(context.Background(), u)
	if s.calls["cx01"] != 9 {
		t.Fatalf("拉成功以后不再拉：%d", s.calls["cx01"])
	}
}

// 重启后补拉：数据库里有清单的号不拉；以前没拉成的号（只有错误、没有清单）马上拉，不等退避。
func TestFillAfterRestart(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	s := &stub{models: map[string][]cred.ModelEntry{"cx01": {entry("gpt-6.1-sol")}, "cx02": {entry("gpt-6.2-sol")}},
		failing: map[string]bool{"cx02": true}}
	c := newCatalog(st, func() time.Time { return t0 })
	c.Add(ctx, "openai", s)
	c.fill(ctx, c.plats["openai"])

	s.set(func(s *stub) { s.failing, s.calls = nil, nil })
	c2 := newCatalog(st, func() time.Time { return t0 })
	c2.Add(ctx, "openai", s)
	c2.fill(ctx, c2.plats["openai"])
	if s.calls["cx01"] != 0 || s.calls["cx02"] != 1 {
		t.Fatalf("重启后只补拉没有清单的号：%v", s.calls)
	}
	if has, _ := listed(c2, "openai", "gpt-6.2-sol"); !has {
		t.Fatal("补拉的清单应该进并集")
	}
}

// 号还没进快照（取不到客户端）时自动补拉跳过，不算失败、不退避；进了快照下一轮就拉。
func TestFillWaitsForSnapshot(t *testing.T) {
	c, s := newTwoAccounts(t)
	c.client = func(account.Account) (*http.Client, bool) { return nil, false }
	u := c.plats["openai"]
	c.fill(context.Background(), u)
	if len(s.calls) != 0 || len(u.retry) != 0 {
		t.Fatalf("没进快照的号不拉、不退避：%v %v", s.calls, u.retry)
	}
	c.client = clientOf
	c.fill(context.Background(), u)
	if s.calls["cx01"] != 1 || s.calls["cx02"] != 1 {
		t.Fatalf("进了快照就拉：%v", s.calls)
	}
}

// Run：启动后自动补拉（每 fillEvery 一轮）。
func TestRun(t *testing.T) {
	c, _ := newTwoAccounts(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ids := models(c, "openai"); len(ids) == 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if ids := models(c, "openai"); len(ids) != 3 {
		t.Fatalf("Run 应该补拉两个号的清单：%v", ids)
	}
}

// 拉清单用每个号自己的客户端；号现在没在用（取不到客户端）时这次不拉、记成失败、保留上次的清单，别的号照拉。
func TestModelsAccountClient(t *testing.T) {
	s := &stub{models: map[string][]cred.ModelEntry{"cx01": {entry("gpt-6.1-sol")}, "cx02": {entry("gpt-6.2-sol")}}}
	c := newCatalog(newStore(t), func() time.Time { return t0 })
	c.Add(context.Background(), "openai", s)
	if _, err := c.Sync(context.Background(), "openai"); err != nil {
		t.Fatal(err)
	}
	if s.clients["cx01"] != accountClients["cx01"] || s.clients["cx02"] != accountClients["cx02"] {
		t.Fatalf("拉清单没用号自己的客户端")
	}
	only1 := func(a account.Account) (*http.Client, bool) { return accountClients["cx01"], a.ID == "cx01" }
	c.client = only1
	s.set(func(s *stub) { s.clients = nil; s.models["cx02"] = []cred.ModelEntry{entry("gpt-6.3-sol")} })
	rs, err := c.Sync(context.Background(), "openai")
	if err != nil {
		t.Fatal(err)
	}
	if _, called := s.clients["cx02"]; called {
		t.Fatal("没在用的号也拉了")
	}
	errs := map[string]string{}
	for _, a := range rs[0].Accounts {
		errs[a.Account] = a.Error
	}
	if !strings.Contains(errs["cx02"], "不可用") || errs["cx01"] != "" {
		t.Fatalf("号的错误：%q", errs)
	}
	if ids := models(c, "openai"); strings.Join(ids, ",") != "gpt-6.1-sol,gpt-6.2-sol" {
		t.Fatalf("没在用的号要保留上次的清单：%v", ids)
	}
}

func TestRecreatedAccountRefetches(t *testing.T) {
	c, s := newTwoAccounts(t)
	ctx := context.Background()
	u := c.plats["openai"]
	a := account.Account{ID: "cx01", Platform: "openai", Gen: 1}
	c.accounts = func() []account.Account { return []account.Account{a} }
	c.fill(ctx, u)
	a.Gen++
	if ms, _ := c.AccountModels(a); len(ms) != 0 {
		t.Fatal("沿用了旧账号模型", ms)
	}
	c.fill(ctx, u)
	if s.calls[a.ID] != 2 {
		t.Fatal("重建后应重新拉取", s.calls)
	}
}
