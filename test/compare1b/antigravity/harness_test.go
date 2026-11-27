// Package agcompare 是第 1 步 1B 的 Antigravity 旧行为对照（设计稿 plan-core-sdk.md 9.3 第二关）。
//
// 做法是“存期望值”：切换前的 record_test.go（已随旧代码删掉，在 git 历史里）用旧网关（app.New + 示例配置的规则 + sqlite 里的号）
// 对本机假 Antigravity 跑全部输入，把“上游收到的请求 + 客户端收到的回复”写成期望文件；
// compare_test.go 用新核心（core.Server + conv/antigravity + 假凭据）跑同样的输入，和期望文件逐字节比。
// 合成输入的期望值在本目录 testdata/golden/；真实抓包的在 testdata/private/golden1b/antigravity/（不提交）。
//
// 旧代码在 1B 切换时删掉，那时 record_test.go 一起删，compare_test.go 留着。
package agcompare

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/testkit/perfcap"
	"rosetta/testsupport/fakeag"
)

// 两边共用的固定值。
const (
	testKey   = "rk-compare1b-ag"
	sessionID = "sess-ag-1b"
	project   = "proj-abc123"
	fixedID   = "0123456789abcdef" // 新核心的请求编号；旧网关的随机编号对照前换成它
	agModel   = "gemini-4-neon-high"
)

// call 是一个客户端请求。Next 不是 nil 时用上一次的客户端回复造请求体（第二轮）。
type call struct {
	Path string // "/v1/messages" 或 "/v1/responses"
	Body []byte
	Next func(t testing.TB, prev string) []byte
}

// tcase 是一个对照样例：几个客户端请求，假上游按顺序回 Replies（没排的回一段文字“你好”）。
type tcase struct {
	Name    string
	Group   string // 入口 × 流式：claude-stream、claude-nonstream、responses-stream、responses-nonstream
	Calls   []call
	Replies []fakeag.Reply
	Expire  bool // 先让 test-ag-access-0 失效：上游回 401，要刷新
}

// record 是一个样例看到的东西。都已经换掉了每次不同的值（请求编号、创建时刻、令牌）。
type record struct {
	Name     string   `json:"name"`
	Group    string   `json:"group"`
	Upstream []string `json:"upstream"` // 每个上游请求：方法、路径和查询串、请求头、请求体
	Client   []string `json:"client"`   // 每个客户端回复：状态码、内容类型、报文体
}

// side 是一边的网关：旧网关或新核心，都对着一个假 Antigravity。
type side interface {
	fake() *fakeag.Server
	url() string
}

// run 跑一批样例。shared 为真时整批共用一套环境（样例之间没有状态：不刷新、不冷却），否则每个样例新建一套。
func run(t testing.TB, mk func(testing.TB) side, cases []tcase, shared bool) []record {
	t.Helper()
	var env side
	if shared {
		env = mk(t)
	}
	out := make([]record, 0, len(cases))
	for _, c := range cases {
		e := env
		if !shared {
			e = mk(t)
		}
		if c.Expire {
			e.fake().Expire("test-ag-access-0")
		}
		e.fake().Push(c.Replies...)
		rec := record{Name: c.Name, Group: c.Group}
		prev := ""
		for _, cl := range c.Calls {
			before := len(e.fake().Calls("streamGenerateContent"))
			body := cl.Body
			if cl.Next != nil {
				body = cl.Next(t, prev)
			}
			status, ctype, got := post(t, e.url()+cl.Path, body)
			prev = got
			var ups []string
			for _, r := range e.fake().Calls("streamGenerateContent")[before:] {
				ups = append(ups, fmt.Sprintf("%s %s\n%s\n%s", r.Method, r.Path, headerText(r.Header), r.Body))
			}
			client := fmt.Sprintf("%d %s\n%s", status, ctype, got)
			ups, client = normalize(ups, client)
			rec.Upstream = append(rec.Upstream, ups...)
			rec.Client = append(rec.Client, client)
		}
		out = append(out, rec)
	}
	return out
}

func post(t testing.TB, url string, body []byte) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("X-Claude-Code-Session-Id", sessionID)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header.Get("Content-Type"), string(b)
}

// headerText 把请求头写成排好序的行；鉴权头的值换成固定串。
func headerText(h http.Header) string {
	ks := make([]string, 0, len(h))
	for k := range h {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	var b strings.Builder
	for _, k := range ks {
		v := strings.Join(h[k], ", ")
		if k == "Authorization" {
			v = "Bearer TOKEN"
		}
		b.WriteString(k + ": " + v + "\n")
	}
	return b.String()
}

var (
	createdRe = regexp.MustCompile(`"(created_at|created)":[0-9]+`)
	// 第 2 步照官方 agy 组装以后，上游请求里每次不同的：requestId 里的毫秒时刻、用户消息里的本地时间（随机器的时区）、
	// -p 重启消息里的 UTC 时间。
	requestMsRe = regexp.MustCompile(`("requestId":"agent/[0-9a-f-]{36}/)[0-9]+/`)
	timeRe      = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(Z|[+-][0-9]{2}:[0-9]{2})`)
)

// normalize 换掉每次不同的值：创建时刻换成 0；上游请求的毫秒时刻换成 0、时间换成 TIME（见上）。
// 请求编号是新核心的固定值 fixedID（NewID），不用换。
func normalize(ups []string, client string) ([]string, string) {
	for i := range ups {
		ups[i] = normalizeUp(ups[i])
	}
	return ups, createdRe.ReplaceAllString(client, `"$1":0`)
}

func normalizeUp(s string) string {
	s = requestMsRe.ReplaceAllString(s, "${1}0/")
	return timeRe.ReplaceAllString(s, "TIME")
}

// ---- 期望文件 ----

// 私有的：第 2 步的期望值在 golden2/antigravity（不提交；合 main 时同步），不在时（或重新生成时）读第 1 步的 golden1b。
func goldenPath(private bool, name string) string {
	if private {
		p := filepath.Join(perfcap.PrivateDir("golden2"), "antigravity", name+".json")
		if _, err := os.Stat(p); err == nil && !recording() {
			return p
		}
		return filepath.Join(perfcap.PrivateDir("golden1b"), "antigravity", name+".json")
	}
	return filepath.Join("testdata", "golden", name+".json")
}

// recordPath 是重新生成时写的地方：合成的写回本目录 testdata/golden（提交）；私有的写进 golden2/antigravity。
func recordPath(private bool, name string) string {
	if private {
		return filepath.Join(perfcap.PrivateDir("golden2"), "antigravity", name+".json")
	}
	return filepath.Join("testdata", "golden", name+".json")
}

// maxInline 是仓库里期望文件一项的上限：更长的只存长度和 sha256（边角请求里有几百 KB 的，原文已经在 testdata/edge）。
// 私有的期望文件存原文，对不上时能报出第一个不同的位置。
const maxInline = 8 << 10

// squash 把仓库里期望文件放不下的长项换成长度和 sha256。两边比之前都做。
func squash(private bool, recs []record) []record {
	if private {
		return recs
	}
	f := func(ss []string) {
		for i, s := range ss {
			if len(s) > maxInline {
				ss[i] = fmt.Sprintf("长 %d 字节，sha256 %x", len(s), sha256.Sum256([]byte(s)))
			}
		}
	}
	for i := range recs {
		f(recs[i].Upstream)
		f(recs[i].Client)
	}
	return recs
}

// readGolden 读期望文件。私有的不在时返回 nil（调用方跳过）。
func readGolden(t testing.TB, private bool, name string) []record {
	t.Helper()
	b, err := os.ReadFile(goldenPath(private, name))
	if os.IsNotExist(err) && private {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var recs []record
	if err := json.Unmarshal(b, &recs); err != nil {
		t.Fatal(err)
	}
	return recs
}

// ---- 输入 ----

const claudeSystem = `"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=9.9.9; cch=1;"},{"type":"text","text":"You are a helpful agent."}]`

const claudeTools = `"tools":[{"name":"Read","description":"读文件","input_schema":{"type":"object","properties":{"file_path":{"type":"string","minLength":1}},"required":["file_path"]}}]`

func claudeBody(model string, stream bool, extra string) []byte {
	return fmt.Appendf(nil, `{"model":%q,"max_tokens":1000,"stream":%v,%s%s,"messages":[{"role":"user","content":"你好"}]}`,
		model, stream, claudeSystem, extra)
}

func claudeCall(stream bool, extra string) call {
	return call{Path: "/v1/messages", Body: claudeBody("claude-sonnet-4-5", stream, extra)}
}

func respBody(stream bool, extra string) []byte {
	return fmt.Appendf(nil, `{"model":%q,"stream":%v,"instructions":"你是写代码的助手。","input":"你好"%s}`, agModel, stream, extra)
}

func respCall(stream bool, extra string) call {
	return call{Path: "/v1/responses", Body: respBody(stream, extra)}
}

func group(path string, stream bool) string {
	g := "claude"
	if path == "/v1/responses" {
		g = "responses"
	}
	if stream {
		return g + "-stream"
	}
	return g + "-nonstream"
}

// secondRound 用第一轮的客户端回复造第二轮：assistant 带回全部内容块（含签名），user 回工具结果。
func secondRound(stream bool) func(testing.TB, string) []byte {
	return func(t testing.TB, prev string) []byte {
		blocks := replyBlocks(t, prev)
		first := claudeBody("claude-sonnet-4-5", stream, ","+claudeTools)
		var m map[string]any
		if err := json.Unmarshal(first, &m); err != nil {
			t.Fatal(err)
		}
		m["messages"] = append(m["messages"].([]any), map[string]any{"role": "assistant", "content": blocks},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": "内容"}}})
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
}

// replyBlocks 从 Claude 入口的回复（"状态 类型\n报文体" 去掉了第一行的报文体）拼回 content 数组：非流式直接取，流式按事件拼。
func replyBlocks(t testing.TB, body string) []any {
	t.Helper()
	if strings.HasPrefix(body, "{") {
		var m struct {
			Content []any `json:"content"`
		}
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatal(err)
		}
		return m.Content
	}
	var blocks []map[string]any
	var args []string
	for _, line := range strings.Split(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		switch ev["type"] {
		case "content_block_start":
			blocks = append(blocks, ev["content_block"].(map[string]any))
			args = append(args, "")
		case "content_block_delta":
			i := int(ev["index"].(float64))
			d := ev["delta"].(map[string]any)
			b := blocks[i]
			switch d["type"] {
			case "text_delta":
				b["text"] = str(b["text"]) + str(d["text"])
			case "thinking_delta":
				b["thinking"] = str(b["thinking"]) + str(d["thinking"])
			case "signature_delta":
				b["signature"] = d["signature"]
			case "input_json_delta":
				args[i] += str(d["partial_json"])
			}
		}
	}
	out := make([]any, len(blocks))
	for i, b := range blocks {
		if b["type"] == "tool_use" && args[i] != "" {
			b["input"] = json.RawMessage(args[i])
		}
		out[i] = b
	}
	return out
}

func str(v any) string { s, _ := v.(string); return s }

// longTool 是超过 64 字节的工具名；发给上游时缩短成 shortTool，回复里还原。
var (
	longTool  = "mcp__" + strings.Repeat("server", 10) + "__search_documents_by_keyword"
	shortTool = "mcp__search_documents_by_keyword"
)

// scenarios 是合成的场景（设计稿第 1 步要求的那些）。
func scenarios() []tcase {
	text := fakeag.Text("你好呀")
	tools := "," + claudeTools
	longTools := `,"tools":[{"name":"` + longTool + `","input_schema":{"type":"object","properties":{"q":{"type":"string"}}}}]`
	think := fakeag.ThinkCall("要读文件", "我读一下", "call_1", "Read", `{"file_path":"/a"}`)
	bare := fakeag.GoogleError(429, "RESOURCE_EXHAUSTED", "Resource has been exhausted (e.g. check quota).", "")
	details := fakeag.GoogleError(429, "RESOURCE_EXHAUSTED", "Rate limited.",
		`[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED"},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"15s"}]`)
	midErr := fakeag.Stream(fakeag.Chunk(`{"text":"一半"}`, "", ""), `{"error":{"code":503,"message":"No capacity available","status":"UNAVAILABLE"}}`)
	earlyErr := fakeag.Stream(`{"error":{"code":500,"message":"Internal error","status":"INTERNAL"}}`)
	cut := fakeag.Stream(fakeag.Chunk(`{"text":"半截"}`, "", ""))
	malformed := fakeag.Stream(fakeag.Chunk(`{"text":"想","thought":true}`, "MALFORMED_FUNCTION_CALL", ""))
	long := fakeag.Stream(fakeag.Chunk(`{"functionCall":{"id":"c9","name":"`+shortTool+`","args":{"q":"x"}}}`, "STOP", fakeag.Usage))
	noID := fakeag.Stream(`{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"没有编号"}]},"finishReason":"MAX_TOKENS"}]}}`)
	var out []tcase
	for _, s := range []bool{true, false} {
		sfx := map[bool]string{true: "-stream", false: "-nonstream"}[s]
		out = append(out,
			tcase{Name: "claude-text" + sfx, Calls: []call{claudeCall(s, "")}, Replies: []fakeag.Reply{text}},
			tcase{Name: "claude-tool-two-rounds" + sfx, Calls: []call{claudeCall(s, tools), {Path: "/v1/messages", Next: secondRound(s)}},
				Replies: []fakeag.Reply{think, text}},
			tcase{Name: "claude-long-tool-name" + sfx, Calls: []call{claudeCall(s, longTools)}, Replies: []fakeag.Reply{long}},
			tcase{Name: "claude-web-search" + sfx, Calls: []call{claudeCall(s, `,"tools":[{"type":"web_search_20250305","name":"web_search"}]`)}},
			tcase{Name: "claude-401-refresh" + sfx, Calls: []call{claudeCall(s, "")}, Expire: true},
			tcase{Name: "claude-429-bare" + sfx, Calls: []call{claudeCall(s, "")}, Replies: []fakeag.Reply{bare}},
			tcase{Name: "claude-429-details" + sfx, Calls: []call{claudeCall(s, "")}, Replies: []fakeag.Reply{details}},
			tcase{Name: "claude-stream-error-mid" + sfx, Calls: []call{claudeCall(s, "")}, Replies: []fakeag.Reply{midErr}},
			tcase{Name: "claude-stream-error-early" + sfx, Calls: []call{claudeCall(s, "")}, Replies: []fakeag.Reply{earlyErr}},
			tcase{Name: "claude-truncated" + sfx, Calls: []call{claudeCall(s, "")}, Replies: []fakeag.Reply{cut}},
			tcase{Name: "claude-malformed-call" + sfx, Calls: []call{claudeCall(s, "")}, Replies: []fakeag.Reply{malformed}},
			tcase{Name: "claude-no-response-id" + sfx, Calls: []call{claudeCall(s, "")}, Replies: []fakeag.Reply{noID}},
			tcase{Name: "responses-text" + sfx, Calls: []call{respCall(s, "")}, Replies: []fakeag.Reply{text}},
			tcase{Name: "responses-tool" + sfx, Calls: []call{respCall(s, `,"tools":[{"type":"function","name":"Read","parameters":{"type":"object","properties":{"file_path":{"type":"string"}}}}]`)},
				Replies: []fakeag.Reply{think}},
			tcase{Name: "responses-401-refresh" + sfx, Calls: []call{respCall(s, "")}, Expire: true},
			tcase{Name: "responses-429-bare" + sfx, Calls: []call{respCall(s, "")}, Replies: []fakeag.Reply{bare}},
			tcase{Name: "responses-stream-error-mid" + sfx, Calls: []call{respCall(s, "")}, Replies: []fakeag.Reply{midErr}},
			tcase{Name: "responses-truncated" + sfx, Calls: []call{respCall(s, "")}, Replies: []fakeag.Reply{cut}},
			tcase{Name: "responses-no-response-id" + sfx, Calls: []call{respCall(s, "")}, Replies: []fakeag.Reply{noID}},
		)
		for _, st := range []int{400, 403, 404, 500, 503} {
			e := fakeag.GoogleError(st, "X", "上游的错", "")
			out = append(out,
				tcase{Name: fmt.Sprintf("claude-%d%s", st, sfx), Calls: []call{claudeCall(s, "")}, Replies: []fakeag.Reply{e}},
				tcase{Name: fmt.Sprintf("responses-%d%s", st, sfx), Calls: []call{respCall(s, "")}, Replies: []fakeag.Reply{e}})
		}
		out = append(out, tcase{Name: "claude-502-not-json" + sfx, Calls: []call{claudeCall(s, "")},
			Replies: []fakeag.Reply{{Status: 502, Header: http.Header{"Content-Type": {"text/html"}}, Body: "<html>bad gateway</html>"}}})
	}
	for i := range out {
		out[i].Group = group(out[i].Calls[0].Path, strings.HasSuffix(out[i].Name, "-stream"))
	}
	return out
}

// bodyCases 把 Claude 请求体原文变成样例：原样一个、流式反过来一个。假上游回默认的一段文字
// （系统提示里有假 429 触发句时回 429：两边都没删触发句，见 record_test.go）。
func bodyCases(prefix string, bodies map[string][]byte) []tcase {
	names := make([]string, 0, len(bodies))
	for n := range bodies {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []tcase
	for _, n := range names {
		b := bodies[n]
		s := streamOf(b)
		out = append(out, tcase{Name: prefix + n + "-" + group("", s), Group: group("", s), Calls: []call{{Path: "/v1/messages", Body: b}}})
		if nb, ok := withStream(b, !s); ok {
			out = append(out, tcase{Name: prefix + n + "-" + group("", !s), Group: group("", !s), Calls: []call{{Path: "/v1/messages", Body: nb}}})
		}
	}
	return out
}

// streamOf 读顶层 stream；没有、不是布尔值或不是 JSON 时当非流式（同 Claude 入口）。
func streamOf(b []byte) bool {
	n, err := jsonv.Parse(b)
	if err != nil || n.Kind() != jsonv.KindObject {
		return false
	}
	s := n.Get("stream")
	return s != nil && s.Kind() == jsonv.KindBool && s.Bool()
}

// withStream 把顶层 stream 换成 v；别的字节不动。不是 JSON 对象时返回 false。
func withStream(b []byte, v bool) ([]byte, bool) {
	n, err := jsonv.Parse(b)
	if err != nil || n.Kind() != jsonv.KindObject {
		return nil, false
	}
	return n.SetKey("stream", jsonv.NewBool(v)).Encode(nil), true
}

func readDir(t testing.TB, dir, pattern string) map[string][]byte {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, pattern))
	out := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))] = b
	}
	return out
}

// edgeBodies 是仓库里合成的边角请求（testdata/edge/req）。
func edgeBodies(t testing.TB) map[string][]byte {
	return readDir(t, filepath.Join(perfcap.Root(), "testdata", "edge", "req"), "*.json")
}

// privateBodies 是真实的 Claude Code 请求：cap/ 60 个、accept/ 3 个、cc-2.1.328.json。没有时返回空。
func privateBodies(t testing.TB) map[string][]byte {
	out := readDir(t, perfcap.PrivateDir("cap"), "*.json")
	for k, v := range readDir(t, perfcap.PrivateDir("accept"), "*.json") {
		out["accept-"+k] = v
	}
	if b, err := os.ReadFile(perfcap.PrivateDir("cc-2.1.328.json")); err == nil {
		out["cc-2.1.328"] = b
	}
	return out
}

// replyCases 把上游回复流原文变成样例：每条流跑 Claude 流式、非流式，Responses 流式、非流式。
func replyCases(prefix string, streams map[string][]byte) []tcase {
	names := make([]string, 0, len(streams))
	for n := range streams {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []tcase
	for _, n := range names {
		rp := fakeag.Reply{Status: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: string(streams[n])}
		for _, s := range []bool{true, false} {
			c := call{Path: "/v1/messages", Body: claudeBody(agModel, s, ","+claudeTools)}
			out = append(out, tcase{Name: prefix + n + "-" + group(c.Path, s), Group: group(c.Path, s), Calls: []call{c}, Replies: []fakeag.Reply{rp}})
			c = respCall(s, "")
			out = append(out, tcase{Name: prefix + n + "-" + group(c.Path, s), Group: group(c.Path, s), Calls: []call{c}, Replies: []fakeag.Reply{rp}})
		}
	}
	return out
}

// synthStreams 是合成的回复流：fakeag 的几种回复，写成 SSE 原文。
func synthStreams() map[string][]byte {
	sse := func(evs ...string) []byte {
		var b []byte
		for _, e := range evs {
			b = append(b, "data: "+e+"\r\n\r\n"...)
		}
		return b
	}
	c := fakeag.Chunk
	return map[string][]byte{
		"text":      sse(c(`{"text":"你好"}`, "", ""), c(`{"text":""}`, "STOP", fakeag.Usage)),
		"thinkcall": sse(fakeag.ThinkCall("想", "说", "call_1", "Read", `{"file_path":"/a"}`).Events...),
		"pending-sig": sse(c(`{"text":"","thoughtSignature":"P1"}`, "", ""), c(`{"text":"想","thought":true}`, "", ""),
			c(`{"text":"答"},{"thought":true,"thoughtSignature":"T9"}`, "STOP", fakeag.Usage)),
		"split-sig": sse(c(`{"text":"先","thought":true}`, "", ""), c(`{"text":"","thought":true,"thoughtSignature":"S1"}`, "", ""),
			c(`{"functionCall":{"name":"Read","args":{"file_path":"/b"}}}`, "", ""), c(`{"text":"","thoughtSignature":"S2"}`, "", ""),
			c(`{"functionCall":{"id":"c2","name":"Read","args":{}},"thoughtSignature":"S3"}`, "STOP", "")),
		"usage-tail": sse(c(`{"text":"答"}`, "STOP", ""),
			`{"response":{"candidates":[],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":40,"candidatesTokenCount":20,"thoughtsTokenCount":5}}}`),
		"stop-reasons": sse(c(`{"text":"x"}`, "SAFETY", "")),
		"bad-event":    sse(`not json`, `[1,2]`, c(`{"text":"好"}`, "STOP", "")),
		"comment":      []byte(": keepalive\r\n\r\n" + string(sse(c(`{"text":"好"}`, "STOP", "")))),
		"empty":        nil,
	}
}

// privateStreams 是真实的上游回复流：agy 抓包 13 条（官方客户端收到的回复）、live-ag 3 条。
func privateStreams(t testing.TB) map[string][]byte {
	out := map[string][]byte{}
	files, _ := filepath.Glob(filepath.Join(perfcap.PrivateDir("agy-cap"), "*", "*streamGenerateContent.resp.body"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out["agy-"+filepath.Base(filepath.Dir(f))+"-"+strings.SplitN(filepath.Base(f), "-", 2)[0]] = b
	}
	for k, v := range readDir(t, perfcap.PrivateDir("live-ag"), "*.sse") {
		out["live-"+k] = v
	}
	return out
}
