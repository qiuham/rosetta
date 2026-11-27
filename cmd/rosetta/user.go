package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"rosetta/config"
	"rosetta/store"
)

// 本文件是 rosetta user 和 rosetta key 两组命令。用户是 key 的主人；带 --admin 的用户能用用户名加密码登录管理网页。

// opts 是解好的命令行：位置参数和 --名字 值。
type opts struct {
	pos   []string
	flags map[string]string
}

// parseOpts 解参数。bools 里的选项不带值（例如 --admin）；其余选项要带值，写成 --x v 或 --x=v。
// 不在 bools、values 里的选项报错。
func parseOpts(args []string, bools, values []string) (*opts, error) {
	o := &opts{flags: map[string]string{}}
	isBool := map[string]bool{}
	for _, b := range bools {
		isBool[b] = true
	}
	known := map[string]bool{}
	for _, v := range values {
		known[v] = true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			o.pos = append(o.pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(a, "=")
		switch {
		case isBool[name] && !hasVal:
			val = "true"
		case !known[name]:
			return nil, fmt.Errorf("不认识的选项 %s", name)
		case !hasVal:
			if i+1 >= len(args) {
				return nil, fmt.Errorf("%s 后面缺值", name)
			}
			i++
			val = args[i]
		}
		o.flags[name] = val
	}
	return o, nil
}

// boolFlag 读 --x true|false。没写时返回 nil。
func (o *opts) boolFlag(name string) (*bool, error) {
	v, ok := o.flags[name]
	if !ok {
		return nil, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return nil, fmt.Errorf("%s 要写 true 或 false，不能写 %q", name, v)
	}
	return &b, nil
}

// readPassword 读新密码。终端里不回显地输两次，两次要一样；不是终端（例如管道）时从标准输入读一行。
// 测试里换掉它。
var readPassword = func(name string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	first, err := ask(fmt.Sprintf("%s 的新密码：", name))
	if err != nil {
		return "", err
	}
	again, err := ask("再输一次：")
	if err != nil {
		return "", err
	}
	if first != again {
		return "", errors.New("两次输的密码不一样")
	}
	return first, nil
}

// userCmd 是 rosetta user add|set|passwd|list|del。
func userCmd(args []string) error {
	if len(args) < 2 {
		return errUsage
	}
	switch args[0] {
	case "add":
		return userAdd(args[1:])
	case "set":
		return userSet(args[1:])
	case "passwd":
		if len(args) != 3 {
			return errUsage
		}
		return withStore(args[1], func(_ *config.Config, st store.Store) error {
			pw, err := readPassword(args[2])
			if err != nil {
				return err
			}
			if err := store.ChangePassword(context.Background(), st, args[2], pw); err != nil {
				return err
			}
			fmt.Printf("改了 %s 的密码，清掉了锁，他的网页会话都退出了\n", args[2])
			return nil
		})
	case "list":
		if len(args) != 2 {
			return errUsage
		}
		return userList(os.Stdout, args[1])
	case "del":
		if len(args) != 3 {
			return errUsage
		}
		return withStore(args[1], func(_ *config.Config, st store.Store) error {
			if err := st.DeleteUser(context.Background(), args[2]); err != nil {
				return fmt.Errorf("删用户：%w", err)
			}
			fmt.Printf("删掉了用户 %s（连同他的 key 和网页会话）\n", args[2])
			return nil
		})
	}
	return errUsage
}

// userAdd 是 user add <配置目录> <名字> [--admin] [--note 说明]。带 --admin 时要输密码。
func userAdd(args []string) error {
	o, err := parseOpts(args, []string{"--admin"}, []string{"--note"})
	if err != nil {
		return err
	}
	if len(o.pos) != 2 {
		return errUsage
	}
	dir, name := o.pos[0], o.pos[1]
	admin := o.flags["--admin"] == "true"
	return withStore(dir, func(_ *config.Config, st store.Store) error {
		pw := ""
		if admin {
			if pw, err = readPassword(name); err != nil {
				return err
			}
		}
		if err := store.CreateUser(context.Background(), st, name, admin, o.flags["--note"], pw); err != nil {
			return err
		}
		if admin {
			fmt.Printf("加了管理员 %s，能用这个名字和密码登录管理网页 /admin/\n", name)
		} else {
			fmt.Printf("加了用户 %s。给这个用户加 key：rosetta key add %s <key 名字> --user %s\n", name, dir, name)
		}
		return nil
	})
}

// userSet 是 user set <配置目录> <名字> [--admin true|false] [--enabled true|false] [--note 说明]。
// 设成管理员时，他以前没有密码就要输一个。
func userSet(args []string) error {
	o, err := parseOpts(args, nil, []string{"--admin", "--enabled", "--note"})
	if err != nil {
		return err
	}
	if len(o.pos) != 2 || len(o.flags) == 0 {
		return errUsage
	}
	dir, name := o.pos[0], o.pos[1]
	var ch store.UserChange
	if ch.Admin, err = o.boolFlag("--admin"); err != nil {
		return err
	}
	if ch.Enabled, err = o.boolFlag("--enabled"); err != nil {
		return err
	}
	if note, ok := o.flags["--note"]; ok {
		ch.Note = &note
	}
	return withStore(dir, func(_ *config.Config, st store.Store) error {
		ctx := context.Background()
		pw := ""
		if ch.Admin != nil && *ch.Admin {
			u, err := st.User(ctx, name)
			if err != nil {
				return err
			}
			if !u.Admin && u.PasswordHash == "" {
				if pw, err = readPassword(name); err != nil {
					return err
				}
			}
		}
		if err := store.UpdateUser(ctx, st, name, ch, pw); err != nil {
			return err
		}
		fmt.Printf("改好了用户 %s\n", name)
		return nil
	})
}

// userList 打印每个用户：名字、管理员、启用、key 数、锁到何时、没过期的网页会话数、备注。
func userList(w io.Writer, dir string) error {
	return withStore(dir, func(_ *config.Config, st store.Store) error {
		ctx := context.Background()
		us, err := st.Users(ctx)
		if err != nil {
			return err
		}
		if len(us) == 0 {
			_, _ = fmt.Fprintln(w, "数据库里还没有用户，用 rosetta user add 加（加 --admin 能登录管理网页）")
			return nil
		}
		ks, err := st.Keys(ctx)
		if err != nil {
			return err
		}
		keyCount := map[string]int{}
		for _, k := range ks {
			keyCount[k.User]++
		}
		now := time.Now()
		sessions, err := st.ActiveSessions(ctx, now)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "名字\t管理员\t启用\tkey 数\t锁到\t网页会话\t备注")
		for _, u := range us {
			locked := "-"
			if u.LockedUntil.After(now) {
				locked = shortTime(u.LockedUntil)
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%d\t%s\n", u.Name, yesNo(u.Admin), yesNo(u.Enabled), keyCount[u.Name],
				locked, sessions[u.Name], u.Note)
		}
		_ = tw.Flush()
		_, _ = fmt.Fprintln(w, "时刻都是北京时间")
		return nil
	})
}

// keyCmd 是 rosetta key add|set|list|del。
func keyCmd(args []string) error {
	if len(args) < 2 {
		return errUsage
	}
	switch {
	case args[0] == "add":
		return keyAdd(os.Stdout, args[1:])
	case args[0] == "set":
		return keySet(args[1:])
	case args[0] == "list" && len(args) == 2:
		return keyList(os.Stdout, args[1])
	case args[0] == "del" && len(args) == 3:
		return withStore(args[1], func(_ *config.Config, st store.Store) error {
			if err := st.DeleteKey(context.Background(), args[2]); err != nil {
				return fmt.Errorf("删 key %s：%w", args[2], err)
			}
			fmt.Printf("删掉了 key %s\n", args[2])
			return nil
		})
	}
	return errUsage
}

// keyAdd 是 key add <配置目录> <名字> --user <用户> [--key -]。不写 --key 时生成一个随机 key；
// 写 --key -（暂定名）时从标准输入读自己的 key（终端里不回显）：只认 -，key 不写在命令行参数里（会进 shell 历史、ps）。
// 数据库只存 sha256。生成的 key 只打印这一次；自己输入的不再打印。
func keyAdd(w io.Writer, args []string) error {
	o, err := parseOpts(args, nil, []string{"--user", "--key"})
	if err != nil {
		return err
	}
	if len(o.pos) != 2 {
		return errUsage
	}
	custom := ""
	if v, ok := o.flags["--key"]; ok {
		if v != "-" {
			return errors.New("--key 只能写 -：从标准输入读 key，不要把 key 写在命令行里")
		}
		if custom, err = readSecret("API 密钥："); err != nil {
			return err
		}
		if custom == "" {
			return errors.New("标准输入里没有 key")
		}
	}
	return withStore(o.pos[0], func(_ *config.Config, st store.Store) error {
		key, err := store.CreateKey(context.Background(), st, o.pos[1], o.flags["--user"], custom)
		if err != nil {
			return err
		}
		if custom != "" {
			_, _ = fmt.Fprintf(w, "加了 key %s（用户 %s），用的是标准输入给的 key\n", o.pos[1], o.flags["--user"])
			return nil
		}
		_, _ = fmt.Fprintf(w, "加了 key %s（用户 %s）。下面是 key，只显示这一次，记下来：\n%s\n", o.pos[1], o.flags["--user"], key)
		return nil
	})
}

// readSecret 读一行不该回显的字：终端里提示 prompt、不回显地输一次；不是终端（例如管道）时从标准输入读一行。
// 首尾空白去掉。测试里换掉它。
var readSecret = func(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return strings.TrimSpace(line), nil
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return strings.TrimSpace(string(b)), err
}

// keySet 是 key set <配置目录> <名字> --user <用户>：把 key 改归到另一个用户。
func keySet(args []string) error {
	o, err := parseOpts(args, nil, []string{"--user"})
	if err != nil {
		return err
	}
	user, ok := o.flags["--user"]
	if len(o.pos) != 2 || !ok {
		return errUsage
	}
	return withStore(o.pos[0], func(_ *config.Config, st store.Store) error {
		if err := st.SetKeyUser(context.Background(), o.pos[1], user); err != nil {
			return fmt.Errorf("改 key %s 的用户：%w", o.pos[1], err)
		}
		fmt.Printf("key %s 改归用户 %s\n", o.pos[1], user)
		return nil
	})
}

func keyList(w io.Writer, dir string) error {
	return withStore(dir, func(_ *config.Config, st store.Store) error {
		ks, err := st.Keys(context.Background())
		if err != nil {
			return err
		}
		if len(ks) == 0 {
			_, _ = fmt.Fprintln(w, "数据库里还没有 key，用 rosetta key add 加")
			return nil
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "名字\t用户\t加入时刻（北京时间）")
		unassigned := 0
		for _, k := range ks {
			user := k.User
			if user == store.UnassignedUser {
				user += "（待分配）"
				unassigned++
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", k.Name, user, k.CreatedAt.In(beijing).Format(time.DateTime))
		}
		_ = tw.Flush()
		if unassigned > 0 {
			_, _ = fmt.Fprintf(w, "%d 个 key 待分配：用 rosetta key set %s <名字> --user <用户> 分给各人\n", unassigned, dir)
		}
		return nil
	})
}
