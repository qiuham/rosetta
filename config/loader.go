package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"go.yaml.in/yaml/v3"
)

// File 是配置目录里的配置文件名。
const File = "rosetta.yaml"

// Status 是热加载的状态。
type Status struct {
	Version     int64     // 当前在用的配置的版本：第一次加载是 1，每换一次加 1
	Hash        string    // 当前在用的 rosetta.yaml 的 sha256
	LoadedAt    time.Time // 当前配置换上的时间
	LastError   string    // 最近一次加载失败的原因；之后成功了、或改回了当前生效的内容，就清空
	LastErrorAt time.Time
	Attempts    int64 // 加载尝试总次数（内容没变而跳过的不算）
	Failures    int64 // 失败次数
	Recovered   bool  // 这次通知是“改坏以后又改回了当前生效的内容”：配置没换，只清掉了 LastError
}

// Loader 加载配置目录里的 rosetta.yaml，改了就重新加载。加载失败时旧配置照用。并发安全。
type Loader struct {
	dir      string
	w        Wiring
	onLoad   func(Status) // 每次加载（成功、失败、恢复）后调；可以是 nil
	cur      atomic.Pointer[Config]
	mu       sync.Mutex // 同一时间只有一次加载
	stat     atomic.Pointer[Status]
	failHash string // 上次失败的内容的 sha256；内容没变就不再重试
	// Check 是加载时额外的检查（组装根给：例如每个平台、客户端的选项能不能按它自己的选项声明加载）。返回错误时这份配置不生效。
	Check func(*Config) error
}

// NewLoader 第一次加载。第一次就失败时返回错误（没有旧配置可留）。onLoad 见 Loader。
func NewLoader(dir string, w Wiring, check func(*Config) error, onLoad func(Status)) (*Loader, error) {
	l := &Loader{dir: dir, w: w, onLoad: onLoad, Check: check}
	l.stat.Store(&Status{})
	if err := l.Reload(); err != nil {
		return nil, err
	}
	return l, nil
}

// Load 读一次配置目录，不热加载（命令行用）。
func Load(dir string, w Wiring) (*Config, error) {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil {
		return nil, err
	}
	return parseFile(dir, b, w)
}

// LoadText 同 Load，内容用 text，不读目录里的 rosetta.yaml：离线转换在换上新文件以前查它用。
func LoadText(dir string, text []byte, w Wiring) (*Config, error) { return parseFile(dir, text, w) }

// Dir 是配置目录。
func (l *Loader) Dir() string { return l.dir }

// Current 返回当前配置。每个请求开头取一次，整个请求用这一份；不要改它。
func (l *Loader) Current() *Config { return l.cur.Load() }

// Status 返回热加载状态。
func (l *Loader) Status() Status {
	if s := l.stat.Load(); s != nil {
		return *s
	}
	return Status{}
}

// Reload 立刻重新加载一次。内容没变就跳过；上次失败的内容没变也跳过，返回上次的错。
// 失败时旧配置照用，返回错误，并写进 Status。改坏以后又改回了当前生效的内容：清掉 LastError，通知一次（Recovered）。
func (l *Loader) Reload() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, rerr := os.ReadFile(filepath.Join(l.dir, File))
	h := hashOf(b, rerr)
	st := l.Status()
	if l.cur.Load() != nil && h == st.Hash {
		if l.failHash != "" {
			l.failHash = ""
			st.LastError, st.LastErrorAt, st.Recovered = "", time.Time{}, true
			l.stat.Store(&st)
			l.notify(st)
		}
		return nil
	}
	if h == l.failHash {
		return errors.New(st.LastError)
	}
	st.Attempts++
	st.Recovered = false
	c, err := l.parse(b, rerr)
	if err != nil {
		st.Failures++
		st.LastError, st.LastErrorAt = err.Error(), time.Now()
		l.failHash = h
		l.stat.Store(&st)
		l.notify(st)
		return err
	}
	l.failHash = ""
	l.cur.Store(c)
	st.Version++
	st.Hash, st.LoadedAt, st.LastError, st.LastErrorAt = h, time.Now(), "", time.Time{}
	l.stat.Store(&st)
	l.notify(st)
	return nil
}

func (l *Loader) parse(b []byte, rerr error) (*Config, error) {
	if rerr != nil {
		return nil, rerr
	}
	c, err := parseFile(l.dir, b, l.w)
	if err != nil {
		return nil, err
	}
	if l.Check != nil {
		if err := l.Check(c); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func hashOf(b []byte, err error) string {
	if err != nil {
		b = []byte("read\x00" + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (l *Loader) notify(st Status) {
	if l.onLoad != nil {
		l.onLoad(st)
	}
}

// parseFile 解析 rosetta.yaml：顶层只许 Keys 里的键；去掉的键（moved）、以前规则引擎的键和目录一律报错，写清改成什么。
func parseFile(dir string, b []byte, w Wiring) (*Config, error) {
	if err := noRules(dir); err != nil {
		return nil, err
	}
	nodes := map[string]*yaml.Node{}
	var root yaml.Node
	if err := yaml.Unmarshal(b, &root); err != nil {
		return nil, fmt.Errorf("%s %w", File, err)
	}
	if len(root.Content) > 0 {
		top := root.Content[0]
		if top.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s 顶层要是映射", File)
		}
		var errs []error
		for i := 0; i+1 < len(top.Content); i += 2 {
			k := top.Content[i]
			switch {
			case retired[k.Value] != "":
				errs = append(errs, fmt.Errorf("%s %s不再写 %s：%s", File, lineText(k.Line), k.Value, retired[k.Value]))
			case moved[k.Value] != "":
				errs = append(errs, fmt.Errorf("%s %s不再写 %s：%s", File, lineText(k.Line), k.Value, moved[k.Value]))
			case !isKey(k.Value):
				errs = append(errs, fmt.Errorf("%s %s不认识的顶层键 %s", File, lineText(k.Line), k.Value))
			case nodes[k.Value] != nil:
				errs = append(errs, fmt.Errorf("%s %s顶层键 %s 写了两次", File, lineText(k.Line), k.Value))
			default:
				nodes[k.Value] = top.Content[i+1]
			}
		}
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
	}
	c, err := Parse(dir, nodes, w)
	if err != nil {
		return nil, fmt.Errorf("%s %w", File, err)
	}
	c.Dir = dir
	return c, nil
}

// retired 是规则引擎退役后不再认的顶层键。
var retired = map[string]string{
	"rules":      "规则引擎已退役，改写成 platforms 里平台的选项（模型名映射、删系统提示、请求头、错误表）",
	"classify":   "规则引擎已退役，删系统提示的写法见 platforms 里的 system_prompt.remove",
	"stages":     "规则引擎已退役",
	"script_ms":  "规则引擎已退役，没有脚本了",
	"session_id": "会话标识的候选顺序现在由入口转换器在 Go 里定（Claude 入口：X-Claude-Code-Session-Id 等），不能配置",
}

func isKey(k string) bool {
	for _, x := range Keys {
		if x == k {
			return true
		}
	}
	return false
}

// noRules：配置目录里还有以前的规则目录（rules/、classify/、scripts/ 下有文件）时报错，不悄悄不生效。
func noRules(dir string) error {
	for _, sub := range []string{"rules", "classify", "scripts"} {
		es, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil {
			continue
		}
		for _, e := range es {
			if !e.IsDir() {
				return fmt.Errorf("配置目录里还有 %s/%s：规则引擎已退役，规则改写成 platforms 里平台的选项后删掉这个目录", sub, e.Name())
			}
		}
	}
	return nil
}

// Watch 监听配置目录，rosetta.yaml 有变化就防抖 200 毫秒再 Reload；另每 poll 轮询一次兜底（0 用 10 秒，负数不轮询）。
// 阻塞到 ctx 结束，返回 nil。加载失败只写进 Status，不让 Watch 退出。
func (l *Loader) Watch(ctx context.Context, poll time.Duration) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	// 监听目录而不是文件：编辑器常用“写临时文件再改名”保存，监听文件会丢。
	_ = w.Add(l.dir)
	if poll == 0 {
		poll = 10 * time.Second
	}
	var pc <-chan time.Time
	if poll > 0 {
		t := time.NewTicker(poll)
		defer t.Stop()
		pc = t.C
	}
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	defer debounce.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-w.Events:
			if !ok {
				return nil
			}
			debounce.Reset(200 * time.Millisecond)
		case _, ok := <-w.Errors:
			if !ok {
				return nil
			}
			debounce.Reset(200 * time.Millisecond)
		case <-debounce.C:
			_ = l.Reload()
		case <-pc:
			_ = l.Reload()
		}
	}
}
