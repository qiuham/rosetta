package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"rosetta/account"
	"rosetta/app"
	"rosetta/config"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/store"
)

// openStore 读配置目录，打开它的数据库。account、key 子命令都用它。
func openStore(dir string) (*config.Config, store.Store, error) {
	cfg, err := app.LoadConfig(dir)
	if err != nil {
		return nil, nil, err
	}
	st, err := app.OpenStore(cfg)
	return cfg, st, err
}

// accountCmd 是 rosetta account add|list|del|set。
func accountCmd(args []string) error {
	if len(args) < 2 {
		return errUsage
	}
	switch args[0] {
	case "add":
		return accountAdd(args[1:])
	case "list":
		if len(args) != 2 {
			return errUsage
		}
		return accountList(os.Stdout, args[1])
	case "del":
		if len(args) != 3 {
			return errUsage
		}
		return withStore(args[1], func(_ *config.Config, st store.Store) error {
			if err := st.DeleteAccount(context.Background(), args[2]); err != nil {
				return fmt.Errorf("删账号 %s：%w", args[2], err)
			}
			fmt.Printf("删掉了账号 %s（连同凭据、冷却、模型清单、用量）\n", args[2])
			return nil
		})
	case "set":
		return accountSet(args[1:])
	}
	return errUsage
}

// accountSet 是 account set <配置目录> <名字> [--enabled true|false] [--max-concurrency <数>] [号的设置]，至少写一个。
// 号的设置：--note、--proxy、--base-url、--format、--options <文件或 ->（同 account add；平台、认证方式不能改）。
// 启用时一起撤掉冷却、清掉停用原因（号被上游停用、人工确认没问题以后用）；停用时原因写“人工停用”。
func accountSet(args []string) error {
	o, err := parseOpts(args, nil, append(append([]string{"--enabled", "--max-concurrency"}, settingFlags...), queryFlags...))
	if err != nil {
		return err
	}
	if len(o.pos) != 2 || len(o.flags) == 0 {
		return errUsage
	}
	enabled, err := o.boolFlag("--enabled")
	if err != nil {
		return err
	}
	n := -1
	if v, ok := o.flags["--max-concurrency"]; ok {
		if n, err = strconv.Atoi(v); err != nil || n < 0 {
			return fmt.Errorf("--max-concurrency 要写不小于 0 的整数，不能写 %q", v)
		}
	}
	if o.flags["--query-credentials"] == "-" && o.flags["--options"] == "-" {
		return errors.New("--query-credentials 和 --options 不能都从标准输入读")
	}
	ch, err := settingsChange(o.flags, os.Stdin)
	if err != nil {
		return err
	}
	dir, id := o.pos[0], o.pos[1]
	return withStore(dir, func(cfg *config.Config, st store.Store) error {
		ctx := context.Background()
		if err := setSettings(ctx, cfg, st, id, ch, n); err != nil {
			return err
		}
		switch {
		case enabled == nil:
		case *enabled:
			if err := store.EnableAccount(ctx, st, id, time.Now()); err != nil {
				return fmt.Errorf("启用账号 %s：%w", id, err)
			}
			fmt.Printf("启用了账号 %s（停用原因、冷却都清掉了）\n", id)
		default:
			if err := st.SetAccountEnabled(ctx, id, false, store.ReasonManualDisable); err != nil {
				return fmt.Errorf("停用账号 %s：%w", id, err)
			}
			fmt.Printf("停用了账号 %s\n", id)
		}
		return nil
	})
}

// setSettings 改号的设置（ch 不空时，和加号同一套检查）和并发上限（n 不小于 0 时）。
func setSettings(ctx context.Context, cfg *config.Config, st store.Store, id string, ch store.AccountChange, n int) error {
	if ch != (store.AccountChange{}) {
		if err := app.UpdateAccount(ctx, st, cfg, id, ch); err != nil {
			return fmt.Errorf("改账号 %s：%w", id, err)
		}
		fmt.Printf("改好了账号 %s 的设置\n", id)
	}
	if n >= 0 {
		if err := st.SetAccountMaxConcurrency(ctx, id, n); err != nil {
			return fmt.Errorf("改账号 %s：%w", id, err)
		}
		fmt.Printf("改好了账号 %s 的并发上限：%s\n", id, concurrencyText(n))
	}
	return nil
}

// concurrencyText 是号自己的并发上限：0 写“默认”（用 limits.max_concurrency）。
func concurrencyText(n int) string {
	if n <= 0 {
		return "默认"
	}
	return strconv.Itoa(n)
}

// withStore 打开配置目录的数据库，跑 fn，关掉。
func withStore(dir string, fn func(*config.Config, store.Store) error) error {
	cfg, st, err := openStore(dir)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	return fn(cfg, st)
}

// settingFlags 是 account add、account set 都能写的号的设置。
var settingFlags = []string{"--note", "--proxy", "--base-url", "--format", "--preset", "--billing", "--options"}

// queryFlags 用凭据文件/stdin 提供额度查询凭据（阿里云 AK/SK），不从命令行参数传密钥。
var queryFlags = []string{"--query-credentials"}

// settingsChange 把写了的号的设置换成 store.AccountChange。--options 是号的设置（第 3 层）的文件，YAML 或 JSON；- 从标准输入读。
func settingsChange(flags map[string]string, stdin io.Reader) (store.AccountChange, error) {
	var ch store.AccountChange
	str := func(name string) *string {
		if v, ok := flags[name]; ok {
			return &v
		}
		return nil
	}
	ch.Note, ch.Proxy, ch.BaseURL, ch.Format, ch.Preset = str("--note"), str("--proxy"), str("--base-url"), str("--format"), str("--preset")
	if path, ok := flags["--query-credentials"]; ok {
		var b []byte
		var err error
		if path == "-" {
			b, err = io.ReadAll(io.LimitReader(stdin, 1<<20))
		} else {
			b, err = os.ReadFile(path)
		}
		if err != nil {
			return ch, fmt.Errorf("读查询凭据：%w", err)
		}
		var f struct {
			AccessKeyID     string `json:"query_access_key_id"`
			SecretAccessKey string `json:"query_secret_access_key"`
		}
		if err := json.Unmarshal(b, &f); err != nil {
			return ch, errors.New("查询凭据不是合法的 JSON：要写 query_access_key_id 和 query_secret_access_key")
		}
		if (f.AccessKeyID == "") != (f.SecretAccessKey == "") {
			return ch, errors.New("查询 AccessKey ID 和查询密钥要一起写")
		}
		if strings.ContainsAny(f.AccessKeyID, "\r\n") || strings.ContainsAny(f.SecretAccessKey, "\r\n") {
			return ch, errors.New("查询凭据里不能有换行")
		}
		ch.QueryAccessKeyID, ch.QuerySecretAccessKey = &f.AccessKeyID, &f.SecretAccessKey
	}
	if v, ok := flags["--billing"]; ok {
		b := account.Billing(v)
		if err := llm.CheckBilling(b); err != nil {
			return ch, err
		}
		ch.Billing = &b
	}
	if path, ok := flags["--options"]; ok {
		var b []byte
		var err error
		if path == "-" {
			b, err = io.ReadAll(io.LimitReader(stdin, 1<<20))
		} else {
			b, err = os.ReadFile(path)
		}
		if err != nil {
			return ch, fmt.Errorf("读号的设置：%w", err)
		}
		s := string(b)
		ch.Options = &s
	}
	return ch, nil
}

// addArgs 是 account add 的参数。
type addArgs struct {
	dir, id, platform, credentials string
	headers                        map[string]string
	settings                       map[string]string // settingFlags 里写了的
}

// parseAddArgs 解 account add 的参数：<配置目录> <名字> --platform <平台> --credentials <JSON 文件或 -> [--header K=V ...]
// --platform 写平台名（例 openai、google）。
// [--note 备注] [--proxy 代理] [--base-url 地址] [--format claude|responses|chat] [--options 文件]。
// 选项可以写成 --platform x 或 --platform=x，可以写在位置参数前后。
func parseAddArgs(args []string) (*addArgs, error) {
	a := &addArgs{}
	var pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			pos = append(pos, arg)
			continue
		}
		name, val, hasVal := strings.Cut(arg, "=")
		if !hasVal {
			if i+1 >= len(args) {
				return nil, fmt.Errorf("%s 后面缺值", arg)
			}
			i++
			val = args[i]
		}
		if err := a.set(name, val); err != nil {
			return nil, err
		}
	}
	if len(pos) != 2 {
		return nil, errUsage
	}
	a.dir, a.id = pos[0], pos[1]
	if a.platform == "" || a.credentials == "" {
		return nil, errors.New("account add 要写 --platform 和 --credentials")
	}
	return a, nil
}

func (a *addArgs) set(name, val string) error {
	switch name {
	case "--platform":
		a.platform = val
	case "--credentials":
		a.credentials = val
	case "--header":
		k, v, ok := strings.Cut(val, "=")
		if !ok || k == "" {
			return fmt.Errorf("--header 要写成 名字=值（值为空表示不发这个头）：%q", val)
		}
		if a.headers == nil {
			a.headers = map[string]string{}
		}
		a.headers[k] = v
	default:
		if !slices.Contains(settingFlags, name) && !slices.Contains(queryFlags, name) {
			return fmt.Errorf("不认识的选项 %s", name)
		}
		if a.settings == nil {
			a.settings = map[string]string{}
		}
		a.settings[name] = val
	}
	return nil
}

func accountAdd(args []string) error {
	a, err := parseAddArgs(args)
	if err != nil {
		return err
	}
	if a.settings["--options"] == "-" && a.credentials == "-" {
		return errors.New("--credentials 和 --options 不能都从标准输入读")
	}
	if a.settings["--query-credentials"] == "-" && (a.credentials == "-" || a.settings["--options"] == "-") {
		return errors.New("--query-credentials 不能和从标准输入读的 --credentials/--options 同时用")
	}
	c, auth, err := readCredential(a.credentials, os.Stdin)
	if err != nil {
		return err
	}
	ch, err := settingsChange(a.settings, os.Stdin)
	if err != nil {
		return err
	}
	acct := store.Account{ID: a.id, Platform: a.platform, Auth: auth, Headers: a.headers}
	for _, f := range []struct {
		dst *string
		src *string
	}{{&acct.Note, ch.Note}, {&acct.Proxy, ch.Proxy}, {&acct.BaseURL, ch.BaseURL}, {&acct.Format, ch.Format},
		{&acct.Preset, ch.Preset}, {&acct.Options, ch.Options}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	return withStore(a.dir, func(cfg *config.Config, st store.Store) error {
		if ch.Billing != nil {
			acct.Billing = *ch.Billing
		}
		if ch.QueryAccessKeyID != nil {
			c.QueryAccessKeyID = *ch.QueryAccessKeyID
		}
		if ch.QuerySecretAccessKey != nil {
			c.QuerySecretAccessKey = *ch.QuerySecretAccessKey
		}
		if (c.QueryAccessKeyID == "") != (c.QuerySecretAccessKey == "") {
			return errors.New("阿里云 AccessKey ID 和 SecretAccessKey 要一起配置或一起清空")
		}
		if err := app.AddAccount(context.Background(), st, cfg, acct, c, ch.Preset != nil); err != nil {
			return fmt.Errorf("加账号 %s：%w", a.id, err)
		}
		billing := acct.Billing
		if as, err := st.Accounts(context.Background()); err == nil {
			for _, x := range as {
				if x.ID == a.id {
					billing = x.Billing
					acct.Preset = x.Preset
				}
			}
		}
		fmt.Printf("加了账号 %s（平台 %s，预设 %s，认证方式 %s，计费方式 %s）。rosetta serve 在跑的话，下一个请求就会用它\n", a.id, acct.Platform, orText(acct.Preset, "-"), auth, billing)
		return nil
	})
}

// readCredential 读凭据 JSON 文件（格式见 docs/host.md 第七节；api key 号写 {"api_key": "…"}），返回凭据和凭据类型。
// path 是 - 时从标准输入读，例如 rosetta account add … --credentials - < ds01.json。
// key 只从文件或标准输入读，不从命令行参数读：参数会进 shell 历史和 ps 的输出。错误写清路径和原因，不带文件内容。例子：
//   - 凭据文件 cx02.json：第 3 行不是合法的 JSON
//   - 凭据文件 cx02.json：缺 refresh_token
func readCredential(path string, stdin io.Reader) (store.Credential, account.Auth, error) {
	var b []byte
	var err error
	if path == "-" {
		path = "标准输入"
		b, err = io.ReadAll(io.LimitReader(stdin, 1<<20))
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return store.Credential{}, "", fmt.Errorf("读凭据文件：%w", err)
	}
	c, auth, err := cred.Parse(b)
	if err != nil {
		return store.Credential{}, "", fmt.Errorf("凭据文件 %s：%w", path, err)
	}
	return c, auth, nil
}

var beijing = time.FixedZone("北京时间", 8*3600)

// shortTime 写成北京时间的月日时分，例如 11-28 02:17；零值写 -。
func shortTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.In(beijing).Format("01-02 15:04")
}

// accountList 打印每个号：名字、平台、认证方式、优先级、启用、凭据状态、过期时刻、冷却到何时、最新的 5 小时和每周用量、并发上限、停用原因。
// 时刻都是北京时间。不打印令牌。
func accountList(w io.Writer, dir string) error {
	return withStore(dir, func(_ *config.Config, st store.Store) error {
		accts, err := store.AccountStatuses(context.Background(), st, time.Now())
		if err != nil {
			return err
		}
		if len(accts) == 0 {
			_, _ = fmt.Fprintln(w, "数据库里还没有账号，用 rosetta account add 加")
			return nil
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "名字\t平台\t预设\t认证\t计费\t启用\t凭据\t过期\t冷却到\t5 小时用量\t每周用量\t月度用量\t并发上限\t停用原因")
		for _, a := range accts {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", a.ID, a.Platform, orText(a.Preset, "-"), a.Auth, a.Billing, yesNo(a.Enabled), orText(a.CredState, "读不了"),
				shortTime(a.ExpiresAt), coolText(a.Cooldown), usageText(a, 300), usageText(a, 10080), usageText(a, 43200), concurrencyText(a.MaxConcurrency),
				orText(a.DisabledReason, "-"))
		}
		_ = tw.Flush()
		_, _ = fmt.Fprintln(w, "时刻都是北京时间")
		return nil
	})
}

func yesNo(b bool) string {
	if b {
		return "是"
	}
	return "否"
}

func orText(s, empty string) string {
	if s == "" {
		return empty
	}
	return s
}

func coolText(c *store.Cooldown) string {
	if c == nil {
		return "-"
	}
	what := c.Reason
	if c.Model != "" {
		what = c.Model + " " + what
	}
	return shortTime(c.Until) + "（" + what + "）"
}

// usageText 写一个窗口的用量，例如 12%（11-20 03:00 重置）。没看到过写 -。
func usageText(a store.AccountStatus, minutes int) string {
	u, ok := a.Window(minutes)
	if !ok {
		return "-"
	}
	s := fmt.Sprintf("%.0f%%", u.UsedPercent)
	if !u.ResetAt.IsZero() {
		s += "（" + shortTime(u.ResetAt) + " 重置）"
	}
	return s
}
