// v4convert 把第 31 版表结构的 rosetta 数据（按插件编号记的）一次性转换成按平台、客户端记的：数据库和 rosetta.yaml。
// 只在停掉服务以后跑一次；程序本身不认旧数据。
//
//	v4convert --dry-run <配置目录>   在临时目录里转换一遍、打出报告，配置目录里什么都不写
//	v4convert <配置目录>             先备份到 <配置目录>/backup-v4-<时刻>/，再换上转换好的数据库和 rosetta.yaml
//
// 有拿不准的（不认识的插件、平台不在内置平台里的号、已有的路由规则），或新程序加载不了的配置、用不了的号，就列出来，什么都不改。
// 回滚：停掉服务，把备份里的文件拷回原处（删掉 rosetta.db-wal、-shm），换回旧镜像。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"rosetta/app"
)

const configFile = "rosetta.yaml"

type options struct {
	dir          string
	dryRun       bool
	discardRules bool
	platforms    map[string]string // 号 → 人指定的平台
	now          time.Time
	out          io.Writer
}

func main() {
	o := options{platforms: map[string]string{}, now: time.Now(), out: os.Stdout}
	flag.BoolVar(&o.dryRun, "dry-run", false, "只在临时目录里转换一遍并打出报告")
	flag.BoolVar(&o.discardRules, "discard-routing-rules", false, "确认丢掉旧的路由规则（备份的数据库里还有）")
	flag.Func("account-platform", "指定号的平台，写成 <号>=<平台>，可以写几次", func(s string) error {
		id, p, ok := strings.Cut(s, "=")
		if !ok || id == "" || platformOfType[p] != p {
			return fmt.Errorf("要写成 <号>=<平台>，平台是 %s 之一", platformNames())
		}
		o.platforms[id] = p
		return nil
	})
	flag.Usage = func() {
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "用法：v4convert [选项] <配置目录>")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	o.dir = flag.Arg(0)
	if err := run(context.Background(), o); err != nil {
		fmt.Fprintln(os.Stderr, "没有转换：", err)
		os.Exit(1)
	}
}

// pluginTypes 是旧数据里插件的叫法：state.json 里的编号 → 插件类型。以前也有直接写类型的，见 typeOf。
type pluginTypes map[string]string

// platformOfType 是旧的上游插件类型 → 平台。compatible 是退役的插件，由 deepseek 接替。
var platformOfType = map[string]string{
	"anthropic": "anthropic", "openai": "openai", "google": "google", "deepseek": "deepseek", "compatible": "deepseek",
}

// clientOfType 是旧的客户端插件类型 → 客户端。
var clientOfType = map[string]string{
	"claude_code": "claude_code", "codex_cli": "codex_cli", "openai_compatible": "antigravity_cli",
}

func platformNames() string { return "anthropic、openai、google、deepseek" }

// typeOf 是旧数据里写的插件（编号或类型）的插件类型；认不出时返回 false。
func (p pluginTypes) typeOf(s string) (string, bool) {
	t, ok := p[s]
	if !ok {
		t = s
	}
	return t, platformOfType[t] != "" || clientOfType[t] != ""
}

// readPlugins 读插件目录的 state.json；没有时是空的。
func readPlugins(dir string, report func(string, ...any)) (pluginTypes, error) {
	out := pluginTypes{}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() != "state.json" {
			report("旧目录保留，不加载：%s", filepath.Join(dir, entry.Name()))
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		report("插件目录 %s 里没有 state.json", dir)
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var st struct {
		Plugins map[string]struct {
			Type    string `json:"type"`
			Name    string `json:"name"`
			Version string `json:"version"`
			Removed bool   `json:"removed"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("%s 的 state.json 读不了：%w", dir, err)
	}
	for _, id := range slices.Sorted(maps.Keys(st.Plugins)) {
		p := st.Plugins[id]
		if p.Type == "" {
			p.Type = id
		}
		out[id] = p.Type
		note := ""
		if p.Version != "preset" && p.Version != "" {
			note += "，上传的版本 " + p.Version + "（不再使用）"
		}
		if p.Removed {
			note += "，已卸载"
		}
		report("插件 %s：类型 %s，名称 %s%s", id, p.Type, p.Name, note)
	}
	return out, nil
}

func run(ctx context.Context, o options) (err error) {
	report := func(format string, a ...any) { _, _ = fmt.Fprintf(o.out, format+"\n", a...) }
	confPath := filepath.Join(o.dir, configFile)
	text, err := os.ReadFile(confPath)
	if err != nil {
		return err
	}
	conf, err := readConfig(o.dir, text)
	if err != nil {
		return err
	}
	plugins, err := readPlugins(conf.plugins, report)
	if err != nil {
		return err
	}
	next, err := conf.convert(plugins, report)
	if err != nil {
		return err
	}

	// 新库先建在旁边（试跑时在临时目录），全部查过再换上。
	if _, err := os.Stat(conf.database); err != nil {
		return err
	}
	work := filepath.Dir(conf.database)
	if o.dryRun {
		work = ""
	} else if err := settle(ctx, conf.database); err != nil {
		return err
	}
	if work, err = os.MkdirTemp(work, ".v4convert-"); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	fresh := filepath.Join(work, "rosetta.db")
	if err := convertDB(ctx, conf.database, fresh, &converter{plugins: plugins, google: conf.google, o: o, report: report}); err != nil {
		return err
	}
	// 用新程序自己的加载和检查再过一遍：不过的号启动后会被悄悄跳过，不能换上。
	if err := app.CheckConverted(ctx, o.dir, next, fresh); err != nil {
		return fmt.Errorf("转换后的数据新程序用不了，先在旧程序里改好或删掉，平台指错的改 --account-platform：\n%w", err)
	}
	if err := settle(ctx, fresh); err != nil { // 检查时打开过，又成了 WAL：并回一个文件再换上
		return err
	}
	if o.dryRun {
		report("试跑通过，配置目录没有改动")
		return nil
	}

	backup := filepath.Join(o.dir, "backup-v4-"+o.now.UTC().Format("20060102T150405Z"))
	if err := os.Mkdir(backup, 0o700); err != nil {
		return err
	}
	savedDB, savedConf := filepath.Join(backup, "rosetta.db"), filepath.Join(backup, configFile)
	if err := errors.Join(copyFile(conf.database, savedDB), copyFile(confPath, savedConf)); err != nil {
		return fmt.Errorf("备份：%w", err)
	}
	if err := copyFile(filepath.Join(conf.plugins, "state.json"), filepath.Join(backup, "state.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("备份：%w", err)
	}
	newConf := filepath.Join(work, configFile)
	if err := os.WriteFile(newConf, next, 0o600); err != nil {
		return err
	}
	if err := errors.Join(sameOwner(conf.database, fresh), sameOwner(confPath, newConf)); err != nil {
		return err
	}
	if err := os.Rename(fresh, conf.database); err != nil {
		return err
	}
	if err := replaceFile(newConf, confPath); err != nil {
		if back := copyFile(savedDB, conf.database); back != nil {
			return fmt.Errorf("%s 换不上（%w），数据库也没能还原（%w）：手动从 %s 拷回", configFile, err, back, backup)
		}
		return fmt.Errorf("%s 换不上，数据库已还原：%w", configFile, err)
	}
	report("转换完成，旧文件备份在 %s；插件目录 %s 不再使用，确认没问题后可以自己删", backup, conf.plugins)
	return nil
}

// sameOwner 把 to 的属主和权限改成和 from 一样（用 root 跑时，换上的文件还归原来的用户）。
func sameOwner(from, to string) error {
	st, err := os.Stat(from)
	if err != nil {
		return err
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		if err := os.Chown(to, int(s.Uid), int(s.Gid)); err != nil {
			return err
		}
	}
	return os.Chmod(to, st.Mode().Perm())
}

// replaceFile 用 from 换掉 to。rosetta.yaml 和数据库可能不在同一个文件系统，所以先拷到 to 旁边再改名。
func replaceFile(from, to string) error {
	f, err := os.CreateTemp(filepath.Dir(to), ".v4convert-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Close(); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	if err := errors.Join(copyFile(from, tmp), sameOwner(from, tmp)); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	if err := os.Rename(tmp, to); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}

// copyFile 把 from 拷成 to（已有的内容换掉，权限照旧；新建的是 0600），落盘后返回。
func copyFile(from, to string) (err error) {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}
