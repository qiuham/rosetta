package official

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSources 是假的发布渠道：npm、GitHub releases、agy 的 manifest 都在一个 httptest 里。回复全是合成的。
type fakeSources struct {
	mu       sync.Mutex
	npm      map[string]string // 包名 → latest 的 version；没有的包回 404
	releases map[string][]rel  // 仓库（owner/name）→ 版本列表，新的在前；/latest 回第一个正式版
	agy      string            // manifest 的 version；空时回 404
	paths    []string
	srv      *httptest.Server
}

type rel struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

func newFake(t *testing.T) *fakeSources {
	f := &fakeSources{npm: map[string]string{}, releases: map[string][]rel{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// sources 是 Defaults 换成指向假服务的地址（方式、前缀、命令照 Defaults）。
func (f *fakeSources) sources() []Source {
	out := append([]Source{}, Defaults...)
	out[0].URL = f.srv.URL + "/npm/@anthropic-ai/claude-code/latest"
	out[1].URL = f.srv.URL + "/gh/repos/openai/codex/releases"
	out[2].URL = f.srv.URL + "/agy/manifests/linux_amd64.json"
	return out
}

func (f *fakeSources) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.URL.RequestURI())
	if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
		http.Error(w, "不该带令牌", http.StatusBadRequest)
		return
	}
	p := r.URL.Path
	switch {
	case p == "/agy/manifests/linux_amd64.json" && f.agy != "":
		_ = json.NewEncoder(w).Encode(map[string]string{"version": f.agy, "url": "https://example.invalid/cli.tar.gz", "sha512": "x"})
	case strings.HasPrefix(p, "/npm/") && strings.HasSuffix(p, "/latest"):
		v, ok := f.npm[strings.TrimSuffix(strings.TrimPrefix(p, "/npm/"), "/latest")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"name": "x", "version": v})
	case strings.HasPrefix(p, "/gh/repos/"):
		rest := strings.TrimPrefix(p, "/gh/repos/")
		repo, latest := strings.CutSuffix(rest, "/releases/latest")
		if !latest {
			repo = strings.TrimSuffix(rest, "/releases")
		}
		list := f.releases[repo]
		if !latest {
			_ = json.NewEncoder(w).Encode(list)
			return
		}
		for _, x := range list {
			if !x.Draft && !x.Prerelease {
				_ = json.NewEncoder(w).Encode(x)
				return
			}
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

// fakeLocal 是假的本机命令：命令 → 版本；没有的算没装。
func fakeLocal(m map[string]string) func(context.Context, string) (string, error) {
	return func(_ context.Context, cmd string) (string, error) {
		if v, ok := m[cmd]; ok {
			return v, nil
		}
		return "", ErrNotInstalled
	}
}

var ours = map[string]string{"Claude Code": "2.1.331", "Codex": "0.172.0", "agy": "1.5.16"}

func check(t *testing.T, f *fakeSources, local map[string]string) ([]Row, string) {
	t.Helper()
	rows := Check(context.Background(), f.sources(), Deps{HTTP: f.srv.Client(), Ours: func(c string) string { return ours[c] },
		Local: fakeLocal(local)})
	var b bytes.Buffer
	Print(&b, rows)
	return rows, b.String()
}

// 一样、落后（本机也旧 / 本机已经是新的）、查不到、没装，表头和每一行。
func TestCheckTable(t *testing.T) {
	f := newFake(t)
	f.npm["@anthropic-ai/claude-code"] = "2.1.332"
	f.releases["openai/codex"] = []rel{{TagName: "rust-v0.173.0-alpha.1", Prerelease: true}, {TagName: "rust-v0.172.0"}}
	f.agy = "1.5.17"
	rows, out := check(t, f, map[string]string{"claude": "2.1.331", "agy": "1.5.16"})
	want := []Row{
		{Name: "Claude Code", Ours: "2.1.331", Latest: "2.1.332", Local: "2.1.331", Status: StatusBehind + "（本机要先升到 2.1.332）"},
		{Name: "Codex", Ours: "0.172.0", Latest: "0.172.0", LocalErr: "没装", Status: StatusSame},
		{Name: "agy", Ours: "1.5.16", Latest: "1.5.17", Local: "1.5.16", Status: StatusBehind + "（本机要先升到 1.5.17）"},
	}
	for i, w := range want {
		if rows[i] != w {
			t.Errorf("第 %d 行：%+v\n要 %+v", i, rows[i], w)
		}
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "上游") || !strings.Contains(lines[0], "rosetta 照的") ||
		!strings.Contains(lines[1], "2.1.332") || !strings.Contains(lines[2], "没装") || !strings.Contains(lines[3], "1.5.17") {
		t.Fatalf("表：\n%s", out)
	}
	for _, p := range f.paths {
		if p != "/npm/@anthropic-ai/claude-code/latest" && p != "/gh/repos/openai/codex/releases/latest" && p != "/agy/manifests/linux_amd64.json" {
			t.Errorf("多查了 %s", p)
		}
	}

	checkTableMore(t, f)
}

func checkTableMore(t *testing.T, f *fakeSources) {
	// 本机已经升到最新：只写“落后：要重录样本”，不提升级本机。agy 查不到、本机比照的新：提一句。
	f.agy = ""
	rows, _ := check(t, f, map[string]string{"claude": "2.1.332", "agy": "1.5.17"})
	if rows[0].Status != StatusBehind || rows[2].Status != StatusUnknown+"（本机 1.5.17 比照的新）" {
		t.Fatalf("状态：%q %q", rows[0].Status, rows[2].Status)
	}
	// 管理网页不读本机版本（Local 为 nil）。
	rows = Check(context.Background(), f.sources()[:1], Deps{HTTP: f.srv.Client(), Ours: func(c string) string { return ours[c] }})
	if rows[0].Local != "" || rows[0].LocalErr != "" || rows[0].Latest != "2.1.332" {
		t.Fatalf("不读本机版本：%+v", rows[0])
	}
}

// 表的写法：客户端不空不重复、方式只认 json 和 github、地址是 http(s)。Defaults 本身要合规矩。
func TestValidateSources(t *testing.T) {
	if err := Validate(Defaults); err != nil {
		t.Fatalf("Defaults：%v", err)
	}
	bad := []Source{{Client: "A", Kind: KindJSON, URL: "https://x"}, {Client: "A", Kind: "npm", URL: "ftp://x"}, {Kind: KindGitHub, URL: "http://x"}}
	err := Validate(bad)
	for _, want := range []string{"第 2 行：客户端 A 重复", "方式要是 json 或 github", "地址要以", "第 3 行：客户端不能为空"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("要报“%s”：%v", want, err)
		}
	}
}

// 存、读检查结果；没查过时是空的。
func TestSaveLoad(t *testing.T) {
	dir := t.TempDir()
	if s := Load(dir); s.CheckedAt != "" || len(s.Clients) != 0 {
		t.Fatalf("没查过：%+v", s)
	}
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	if err := Save(dir, []Row{{Name: "Claude Code", Latest: "2.1.332"}, {Name: "agy", LatestErr: "回 404"}}, at); err != nil {
		t.Fatal(err)
	}
	s := Load(dir)
	if s.CheckedAt != "2026-11-27T10:00:00+08:00" || s.Clients["Claude Code"].Latest != "2.1.332" || s.Clients["agy"].Error != "回 404" {
		t.Fatalf("读回来：%+v", s)
	}
}

// 查失败：那一行写“失败”，原因列在表下面；别的行照查。latest 是预发布时扫列表；都不是正式版时报错。
func TestCheckFailures(t *testing.T) {
	f := newFake(t)
	f.releases["openai/codex"] = []rel{{TagName: "rust-v0.180.0", Draft: true}, {TagName: "codex-desktop-1.2.0"}}
	rows, out := check(t, f, nil)
	if rows[0].Latest != "" || !strings.Contains(rows[0].LatestErr, "回 404") || rows[0].Status != StatusUnknown {
		t.Fatalf("npm 404：%+v", rows[0])
	}
	if !strings.Contains(rows[1].LatestErr, "没有 rust-v 开头的正式版") {
		t.Fatalf("没有正式版：%+v", rows[1])
	}
	if !strings.Contains(out, "Claude Code 查官方最新版失败：") || !strings.Contains(out, "Codex 查官方最新版失败：") ||
		!strings.Contains(out, "agy 查官方最新版失败") {
		t.Fatalf("失败原因：\n%s", out)
	}
	f.npm["@anthropic-ai/claude-code"] = "latest"
	if rows, _ := check(t, f, nil); !strings.Contains(rows[0].LatestErr, "不是 x.y.z") {
		t.Fatalf("npm 的版本不是 x.y.z：%+v", rows[0])
	}
}

// LatestRelease：latest 是正式版就用它；不是时扫列表取最大的正式版（照 sub2api）。
func TestLatestRelease(t *testing.T) {
	f := newFake(t)
	base := f.srv.URL + "/gh/repos/openai/codex/releases"
	f.releases["openai/codex"] = []rel{{TagName: "rust-v0.171.0"}}
	if v, err := LatestRelease(context.Background(), f.srv.Client(), base, "rust-v"); err != nil || v != "0.171.0" {
		t.Fatalf("latest：%q %v", v, err)
	}
	f.releases["openai/codex"] = []rel{{TagName: "codex-desktop-1.2.0"}, {TagName: "rust-v0.172.0-alpha.1", Prerelease: true},
		{TagName: "rust-v0.173.0", Draft: true}, {TagName: "rust-v0.170.2"}, {TagName: "rust-v0.171.0"}}
	if v, err := LatestRelease(context.Background(), f.srv.Client(), base, "rust-v"); err != nil || v != "0.171.0" {
		t.Fatalf("回退扫列表：%q %v", v, err)
	}
}

// LocalVersion：跑 <命令> --version 取第一个 x.y.z；PATH 里没有时是“没装”；输出里没有版本号时报错。
func TestLocalVersion(t *testing.T) {
	dir := t.TempDir()
	for name, out := range map[string]string{"fake-claude": "2.1.332 (Claude Code)", "fake-codex": "codex-cli 0.172.0", "fake-bad": "dev build"} {
		script := "#!/bin/sh\n[ \"$1\" = --version ] || exit 3\necho '" + out + "'\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	for cmd, want := range map[string]string{"fake-claude": "2.1.332", "fake-codex": "0.172.0"} {
		if v, err := LocalVersion(context.Background(), cmd); err != nil || v != want {
			t.Errorf("%s：%q %v", cmd, v, err)
		}
	}
	if _, err := LocalVersion(context.Background(), "fake-none"); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("没装：%v", err)
	}
	if _, err := LocalVersion(context.Background(), "fake-bad"); err == nil || !strings.Contains(err.Error(), "没有 x.y.z") {
		t.Errorf("输出里没有版本号：%v", err)
	}
}
