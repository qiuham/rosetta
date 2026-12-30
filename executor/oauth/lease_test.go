package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"rosetta/sdk/cred"

	"rosetta/executor/oauth"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// rotating 是假的令牌接口：每次刷新换一个新的 refresh token，旧的用过就作废（refresh_token_reused）。
type rotating struct {
	mu    sync.Mutex
	valid string // 现在有效的 refresh token
	n     int    // 成功换了几次
	calls int    // 一共收到几次刷新
}

func (r *rotating) exchange(_ context.Context, _ *http.Client, _ cred.Account, c store.Credential) (store.Credential, cred.AuthReason, error) {
	time.Sleep(50 * time.Millisecond) // 刷新要一会儿：两个进程的刷新会重叠
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if c.RefreshToken != r.valid {
		return store.Credential{}, cred.AuthRelogin, errors.New("invalid_grant: refresh_token_reused")
	}
	r.n++
	r.valid = fmt.Sprintf("test-refresh-%d", r.n)
	return store.Credential{AccessToken: fmt.Sprintf("test-access-%d", r.n), RefreshToken: r.valid,
		ExpiresAt: time.Now().Add(time.Hour)}, "", nil
}

func (r *rotating) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// openShared 开同一个数据库文件两次：交班时新旧两个进程各开一次。
func openShared(t *testing.T) (*sqlite.DB, *sqlite.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rosetta.db")
	open := func() *sqlite.DB {
		db, err := sqlite.Open(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	return open(), open()
}

// 交班时新旧两个进程（各开一次数据库、各有一个 Tokens）同时刷新同一个号：
// 只能发一次刷新；两边都拿到新令牌；数据库里不能被写回旧值或 relogin。
func TestRefreshLeaseAcrossProcesses(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%v", force), func(t *testing.T) {
			ctx := context.Background()
			oldDB, newDB := openShared(t)
			acct := cred.Account{ID: "cx01", Slot: "oauth"}
			if err := oldDB.AddAccount(ctx, store.Account{ID: acct.ID, Platform: "openai", Auth: cred.AuthOAuth, Enabled: true},
				store.Credential{AccessToken: "test-access-0", RefreshToken: "test-refresh-0", ExpiresAt: time.Now().Add(time.Minute),
					State: store.StateOK}); err != nil {
				t.Fatal(err)
			}
			up := &rotating{valid: "test-refresh-0"}
			mk := func(db *sqlite.DB) *oauth.Tokens {
				return oauth.New(oauth.Options{Creds: db, TokenRules: cred.TokenRules{Exchange: up.exchange, Skew: func(cred.Account) time.Duration { return 5 * time.Minute }}})
			}
			procs := []*oauth.Tokens{mk(oldDB), mk(newDB)}
			var wg sync.WaitGroup
			got := make([]store.Credential, len(procs))
			errs := make([]error, len(procs))
			for i, tk := range procs {
				wg.Go(func() {
					if force {
						if errs[i] = tk.RefreshVersion(ctx, acct, cred.VersionOf("test-access-0"), nil); errs[i] != nil {
							return
						}
					}
					got[i], errs[i] = tk.Token(ctx, acct, nil)
				})
			}
			wg.Wait()
			for i := range procs {
				if errs[i] != nil {
					t.Errorf("进程 %d：%v", i, errs[i])
				} else if got[i].RefreshToken != "test-refresh-1" {
					t.Errorf("进程 %d 拿到的不是新令牌", i)
				}
			}
			if n := up.count(); n != 1 {
				t.Errorf("刷新发了 %d 次，要 1 次", n)
			}
			c, err := newDB.Credential(ctx, acct.ID, acct.Slot)
			if err != nil {
				t.Fatal(err)
			}
			if c.State != store.StateOK || c.RefreshToken != "test-refresh-1" {
				t.Errorf("数据库里：state=%q 是不是新令牌=%v", c.State, c.RefreshToken == "test-refresh-1")
			}
		})
	}
}
