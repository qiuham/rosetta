package sqlite_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/store/storetest"
)

var ctx = context.Background()

func open(t *testing.T, path string) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestContract(t *testing.T) {
	storetest.Run(t, func(t *testing.T) store.Store {
		return open(t, filepath.Join(t.TempDir(), "rosetta.db"))
	})
}

// 文件权限 0600，目录 0700；开着 WAL；再打开一次不重复升级表结构。
func TestOpenFileModes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "rosetta.db")
	db := open(t, path)
	if err := db.AddUser(ctx, store.User{Name: "u", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := db.AddKey(ctx, store.Key{Name: "k", SHA256: sha256.Sum256([]byte("k")), User: "u"}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700, path + "-wal": 0o600} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Fatalf("%s 的权限是 %o，要 %o", p, st.Mode().Perm(), want)
		}
	}
	_ = db.Close()
	again := open(t, path)
	defer func() { _ = again.Close() }()
	if ks, err := again.Keys(ctx); err != nil || len(ks) != 1 {
		t.Fatalf("重新打开后：%v %v", ks, err)
	}
}

// 同一个文件被两个句柄（相当于 rosetta serve 和命令行两个进程）同时打开、同时写：都成功，
// 一边加的号，另一边马上读到，修订号跟着变。
func TestTwoHandlesSameFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rosetta.db")
	var a, b *sqlite.DB
	var errA, errB error
	var wg sync.WaitGroup
	wg.Go(func() { a, errA = sqlite.Open(ctx, path) })
	wg.Go(func() { b, errB = sqlite.Open(ctx, path) })
	wg.Wait()
	if errA != nil || errB != nil {
		t.Fatalf("同时打开：%v %v", errA, errB)
	}
	defer func() { _ = a.Close(); _ = b.Close() }()
	rev, err := a.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 40)
	for i := range 20 {
		wg.Go(func() {
			errs <- a.AddRequests(ctx, []store.RequestRecord{{RequestID: fmt.Sprint("a", i)}})
		})
		wg.Go(func() {
			errs <- b.AddAccount(ctx, store.Account{ID: fmt.Sprint("cx", i), Platform: "openai", Enabled: true},
				store.Credential{AccessToken: "test-access", RefreshToken: "test-refresh", State: store.StateOK})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	as, err := a.Accounts(ctx)
	if err != nil || len(as) != 20 {
		t.Fatalf("另一个句柄加的号：%d %v", len(as), err)
	}
	if now, _ := a.Revision(ctx); now != rev+20 {
		t.Fatalf("修订号应加 20：%d → %d", rev, now)
	}
}
