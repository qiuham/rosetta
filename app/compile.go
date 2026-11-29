package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"rosetta/config"
	"rosetta/convgen"
	"rosetta/core/master"
)

// 后台编译和进程接班（配置 compile，见 docs/compile.md、docs/plan-core-sdk.md 9.1、9.3）。
//
// 工作进程每隔一会看一次 compile.source（rosetta 的 Go 源码）。源码和正在跑的程序不一样时，在后台：
//  1. 做一份不可变的源码快照：复制进 <work>/snap/<源码哈希>/，在复制品里重新生成转换器登记表（convgen，app/registry_gen.go），
//     再算哈希，文件和目录都改成只读；哈希按快照里的内容算（含生成的文件）。转换器不合约定时这一步失败，源码再变才再试；
//  2. 准备依赖：go.mod、go.sum 变了才 go mod download 进固定的模块缓存 <work>/modcache（这一步可以联网）；
//  3. 从快照断网编译：GOPROXY=off、GOFLAGS=-mod=readonly、GOTOOLCHAIN=local、CGO_ENABLED=0、GOENV=off；
//     先 go vet，再 go build；
//  4. 新程序自检（rosetta check <配置目录>）；
//  5. 写构建清单 <work>/bin/rosetta-<源码哈希前 16 位>.json（9.3 表里的全部项），程序放在它旁边；
//  6. 请主进程（package master）用新程序起新工作进程；新的报就绪后，主进程叫这个进程交班。
//
// 任何一步不成，只记日志、在管理接口报状态，接着用这个程序；同一份源码哈希失败过不再编（源码再变才编）。
// 新工作进程就绪后崩溃或卡死，主进程退回上一份程序，并把这一版的源码哈希告诉以后的工作进程，它们不再编这一版。
//
// 工作进程启动时自查：程序旁边有构建清单的，程序的 SHA-256 要和清单一致，否则不报就绪（主进程按“就绪前失败”处理）。
// 没有清单的程序（手工编的、发布的）：把启动后第一次看到的源码当作“已经编过的”，源码再变才编。

// CompileStatus 是后台编译的状态（管理接口 GET /admin/api/compile）。
type CompileStatus struct {
	Enabled   bool      `json:"enabled"`
	State     string    `json:"state"`              // off 关着；idle 没事做；building 在编；failed 上次失败（同一份源码不再试）；handoff 在接班
	Running   string    `json:"running"`            // 正在跑的程序的源码哈希；没有构建清单时是启动后第一次看到的源码的哈希
	Manifest  *Manifest `json:"manifest"`           // 正在跑的程序的构建清单；手工编的程序没有
	Building  string    `json:"building,omitempty"` // 在编的源码哈希
	LastError string    `json:"last_error,omitempty"`
	LastAt    string    `json:"last_at,omitempty"`    // 上次编译结束的时刻
	LastSteps string    `json:"last_steps,omitempty"` // 上次各步耗时
	PID       int       `json:"pid"`
}

// Manifest 是构建清单（docs/plan-core-sdk.md 9.3）：一个程序是从哪份源码、哪些依赖、哪个工具链编出来的。
type Manifest struct {
	Format    int       `json:"format"` // 清单格式，现在是 1
	Source    Source    `json:"source"`
	Deps      Deps      `json:"deps"`
	Toolchain Toolchain `json:"toolchain"`
	Tags      []string  `json:"tags"`  // 构建标签；现在没有
	Flags     []string  `json:"flags"` // go build 的参数和决定构建结果的环境变量
	Materials Materials `json:"materials"`
	Defaults  string    `json:"defaults"` // 第 1 层默认配置（official.yaml）；在源码快照里，哈希已含在源码哈希里；现在还没有这个文件时写“无”
	Baseline  string    `json:"baseline"` // 性能对比的固定基线（配置 compile.baseline，原样记）；没写时空
	// Plugins 是编进这个程序的插件和版本：preset（源码目录里那份）或上传的版本号（插件目录，plugindir.go）。
	Plugins map[string]string `json:"plugins,omitempty"`
	Checks  []string          `json:"checks"` // 过了的检查（第一关）
	Program Program           `json:"program"`
	BuiltAt string            `json:"built_at"`
	Steps   string            `json:"steps"` // 各步耗时
}

// Source 是源码快照。
type Source struct {
	Hash     string `json:"hash"`     // 快照内容的 SHA-256（见 snapshot）
	Snapshot string `json:"snapshot"` // 只读的快照目录
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
}

// Deps 是依赖：go.sum 固定每个模块的哈希，模块缓存是准备好的、断网可用的一份。
type Deps struct {
	Mode     string   `json:"mode"`     // modcache：固定的模块缓存
	ModCache string   `json:"modcache"` // 模块缓存目录（GOMODCACHE）
	GoMod    string   `json:"go_mod"`   // go.mod 的 SHA-256
	GoSum    string   `json:"go_sum"`   // go.sum 的 SHA-256
	Modules  []string `json:"modules"`  // 实际用到的模块（go list -deps -test）：“模块 版本”
}

// Toolchain 是工具链。
type Toolchain struct {
	Go     string `json:"go"` // go env GOVERSION
	GOOS   string `json:"goos"`
	GOARCH string `json:"goarch"`
}

// Materials 是测试材料：快照里的 testdata 已含在源码哈希里；私有的官方样例按“上游/版本”引用，各记一个哈希。
type Materials struct {
	Testdata string            `json:"testdata"` // 快照里全部 testdata 目录的 SHA-256（快照不含 testdata/private）
	Official map[string]string `json:"official"` // testdata/private/official/<上游>/<版本> → 内容 SHA-256；没有时为空
}

// Program 是编出的程序。
type Program struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// manifestFormat 是现在的清单格式。
const manifestFormat = 1

// buildTimeout 是一次构建（依赖、vet、build、自检）的上限。
const buildTimeout = 20 * time.Minute

// builder 盯着源码目录，需要时在后台编新程序；编好、自检过了，从 ready 交给 Serve 请主进程换。
type builder struct {
	cfg   func() *config.Config // 当前配置（热加载）
	dir   string                // 配置目录
	log   *slog.Logger
	ready chan built
	keep  []string        // 主进程可能退回去用的程序：清理时别删
	bad   map[string]bool // 就绪后崩溃或卡死过的源码哈希（主进程告诉的）
	// onBuilt 是一次编译结束时调的（插件目录记操作日志）；nil 时不调。
	onBuilt func(tag string, err error)

	mu      sync.Mutex
	st      CompileStatus
	sig     string          // 上次看源码目录时的文件签名（路径、大小、修改时刻）：没变就不做快照
	running string          // 正在跑的程序的源码哈希
	failed  map[string]bool // 编过但没成的源码哈希：不再试
}

// built 是编好、自检过的新程序。
// built 是要交给主进程换上的程序：tag 是构建标识（主进程不认识，只用来记哪一版崩溃过）。
// restart 为真是网页上点的重启（Gateway.Restart），不是后台编译编出来的。
type built struct {
	bin, tag string
	restart  bool
}

func newBuilder(cfg func() *config.Config, dir string, log *slog.Logger) *builder {
	b := &builder{cfg: cfg, dir: dir, log: log, ready: make(chan built), keep: master.KeepBins(), bad: map[string]bool{},
		failed: map[string]bool{}}
	for _, t := range master.BadBuilds() {
		b.bad[t] = true
	}
	b.st.PID = os.Getpid()
	b.refresh()
	return b
}

// selfCheck 是工作进程启动时的自查：程序旁边有构建清单时，程序的 SHA-256 要和清单一致。
// 返回清单（没有时 nil）。对不上返回错误：这个工作进程不该报就绪。
func (b *builder) selfCheck() (*Manifest, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	m, err := readManifest(exe + ".json")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读构建清单：%w", err)
	}
	sum, _, err := fileSHA256(exe)
	if err != nil {
		return nil, err
	}
	if sum != m.Program.SHA256 {
		return nil, fmt.Errorf("程序 %s 的 SHA-256 是 %s，构建清单写的是 %s：程序和清单对不上", exe, sum, m.Program.SHA256)
	}
	b.mu.Lock()
	b.running, b.st.Running, b.st.Manifest = m.Source.Hash, m.Source.Hash, m
	b.mu.Unlock()
	return m, nil
}

// Status 返回状态的副本。
func (b *builder) Status() CompileStatus {
	b.refresh()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.st
}

// refresh 按当前配置更新开关。
func (b *builder) refresh() {
	cfg := b.cfg()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.st.Enabled = cfg.Compile.Enabled
	if !cfg.Compile.Enabled {
		b.st.State = "off"
	} else if b.st.State == "off" || b.st.State == "" {
		b.st.State = "idle"
	}
}

func (b *builder) set(f func(st *CompileStatus)) {
	b.mu.Lock()
	f(&b.st)
	b.mu.Unlock()
}

// run 每隔 tick 看一次源码目录；源码和正在跑的程序不一样、这一份没失败过，就编。阻塞到 ctx 结束。
func (b *builder) run(ctx context.Context, tick time.Duration) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		if b.once(ctx) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// once 看一次源码，需要就编、请主进程换。返回真表示 ctx 结束了。
func (b *builder) once(ctx context.Context) bool {
	b.refresh()
	c := b.cfg().Compile
	if !c.Enabled {
		return false
	}
	sig, err := sourceSig(c.Source)
	sig += pluginsSig(c.Plugins)
	if err != nil {
		b.log.Error("看源码目录出错", "source", c.Source, "err", err)
		b.set(func(st *CompileStatus) { st.State, st.LastError = "failed", "看源码目录："+err.Error() })
		return false
	}
	if sig == b.sig {
		return false
	}
	t0 := time.Now()
	snap, plugs, err := b.snap(c, sig)
	if err != nil {
		return false
	}
	b.sig = sig
	tag := snap.Hash
	if !b.wants(tag) {
		return false
	}
	b.set(func(st *CompileStatus) { st.State, st.Building, st.LastError = "building", tag, "" })
	m, err := b.build(ctx, c, snap, plugs)
	if b.onBuilt != nil && ctx.Err() == nil {
		b.onBuilt(tag, err)
	}
	b.set(func(st *CompileStatus) {
		st.Building, st.LastAt = "", time.Now().Format(time.RFC3339)
		if m != nil {
			st.LastSteps = m.Steps
		}
		if err != nil {
			st.State, st.LastError = "failed", err.Error()
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			return true
		}
		b.failed[tag] = true
		steps := ""
		if m != nil {
			steps = m.Steps
		}
		b.log.Error("后台编译没成，接着用这个程序", "source", tag[:16], "steps", steps, "err", err)
		return false
	}
	b.log.Info("后台编译完成，自检通过，请主进程换工作进程", "source", tag[:16], "steps", m.Steps,
		"total", time.Since(t0).Round(time.Millisecond), "bin", m.Program.Path)
	b.set(func(st *CompileStatus) { st.State = "handoff" })
	select {
	case b.ready <- built{bin: m.Program.Path, tag: tag}:
	case <-ctx.Done():
		return true
	}
	return false
}

// snap 做源码快照，叠上插件目录（plugindir.go），返回快照和每个插件的版本。出错时记日志、报状态；
// 转换器不合约定（genError）时记下签名 sig，源码和插件目录不变就不再试。
func (b *builder) snap(c config.Compile, sig string) (Source, map[string]string, error) {
	var plugs map[string]string
	snap, err := snapshot(c.Source, filepath.Join(c.Work, "snap"), func(dir string) error {
		keep, vers, err := overlay(c.Plugins, dir)
		if err != nil {
			return err
		}
		plugs = vers
		return convgen.WriteKeep(dir, keep)
	})
	if err != nil {
		var ge *genError
		if errors.As(err, &ge) {
			b.sig = sig
		}
		b.log.Error("做源码快照出错", "source", c.Source, "err", err)
		b.set(func(st *CompileStatus) { st.State, st.LastError = "failed", "源码快照："+err.Error() })
	}
	return snap, plugs, err
}

// wants 判断源码哈希 tag 要不要编：和正在跑的一样、出过事、失败过的都不编。
func (b *builder) wants(tag string) bool {
	b.mu.Lock()
	if b.running == "" { // 没有构建清单的程序：启动后第一次看到的源码当作已经编过的
		b.running, b.st.Running = tag, tag
		b.mu.Unlock()
		b.log.Info("这个程序没有构建清单，把现在的源码当作它的源码，源码再变才编", "source", tag[:16])
		return false
	}
	running := b.running
	b.mu.Unlock()
	switch {
	case tag == running:
		return false
	case b.bad[tag]:
		b.log.Warn("这一版的新工作进程就绪后出过事，不再编", "source", tag[:16])
		b.set(func(st *CompileStatus) {
			st.State, st.LastError = "failed", "这一版的新工作进程就绪后崩溃或卡死过"
		})
		return false
	case b.failed[tag]:
		return false
	}
	return true
}

// handoffFailed 是没换成：记下来，接着用这个程序。
func (b *builder) handoffFailed(bin string, err error) {
	b.log.Error("新工作进程没接上班，接着用这个进程", "bin", bin, "err", err)
	b.set(func(st *CompileStatus) { st.State, st.LastError = "failed", "接班："+err.Error() })
}

// build 从快照准备依赖、检查、编译、自检、写清单。返回的清单在失败时也带着各步耗时。
func (b *builder) build(ctx context.Context, c config.Compile, snap Source, plugs map[string]string) (*Manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()
	r := &buildRun{ctx: ctx, c: c, dir: snap.Snapshot,
		m: &Manifest{Format: manifestFormat, Source: snap, Tags: []string{}, Baseline: c.Baseline, Plugins: plugs}}
	if err := r.deps(); err != nil {
		return r.m, err
	}
	if err := r.vet(); err != nil {
		return r.m, err
	}
	bdir := filepath.Join(c.Work, "bin")
	if err := os.MkdirAll(bdir, 0o755); err != nil {
		return r.m, err
	}
	self, _ := os.Executable()
	cleanBins(bdir, self, b.keep)
	bin := filepath.Join(bdir, "rosetta-"+snap.Hash[:16])
	if err := r.compile(bin); err != nil {
		return r.m, err
	}
	if err := r.selfCheck(bin, b.dir); err != nil {
		_ = os.Remove(bin)
		return r.m, err
	}
	if err := r.finish(bin, c.Source); err != nil {
		_ = os.Remove(bin)
		return r.m, err
	}
	cleanSnaps(filepath.Join(c.Work, "snap"), append(b.keepHashes(), snap.Hash, b.running))
	return r.m, nil
}

// buildRun 是一次构建：在快照目录 dir 里跑 go，往清单 m 里记。
type buildRun struct {
	ctx   context.Context
	c     config.Compile
	dir   string
	m     *Manifest
	steps []string
}

func (r *buildRun) step(name string, t0 time.Time) {
	r.steps = append(r.steps, name+" "+time.Since(t0).Round(time.Millisecond).String())
	r.m.Steps = strings.Join(r.steps, "，")
}

func (r *buildRun) gocmd(env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(r.ctx, r.c.Go, args...)
	cmd.Dir = r.dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("go %s：%w：%s", strings.Join(args, " "), err, tail(out, 2000))
	}
	return out, nil
}

// deps 准备依赖，记工具链和模块清单。
func (r *buildRun) deps() error {
	t0 := time.Now()
	deps, err := prepareDeps(r.c, r.dir, func(args ...string) error {
		_, err := r.gocmd(depsEnv(r.c), args...)
		return err
	})
	if err != nil {
		r.step("依赖（失败）", t0)
		return fmt.Errorf("准备依赖：%w", err)
	}
	r.m.Deps = deps
	r.step("依赖", t0)
	env := buildEnv(r.c)
	r.m.Flags = append([]string{"-trimpath", "-p", strconv.Itoa(r.c.Jobs)}, hermeticEnv(r.c)...)
	out, err := r.gocmd(env, "env", "GOVERSION", "GOOS", "GOARCH")
	if err != nil {
		return err
	}
	if f := strings.Fields(string(out)); len(f) == 3 {
		r.m.Toolchain = Toolchain{Go: f[0], GOOS: f[1], GOARCH: f[2]}
	}
	// 实际用到的模块（含测试）：go list -m all 要整张模块图的 go.mod，断网时准备好的缓存里不一定全有。
	if out, err = r.gocmd(env, "list", "-deps", "-test", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{end}}{{end}}", "./..."); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" && !seen[l] {
			seen[l] = true
			r.m.Deps.Modules = append(r.m.Deps.Modules, l)
		}
	}
	sort.Strings(r.m.Deps.Modules)
	return nil
}

// vet 断网跑 go vet ./...（第一关的一项）。
func (r *buildRun) vet() error {
	t0 := time.Now()
	if _, err := r.gocmd(buildEnv(r.c), "vet", "-p", strconv.Itoa(r.c.Jobs), "./..."); err != nil {
		r.step("go vet（没过）", t0)
		return err
	}
	r.m.Checks = append(r.m.Checks, "go vet ./...")
	r.step("go vet", t0)
	return nil
}

// compile 断网 go build 出 bin。
func (r *buildRun) compile(bin string) error {
	t0 := time.Now()
	_ = os.Remove(bin)
	_ = os.Remove(bin + ".json")
	if _, err := r.gocmd(buildEnv(r.c), "build", "-trimpath", "-p", strconv.Itoa(r.c.Jobs), "-o", bin, "./cmd/rosetta"); err != nil {
		r.step("go build（失败）", t0)
		return err
	}
	r.m.Checks = append(r.m.Checks, "go build ./cmd/rosetta")
	r.step("go build", t0)
	return nil
}

// selfCheck 让新程序检查配置目录 conf（rosetta check：配置、每个插件的插件设置、账号的凭据）。
func (r *buildRun) selfCheck(bin, conf string) error {
	t0 := time.Now()
	out, err := exec.CommandContext(r.ctx, bin, "check", conf).CombinedOutput()
	if err != nil {
		r.step("自检（没过）", t0)
		return fmt.Errorf("新程序自检（rosetta check）没过：%w：%s", err, tail(out, 2000))
	}
	r.m.Checks = append(r.m.Checks, "rosetta check <配置目录>")
	r.step("自检", t0)
	return nil
}

// finish 记测试材料、默认配置、程序哈希，写清单。src 是源码目录（私有的官方样例在它下面）。
func (r *buildRun) finish(bin, src string) error {
	var err error
	if r.m.Materials, err = materials(r.dir, src); err != nil {
		return fmt.Errorf("测试材料：%w", err)
	}
	r.m.Defaults = "无"
	if _, err := os.Stat(filepath.Join(r.dir, "official.yaml")); err == nil {
		r.m.Defaults = "official.yaml（在源码快照里）"
	}
	sum, n, err := fileSHA256(bin)
	if err != nil {
		return err
	}
	r.m.Program = Program{Path: bin, SHA256: sum, Bytes: n}
	r.m.BuiltAt = time.Now().Format(time.RFC3339)
	return writeManifest(bin+".json", r.m)
}

// keepHashes 是主进程可能退回去用的程序的源码哈希（读它们的清单）。
func (b *builder) keepHashes() []string {
	var hs []string
	for _, k := range b.keep {
		if m, err := readManifest(k + ".json"); err == nil {
			hs = append(hs, m.Source.Hash)
		}
	}
	return hs
}

// hermeticEnv 是决定构建结果、写进清单的环境变量：断网、只认 go.sum、本机工具链、不用 cgo、不读用户的 go env。
func hermeticEnv(c config.Compile) []string {
	return []string{"GOPROXY=off", "GOFLAGS=-mod=readonly", "GOTOOLCHAIN=local", "CGO_ENABLED=0", "GOENV=off", "GOWORK=off",
		"GOSUMDB=off", "GOMODCACHE=" + modCache(c)}
}

// buildEnv 是检查、编译用的环境：只带 PATH、HOME、TMPDIR 和 hermeticEnv，不继承别的 GO* 变量。
func buildEnv(c config.Compile) []string {
	env := baseEnv()
	if c.Cache != "" {
		env = append(env, "GOCACHE="+c.Cache)
	}
	return append(env, hermeticEnv(c)...)
}

// depsEnv 是准备依赖用的环境：可以联网（GOPROXY、GOSUMDB、GONOSUMDB 等照进程的环境），下载的模块要和 go.sum 对上。
func depsEnv(c config.Compile) []string {
	env := baseEnv()
	for _, kv := range os.Environ() {
		for _, k := range []string{"GOPROXY=", "GOSUMDB=", "GONOSUMDB=", "GOPRIVATE=", "GONOPROXY=", "GOINSECURE=", "HTTPS_PROXY=", "HTTP_PROXY=", "NO_PROXY=",
			"https_proxy=", "http_proxy=", "no_proxy=", "SSL_CERT_FILE=", "SSL_CERT_DIR="} {
			if strings.HasPrefix(kv, k) {
				env = append(env, kv)
			}
		}
	}
	if c.Cache != "" {
		env = append(env, "GOCACHE="+c.Cache)
	}
	return append(env, "GOFLAGS=-mod=readonly", "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOMODCACHE="+modCache(c))
}

func baseEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func modCache(c config.Compile) string { return filepath.Join(c.Work, "modcache") }

// prepareDeps 准备依赖：go.mod、go.sum 和上次准备的一样就跳过，不一样才 go mod download（下载的模块 go 会按 go.sum 核对）。
// 准备好后在模块缓存里记一个标记（go.mod、go.sum 的哈希）。
func prepareDeps(c config.Compile, snap string, download func(args ...string) error) (Deps, error) {
	d := Deps{Mode: "modcache", ModCache: modCache(c)}
	var err error
	if d.GoMod, _, err = fileSHA256(filepath.Join(snap, "go.mod")); err != nil {
		return d, err
	}
	if d.GoSum, _, err = fileSHA256(filepath.Join(snap, "go.sum")); err != nil {
		return d, err
	}
	mark := filepath.Join(d.ModCache, ".rosetta-deps")
	want := d.GoMod + " " + d.GoSum + "\n"
	if b, err := os.ReadFile(mark); err == nil && string(b) == want {
		return d, nil
	}
	if err := os.MkdirAll(d.ModCache, 0o755); err != nil {
		return d, err
	}
	if err := download("mod", "download"); err != nil {
		return d, err
	}
	return d, os.WriteFile(mark, []byte(want), 0o644)
}

func tail(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return strings.TrimSpace(string(b))
}

// ---- 源码快照 ----

// skipDir 是不进快照的目录：点开头的（.git、.build 这类）、node_modules、web（管理网页源码，程序嵌的是 admin/dist）、
// testdata/private（私有抓包，按版本引用，见 materials）。
func skipDir(rel, name string) bool {
	return strings.HasPrefix(name, ".") || name == "node_modules" || name == "web" ||
		filepath.ToSlash(rel) == "testdata/private" || strings.HasSuffix(filepath.ToSlash(rel), "/testdata/private")
}

// walkSource 按字典序走源码目录里要进快照的普通文件（软链接、设备文件不进）。
func walkSource(src string, f func(rel string, d fs.DirEntry) error) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			if rel != "." && skipDir(rel, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return f(rel, d)
	})
}

// sourceSig 是源码目录的文件签名：每个文件的路径、大小、修改时刻。只用来判断“要不要重做快照”，不进清单。
func sourceSig(src string) (string, error) {
	if src == "" {
		return "", errors.New("compile.source 没写")
	}
	h := sha256.New()
	err := walkSource(src, func(rel string, d fs.DirEntry) error {
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00%o\n", rel, info.Size(), info.ModTime().UnixNano(), info.Mode().Perm())
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

// snapshot 把源码目录 src 复制进 root 下一个新目录；gen 不是 nil 时在复制品里跑一次（生成转换器登记表，convgen.Write）；
// 然后算哈希，改名成 root/<哈希>，文件和目录都改成只读。生成的文件也进哈希：哈希说的就是要编的那份字节。
// 同一个哈希的快照已经有了，就用现成的（丢掉刚复制的）。哈希按复制品的字节算，复制期间源码又改了也不会对不上。
// 哈希的输入：每个文件按路径字典序，“路径 \0 可执行位 \0 长度 \0 内容”。gen 失败返回 *genError。
func snapshot(src, root string, gen func(dir string) error) (Source, error) {
	if _, err := os.Stat(filepath.Join(src, "go.mod")); err != nil {
		return Source{}, fmt.Errorf("%s 不是 Go 源码目录（没有 go.mod）", src)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return Source{}, err
	}
	tmp, err := os.MkdirTemp(root, ".tmp-")
	if err != nil {
		return Source{}, err
	}
	defer func() { _ = removeTree(tmp) }()
	if err := copySource(src, tmp); err != nil {
		return Source{}, err
	}
	if gen != nil {
		if err := gen(tmp); err != nil {
			return Source{}, &genError{err}
		}
	}
	h := sha256.New()
	s, err := sealTree(tmp, h)
	if err != nil {
		return Source{}, err
	}
	s.Hash = hex.EncodeToString(h.Sum(nil))
	s.Snapshot = filepath.Join(root, s.Hash)
	if _, err := os.Stat(s.Snapshot); err == nil {
		return s, nil
	}
	if err := os.Rename(tmp, s.Snapshot); err != nil {
		return Source{}, err
	}
	return s, readOnlyDirs(s.Snapshot)
}

// copySource 把 src 里要进快照的文件复制进 dst（可写；可执行位照旧）。
func copySource(src, dst string) error {
	return walkSource(src, func(rel string, d fs.DirEntry) error {
		info, err := d.Info()
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		b, err := os.ReadFile(filepath.Join(src, rel))
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o600)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o700
		}
		return os.WriteFile(to, b, mode)
	})
}

// sealTree 按字典序把 dir 里每个文件喂进 h，并把文件改成只读（可执行的 0555，别的 0444）。返回文件数、字节数。
func sealTree(dir string, h io.Writer) (Source, error) {
	s := Source{}
	err := walkSource(dir, func(rel string, d fs.DirEntry) error {
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o444)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o555
		}
		n, err := hashSnapFile(h, filepath.Join(dir, rel), mode, filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		s.Files++
		s.Bytes += n
		return os.Chmod(filepath.Join(dir, rel), mode)
	})
	return s, err
}

// genError 是做快照时生成登记表失败（转换器不合约定）：源码不变就不再试。
type genError struct{ error }

func (e *genError) Unwrap() error { return e.error }

// hashSnapFile 把“路径 \0 可执行位 \0 长度 \0 内容”喂进 h。返回字节数。
func hashSnapFile(h io.Writer, p string, mode fs.FileMode, rel string) (int64, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0, err
	}
	fmt.Fprintf(h, "%s\x00%t\x00%d\x00", rel, mode&0o111 != 0, len(b))
	_, _ = h.Write(b)
	return int64(len(b)), nil
}

// readOnlyDirs 把目录树里的目录都改成只读（文件复制时已经是只读）。
func readOnlyDirs(root string) error {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return err
	})
	for i := len(dirs) - 1; i >= 0; i-- { // 先改里面的
		if e := os.Chmod(dirs[i], 0o555); e != nil && err == nil {
			err = e
		}
	}
	return err
}

// removeTree 删一个目录树（快照是只读的，先把目录改回可写）。
func removeTree(root string) error {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o755)
		}
		return nil
	})
	return os.RemoveAll(root)
}

// snapName 是快照目录的名字：64 位十六进制。清理只删这种名字的目录。
var snapName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// cleanSnaps 删掉 root 下不在 keep 里的快照（只认 snapshot 建的目录名，别的不碰）。
func cleanSnaps(root string, keep []string) {
	stay := map[string]bool{}
	for _, k := range keep {
		stay[k] = true
	}
	es, _ := os.ReadDir(root)
	for _, e := range es {
		if e.IsDir() && snapName.MatchString(e.Name()) && !stay[e.Name()] {
			_ = removeTree(filepath.Join(root, e.Name()))
		}
	}
}

// materials 算测试材料：快照里的 testdata（不含 private），和源码目录 testdata/private/official 下按“上游/版本”的官方样例。
func materials(snap, src string) (Materials, error) {
	m := Materials{Official: map[string]string{}}
	h := sha256.New()
	err := walkSource(snap, func(rel string, _ fs.DirEntry) error {
		if !strings.Contains("/"+filepath.ToSlash(rel), "/testdata/") {
			return nil
		}
		return hashFile(h, snap, rel)
	})
	if err != nil {
		return m, err
	}
	m.Testdata = hex.EncodeToString(h.Sum(nil))
	off := filepath.Join(src, "testdata", "private", "official")
	ups, _ := os.ReadDir(off)
	for _, u := range ups {
		vs, _ := os.ReadDir(filepath.Join(off, u.Name()))
		for _, v := range vs {
			if !u.IsDir() || !v.IsDir() {
				continue
			}
			dir := filepath.Join(off, u.Name(), v.Name())
			h := sha256.New()
			err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || !d.Type().IsRegular() {
					return err
				}
				rel, _ := filepath.Rel(dir, p)
				return hashFile(h, dir, rel)
			})
			if err != nil {
				return m, err
			}
			m.Official[u.Name()+"/"+v.Name()] = hex.EncodeToString(h.Sum(nil))
		}
	}
	return m, nil
}

func hashFile(h io.Writer, dir, rel string) error {
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		return err
	}
	fmt.Fprintf(h, "%s\x00%d\x00", filepath.ToSlash(rel), len(b))
	_, _ = h.Write(b)
	return nil
}

func fileSHA256(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func readManifest(p string) (*Manifest, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	m := &Manifest{}
	if err := json.Unmarshal(b, m); err != nil {
		return nil, err
	}
	if m.Format != manifestFormat {
		return nil, fmt.Errorf("构建清单格式 %d，这个程序只认 %d", m.Format, manifestFormat)
	}
	return m, nil
}

func writeManifest(p string, m *Manifest) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return err
	}
	return os.WriteFile(p, buf.Bytes(), 0o644)
}

// cleanBins 删掉编译工作区里旧的程序和它们的清单，正在跑的这个和 keep 里的留着。
// 按真实路径比（工作区可能写成相对路径，os.Executable 是绝对路径），keep 是主进程要留着退回用的程序。
func cleanBins(dir, self string, keep []string) {
	stay := map[string]bool{realPath(self): true}
	for _, k := range keep {
		stay[realPath(k)] = true
	}
	ms, _ := filepath.Glob(filepath.Join(dir, "rosetta-*"))
	sort.Strings(ms)
	for _, m := range ms {
		if stay[realPath(strings.TrimSuffix(m, ".json"))] {
			continue
		}
		_ = os.Remove(m)
	}
}

// realPath 是 p 的绝对路径，解析掉软链接；解析不了就只取绝对路径。
func realPath(p string) string {
	p, _ = filepath.Abs(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// ---- 接班 ----

// conns 记着每条连接的状态和进入这个状态的时刻：交班时按它关空闲的旧连接。
type conns struct {
	mu sync.Mutex
	m  map[net.Conn]connState
}

type connState struct {
	st    http.ConnState
	since time.Time
}

// hook 挂在 http.Server.ConnState 上。
func (c *conns) hook(nc net.Conn, st http.ConnState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st == http.StateClosed || st == http.StateHijacked {
		delete(c.m, nc)
		return
	}
	c.m[nc] = connState{st, time.Now()}
}

// drain 交班：先停止接新连接（关这个进程手里的监听套接字，新程序手里那份不受影响）；
// 旧连接上来的请求照接，回复带 Connection: close（由 Serve 的处理器加），回完连接就关；
// 空闲（或连上了还没发请求）满 idle 的连接才由这里关——刚回完一个长流的连接，客户端往往马上复用，
// 这时关会撞上客户端正发的请求，所以要等它空闲一阵。全部连接都关了返回 0；到 timeout 还剩几条，返回剩几条。
func (c *conns) drain(ln net.Listener, idle, timeout time.Duration) int {
	_ = ln.Close()
	deadline := time.Now().Add(timeout)
	for {
		c.mu.Lock()
		now := time.Now()
		for nc, s := range c.m {
			if (s.st == http.StateIdle || s.st == http.StateNew) && now.Sub(s.since) >= idle {
				_ = nc.Close()
				delete(c.m, nc)
			}
		}
		n := len(c.m)
		c.mu.Unlock()
		if n == 0 {
			return 0
		}
		if now.After(deadline) {
			return n
		}
		time.Sleep(50 * time.Millisecond)
	}
}
