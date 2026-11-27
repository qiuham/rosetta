package compare1a

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"rosetta/sdk/testkit/perfcap"
)

// 回复流对照：同一条 Codex 回复流，新链路（真的核心 + conv/codex 读者 + 新入口写者）写的客户端回复，
// 和旧链路（codec/responses 解析 + 入口编码器，照以前 pipeline 的写法驱动）存下的期望值比状态码、内容类型、报文体。
// 每条流跑 4 种：Claude 入口流式、非流式；Responses 入口流式（回复直通）、非流式。

type streamCase struct {
	name    string
	model   string
	account string
	names   map[string]string
	sse     []byte
	private bool
}

type sseEvent struct {
	Name string `json:"name"`
	Data string `json:"data"`
}

func toSSE(evs []sseEvent) []byte {
	var b bytes.Buffer
	for _, e := range evs {
		if e.Name != "" {
			b.WriteString("event: " + e.Name + "\n")
		}
		b.WriteString("data: " + e.Data + "\n\n")
	}
	return b.Bytes()
}

func synthStreams(tb testing.TB) []streamCase {
	f, err := os.Open("testdata/streams.jsonl")
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []streamCase
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for i := 0; sc.Scan(); i++ {
		var s struct {
			Model     string            `json:"model"`
			Account   string            `json:"account"`
			ToolNames map[string]string `json:"tool_names"`
			Events    []sseEvent        `json:"events"`
		}
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			tb.Fatal(err)
		}
		out = append(out, streamCase{name: "synth" + itoa(i), model: s.Model, account: s.Account, names: s.ToolNames, sse: toSSE(s.Events)})
	}
	return out
}

func edgeStream(name string, lines ...string) streamCase {
	var evs []sseEvent
	for _, l := range lines {
		n, d, _ := strings.Cut(l, " ")
		evs = append(evs, sseEvent{Name: n, Data: d})
	}
	return streamCase{name: "edge-" + name, model: "gpt-x", account: "cx01",
		names: map[string]string{"short_tool": "mcp__very_long_original_name"}, sse: toSSE(evs)}
}

// privateStreams 是真实抓到的 Codex 回复流（只读，不打印内容），账号标记空和有各一次。
func privateStreams(tb testing.TB) []streamCase {
	files, _ := filepath.Glob(filepath.Join(perfcap.PrivateDir("live"), "raw*.sse"))
	var out []streamCase
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			tb.Fatal(err)
		}
		for _, acct := range []string{"", node} {
			out = append(out, streamCase{name: "live/" + filepath.Base(f) + "/" + acct, model: perfModel, account: acct, sse: b, private: true})
		}
	}
	return out
}

func allStreams(tb testing.TB) []streamCase {
	cases := append(synthStreams(tb), edgeStreams()...)
	return append(cases, privateStreams(tb)...)
}

// streamModes 是每条流跑的 4 种接法。
var streamModes = []struct {
	entry  string
	stream bool
}{{"claude", true}, {"claude", false}, {"responses", true}, {"responses", false}}

func streamKey(c streamCase, entry string, stream bool) string {
	return c.name + " " + entry + " stream=" + strconv.FormatBool(stream)
}

func TestStreamCompare(t *testing.T) {
	cases := allStreams(t)
	g := loadPair[goldReply](t, "streams.json")
	up := newUpstream(t)
	pass, n, nPriv := 0, 0, 0
	for _, c := range cases {
		if c.private {
			nPriv++
			if !g.hasPriv {
				continue
			}
		}
		up.set(200, "text/event-stream", c.sse)
		for _, m := range streamModes {
			n++
			w, ok := g.get(t, streamKey(c, m.entry, m.stream))
			if !ok {
				continue
			}
			want := w.reply()
			// 每次新建核心：流里的 usage_limit 会摘除节点，不能带到下一次。
			s := newCore(t, replayConv{model: c.model, account: c.account, names: c.names}, up.srv.URL, 1)
			got := do(s, m.entry, m.stream)
			if want != got {
				if c.private {
					t.Errorf("%s %s stream=%v：不同（真实数据，不打印）", c.name, m.entry, m.stream)
					continue
				}
				t.Errorf("%s %s stream=%v：\n旧 %d %s\n%s\n新 %d %s\n%s", c.name, m.entry, m.stream, want.status, want.ctype, want.body, got.status, got.ctype, got.body)
				continue
			}
			pass++
		}
	}
	t.Logf("回复流对照：%d 条流（合成 %d，真实 %d）× 4 种 = %d，逐字节相同 %d", len(cases), len(cases)-nPriv, nPriv, n, pass)
	g.done(t, nPriv)
}
