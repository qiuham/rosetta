package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGitHub 是本机的假 GitHub：几个 Release，每个带这个系统、架构的程序包（里面的 rosetta 是个打印版本号的脚本）
// 和 checksums.txt。bad 为真时 checksums.txt 里的哈希是错的。
type fakeGitHub struct {
	srv   *httptest.Server
	calls atomic.Int32 // 查 latest 的次数
	bad   bool
	vers  []string // 新的在前，第一个是 latest
}

func newFake(t *testing.T, vers ...string) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{vers: vers}
	pkgs := map[string][]byte{}
	for _, v := range vers {
		pkgs[v] = pkgOf(t, v)
	}
	mux := http.NewServeMux()
	rel := func(v string) map[string]any {
		name := fmt.Sprintf("rosetta_%s_%s_%s.tar.gz", strings.TrimPrefix(v, "v"), runtime.GOOS, runtime.GOARCH)
		return map[string]any{"tag_name": v, "name": "rosetta " + v, "body": "- 改了 " + v, "published_at": "2026-11-28T10:00:00Z",
			"html_url": f.srv.URL + "/releases/" + v, "assets": []map[string]string{
				{"name": name, "browser_download_url": f.srv.URL + "/dl/" + v + "/" + name},
				{"name": "checksums.txt", "browser_download_url": f.srv.URL + "/dl/" + v + "/checksums.txt"},
			}}
	}
	mux.HandleFunc("GET /repos/qiuham/rosetta/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		f.calls.Add(1)
		_ = json.NewEncoder(w).Encode(rel(f.vers[0]))
	})
	mux.HandleFunc("GET /repos/qiuham/rosetta/releases", func(w http.ResponseWriter, _ *http.Request) {
		var out []map[string]any
		for _, v := range f.vers {
			out = append(out, rel(v))
		}
		out = append(out, map[string]any{"tag_name": "v9.9.9", "draft": true}) // 草稿不算
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /dl/{v}/{name}", func(w http.ResponseWriter, r *http.Request) {
		v, name := r.PathValue("v"), r.PathValue("name")
		if name == "checksums.txt" {
			sum := sha256.Sum256(pkgs[v])
			h := hex.EncodeToString(sum[:])
			if f.bad {
				h = strings.Repeat("0", 64)
			}
			_, _ = fmt.Fprintf(w, "%s  %s\n", h, fmt.Sprintf("rosetta_%s_%s_%s.tar.gz", strings.TrimPrefix(v, "v"), runtime.GOOS, runtime.GOARCH))
			return
		}
		_, _ = w.Write(pkgs[v])
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// pkgOf 是版本 v 的程序包：rosetta_<v>_<系统>_<架构>/rosetta 是个脚本，“rosetta version” 打印 “rosetta <v>”。
func pkgOf(t *testing.T, v string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	script := []byte("#!/bin/sh\necho rosetta " + v + "\n")
	dir := fmt.Sprintf("rosetta_%s_%s_%s/", strings.TrimPrefix(v, "v"), runtime.GOOS, runtime.GOARCH)
	for _, h := range []*tar.Header{{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}, {Name: dir + "README.md", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2}} {
		must(t, tw.WriteHeader(h))
		if h.Typeflag == tar.TypeReg {
			_, _ = tw.Write([]byte("hi"))
		}
	}
	must(t, tw.WriteHeader(&tar.Header{Name: dir + "rosetta", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(script))}))
	_, _ = tw.Write(script)
	must(t, tw.Close())
	must(t, zw.Close())
	return buf.Bytes()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// updater 是现在版本 current 的 Updater：查本机的假 GitHub，程序文件是临时目录里的 rosetta（内容 “old”）。
func (f *fakeGitHub) updater(t *testing.T, current string, now func() time.Time) (*Updater, string) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "rosetta")
	must(t, os.WriteFile(exe, []byte("old"), 0o755))
	host := strings.TrimPrefix(f.srv.URL, "http://")
	return New(current, Options{API: f.srv.URL, Client: f.srv.Client(), Exe: func() (string, error) { return exe, nil }, Now: now,
		Trusted: func(u *url.URL) bool { return u.Host == host }}), exe
}

// 查新版本：有新的报 has_update、带说明；20 分钟内不再查 GitHub，force 时查；查不成时回上次记的、带原因。
func TestCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("没有 Windows 版")
	}
	f := newFake(t, "v0.1.6", "v0.1.5")
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	u, _ := f.updater(t, "v0.1.5", func() time.Time { return now })
	ctx := context.Background()
	info := u.Check(ctx, false)
	if !info.HasUpdate || info.Latest != "v0.1.6" || info.Release == nil || info.Release.Notes != "- 改了 v0.1.6" || info.Warning != "" {
		t.Fatalf("有新版本：%+v", info)
	}
	now = now.Add(19 * time.Minute)
	u.Check(ctx, false)
	if f.calls.Load() != 1 {
		t.Fatalf("20 分钟内用记的：查了 %d 次", f.calls.Load())
	}
	u.Check(ctx, true)
	now = now.Add(21 * time.Minute)
	u.Check(ctx, false)
	if f.calls.Load() != 3 {
		t.Fatalf("force、过了 20 分钟都要查：查了 %d 次", f.calls.Load())
	}
	f.srv.Close()
	if info := u.Check(ctx, true); info.Latest != "v0.1.6" || info.Warning == "" {
		t.Fatalf("查不成回上次的：%+v", info)
	}
	if info := New("v0.1.5", Options{API: f.srv.URL}).Check(ctx, false); info.HasUpdate || info.Latest != "v0.1.5" || info.Warning == "" {
		t.Fatalf("从没查成过：%+v", info)
	}
}

// 一键更新：换成新程序，旧的留成 .backup；已是最新回 ErrUpToDate；校验和不对不换。
func TestUpdate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("没有 Windows 版")
	}
	f := newFake(t, "v0.1.6", "v0.1.5")
	ctx := context.Background()
	u, exe := f.updater(t, "v0.1.5", nil)
	v, err := u.Update(ctx)
	if err != nil || v != "v0.1.6" {
		t.Fatalf("更新：%s %v", v, err)
	}
	if b, _ := os.ReadFile(exe); !strings.Contains(string(b), "echo rosetta v0.1.6") {
		t.Fatalf("程序没换：%q", b)
	}
	if b, _ := os.ReadFile(exe + ".backup"); string(b) != "old" {
		t.Fatalf("旧程序要留成 .backup：%q", b)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".rosetta-update-*")); len(left) != 0 {
		t.Fatalf("临时目录要删：%v", left)
	}
	u2, _ := f.updater(t, "v0.1.6", nil)
	if _, err := u2.Update(ctx); !errors.Is(err, ErrUpToDate) {
		t.Fatalf("已是最新：%v", err)
	}
	f.bad = true
	u3, exe3 := f.updater(t, "v0.1.5", nil)
	if _, err := u3.Update(ctx); err == nil || !strings.Contains(err.Error(), "sha256 对不上") {
		t.Fatalf("校验和不对：%v", err)
	}
	if b, _ := os.ReadFile(exe3); string(b) != "old" {
		t.Fatalf("校验和不对时不换：%q", b)
	}
}

// 退回：只列比现在旧的正式版本，新的在前，最多 3 个；不在列表里的版本不让退。
func TestRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("没有 Windows 版")
	}
	f := newFake(t, "v0.1.6", "v0.1.5", "v0.1.4", "v0.1.3", "v0.1.2", "v0.1.1")
	ctx := context.Background()
	u, exe := f.updater(t, "v0.1.5", nil)
	rs, err := u.Rollbacks(ctx)
	must(t, err)
	var got []string
	for _, r := range rs {
		got = append(got, r.Version)
	}
	if strings.Join(got, ",") != "v0.1.4,v0.1.3,v0.1.2" {
		t.Fatalf("能退回的：%v", got)
	}
	if err := u.Rollback(ctx, "0.1.1"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("太旧的不让退：%v", err)
	}
	if err := u.Rollback(ctx, "v0.1.6"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("新的不算退回：%v", err)
	}
	must(t, u.Rollback(ctx, "0.1.3"))
	if b, _ := os.ReadFile(exe); !strings.Contains(string(b), "echo rosetta v0.1.3") {
		t.Fatalf("没退回：%q", b)
	}
}

// 不信的地址不下载：默认只信 https 的 github.com、*.githubusercontent.com。
func TestTrusted(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://github.com/qiuham/rosetta/releases/download/v0.1.6/checksums.txt": true,
		"https://release-assets.githubusercontent.com/x":                           true,
		"https://objects.githubusercontent.com/x":                                  true,
		"http://github.com/x":                 false,
		"https://github.com.evil.example/x":   false,
		"https://evilgithubusercontent.com/x": false,
	} {
		u, _ := url.Parse(raw)
		if github(u) != want {
			t.Errorf("%s：应该是 %v", raw, want)
		}
	}
}

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"v0.1.5", "v0.1.6", -1}, {"v0.1.10", "v0.1.9", 1}, {"0.2.0", "v0.2.0", 0}, {"v0.1.5-3-g1a2b3c4", "v0.1.5", 0}, {"dev", "v0.0.1", -1}} {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("%s 比 %s：%d，应该是 %d", c.a, c.b, got, c.want)
		}
	}
}
