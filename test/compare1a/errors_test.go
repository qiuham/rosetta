package compare1a

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// errBodies 是 Codex 上游错误体的样例（和以前 templates/responses_error_test.go 相同）。
var errBodies = []string{
	`{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_at":1763600000}}`,
	`{"error":{"code":"server_is_overloaded","message":"忙"}}`,
	`{"error":{"code":"rate_limit_exceeded"}}`,
	`{"error":{"type":"invalid_request_error","message":""}}`,
	`{"error":{"code":"context_length_exceeded","type":"x","message":"too long"}}`,
	`{"error":{"code":"token_expired","message":"m"}}`,
	`{"error":{"code":"slow_down","message":"m"}}`,
	`{"error":"plain string"}`,
	`{"detail":"Unauthorized"}`,
	`{"error":{"message":5}}`,
	`{"error":{}}`,
	`{"other":1}`,
	`null`,
	`[1,2]`,
	`"str"`,
	`not json at all  `,
	``,
	`<html>502 Bad Gateway</html>`,
}

var errStatuses = []int{400, 401, 403, 404, 408, 413, 422, 429, 500, 502, 503, 504, 529, 200, 0, 418}

// newReader 是转换时的一个读者（用一个最小的中间值生成）。
func newReader(t testing.TB) core.UpstreamReader[ir.Event] {
	o := options()
	_, rd, err := codex.Converter{}.Build(core.MidInput[ir.Request](nil, &ir.Request{Model: "m"}), attempt(&o))
	if err != nil {
		t.Fatal(err)
	}
	return rd
}

func parseErrorKey(bi, st int) string { return fmt.Sprintf("body%02d/%d", bi, st) }

// 上游错误体 → 给客户端的错误：新读者的 Classify 和旧 responses.ParseError 的期望值相同（状态码、种类、文字）。
func TestParseErrorCompare(t *testing.T) {
	rd := newReader(t)
	var want map[string]goldError
	loadGolden(t, "parse_errors.json", false, &want)
	n, pass := 0, 0
	for bi, b := range errBodies {
		for _, st := range errStatuses {
			n++
			w, ok := want[parseErrorKey(bi, st)]
			if !ok {
				t.Errorf("%d %s：期望文件里没有这个样例", st, b)
				continue
			}
			v := rd.Classify(&core.ErrReply{Status: st, Body: []byte(b)})
			got, _ := v.Failure.Detail.(ir.ErrorInfo)
			if w.Status != got.Status || w.Type != string(got.Type) || w.Msg != got.Message ||
				v.Failure.Status != got.Status {
				t.Errorf("%d %s：\n旧 %+v\n新 %+v", st, b, w, got)
				continue
			}
			pass++
		}
	}
	if len(want) != n {
		t.Errorf("期望文件有 %d 个，这次跑了 %d 个", len(want), n)
	}
	t.Logf("上游错误体对照：%d，通过 %d", n, pass)
}

// errHeaders 是 429 判断要看的几组回复头。
var errHeaders = []http.Header{
	{},
	{"X-Codex-Primary-Used-Percent": {"100.0"}, "X-Codex-Primary-Reset-After-Seconds": {"600"}},
	{"X-Codex-Secondary-Used-Percent": {"100"}, "X-Codex-Secondary-Reset-After-Seconds": {"86400"}},
	{"X-Codex-Primary-Used-Percent": {"100"}},
	{"X-Codex-Primary-Used-Percent": {"42"}},
	{"Retry-After": {"2"}},
	{"Retry-After": {"Wed, 21 Oct 2015 07:28:00 GMT"}},
}

// extraBodies 是只有规则才看的错误体。
var extraBodies = []string{
	`{"error":{"type":"server_error","message":"An error occurred. You can retry your request."}}`,
	`{"error":{"type":"server_error","message":"boom"}}`,
	`{"error":{"code":"invalid_encrypted_content","message":"x"}}`,
	`{"error":{"message":"The encrypted content could not be verified."}}`,
	`{"error":{"code":"previous_response_not_found"}}`,
	`{"error":{"code":"cyber_policy"}}`,
	`{"error":{"type":"rate_limit_exceeded","message":"slow down"}}`,
	`{"error":{"message":"model is at capacity"}}`,
	`{"error":{"type":"service_unavailable_error"}}`,
	`{"error":{"code":"usage_limit_reached","resets_in_seconds":120}}`,
	`{"error":{"code":"usage_limit_reached","resets_at":"2026-12-01T00:00:00Z"}}`,
	`{"error":{"code":"usage_limit_reached","resets_at":1}}`,
}

// signalBodies 是错误规则对照的全部错误体。
func signalBodies() []string { return append(append([]string(nil), errBodies...), extraBodies...) }

func signalKey(bi, st, hi int) string { return fmt.Sprintf("body%02d/%d/header%d", bi, st, hi) }

// signalText 是一个结论的简写（有意变化的分类用）：下一步、等多久、摘除多久（相对样例时刻不算，只写有没有）、原因。
func signalText(g goldSignal) string {
	then := [...]string{"回错", "同号再试", "换号"}[g.Then]
	out := then
	if g.Wait != 0 {
		out += fmt.Sprintf(" 等 %v", time.Duration(g.Wait))
	}
	if g.EjectUntil != 0 {
		out += " 摘除"
	}
	if g.CredentialInvalid {
		out += " 刷新"
	}
	if len(g.Marks) > 0 {
		out += " 标记 " + strings.Join(g.Marks, ",")
	}
	if g.Reason != "" {
		out += "（" + g.Reason + "）"
	}
	return out
}

func goldOf(s core.Signal) goldSignal {
	g := goldSignal{Then: uint8(s.Then), Times: s.Times, Wait: int64(s.Wait), CredentialInvalid: s.CredentialInvalid,
		Marks: s.Marks, Reason: s.Reason}
	if !s.EjectUntil.IsZero() {
		g.EjectUntil = s.EjectUntil.UnixNano()
	}
	return g
}

// 错误 → 信号：新 Classify 的结论和以前的 error 规则（examples/codex/rules）的期望值相同
// （下一步、次数、等待、摘除到哪、刷新、重试标记、规则名）。
func TestSignalCompare(t *testing.T) {
	rd := newReader(t)
	var want goldSignals
	loadGolden(t, "signals.json", false, &want)
	n, pass := 0, 0
	record := os.Getenv("ROSETTA_RECORD3") == "1"
	fresh := goldSignals{RuleErrors: want.RuleErrors, Cases: map[string]goldSignal{}}
	changes := map[string]int{} // 有意变化的分类：状态码、旧结论 → 新结论
	for bi, b := range signalBodies() {
		for _, st := range errStatuses {
			for hi, h := range errHeaders {
				n++
				w, ok := want.Cases[signalKey(bi, st, hi)]
				if !ok && !record {
					t.Errorf("%d %v %s：期望文件里没有这个样例", st, h, b)
					continue
				}
				got := goldOf(rd.Classify(&core.ErrReply{Status: st, Header: core.HeaderOf(h), Body: []byte(b)}).Signal)
				fresh.Cases[signalKey(bi, st, hi)] = got
				if !reflect.DeepEqual(w, got) {
					changes[fmt.Sprintf("%d：%s → %s", st, signalText(w), signalText(got))]++
					if !record {
						t.Errorf("%d %v %s：\n旧 %+v\n新 %+v", st, h, b, w, got)
					}
					continue
				}
				pass++
			}
		}
	}
	if record { // step3（账号安全）重新生成：默认错误表补行、凭据刷新过的标记、Retry-After 交给预设
		keys := make([]string, 0, len(changes))
		for k := range changes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			t.Logf("有意变化 %4d 个  %s", changes[k], k)
		}
		writeGolden(t, "signals.json", false, fresh)
		return
	}
	if len(want.Cases) != n {
		t.Errorf("期望文件有 %d 个，这次跑了 %d 个", len(want.Cases), n)
	}
	t.Logf("错误规则对照：%d（错误体 %d × 状态码 %d × 回复头 %d），相同 %d；其中以前的规则出错跳过 %d 次", n, len(errBodies)+len(extraBodies), len(errStatuses), len(errHeaders), pass, want.RuleErrors)
}

// recCore 是新写者的出口：记下状态码、内容类型、报文体。
type recCore struct {
	status  int
	h       core.Header
	headSet bool
	body    bytes.Buffer
	written bool
}

func (o *recCore) Head(status int, h core.Header) {
	if !o.written {
		o.status, o.h, o.headSet = status, h, true
	}
}

func (o *recCore) Write(p []byte) error {
	o.written = true
	o.body.Write(p)
	return nil
}

func (o *recCore) reply() reply {
	return reply{status: o.status, ctype: o.h.Get("Content-Type"), body: o.body.String()}
}

// newClaudeReply 是新的：读者的事件照核心的规矩（可写出以后才交给写者）写，再回错误。
func newClaudeReply(c streamCase, stream bool, x *ir.ErrorInfo) reply {
	o := &recCore{}
	a := &core.Attempt{RequestID: testReqID, Start: testStart, Now: testStart}
	rd := codex.Replay(&ir.Request{Model: c.model, Account: c.account, ToolNames: c.names}, a)
	w := claude.Client{}.Writer(core.Inspect{ClientStream: stream})
	var pending []ir.Event
	flushed := false
	var fail *core.Failure
	take := func(s *core.Step[ir.Event]) {
		pending = append(pending, s.Events...)
		flushed = flushed || s.Flush
		if flushed && len(pending) > 0 {
			_ = w.Write(o, pending)
			pending = nil
		}
		if s.Failure != nil && fail == nil {
			fail = s.Failure
		}
	}
	fr := sse.Framer(bytes.NewReader(c.sse))
	for {
		ev, err := fr.Next()
		if err != nil {
			break
		}
		var s core.Step[ir.Event]
		rd.Feed(ev, &s)
		take(&s)
	}
	var s core.Step[ir.Event]
	rd.Finish(&s)
	take(&s)
	if len(pending) > 0 {
		_ = w.Write(o, pending) // 以前的对照把没开内容块的事件也交给编码器
	}
	if fail != nil {
		if o.written {
			_ = w.StreamError(o, *fail)
		} else {
			_ = w.Fail(o, *fail)
		}
	}
	if x != nil {
		_ = w.Fail(o, core.Failure{Status: x.Status, Code: string(x.Type), Message: x.Message, Detail: *x})
	}
	_ = w.Finish(o)
	return o.reply()
}

// claudeErrs 是 Claude 入口要写的 5 种错误。
var claudeErrs = []ir.ErrorInfo{
	{Status: 429, Type: ir.ErrRateLimit, Message: "慢点"},
	{Type: ir.ErrOverloaded, Message: "忙"},
	{Type: ir.ErrTimeout, Message: "上游太久没回"},
	{Status: 502, Type: "weird", Message: "x\"<y>"},
	{Type: ir.ErrInvalidRequest, Message: ""},
}

// claudeErrCases 是 Claude 入口错误对照用的流：合成流的前 10 条。
func claudeErrCases(tb testing.TB) []streamCase {
	cases := synthStreams(tb)
	return cases[:min(10, len(cases))]
}

func claudeErrKey(c streamCase, xi int, stream bool) string {
	return fmt.Sprintf("%s/err%d/stream=%v", c.name, xi, stream)
}

func claudeFailKey(xi int) string { return fmt.Sprintf("before-encoder/err%d", xi) }

// Claude 入口写错误：流写到一半出错（写过内容后）和流开始前出错，错误事件、错误体（状态码）相同；
// 还没建编码器时回错误（请求解析失败、找不到上游）。照以前的 TestClaudeResponseErrors：10 条流 × 5 种错误 × 流式和非流式 + 5。
func TestClaudeErrorsCompare(t *testing.T) {
	var want map[string]goldReply
	loadGolden(t, "claude_errors.json", false, &want)
	check := func(key string, got reply) bool {
		w, ok := want[key]
		if !ok {
			t.Errorf("%s：期望文件里没有这个样例", key)
			return false
		}
		if w.reply() != got {
			t.Errorf("%s：\n旧 %+v\n新 %+v", key, w.reply(), got)
			return false
		}
		return true
	}
	pass, n := 0, 0
	for _, c := range claudeErrCases(t) {
		for xi, x := range claudeErrs {
			for _, stream := range []bool{true, false} {
				n++
				if check(claudeErrKey(c, xi, stream), newClaudeReply(c, stream, &x)) {
					pass++
				}
			}
		}
	}
	for xi, x := range claudeErrs {
		n++
		no := &recCore{}
		_ = claude.Client{}.Writer(core.Inspect{ClientStream: false}).Fail(no, core.Failure{Status: x.Status, Code: string(x.Type), Message: x.Message, Detail: x})
		if check(claudeFailKey(xi), no.reply()) {
			pass++
		}
	}
	if len(want) != n {
		t.Errorf("期望文件有 %d 个，这次跑了 %d 个", len(want), n)
	}
	t.Logf("Claude 入口错误对照：%d，通过 %d", n, pass)
}
