package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"rosetta/store"
)

func init() { store.PasswordCost = bcrypt.MinCost } // 测试里不花 cost 12 的时间

// withPassword 让 readPassword 回 pw（相当于在终端里输了它），测试结束换回来。
func withPassword(t *testing.T, pw string) {
	t.Helper()
	old := readPassword
	readPassword = func(string) (string, error) { return pw, nil }
	t.Cleanup(func() { readPassword = old })
}

// user add、set、passwd、list、del：管理员要输密码，密码存 bcrypt；list 有管理员、启用、key 数；del 连 key 一起删。
func TestUserCommands(t *testing.T) {
	dir := newConfDir(t)
	withPassword(t, "correct horse battery")
	capture(t, func() error { return userCmd([]string{"add", dir, "ann", "--admin", "--note", "我"}) })
	capture(t, func() error { return userCmd([]string{"add", dir, "bob"}) })
	capture(t, func() error { return keyCmd([]string{"add", dir, "bob-laptop", "--user", "bob"}) })
	st := openDB(t, dir)
	ctx := context.Background()
	u, err := st.User(ctx, "ann")
	if err != nil || !u.Admin || u.Note != "我" || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("correct horse battery")) != nil {
		t.Fatalf("ann：%+v %v", u, err)
	}
	var b strings.Builder
	if err := userList(&b, dir); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"名字", "bob  否    是   1", "ann  是    是   0", "我"} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("list 缺 %q：\n%s", want, b.String())
		}
	}
	capture(t, func() error { return userCmd([]string{"set", dir, "bob", "--enabled", "false", "--note", "停了"}) })
	if u, _ := st.User(ctx, "bob"); u.Enabled || u.Note != "停了" {
		t.Fatalf("set 以后：%+v", u)
	}
	withPassword(t, "another long password")
	capture(t, func() error { return userCmd([]string{"passwd", dir, "ann"}) })
	if u, _ := st.User(ctx, "ann"); bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("another long password")) != nil {
		t.Fatal("passwd 没改到密码")
	}
	capture(t, func() error { return userCmd([]string{"del", dir, "bob"}) })
	if ks, _ := st.Keys(ctx); len(ks) != 0 {
		t.Fatalf("删用户应连 key 一起删：%+v", ks)
	}
}

// user 命令的错误：密码是空的、普通用户改密码、设成管理员要输密码、选项写错、key 不写 --user 或用户不存在。
func TestUserCommandErrors(t *testing.T) {
	dir := newConfDir(t)
	withPassword(t, "")
	if err := userCmd([]string{"add", dir, "ann", "--admin"}); err == nil || !strings.Contains(err.Error(), "请输入密码") {
		t.Fatalf("密码是空的：%v", err)
	}
	capture(t, func() error { return userCmd([]string{"add", dir, "bob"}) })
	cases := map[string]struct {
		run  func() error
		want string
	}{
		"普通用户改密码":    {func() error { return userCmd([]string{"passwd", dir, "bob"}) }, "不是管理员"},
		"设成管理员密码是空的": {func() error { return userCmd([]string{"set", dir, "bob", "--admin", "true"}) }, "要同时给密码"},
		"布尔值写错":      {func() error { return userCmd([]string{"set", dir, "bob", "--enabled", "maybe"}) }, "true 或 false"},
		"不认识的选项":     {func() error { return userCmd([]string{"add", dir, "x", "--password", "p"}) }, "不认识的选项 --password"},
		"key 不写用户":   {func() error { return keyCmd([]string{"add", dir, "k1"}) }, "--user"},
		"key 的用户不存在": {func() error { return keyCmd([]string{"add", dir, "k1", "--user", "nobody"}) }, "用户 nobody"},
		"名字写法":       {func() error { return userCmd([]string{"add", dir, "a b"}) }, "字母或数字开头"},
	}
	for name, c := range cases {
		if err := c.run(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：错误应含 %q：%v", name, c.want, err)
		}
	}
	if err := userCmd([]string{"set", dir, "bob"}); !errors.Is(err, errUsage) {
		t.Fatalf("set 什么都不改应报用法：%v", err)
	}
}

// 迁移时的 key 归 unassigned：key list 标出来，key set --user 分给人。
func TestKeySetUser(t *testing.T) {
	dir := newConfDir(t)
	st := openDB(t, dir)
	ctx := context.Background()
	if err := st.AddUser(ctx, store.User{Name: store.UnassignedUser, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddKey(ctx, store.Key{Name: "old", SHA256: sha256Of("old"), User: store.UnassignedUser}); err != nil {
		t.Fatal(err)
	}
	out := capture(t, func() error { return keyCmd([]string{"list", dir}) })
	if !strings.Contains(out, "unassigned（待分配）") || !strings.Contains(out, "1 个 key 待分配") {
		t.Fatalf("list：\n%s", out)
	}
	capture(t, func() error { return userCmd([]string{"add", dir, "bob"}) })
	capture(t, func() error { return keyCmd([]string{"set", dir, "old", "--user", "bob"}) })
	if ks, _ := st.Keys(ctx); len(ks) != 1 || ks[0].User != "bob" {
		t.Fatalf("set 以后：%+v", ks)
	}
}
