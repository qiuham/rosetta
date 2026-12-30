package oauth_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rosetta/account"

	"rosetta/auth"
	convanthropic "rosetta/conv/anthropic"
	"rosetta/conv/antigravity"
	"rosetta/conv/codex"
	"rosetta/executor/oauth"
	"rosetta/sdk/cred"
	"rosetta/store"
)

// 令牌主动刷新（v2-refresh）：后台到时候了就刷（auth.Credentials.RefreshDue）、不到时候不刷、要人工处理的号不刷、
// 手动刷（RefreshNow）、每次刷新的结果记进数据库（时刻、分类后的原因）、交班时两个进程不同时刷。
// 三家真的执行器，刷新请求发到本机假服务；令牌都是假值。

// okReply 是刷新成功：新的一对令牌，1 小时后过期。
var okReply = reply(200, `{"access_token":"test-access-1","refresh_token":"test-refresh-1","expires_in":3600}`)

// skew 是每家的提前量：离过期不到这么久就刷新（照官方客户端，平台选项 refresh_skew 的默认值）。
var skew = map[string]time.Duration{"google": time.Duration(antigravity.Defaults().RefreshSkew) * time.Second,
	"codex": time.Duration(codex.Defaults().RefreshSkew) * time.Second, "anthropic": time.Duration(convanthropic.SubDefaults().RefreshSkew) * time.Second}

func (r *rig) cred() store.Credential {
	r.t.Helper()
	c, err := r.st.Credential(context.Background(), r.acct.ID, r.acct.InferenceSlot)
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

// settle 等后台刷新做完：数据库里记下了刷新结果，或者等满 300 毫秒（不该刷的情况）。
func (r *rig) settle() {
	r.t.Helper()
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if !r.cred().Refreshed.At.IsZero() {
			return
		}
	}
}

// 快过期的号（离过期 5 秒，比三家的提前量都短）：没有请求，后台也刷；下次刷新是新令牌的过期时刻减提前量。
func TestBackgroundRefreshDue(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			r := newRig(t, f, server(t, okReply), nil, c0.Add(5*time.Second))
			if at, ok := r.creds.NextRefresh(context.Background(), r.acct.ID); !ok || !at.Equal(c0.Add(5*time.Second-skew[f.name])) {
				t.Fatalf("下次刷新：%v %v", at, ok)
			}
			r.creds.RefreshDue(context.Background(), []string{r.acct.ID})
			r.settle()
			c := r.cred()
			if r.tries() != 1 || c.AccessToken != "test-access-1" || c.State != store.StateOK {
				t.Fatalf("应刷 1 次、换上新令牌：刷了 %d 次，state %q", r.tries(), c.State)
			}
			if !c.Refreshed.At.Equal(c0) || c.Refreshed.Error != "" {
				t.Fatalf("刷新结果：%+v", c.Refreshed)
			}
			if at, ok := r.creds.NextRefresh(context.Background(), r.acct.ID); !ok || !at.Equal(c0.Add(time.Hour-skew[f.name])) {
				t.Fatalf("刷完以后下次刷新：%v %v", at, ok)
			}
		})
	}
}

// 不快过期的号（还有 1 小时）：后台不刷。
func TestBackgroundRefreshNotDue(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			r := newRig(t, f, server(t, okReply), nil, c0.Add(time.Hour))
			r.creds.RefreshDue(context.Background(), []string{r.acct.ID})
			r.settle()
			if r.tries() != 0 || r.cred().AccessToken != "test-access-0" {
				t.Fatalf("不该刷：刷了 %d 次", r.tries())
			}
		})
	}
}

// 要重新登录、要人工看的号：令牌过期了后台也不刷，也没有“下次刷新”。
func TestBackgroundRefreshSkipsBroken(t *testing.T) {
	for _, f := range families {
		for _, state := range []string{store.StateRelogin, store.StateNeedsHuman} {
			t.Run(f.name+"/"+state, func(t *testing.T) {
				r := newRig(t, f, server(t, okReply), nil, c0.Add(-time.Minute))
				c := r.cred()
				c.State = state
				if err := r.st.SaveTokens(context.Background(), r.acct.ID, r.acct.InferenceSlot, c); err != nil {
					t.Fatal(err)
				}
				if at, ok := r.creds.NextRefresh(context.Background(), r.acct.ID); ok {
					t.Fatalf("不该有下次刷新：%v", at)
				}
				r.creds.RefreshDue(context.Background(), []string{r.acct.ID})
				r.settle()
				if r.tries() != 0 {
					t.Fatalf("不该刷：刷了 %d 次", r.tries())
				}
			})
		}
	}
}

// 手动刷新：令牌还有 1 小时也马上刷。
func TestManualRefresh(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			r := newRig(t, f, server(t, okReply), nil, c0.Add(time.Hour))
			if err := r.creds.RefreshNow(context.Background(), r.acct.ID); err != nil {
				t.Fatal(err)
			}
			if c := r.cred(); r.tries() != 1 || c.AccessToken != "test-access-1" || !c.Refreshed.At.Equal(c0) || c.Refreshed.Error != "" {
				t.Fatalf("应马上刷 1 次：刷了 %d 次，结果 %+v", r.tries(), c.Refreshed)
			}
		})
	}
}

// api key 号不能刷新（anthropic 收 api key 号）。
func TestManualRefreshAPIKey(t *testing.T) {
	r := newRig(t, families[2], server(t, okReply), nil, c0.Add(time.Hour))
	r.acct.Auth = cred.AuthAPIKey
	if err := r.creds.RefreshNow(context.Background(), r.acct.ID); err == nil || !strings.Contains(err.Error(), "不是登录的号") {
		t.Fatalf("api key 号：%v", err)
	}
	if _, ok := r.creds.NextRefresh(context.Background(), r.acct.ID); ok || r.tries() != 0 {
		t.Fatal("api key 号不该刷")
	}
}

// 刷新失败记下分类后的原因（给人看的中文，不含令牌）；稍后再刷的下次刷新是约好的时刻。
func TestRefreshFailureRecorded(t *testing.T) {
	cases := []struct {
		name  string
		h     http.HandlerFunc // nil 是连不上
		fams  []string
		why   string
		state string
		next  time.Duration // 稍后再刷时：下次刷新离 c0 多久；0 表示没有下次刷新
	}{
		{"invalid_grant", reply(400, `{"error":"invalid_grant"}`), []string{"google", "codex", "anthropic"}, "授权已撤销", store.StateRelogin, 0},
		{"连不上", nil, []string{"google", "codex", "anthropic"}, "连接刷新地址失败", store.StateOK, oauth.RetryLater},
		{"503", reply(503, `{}`), []string{"codex", "anthropic"}, "刷新接口错误：503", store.StateNeedsHuman, 0},
		{"503", reply(503, `{}`), []string{"google"}, "刷新接口错误：503", store.StateOK, oauth.RetryLater},
		{"429", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "60")
			reply(429, `{}`)(w, r)
		}, []string{"anthropic"}, "刷新太频繁", store.StateOK, time.Minute},
	}
	for _, f := range families {
		for _, c := range cases {
			if !strings.Contains(strings.Join(c.fams, ","), f.name) {
				continue
			}
			t.Run(f.name+"/"+c.name, func(t *testing.T) {
				u, tr := "", (*http.Transport)(nil)
				if c.h == nil {
					u, tr = notSent[0].mk(t)
				} else {
					u = server(t, c.h)
				}
				r := newRig(t, f, u, tr, c0.Add(-time.Minute))
				if err := r.creds.RefreshNow(context.Background(), r.acct.ID); err == nil || oauth.Why(err) != c.why {
					t.Fatalf("手动刷新的错误要分成 %q：%v（%q）", c.why, err, oauth.Why(err))
				}
				got := r.cred()
				if got.Refreshed.Error != c.why || !got.Refreshed.At.Equal(c0) || got.State != c.state {
					t.Fatalf("数据库里：结果 %+v，state %q；要原因 %q、state %q", got.Refreshed, got.State, c.why, c.state)
				}
				at, ok := r.creds.NextRefresh(context.Background(), r.acct.ID)
				if c.next == 0 && ok || c.next != 0 && (!ok || !at.Equal(c0.Add(c.next))) {
					t.Fatalf("下次刷新：%v %v，要 c0+%v", at, ok, c.next)
				}
			})
		}
	}
}

// 交班时新旧两个进程（各开一次数据库、各有一个执行器和后台刷新）同时发现同一个号快过期：刷新请求只发一次，
// 两边都用上新令牌。Codex、Anthropic 的 refresh token 只能用一次，发两次第二次就会作废号。
func TestBackgroundRefreshLease(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			var hits atomic.Int32
			u := server(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost { // 刷新后 anthropic 取 profile（认套餐）的 GET 不算刷新
					w.WriteHeader(http.StatusNotFound)
					return
				}
				hits.Add(1)
				time.Sleep(100 * time.Millisecond) // 刷新要一会儿：两个进程的刷新会重叠
				okReply(w, r)
			})
			oldDB, newDB := openShared(t)
			acct := account.Account{ID: "acct01", Platform: f.name, InferenceSlot: "oauth", Auth: cred.AuthOAuth, Gen: 1}
			if err := oldDB.AddAccount(context.Background(), store.Account{ID: acct.ID, Platform: f.name, Auth: cred.AuthOAuth, Enabled: true},
				store.Credential{AccessToken: "test-access-0", RefreshToken: "test-refresh-0", ExpiresAt: c0.Add(5 * time.Second),
					State: store.StateOK, AccountID: "test-account-uuid", DeviceID: strings.Repeat("ab", 32), ProjectID: "test-project"}); err != nil {
				t.Fatal(err)
			}
			now := func() time.Time { return c0 }
			var procs []*auth.Credentials
			for _, db := range []store.Store{oldDB, newDB} {
				ex, cl := f.mk(u, db, now), &http.Client{}
				procs = append(procs, auth.New(func(string) (account.Account, auth.Provider, *http.Client, bool) { return acct, ex, cl, true }, now))
			}
			var wg sync.WaitGroup
			for _, p := range procs {
				wg.Go(func() { p.RefreshDue(context.Background(), []string{acct.ID}) })
			}
			wg.Wait()
			for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if c, _ := newDB.Credential(context.Background(), acct.ID, acct.InferenceSlot); c.AccessToken == "test-access-1" {
					break
				}
			}
			time.Sleep(300 * time.Millisecond) // 没抢到租约的那个进程也做完
			if n := hits.Load(); n != 1 {
				t.Fatalf("刷新请求发了 %d 次，要 1 次", n)
			}
			for i, db := range []store.Store{oldDB, newDB} {
				if c, err := db.Credential(context.Background(), acct.ID, acct.InferenceSlot); err != nil || c.AccessToken != "test-access-1" || c.State != store.StateOK {
					t.Errorf("进程 %d 看到的：%v state=%q", i, err, c.State)
				}
			}
		})
	}
}
