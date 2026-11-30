// Package anthropic 是第 1 步 1B 的旧行为对照：Claude 格式的上游（anthropic-key、anthropic-sub、deepseek-claude）
// 和 deepseek-responses。deepseek 的两个（v5-deepseek 以前是 compatible-claude、compatible-responses，分组名 compat-* 沿用，
// 期望值不变：发出的请求 0 差异）。
//
// 期望值由 record_test.go 用旧网关整条路（app.New + 临时配置目录 + sqlite 里的号）对本机假上游跑出来，存成文件：
// 合成输入的存在 testdata/golden/（提交）；真实抓包的存在仓库的 testdata/private/golden1b/anthropic/（不提交）。
// 本文件的对照只跑新代码：core.Server + 新转换器 + 假凭据 + 和旧配置等价的选项，逐字节比。
package anthropic

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/conv/anthropic"
	"rosetta/conv/deepseek"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/testkit/perfcap"
)

// 固定值：旧的一边写进配置和数据库，新的一边写进快照和假凭据。
const (
	acctID    = "acct1"
	callerKey = "tester"
	clientKey = "test-client-key"
	apiKey    = "test-api-key"
	oauthTok  = "test-oauth-access"
	version   = "9.9.9"
	redacted  = "<redacted>"
)

// privateRoot 是真实抓包和它们的期望值（仓库的 testdata/private，不提交；和别的比对测试同一个地方，见 perfcap.PrivateDir）。
var (
	privateRoot   = perfcap.PrivateDir("")
	privateGolden = perfcap.PrivateDir("golden1b/anthropic")
)

// login 是一种上游（旧的执行器配置 × 号的登录方式；新的转换器）。
type login struct {
	name   string // 分组用：key、sub、compat-claude、compat-responses
	conv   string // 新转换器的实现名
	format string // 上游吃的格式：claude、responses
	oauth  bool   // 旧的号是 oauth 号
	prefix string // 地址后缀，例：/compat
	model  string // 请求里写的模型名
}

var logins = []login{
	{name: "key", conv: anthropic.NameKey, format: "claude", model: "claude-sonnet-4-5"},
	{name: "sub", conv: anthropic.NameSub, format: "claude", oauth: true, model: "claude-opus-4-6"},
	{name: "compat-claude", conv: deepseek.NameClaude, format: "claude", prefix: "/compat", model: "deepseek-chat"},
	{name: "compat-responses", conv: deepseek.NameResponses, format: "responses", prefix: "/v1", model: "deepseek-chat"},
}

// headerOpts 是请求头的选项：以前的上游配置 pass_headers、replace_headers、headers 和账号的 headers。
type headerOpts struct {
	name     string
	pass     []string
	replace  bool
	upstream map[string]string
	account  map[string]string
}

var headerVariants = []headerOpts{
	{name: "plain"},
	{name: "layers", pass: []string{"x-trace-*"},
		upstream: map[string]string{"X-Up": "u-{version}", "Anthropic-Version": "2024-01-01", "X-Stainless-Lang": "", "Anthropic-Beta": "b1"},
		account:  map[string]string{"X-Acct": "a1", "User-Agent": "acct/{version}"}},
	{name: "replace", pass: []string{"x-trace-id"}, replace: true, upstream: map[string]string{"X-Only": "1"}},
}

// variant 是一套环境：一种上游 + 一种请求头选项。
type variant struct {
	login
	headerOpts
}

func (v variant) id() string { return v.login.name + "-" + v.headerOpts.name }

// clientReq 是客户端发给网关的请求。
type clientReq struct {
	path   string // /v1/messages、/v1/messages/count_tokens、/v1/responses
	header [][2]string
	body   []byte
}

// upReply 是假上游的回复。
type upReply struct {
	status int
	header [][2]string
	body   []byte
}

// tcase 是一个对照样例。
type tcase struct {
	name  string
	group string // 入口 × 登录方式 × 流式/非流式
	v     variant
	req   clientReq
	reply upReply
	hash  bool // 期望值只存散列（真实抓包）
}

// result 是一个样例跑完看到的东西：上游收到的请求和客户端收到的回复。
type result struct {
	Name     string   `json:"name"`
	Group    string   `json:"group"`
	Upstream []upSeen `json:"upstream"`
	Status   int      `json:"status"`
	Header   []string `json:"header"`
	Body     string   `json:"body"`
}

type upSeen struct {
	Method string   `json:"method"`
	Path   string   `json:"path"`
	Header []string `json:"header"`
	Body   string   `json:"body"`
}

// ---- 假上游 ----

// fakeUp 是假上游：记下收到的请求，回当前样例的回复。样例一个一个跑。
type fakeUp struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reply upReply
	seen  []upSeen
	hash  bool
}

func newFakeUp(t testing.TB) *fakeUp {
	f := &fakeUp{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		rep := f.reply
		f.seen = append(f.seen, upSeen{Method: r.Method, Path: r.URL.RequestURI(), Header: headerLines(r.Header, true), Body: bodyText(b, f.hash)})
		f.mu.Unlock()
		for _, kv := range rep.header {
			w.Header().Add(kv[0], kv[1])
		}
		w.WriteHeader(rep.status)
		_, _ = w.Write(rep.body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeUp) start(c *tcase) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reply, f.seen, f.hash = c.reply, nil, c.hash
}

func (f *fakeUp) take() []upSeen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen
}

// headerLines 把头写成排好序的“名字: 值”。鉴权头的值换成固定串。
func headerLines(h http.Header, request bool) []string {
	var out []string
	for k, vs := range h {
		if !request && (k == "Date" || k == "Content-Length" || k == "Transfer-Encoding") {
			continue
		}
		for _, v := range vs {
			if request && (k == "Authorization" || k == "X-Api-Key") {
				v = redacted
			}
			out = append(out, k+": "+v)
		}
	}
	sort.Strings(out)
	return out
}

func bodyText(b []byte, hash bool) string {
	if hash {
		s := sha256.Sum256(b)
		return "sha256:" + hex.EncodeToString(s[:])
	}
	return string(b)
}

var createdAt = regexp.MustCompile(`"created_at":\d+`)

// normalize 去掉两边必然不同的东西：Responses 回复里的 created_at（收到请求的时刻）。
func normalize(b []byte) []byte { return createdAt.ReplaceAll(b, []byte(`"created_at":0`)) }

// send 把客户端请求发给网关（h），返回客户端看到的回复。
func send(h http.Handler, c *tcase) (int, []string, []byte) {
	req := httptest.NewRequest(http.MethodPost, c.req.path, bytes.NewReader(c.req.body))
	for _, kv := range c.req.header {
		req.Header.Add(kv[0], kv[1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, headerLines(rec.Header(), false), normalize(rec.Body.Bytes())
}

// run 跑一组样例，返回结果。h 是网关，up 是假上游。
func run(h http.Handler, up *fakeUp, cases []tcase) []result {
	out := make([]result, 0, len(cases))
	for i := range cases {
		c := &cases[i]
		up.start(c)
		st, hd, body := send(h, c)
		out = append(out, result{Name: c.name, Group: c.group, Upstream: up.take(), Status: st, Header: hd, Body: bodyText(body, c.hash)})
	}
	return out
}

// ---- 新的一边 ----

type callers struct{}

func (callers) Lookup(*http.Request, *core.Entry) (core.Caller, *core.Failure) {
	return core.Caller{Name: callerKey, Strip: []string{"X-Api-Key", "Authorization"}}, nil
}

// creds 给和旧的数据库里一样的凭据。
type creds struct{ h core.Header }

func (c creds) Get(context.Context, string, uint64) (core.Credential, error) {
	return core.Credential{Version: 1, Header: c.h}, nil
}

func (c creds) Invalid(context.Context, string, uint64, uint64) core.InvalidResult {
	return core.InvalidResult{Kind: core.Fresh, Cred: core.Credential{Version: 1, Header: c.h}}
}

type quiet struct{}

func (quiet) Eject(string, uint64, time.Time, string) {}
func (quiet) Meter(string, uint64, []core.Meter)      {}
func (quiet) Record(core.Record)                      {}
func (quiet) Log(int, string, ...any)                 {}

// fillVersion 照以前 cred.FillVersion。
func fillVersion(v, ver string) string { return strings.ReplaceAll(v, "{version}", ver) }

// mapHeaders 把以前的头映射（值为空串表示不发，值里能写 {version}）换成 headers 选项，按名字排序。
func mapHeaders(m map[string]string, ver string) []opt.Header {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]opt.Header, 0, len(m))
	for _, k := range keys {
		if m[k] == "" {
			out = append(out, opt.Header{Name: http.CanonicalHeaderKey(k), Delete: true})
			continue
		}
		out = append(out, opt.Header{Name: http.CanonicalHeaderKey(k), Value: fillVersion(m[k], ver)})
	}
	return out
}

// options 是和旧配置等价的选项。只有 anthropic-sub 有版本号（以前只有 oauth 号用 {version}）。
func options(t testing.TB, v variant) any {
	ver := ""
	if v.oauth {
		ver = version
	}
	base := opt.Base{PassHeaders: v.pass, ReplaceHeaders: v.replace,
		Headers: append(mapHeaders(v.upstream, ver), mapHeaders(v.account, ver)...)}
	var o interface{ Validate() error }
	switch v.conv {
	case anthropic.NameKey:
		x := anthropic.KeyDefaults()
		base.TLS = x.TLS // 第 1 层默认的 TLS 档案（official.yaml）照用
		x.Base = base
		o = &x
	case anthropic.NameSub:
		x := anthropic.SubDefaults()
		base.TLS = x.TLS
		x.Base, x.ClientVersion = base, version
		o = &x
	case deepseek.NameClaude:
		x := deepseek.ClaudeDefaults()
		x.Base = base
		o = &x
	case deepseek.NameResponses:
		x := deepseek.ResponsesDefaults()
		x.Base = base
		o = &x
	}
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	return o
}

func credOf(v variant) core.Header {
	switch {
	case v.oauth:
		return core.Header{{Name: "Authorization", Value: "Bearer " + oauthTok}}
	case v.format == "responses":
		return core.Header{{Name: "Authorization", Value: "Bearer " + apiKey}}
	}
	return core.Header{{Name: "X-Api-Key", Value: apiKey}}
}

// newCore 建新的一边：核心 + 三个入口 + 这个变体的转换器，一个节点指向假上游。
func newCore(t testing.TB, v variant, base string) http.Handler {
	paths := []string{"POST /v1/messages", "POST /v1/messages/count_tokens", "POST /v1/responses"}
	s := core.New(core.Config[ir.Request, ir.Event]{
		Clients: map[string]core.Client[ir.Request, ir.Event]{
			paths[0]: claude.Client{},
			paths[1]: claude.Client{},
			paths[2]: responses.Client{},
		},
		Upstreams: map[string]core.Upstream[ir.Request, ir.Event]{anthropic.NameKey: anthropic.Key{}, anthropic.NameSub: anthropic.Sub{},
			deepseek.NameClaude: deepseek.Claude.Converter, deepseek.NameResponses: deepseek.Responses.Converter},
		Callers:     callers{},
		Credentials: creds{h: credOf(v)},
		Reporter:    quiet{},
		NewID:       func() string { return "req0123456789abc" },
		Now:         func() time.Time { return time.Unix(1763600000, 0) },
	})
	snap := &core.Snapshot{Version: 1,
		Pools: []core.Pool{{Name: "up", Retry: core.RetryPolicy{MaxAttempts: 3, MaxWait: time.Second},
			Timeouts: core.Timeouts{FirstByte: 5 * time.Second, Idle: 5 * time.Second}}},
		Nodes: []core.Node{{ID: acctID, Gen: 1, Pool: "up", Endpoint: core.Endpoint{BaseURL: base + v.prefix}, Converter: v.conv,
			Opts: options(t, v), Weight: 1}}}
	for _, p := range paths {
		snap.Routes = append(snap.Routes, core.Route{EntryPath: p, Pool: "up"})
		snap.Entries = append(snap.Entries, coretest.EntriesFor(p)...)
	}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	// 每个样例前重新换上同一份快照（Taken 是零值：清掉本地摘除）。样例各自独立：一个样例的错误（例：403 冷却）
	// 摘除了节点，不影响下一个样例；会话状态、连接照留。
	h := s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next := *snap
		if err := s.Apply(&next); err != nil {
			t.Fatal(err)
		}
		h.ServeHTTP(w, r)
	})
}

// runNew 用新代码跑全部样例（按变体分组，一个变体一套核心）。
func runNew(t testing.TB, cases []tcase) []result {
	up := newFakeUp(t)
	var out []result
	for _, group := range byVariant(cases) {
		h := newCore(t, group[0].v, up.srv.URL)
		out = append(out, run(h, up, group)...)
	}
	return out
}

// byVariant 按变体分组，保持样例的先后。
func byVariant(cases []tcase) [][]tcase {
	idx := map[string]int{}
	var out [][]tcase
	for _, c := range cases {
		i, ok := idx[c.v.id()]
		if !ok {
			i = len(out)
			idx[c.v.id()] = i
			out = append(out, nil)
		}
		out[i] = append(out[i], c)
	}
	return out
}

// ---- 期望值文件 ----

func readGolden(t testing.TB, path string) map[string]result {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	out := map[string]result{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<26)
	for sc.Scan() {
		var r result
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		out[r.Name] = r
	}
	return out
}

// tally 是一组的对照数字。
type tally struct{ n, same int }

// compare 逐个比，只报样例名、哪一项、差异类型和位置（不打印报文内容）。返回每组的数字。
func compare(t *testing.T, want map[string]result, got []result) map[string]*tally {
	groups := map[string]*tally{}
	for _, g := range got {
		tl := groups[g.Group]
		if tl == nil {
			tl = &tally{}
			groups[g.Group] = tl
		}
		tl.n++
		w, ok := want[g.Name]
		if !ok {
			t.Errorf("%s：没有期望值", g.Name)
			continue
		}
		if d := diff(w, g); d != "" {
			t.Errorf("%s：%s", g.Name, d)
			continue
		}
		tl.same++
	}
	if len(got) != len(want) {
		t.Errorf("样例 %d 个，期望值 %d 个", len(got), len(want))
	}
	return groups
}

func diff(w, g result) string {
	switch {
	case w.Status != g.Status:
		return fmt.Sprintf("客户端状态码不同：旧 %d，新 %d", w.Status, g.Status)
	case len(w.Upstream) != len(g.Upstream):
		return fmt.Sprintf("上游收到的请求数不同：旧 %d，新 %d", len(w.Upstream), len(g.Upstream))
	}
	for i := range w.Upstream {
		a, b := w.Upstream[i], g.Upstream[i]
		switch {
		case a.Method != b.Method || a.Path != b.Path:
			return fmt.Sprintf("第 %d 个上游请求的方法或路径不同：旧 %s %s，新 %s %s", i+1, a.Method, a.Path, b.Method, b.Path)
		case strings.Join(a.Header, "\n") != strings.Join(b.Header, "\n"):
			return fmt.Sprintf("第 %d 个上游请求的头不同：%s", i+1, lineDiff(a.Header, b.Header))
		case a.Body != b.Body:
			return fmt.Sprintf("第 %d 个上游请求体不同，从第 %d 个字节起", i+1, firstDiff(a.Body, b.Body))
		}
	}
	switch {
	case strings.Join(w.Header, "\n") != strings.Join(g.Header, "\n"):
		return "客户端回复头不同：" + lineDiff(w.Header, g.Header)
	case w.Body != g.Body:
		return fmt.Sprintf("客户端回复体不同，从第 %d 个字节起", firstDiff(w.Body, g.Body))
	}
	return ""
}

// lineDiff 只报头名：哪些名字只在一边有，或值不同。
func lineDiff(a, b []string) string {
	name := func(l string) string { n, _, _ := strings.Cut(l, ":"); return n }
	ma, mb := map[string][]string{}, map[string][]string{}
	for _, l := range a {
		ma[name(l)] = append(ma[name(l)], l)
	}
	for _, l := range b {
		mb[name(l)] = append(mb[name(l)], l)
	}
	var out []string
	for n, la := range ma {
		if strings.Join(la, "\n") != strings.Join(mb[n], "\n") {
			out = append(out, n)
		}
	}
	for n := range mb {
		if _, ok := ma[n]; !ok {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

func firstDiff(a, b string) int {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}
