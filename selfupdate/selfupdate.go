// Package selfupdate 查新版本、换程序、退回旧版本。照 sub2api 的 update_service.go（backend/internal/service）：
//   - 查 GitHub 上 qiuham/rosetta 的最新 Release，结果记 20 分钟（同 sub2api 的 updateCacheTTL）；force 时不看记的。
//   - 一键更新：下载这个系统、架构的程序包（rosetta_<版本>_<系统>_<架构>.tar.gz），按 checksums.txt 核对 sha256，
//     解出 rosetta，先跑一次 “rosetta version” 看版本号对不对，再原子替换程序文件（旧的复制一份留成 <程序>.backup）。
//   - 退回：只能退回比现在旧的最近 3 个正式版本（同 sub2api 的 maxRollbackVersions），做法和更新一样。
//   - 只从 github.com 和 *.githubusercontent.com 下载（同 sub2api 的 validateDownloadURL），只走 https。
//
// 换完程序不重启：管理网页再点“立即重启”，主进程用新程序起新工作进程、旧的交班（core/master）。
// 只有 GitHub Release 的程序包能这样换（buildinfo.InstallRelease）；镜像和源码编的由调用方挡掉。
package selfupdate

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Repo 是发版本的 GitHub 仓库。
	Repo = "qiuham/rosetta"
	// CacheTTL 是查到的最新版本记多久（同 sub2api 的 20 分钟）。
	CacheTTL = 20 * time.Minute
	// MaxRollback 是最多列几个能退回的版本（同 sub2api）。
	MaxRollback = 3
	// maxDownload 是程序包、程序最大多少字节（sub2api 是 500 MB；rosetta 的程序包约 30 MB）。
	maxDownload = 200 << 20
	// rollbackPage 是列退回版本时取几个 Release（去掉草稿、预发布、不比现在旧的，还要剩够 3 个）。
	rollbackPage = 15
)

// ErrBusy 是已经有一次更新或退回在做。
var ErrBusy = errors.New("已经在更新或回退，等它做完")

// ErrUpToDate 是已经是最新版本，不用更新。
var ErrUpToDate = errors.New("已是最新版本")

// ErrNotAllowed 是要退回的版本不在能退回的列表里（只能退回比现在旧的最近 3 个正式版本）。
var ErrNotAllowed = errors.New("只能回退到比当前旧的最近 3 个版本")

// Release 是一个 GitHub Release。Version 带 v，例 v0.1.6；Notes 是它的说明（publish.sh 写的“这一版改了什么”）。
type Release struct {
	Version     string `json:"version"`
	Name        string `json:"name"`
	Notes       string `json:"notes"`
	PublishedAt string `json:"published_at"`
	URL         string `json:"url"`
	assets      []asset
}

type asset struct{ name, url string }

// Info 是一次查新版本的结果。
type Info struct {
	Current   string   `json:"current"`    // 现在的版本，例 v0.1.5
	Latest    string   `json:"latest"`     // 最新的正式版本；没查到时同 Current
	HasUpdate bool     `json:"has_update"` // 最新的比现在的新
	Release   *Release `json:"release"`    // 最新版本的说明；没查到时 null
	CheckedAt string   `json:"checked_at"` // 什么时候从 GitHub 查的（RFC 3339）；没查到过时为空
	// Warning 是这次没查成的原因（例“连不上 api.github.com”）；有上次记的结果时照样回那份。
	Warning string `json:"warning,omitempty"`
}

// Updater 管查新版本、更新、退回。零值不能用，用 New。并发安全。
type Updater struct {
	current string
	api     string                 // GitHub API 的地址，测试换成本机的
	client  *http.Client           // 查 Release、下载用
	exe     func() (string, error) // 要换的程序文件；默认 os.Executable（解开符号链接）
	trusted func(*url.URL) bool    // 能从哪里下载；默认 github.com、*.githubusercontent.com，只走 https
	now     func() time.Time

	mu        sync.Mutex
	latest    *Release
	checkedAt time.Time

	busy sync.Mutex // 同一时刻只做一次更新或退回
}

// Options 是 New 的选项，零值可用（测试才改）。
type Options struct {
	API     string                 // 默认 https://api.github.com
	Client  *http.Client           // 默认带 2 分钟超时的客户端（走环境变量的代理）
	Exe     func() (string, error) // 默认 os.Executable
	Trusted func(*url.URL) bool    // 默认只信 github.com、*.githubusercontent.com 的 https
	Now     func() time.Time
}

// Program 是要换的程序文件（启动时认的，解开了符号链接）。重启（主进程换工作进程）用它起新工作进程。
func (u *Updater) Program() (string, error) { return u.exe() }

// New 建一个 Updater。current 是现在的版本号（buildinfo.Version）。
func New(current string, o Options) *Updater {
	u := &Updater{current: current, api: o.API, client: o.Client, exe: o.Exe, trusted: o.Trusted, now: o.Now}
	if u.api == "" {
		u.api = "https://api.github.com"
	}
	if u.client == nil {
		u.client = &http.Client{Timeout: 2 * time.Minute}
	}
	if u.exe == nil {
		// 启动时认一次：后来程序文件换过，os.Executable 也还是这个路径（见 install），这里先认下更稳。
		p, err := os.Executable()
		if err == nil {
			p, err = filepath.EvalSymlinks(p)
		}
		u.exe = func() (string, error) { return p, err }
	}
	if u.trusted == nil {
		u.trusted = github
	}
	if u.now == nil {
		u.now = time.Now
	}
	return u
}

// github 是默认能下载的地方：https 的 github.com、*.githubusercontent.com（Release 的文件跳转到那里）。
func github(u *url.URL) bool {
	h := u.Hostname()
	return u.Scheme == "https" && (h == "github.com" || strings.HasSuffix(h, ".github.com") || strings.HasSuffix(h, ".githubusercontent.com"))
}

// Check 查最新版本。记的结果不到 20 分钟、force 为假时直接用记的。查不成时回上次记的（带 Warning），没有就回 Current。
func (u *Updater) Check(ctx context.Context, force bool) Info {
	u.mu.Lock()
	r, at := u.latest, u.checkedAt
	u.mu.Unlock()
	warn := ""
	if force || r == nil || u.now().Sub(at) >= CacheTTL {
		got, err := u.fetchLatest(ctx)
		if err == nil {
			r, at = got, u.now()
			u.mu.Lock()
			u.latest, u.checkedAt = r, at
			u.mu.Unlock()
		} else {
			warn = err.Error()
		}
	}
	info := Info{Current: u.current, Latest: u.current, Warning: warn}
	if r != nil {
		info.Latest, info.Release, info.CheckedAt = r.Version, r, at.UTC().Format(time.RFC3339)
		info.HasUpdate = Compare(u.current, r.Version) < 0
	}
	return info
}

// Update 换成最新版本，返回换上的版本号。已是最新时返回 ErrUpToDate。
func (u *Updater) Update(ctx context.Context) (string, error) {
	if !u.busy.TryLock() {
		return "", ErrBusy
	}
	defer u.busy.Unlock()
	r, err := u.fetchLatest(ctx)
	if err != nil {
		return "", err
	}
	if Compare(u.current, r.Version) >= 0 {
		return "", ErrUpToDate
	}
	return r.Version, u.install(ctx, r)
}

// Rollbacks 是能退回的版本：比现在旧的正式版本（不要草稿、预发布），新的在前，最多 3 个。
func (u *Updater) Rollbacks(ctx context.Context) ([]Release, error) {
	var rs []ghRelease
	if err := u.getJSON(ctx, fmt.Sprintf("%s/repos/%s/releases?per_page=%d", u.api, Repo, rollbackPage), &rs); err != nil {
		return nil, err
	}
	var out []Release
	for _, g := range rs {
		r := g.release()
		if g.Draft || g.Prerelease || Compare(r.Version, u.current) >= 0 || slices.ContainsFunc(out, func(o Release) bool { return o.Version == r.Version }) {
			continue
		}
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b Release) int { return Compare(b.Version, a.Version) })
	if len(out) > MaxRollback {
		out = out[:MaxRollback]
	}
	return out, nil
}

// Rollback 退回到 version（带不带 v 都行），它要在 Rollbacks 里。
func (u *Updater) Rollback(ctx context.Context, version string) error {
	if !u.busy.TryLock() {
		return ErrBusy
	}
	defer u.busy.Unlock()
	rs, err := u.Rollbacks(ctx)
	if err != nil {
		return err
	}
	want := "v" + strings.TrimPrefix(strings.TrimSpace(version), "v")
	i := slices.IndexFunc(rs, func(r Release) bool { return r.Version == want })
	if i < 0 {
		return ErrNotAllowed
	}
	return u.install(ctx, &rs[i])
}

// ghRelease 是 GitHub API 回的一个 Release（只取用到的字段）。
type ghRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	HTMLURL     string `json:"html_url"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	Assets      []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func (g ghRelease) release() Release {
	r := Release{Version: "v" + strings.TrimPrefix(g.TagName, "v"), Name: g.Name, Notes: g.Body, PublishedAt: g.PublishedAt, URL: g.HTMLURL}
	for _, a := range g.Assets {
		r.assets = append(r.assets, asset{a.Name, a.URL})
	}
	return r
}

func (u *Updater) fetchLatest(ctx context.Context) (*Release, error) {
	var g ghRelease
	if err := u.getJSON(ctx, fmt.Sprintf("%s/repos/%s/releases/latest", u.api, Repo), &g); err != nil {
		return nil, err
	}
	r := g.release()
	return &r, nil
}

func (u *Updater) getJSON(ctx context.Context, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := u.client.Do(req)
	if err != nil {
		return fmt.Errorf("查 GitHub 的版本：%w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("查 GitHub 的版本：回 %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v); err != nil {
		return fmt.Errorf("查 GitHub 的版本：读不懂回复：%w", err)
	}
	return nil
}

// install 下载 r 的程序包、核对、解出程序、试跑，再原子替换程序文件（旧的复制一份留成 <程序>.backup）。
func (u *Updater) install(ctx context.Context, r *Release) error {
	pkg := fmt.Sprintf("rosetta_%s_%s_%s.tar.gz", strings.TrimPrefix(r.Version, "v"), runtime.GOOS, runtime.GOARCH)
	var pkgURL, sumURL string
	for _, a := range r.assets {
		switch a.name {
		case pkg:
			pkgURL = a.url
		case "checksums.txt":
			sumURL = a.url
		}
	}
	if pkgURL == "" {
		return fmt.Errorf("%s 没有 %s/%s 的程序包", r.Version, runtime.GOOS, runtime.GOARCH)
	}
	if sumURL == "" {
		return fmt.Errorf("%s 没有 checksums.txt，不能核对程序包", r.Version)
	}
	exe, err := u.exe()
	if err != nil {
		return fmt.Errorf("找不到程序文件：%w", err)
	}
	// 临时目录放在程序旁边：最后的 rename 在同一个文件系统上，是原子的。
	tmp, err := os.MkdirTemp(filepath.Dir(exe), ".rosetta-update-*")
	if err != nil {
		return fmt.Errorf("程序所在的目录写不了（%w）：要让运行 rosetta 的用户能写这个目录", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	sums, err := u.download(ctx, sumURL, 1<<20)
	if err != nil {
		return err
	}
	data, err := u.download(ctx, pkgURL, maxDownload)
	if err != nil {
		return err
	}
	if err := verify(data, pkg, sums); err != nil {
		return err
	}
	bin := filepath.Join(tmp, "rosetta")
	if err := extract(data, bin); err != nil {
		return err
	}
	if err := tryRun(ctx, bin, r.Version); err != nil {
		return err
	}
	// 旧程序复制一份留成 .backup，新程序再 rename 盖到原来的路径上（原子的）。不把旧程序改名：正在跑的进程
	// 按 /proc/self/exe 认自己的程序，改了名它就认成 .backup 了；盖上去时旧的那份被删，它还认原来的路径。
	if err := copyFile(exe, exe+".backup"); err != nil {
		return fmt.Errorf("备份旧程序：%w", err)
	}
	if err := os.Rename(bin, exe); err != nil {
		return fmt.Errorf("换程序：%w", err)
	}
	return nil
}

// copyFile 把 src 复制成 dst（先写临时文件再改名，权限同 src）。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// download 下载 rawURL（只从信得过的地方，跟着跳转也查），最多 limit 字节。
func (u *Updater) download(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	p, err := url.Parse(rawURL)
	if err != nil || !u.trusted(p) {
		return nil, fmt.Errorf("不从这个地址下载：%s", rawURL)
	}
	c := *u.client
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !u.trusted(req.URL) {
			return fmt.Errorf("不跳转到这个地址：%s", req.URL.Host)
		}
		if len(via) >= 10 {
			return errors.New("跳转太多次")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载 %s：%w", path(p), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载 %s：回 %d", path(p), resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("下载 %s：%w", path(p), err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("下载 %s：超过 %d 字节", path(p), limit)
	}
	return b, nil
}

func path(u *url.URL) string { return filepath.Base(u.Path) }

// verify 按 checksums.txt（sha256sum 的格式：“<哈希>  <文件名>”）核对程序包。
func verify(data []byte, name string, sums []byte) error {
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			if !strings.EqualFold(f[0], got) {
				return fmt.Errorf("%s 的 sha256 对不上：应该是 %s，下载到的是 %s", name, f[0], got)
			}
			return nil
		}
	}
	return fmt.Errorf("checksums.txt 里没有 %s", name)
}

// extract 从程序包里解出 rosetta（只要名字是 rosetta 的普通文件，不管在哪层目录），写到 dst（可执行）。
func extract(data []byte, dst string) error {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("程序包不是 gzip：%w", err)
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("程序包里没有 rosetta")
		}
		if err != nil {
			return fmt.Errorf("读程序包：%w", err)
		}
		if h.Typeflag != tar.TypeReg || filepath.Base(h.Name) != "rosetta" || strings.Contains(h.Name, "..") {
			continue
		}
		if h.Size > maxDownload {
			return fmt.Errorf("程序太大：%d 字节", h.Size)
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, io.LimitReader(tr, maxDownload))
		if e := f.Close(); err == nil {
			err = e
		}
		return err
	}
}

// tryRun 跑一次新程序的 “rosetta version”：要能在这台机器上跑，打出来的版本号要是 want。
func tryRun(ctx context.Context, bin, want string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "version").Output()
	if err != nil {
		return fmt.Errorf("新程序跑不起来：%w", err)
	}
	if got := strings.TrimSpace(string(out)); got != "rosetta "+want {
		return fmt.Errorf("新程序的版本不对：%q，应该是 rosetta %s", got, want)
	}
	return nil
}

// Compare 比较两个版本号（vX.Y.Z，后面的 -xxx 不看，dev 算 0.0.0）：a 旧回 -1，一样回 0，a 新回 1。
// 照 sub2api 的 compareVersions。
func Compare(a, b string) int {
	pa, pb := parse(a), parse(b)
	for i := range pa {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func parse(v string) [3]int {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexByte(v, '-'); i >= 0 {
		v = v[:i]
	}
	var out [3]int
	for i, p := range strings.SplitN(v, ".", 3) {
		out[i], _ = strconv.Atoi(p)
	}
	return out
}
