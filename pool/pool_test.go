package pool

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/store"
)

// clock 是测试用的可调时钟。
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *clock { return &clock{t: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)} }

func accts(ids ...string) []account.Account {
	out := make([]account.Account, len(ids))
	for i, id := range ids {
		out[i] = account.Account{ID: id, Platform: "up"}
	}
	return out
}

func mustPick(t *testing.T, p *Pool, as []account.Account, ex map[string]bool) string {
	t.Helper()
	a, err := p.Pick(as, ex)
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	return a.ID
}

func TestPickRoundRobin(t *testing.T) {
	p := New(newClock().now)
	as := accts("a1", "a2", "a3")
	var got []string
	for range 4 {
		got = append(got, mustPick(t, p, as, nil))
	}
	want := []string{"a1", "a2", "a3", "a1"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("顺序 %v，要 %v", got, want)
		}
	}
}

// 改名：内存里的冷却跟着挪到新名字下，新名字照样在冷却。
func TestRenameAccount(t *testing.T) {
	c := newClock()
	p := New(c.now)
	p.Cool(Cooldown{Account: "a1", Gen: 2, Until: c.now().Add(time.Hour), Reason: ReasonWindowExhausted})
	p.RenameAccount("a1", "b1")
	act := p.Active()
	if len(act) != 1 || act[0].Account != "b1" || act[0].Gen != 2 {
		t.Fatalf("改名后的冷却：%+v", act)
	}
	as := accts("b1")
	as[0].Gen = 2
	if _, err := p.Pick(as, nil); !errors.As(err, new(*AllCoolingError)) {
		t.Fatalf("新名字应还在冷却：%v", err)
	}
	if act := p.Active(); len(act) != 1 || act[0].Account != "b1" {
		t.Fatalf("旧名字不该留着：%+v", act)
	}
}

func TestPickErrors(t *testing.T) {
	c := newClock()
	p := New(c.now)
	if _, err := p.Pick(nil, nil); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("没有账号：%v", err)
	}
	as := accts("a1", "a2")
	if _, err := p.Pick(as, map[string]bool{"a1": true, "a2": true}); !errors.Is(err, ErrAllExcluded) {
		t.Fatalf("全部排除：%v", err)
	}
	p.Cool(Cooldown{Account: "a1", Until: c.now().Add(2 * time.Hour), Reason: ReasonCapacity})
	p.Cool(Cooldown{Account: "a2", Until: c.now().Add(time.Hour), Reason: ReasonRateLimited})
	_, err := p.Pick(as, nil)
	var ac *AllCoolingError
	if !errors.As(err, &ac) {
		t.Fatalf("全部冷却：%v", err)
	}
	if !ac.Until.Equal(c.now().Add(time.Hour)) || ac.Reason != ReasonRateLimited {
		t.Fatalf("最早恢复的应是 a2：%+v", ac)
	}
	// 一个排除、一个冷却：没被排除的都在冷却，回 AllCoolingError。
	if _, err := p.Pick(as, map[string]bool{"a1": true}); !errors.As(err, &ac) {
		t.Fatalf("排除加冷却：%v", err)
	}
	c.add(time.Hour)
	if id := mustPick(t, p, as, nil); id != "a2" {
		t.Fatalf("a2 冷却到点后应能挑到，挑到 %s", id)
	}
}

func TestCoolOnlyExtendsAndCaps(t *testing.T) {
	c := newClock()
	p := New(c.now)
	now := c.now()
	p.Cool(Cooldown{Account: "a1", Until: now.Add(time.Hour), Reason: ReasonWindowExhausted})
	p.Cool(Cooldown{Account: "a1", Until: now.Add(time.Minute), Reason: ReasonRateLimited})
	act := p.Active()
	if len(act) != 1 || !act[0].Until.Equal(now.Add(time.Hour)) || act[0].Reason != ReasonWindowExhausted {
		t.Fatalf("短的不该覆盖长的：%+v", act)
	}
	p.Cool(Cooldown{Account: "a1", Until: now.Add(30 * 24 * time.Hour), Reason: ReasonAuth})
	if act = p.Active(); !act[0].Until.Equal(now.Add(MaxCooldown)) || act[0].Reason != ReasonAuth {
		t.Fatalf("应截到 8 天：%+v", act)
	}
	p.Cool(Cooldown{Account: "a0", Until: now.Add(-time.Second)})
	if act = p.Active(); len(act) != 1 {
		t.Fatalf("过去的时刻不该生效：%+v", act)
	}
	c.add(MaxCooldown)
	if act = p.Active(); len(act) != 0 {
		t.Fatalf("到点应清掉：%+v", act)
	}
}

// TestCool429ResetsAt 模拟上游 429 usage_limit_reached：按 resets_at 冷却到点，换号，到点后恢复。
func TestCool429ResetsAt(t *testing.T) {
	c := newClock()
	p := New(c.now)
	resetsAt := c.now().Add(3*time.Hour + 17*time.Second).Unix()
	body := []byte(`{"error":{"type":"usage_limit_reached","message":"limit","resets_at":` +
		itoa(resetsAt) + `,"resets_in_seconds":11000}}`)
	var e struct {
		Error struct {
			ResetsAt        json.Number `json:"resets_at"`
			ResetsInSeconds json.Number `json:"resets_in_seconds"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatal(err)
	}
	as := accts("cx01", "cx02")
	if id := mustPick(t, p, as, nil); id != "cx01" {
		t.Fatalf("先挑 cx01，挑到 %s", id)
	}
	until, ok := p.Until(Spec{Until: e.Error.ResetsAt.String(), Seconds: e.Error.ResetsInSeconds.String(), For: time.Hour})
	if !ok || until.Unix() != resetsAt {
		t.Fatalf("应冷却到 resets_at：%v %v", until, ok)
	}
	p.Cool(Cooldown{Account: "cx01", Until: until, Reason: ReasonWindowExhausted, Rule: "r429"})
	for range 3 {
		if id := mustPick(t, p, as, nil); id != "cx02" {
			t.Fatalf("cx01 冷却中，应挑 cx02，挑到 %s", id)
		}
	}
	c.add(3*time.Hour + 16*time.Second)
	if _, err := p.Pick(as, map[string]bool{"cx02": true}); err == nil {
		t.Fatal("还差 1 秒，cx01 不该恢复")
	}
	c.add(time.Second)
	if id := mustPick(t, p, as, map[string]bool{"cx02": true}); id != "cx01" {
		t.Fatalf("到点 cx01 应恢复，挑到 %s", id)
	}
}

func itoa(v int64) string { b, _ := json.Marshal(v); return string(b) }

func TestUntil(t *testing.T) {
	c := newClock()
	p := New(c.now)
	now := c.now()
	at := func(d time.Duration) string { return itoa(now.Add(d).Unix()) }
	cases := []struct {
		name string
		s    Spec
		want time.Duration
		ok   bool
	}{
		{"until 优先", Spec{Until: at(time.Hour), Seconds: "60", For: time.Minute}, time.Hour, true},
		{"until 是 RFC 3339", Spec{Until: now.Add(2 * time.Hour).Format(time.RFC3339)}, 2 * time.Hour, true},
		{"until 已过去就看 seconds", Spec{Until: at(-time.Hour), Seconds: "90"}, 90 * time.Second, true},
		{"until 不是数字就看 seconds", Spec{Until: "abc", Seconds: "1.5"}, 1500 * time.Millisecond, true},
		{"seconds 无效就看 for", Spec{Seconds: "-3", For: time.Minute}, time.Minute, true},
		{"都没有", Spec{Seconds: "NaN"}, 0, false},
		{"按 min 截", Spec{Seconds: "5", Min: time.Minute}, time.Minute, true},
		{"按 max 截", Spec{Until: at(30 * time.Minute), Max: 10 * time.Minute}, 10 * time.Minute, true},
		{"不超过 8 天", Spec{Seconds: "1e12"}, MaxCooldown, true},
		{"for 也截到 8 天", Spec{For: 30 * 24 * time.Hour}, MaxCooldown, true},
	}
	for _, tc := range cases {
		got, ok := p.Until(tc.s)
		if ok != tc.ok || (ok && !got.Equal(now.Add(tc.want))) {
			t.Errorf("%s：得到 %v %v，要 %v %v", tc.name, got.Sub(now), ok, tc.want, tc.ok)
		}
	}
}

func TestParseReason(t *testing.T) {
	if r, ok := ParseReason("window_exhausted"); !ok || r != ReasonWindowExhausted {
		t.Fatal("window_exhausted 应认识")
	}
	if _, ok := ParseReason("tired"); ok {
		t.Fatal("tired 不该认识")
	}
}

func TestConcurrent(t *testing.T) {
	c := newClock()
	p := New(c.now)
	as := accts("a1", "a2", "a3")
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				a, err := p.Pick(as, nil)
				if errors.Is(err, ErrNoAccount) || errors.Is(err, ErrAllExcluded) {
					t.Error(err)
					return
				}
				if err == nil && i%2 == 0 {
					p.Cool(Cooldown{Account: a.ID, Until: c.now().Add(time.Millisecond)})
				}
				_ = p.Active()
			}
		}()
	}
	wg.Wait()
}

// 因令牌不可用冷却的账号：检查函数说能用了就撤掉冷却；别的原因的冷却不问它。
func TestProbeLiftsAuthCooldown(t *testing.T) {
	c := newClock()
	p := New(c.now)
	fixed := false
	asked := 0
	p.SetProbe(func(a account.Account) bool { asked++; return fixed && a.ID == "a" })
	as := accts("a")
	p.Cool(Cooldown{Account: "a", Until: c.now().Add(MaxCooldown), Reason: ReasonAuth})
	if _, err := p.Pick(as, nil); err == nil {
		t.Fatal("凭据还没改好，应还在冷却")
	}
	fixed = true
	if got := mustPick(t, p, as, nil); got != "a" {
		t.Fatalf("挑到 %s", got)
	}
	if len(p.Active()) != 0 {
		t.Fatal("冷却应已撤掉")
	}
	p.Cool(Cooldown{Account: "a", Until: c.now().Add(time.Hour), Reason: ReasonWindowExhausted})
	n := asked
	if _, err := p.Pick(as, nil); err == nil || asked != n {
		t.Fatalf("额度冷却不该问检查函数：err=%v asked=%d", err, asked-n)
	}
}

// memCooldowns 是内存里的 CooldownStore。
type memCooldowns struct {
	mu  sync.Mutex
	m   map[string]store.Cooldown
	gen map[string]uint64 // 号现在的世代；不为 nil 时世代对不上的写回 ErrNotFound（同 store.Store）
}

func (m *memCooldowns) SaveCooldown(_ context.Context, c store.Cooldown) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen != nil && m.gen[c.Account] != c.Gen {
		return store.ErrNotFound
	}
	m.m[c.Account] = c
	return nil
}

func (m *memCooldowns) ClearCooldowns(_ context.Context, account string, gen uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if gen == 0 || m.m[account].Gen == gen {
		delete(m.m, account)
	}
	return nil
}

func (m *memCooldowns) Cooldowns(_ context.Context, now time.Time) ([]store.Cooldown, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.Cooldown
	for _, c := range m.m {
		if c.Until.After(now) {
			out = append(out, c)
		}
	}
	return out, nil
}

// Persist：生效的冷却写进存储；新的账号池读回没到期的（相当于重启）。
func TestPersist(t *testing.T) {
	clk := newClock()
	st := &memCooldowns{m: map[string]store.Cooldown{}}
	p := New(clk.now)
	if err := p.Persist(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	p.Cool(Cooldown{Account: "a1", Until: clk.now().Add(time.Hour), Reason: ReasonRateLimited, Rule: "r1"})
	p.Cool(Cooldown{Account: "a1", Until: clk.now().Add(time.Minute), Reason: ReasonManual}) // 不缩短，不写
	p.Cool(Cooldown{Account: "a2", Until: clk.now().Add(time.Minute), Reason: ReasonCapacity})
	if c := st.m["a1"]; c.Reason != "rate_limited" || c.Rule != "r1" || !c.Until.Equal(clk.now().Add(time.Hour)) {
		t.Fatalf("存下的冷却：%+v", c)
	}
	clk.add(2 * time.Minute)
	again := New(clk.now)
	if err := again.Persist(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	act := again.Active()
	if len(act) != 1 || act[0].Account != "a1" || act[0].Reason != ReasonRateLimited {
		t.Fatalf("重启后读回没到期的：%+v", act)
	}
	if got := mustPick(t, again, accts("a1", "a2"), nil); got != "a2" {
		t.Fatalf("a1 还在冷却，应挑 a2：%s", got)
	}
}

// 查过凭据提前撤掉的冷却，在存储里也撤掉（重启后不再读回）。
func TestProbeLiftSaved(t *testing.T) {
	clk := newClock()
	st := &memCooldowns{m: map[string]store.Cooldown{}}
	p := New(clk.now)
	if err := p.Persist(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	p.SetProbe(func(account.Account) bool { return true })
	p.Cool(Cooldown{Account: "a1", Until: clk.now().Add(time.Hour), Reason: ReasonAuth, Rule: "auth-broken"})
	if got := mustPick(t, p, accts("a1"), nil); got != "a1" {
		t.Fatalf("凭据能用了应撤掉冷却：%s", got)
	}
	if cs, _ := st.Cooldowns(context.Background(), clk.now()); len(cs) != 0 {
		t.Fatalf("存储里也应撤掉：%+v", cs)
	}
}

// 交班时新旧两个进程各有一个账号池，共用一个数据库：一边定的冷却、撤的冷却，另一边过一会儿（syncEvery）也看得到。
// 例子：旧进程在新进程启动以后把 a1 冷却 1 小时，新进程不能接着挑 a1。
func TestCooldownSyncAcrossProcesses(t *testing.T) {
	clk := newClock()
	st := &memCooldowns{m: map[string]store.Cooldown{}}
	oldP, newP := New(clk.now), New(clk.now)
	for _, p := range []*Pool{oldP, newP} {
		if err := p.Persist(context.Background(), st, nil); err != nil {
			t.Fatal(err)
		}
	}
	as := accts("a1", "a2")
	oldP.Cool(Cooldown{Account: "a1", Until: clk.now().Add(time.Hour), Reason: ReasonWindowExhausted, Rule: "r1"})
	clk.add(syncEvery)
	for range 4 {
		if got := mustPick(t, newP, as, nil); got != "a2" {
			t.Fatalf("旧进程冷却了 a1，新进程应只挑 a2：%s", got)
		}
	}
	// 别的进程（或 rosetta account 命令）撤掉冷却：存储里写到期时刻为现在。
	if err := st.SaveCooldown(context.Background(), store.Cooldown{Account: "a1", Until: clk.now(), Reason: "manual"}); err != nil {
		t.Fatal(err)
	}
	clk.add(syncEvery)
	seen := map[string]bool{}
	for range 4 {
		seen[mustPick(t, newP, as, nil)] = true
	}
	if !seen["a1"] {
		t.Fatalf("撤掉的冷却应同步过来：%v", seen)
	}
}

// 按模型冷却和连续退避：同账号不同模型互不影响；退避按级数翻倍，成功后清零。
func TestModelCooldownAndBackoff(t *testing.T) {
	clk := newClock()
	p := New(clk.now)
	p.Cool(Cooldown{Account: "a1", Model: "m1", Until: clk.now().Add(time.Hour), Reason: ReasonModelMissing, Rule: "m"})
	p.Cool(Cooldown{Account: "a1", Until: clk.now().Add(2 * time.Hour), Reason: ReasonRateLimited, Rule: "acc"})
	act := p.Active()
	if len(act) != 2 || act[0].Model != "" || act[1].Model != "m1" || act[1].Reason != ReasonModelMissing {
		t.Fatalf("按账号、模型分开：%+v", act)
	}
	p.CoolBackoff(Cooldown{Account: "a2", Model: "m1", Reason: ReasonRateLimited, Rule: "r"}, time.Second, 10*time.Second)
	p.CoolBackoff(Cooldown{Account: "a2", Model: "m1", Reason: ReasonRateLimited, Rule: "r"}, time.Second, 10*time.Second) // 还在冷却里不升级
	for _, c := range p.Active() {
		if c.Account == "a2" && c.Model == "m1" {
			if c.Level != 1 || !c.Until.Equal(clk.now().Add(time.Second)) {
				t.Fatalf("第 1 次级数、1 秒：%+v", c)
			}
		}
	}
	clk.add(2 * time.Second) // 旧冷却到期，级数保留
	p.CoolBackoff(Cooldown{Account: "a2", Model: "m1", Reason: ReasonRateLimited, Rule: "r"}, time.Second, 10*time.Second)
	for _, c := range p.Active() {
		if c.Account == "a2" && c.Model == "m1" {
			if c.Level != 2 || !c.Until.Equal(clk.now().Add(2*time.Second)) {
				t.Fatalf("第 2 次级数、2 秒：%+v", c)
			}
		}
	}
	clk.add(3 * time.Second)
	p.CoolBackoff(Cooldown{Account: "a2", Model: "m1", Reason: ReasonRateLimited, Rule: "r"}, time.Second, 10*time.Second)
	for _, c := range p.Active() {
		if c.Account == "a2" && c.Model == "m1" {
			if c.Level != 3 || !c.Until.Equal(clk.now().Add(4*time.Second)) {
				t.Fatalf("第 3 次级数、4 秒：%+v", c)
			}
		}
	}
	p.ResetLevel("a2", 0, "m1")
	clk.add(5 * time.Second)
	p.CoolBackoff(Cooldown{Account: "a2", Model: "m1", Reason: ReasonRateLimited, Rule: "r"}, time.Second, 10*time.Second)
	for _, c := range p.Active() {
		if c.Account == "a2" && c.Model == "m1" {
			if c.Level != 1 || !c.Until.Equal(clk.now().Add(time.Second)) {
				t.Fatalf("成功后清零，从 1 秒重来：%+v", c)
			}
		}
	}
}

// 退避并发不误升级：两个同时到的失败只升到第 1 级；成功后 ResetLevel 把持久化的 level 也清到 0（重启不复活）。
func TestBackoffRaceAndResetPersisted(t *testing.T) {
	clk := newClock()
	st := &memCooldowns{m: map[string]store.Cooldown{}}
	p := New(clk.now)
	if err := p.Persist(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.CoolBackoff(Cooldown{Account: "a3", Model: "m1", Reason: ReasonRateLimited, Rule: "r"}, time.Second, 10*time.Second)
		}()
	}
	wg.Wait()
	for _, c := range p.Active() {
		if c.Account == "a3" && (c.Level != 1 || !c.Until.Equal(clk.now().Add(time.Second))) {
			t.Fatalf("并发失败只该升到第 1 级：%+v", c)
		}
	}
	p.ResetLevel("a3", 0, "m1")
	if c := st.m["a3"]; c.Level != 0 {
		t.Fatalf("清级数要写进存储：%+v", c)
	}
	again := New(clk.now)
	if err := again.Persist(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	clk.add(2 * time.Second)
	again.CoolBackoff(Cooldown{Account: "a3", Model: "m1", Reason: ReasonRateLimited, Rule: "r"}, time.Second, 10*time.Second)
	for _, c := range again.Active() {
		if c.Account == "a3" && c.Level != 1 {
			t.Fatalf("重启后应从第 1 级重来：%+v", c)
		}
	}
}

// 号删了又加（同名、世代变了）：旧世代的冷却、退避、清级数都不影响新号，存储拒收的在内存里也删掉。
func TestStaleGenerationIgnored(t *testing.T) {
	clk := newClock()
	st := &memCooldowns{m: map[string]store.Cooldown{}, gen: map[string]uint64{"a1": 2}}
	p := New(clk.now)
	if err := p.Persist(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	p.Cool(Cooldown{Account: "a1", Gen: 1, Until: clk.now().Add(MaxCooldown), Reason: ReasonDisabled})
	p.CoolBackoff(Cooldown{Account: "a1", Gen: 1, Model: "m1", Reason: ReasonRateLimited}, time.Second, 10*time.Second)
	if act := p.Active(); len(act) != 0 || len(st.m) != 0 {
		t.Fatalf("旧世代的冷却不能留下：内存 %+v，存储 %+v", act, st.m)
	}
	as := []account.Account{{ID: "a1", Platform: "up", Gen: 2}}
	mustPick(t, p, as, nil)

	// 新号退避到第 1 级，旧号的成功不清它的级数，旧号的失败也不升级
	back := func(gen uint64) {
		p.CoolBackoff(Cooldown{Account: "a1", Gen: gen, Model: "m1", Reason: ReasonRateLimited}, time.Second, 10*time.Second)
	}
	back(2)
	clk.add(2 * time.Second)
	p.ResetLevel("a1", 1, "m1")
	back(1)
	back(2)
	act := p.Active()
	if len(act) != 1 || act[0].Gen != 2 || act[0].Level != 2 {
		t.Fatalf("新号要到第 2 级：%+v", act)
	}
}

// 只在内存里时（没有存储可校验），旧世代的冷却按世代分开记，挑号只看号自己这一代的。
func TestPickByGeneration(t *testing.T) {
	clk := newClock()
	p := New(clk.now)
	p.Cool(Cooldown{Account: "a1", Gen: 1, Until: clk.now().Add(time.Hour), Reason: ReasonRateLimited})
	mustPick(t, p, []account.Account{{ID: "a1", Platform: "up", Gen: 2}}, nil)
	if _, err := p.Pick([]account.Account{{ID: "a1", Platform: "up", Gen: 1}}, nil); err == nil {
		t.Fatal("旧世代自己还在冷却")
	}
}
