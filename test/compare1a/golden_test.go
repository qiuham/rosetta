package compare1a

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"rosetta/sdk/testkit/perfcap"
)

// 期望值：旧代码算出的结果，由切换前的 record_test.go 写成文件（已随旧代码删掉，在 git 历史里）。
// 一个对照一个 gzip 压缩的 JSON 文件（大请求体有 1 MB，不压缩要 8 MB），键是样例名，值里的字节是 base64。
// 合成输入的写进 testdata/golden/（提交）；真实抓包的写进 testdata/private/golden2/codex/（不提交）。
//
// 第 2 步（Codex 照官方组装）有意改了 Codex 的请求：requests.json、claude_to_codex.json 两个期望文件用 ROSETTA_RECORD2=1
// 重新生成（只换请求，回复流、错误、信号的期望文件不动），差异统计打在日志里（待用户批，见第 2 步报告）。
// 第 1 步的私有期望值在 testdata/private/golden1b/codex/，统计时当旧值读。

const goldenDir = "testdata/golden"

func privateGoldenDir() string { return filepath.Join(perfcap.PrivateDir("golden1b"), "codex") }

// changed2 是第 2 步重新生成的期望文件：私有的那份在 golden2（第 1 步的留在 golden1b，别的分支还要用）。
var changed2 = map[string]bool{"requests.json": true, "claude_to_codex.json": true}

// recording 报告这次是不是在重新生成第 2 步改过的请求期望值（ROSETTA_RECORD2=1）。
func recording() bool { return os.Getenv("ROSETTA_RECORD2") == "1" }

// writeGolden 写一个期望文件（gzip 压缩的 JSON）。
func writeGolden(tb testing.TB, name string, private bool, v any) {
	tb.Helper()
	p := goldenPath(name, private)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		tb.Fatal(err)
	}
	f, err := os.Create(p)
	if err != nil {
		tb.Fatal(err)
	}
	zw, _ := gzip.NewWriterLevel(f, gzip.BestCompression)
	if err := json.NewEncoder(zw).Encode(v); err != nil {
		tb.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		tb.Fatal(err)
	}
	if err := f.Close(); err != nil {
		tb.Fatal(err)
	}
}

func goldenPath(name string, private bool) string {
	if private && changed2[name] {
		return filepath.Join(perfcap.PrivateDir("golden2"), "codex", name+".gz")
	}
	if private {
		return filepath.Join(privateGoldenDir(), name+".gz")
	}
	return filepath.Join(goldenDir, name+".gz")
}

// goldReq 是一个请求体的期望值：报文体，或者错误文字。
type goldReq struct {
	Body []byte `json:"body,omitempty"`
	Err  string `json:"err,omitempty"`
}

// goldReply 是写给客户端的回复。
type goldReply struct {
	Status int    `json:"status"`
	Ctype  string `json:"ctype"`
	Body   []byte `json:"body"`
}

func (g goldReply) reply() reply {
	return reply{status: g.Status, ctype: g.Ctype, body: string(g.Body)}
}

// goldError 是上游错误体转成的客户端错误。
type goldError struct {
	Status int    `json:"status"`
	Type   string `json:"type"`
	Msg    string `json:"message"`
}

// goldSignal 是错误规则的结论。EjectUntil 是 Unix 纳秒，0 表示不摘除；Wait 是纳秒。
type goldSignal struct {
	Then              uint8    `json:"then"`
	Times             int      `json:"times,omitempty"`
	Wait              int64    `json:"wait,omitempty"`
	EjectUntil        int64    `json:"eject_until,omitempty"`
	CredentialInvalid bool     `json:"credential_invalid,omitempty"`
	Marks             []string `json:"marks"`
	Reason            string   `json:"reason,omitempty"`
}

// goldSignals 是错误规则对照的期望文件：结论，加上以前的规则执行出错的次数（只用来打日志）。
type goldSignals struct {
	RuleErrors int                   `json:"rule_errors"`
	Cases      map[string]goldSignal `json:"cases"`
}

// loadGolden 读一个期望文件。私有文件不在时返回 false；合成的不在算失败。
func loadGolden(tb testing.TB, name string, private bool, v any) bool {
	f, err := os.Open(goldenPath(name, private))
	if private && errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		tb.Fatalf("读期望文件：%v（切换前的记录器生成，见 git 历史里的 record_test.go）", err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		tb.Fatalf("期望文件 %s 坏了：%v", name, err)
	}
	if err := json.NewDecoder(zr).Decode(v); err != nil {
		tb.Fatalf("期望文件 %s 坏了：%v", name, err)
	}
	return true
}

// golden 是一个对照的期望值：合成的和真实抓包的分两个文件。
type golden[T any] struct {
	want    map[string]T
	priv    map[string]bool // 真实抓包的样例名
	hasPriv bool
	seen    map[string]bool
	fresh   map[string]T // 重新生成的新值（recording）
	stats   *diffStats
}

func loadPair[T any](tb testing.TB, name string) *golden[T] {
	g := &golden[T]{want: map[string]T{}, priv: map[string]bool{}, seen: map[string]bool{}}
	loadGolden(tb, name, false, &g.want)
	if recording() {
		// 重新生成时，私有的旧值从第 1 步的目录读（统计差异用）。
		var priv map[string]T
		old := filepath.Join(privateGoldenDir(), name+".gz")
		if f, err := os.Open(old); err == nil {
			zr, _ := gzip.NewReader(f)
			if json.NewDecoder(zr).Decode(&priv) == nil {
				g.hasPriv = true
				for k, v := range priv {
					g.want[k], g.priv[k] = v, true
				}
			}
			_ = f.Close()
		}
		return g
	}
	var priv map[string]T
	if g.hasPriv = loadGolden(tb, name, true, &priv); g.hasPriv {
		for k, v := range priv {
			g.want[k], g.priv[k] = v, true
		}
	}
	return g
}

// get 取一个样例的期望值；期望文件里没有就报失败。
func (g *golden[T]) get(tb testing.TB, name string) (T, bool) {
	g.seen[name] = true
	v, ok := g.want[name]
	if !ok {
		tb.Errorf("%s：期望文件里没有这个样例", name)
	}
	return v, ok
}

// unused 报期望文件里有、这次没跑到的样例（输入少了）。没有真实抓包时不看私有的。
func (g *golden[T]) unused(tb testing.TB, nPriv int) {
	var left []string
	for k := range g.want {
		if !g.seen[k] && (nPriv > 0 || !g.priv[k]) {
			left = append(left, k)
		}
	}
	sort.Strings(left)
	for _, k := range left {
		tb.Errorf("%s：期望文件里有，这次没跑到", k)
	}
}

// skipPrivate：真实抓包在、私有期望值不在时，真实抓包这部分跳过。
func (g *golden[T]) skipPrivate(nPriv int) bool { return nPriv > 0 && !g.hasPriv }

// done 在对照最后调：报没跑到的样例；真实抓包那部分跳过了就 t.Skip。
func (g *golden[T]) done(t *testing.T, nPriv int) {
	g.unused(t, nPriv)
	if g.skipPrivate(nPriv) {
		t.Skipf("私有期望值不在（%s），真实抓包 %d 个跳过", privateGoldenDir(), nPriv)
	}
}
