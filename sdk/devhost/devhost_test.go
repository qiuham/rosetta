package devhost

import (
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
	"rosetta/sdk/format/chat"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/opt"
	"rosetta/sdk/sse"
)

// 测试用的最小转换器：chat 格式的上游，路径和 User-Agent 在选项里。

type testOptions struct {
	llm.Common `yaml:",inline"`
	opt.Base   `yaml:",inline"`
	Path       string `yaml:"path"`
	UserAgent  string `yaml:"user_agent"`
}

func testDefaults() testOptions {
	return testOptions{Path: "/chat/completions", UserAgent: "t-cli/1.0"}
}

type testConv struct{}

func (testConv) Format() string { return string(llm.FormatChat) }
func (testConv) Build(in convert.Input[ir.Request], a *convert.Attempt) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	o := opt.Of[testOptions](a)
	mid, err := in.Request()
	if err != nil {
		return nil, nil, err
	}
	r := mid.Clone()
	body, _, err := chat.Codec{}.EncodeRequest(r, chat.EncodeOptions{MaxToolName: 64, ReasoningPassback: chat.ReasoningAlways})
	if err != nil {
		return nil, nil, err
	}
	h := append(o.Pass(convert.Header{{Name: "User-Agent", Value: o.UserAgent}}, in.Raw.Header), convert.Field{Name: "Authorization", Slot: convert.SlotRequired},
		convert.Field{Name: "Content-Type", Value: "application/json"}, convert.Field{Name: "Host", Slot: convert.SlotTransport})
	return &convert.OutRequest{Transport: convert.TransportHTTP, Method: "POST", Path: o.Path, Header: h, Body: body, UpstreamStream: true},
		&testReader{dec: (chat.Codec{}).DecodeStream(r)}, nil
}

type testReader struct{ dec *chat.Decoder }

func (r *testReader) ReadHead(_ int, h convert.Header) convert.Head {
	if strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		return convert.Head{Framer: sse.Framer}
	}
	return convert.Head{}
}
func (r *testReader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
	evs := r.dec.Feed(sse.Of(ev))
	out.Events, out.Flush = append(out.Events, evs...), ir.HasContent(evs)
}
func (r *testReader) Finish(out *convert.Step[ir.Event]) bool {
	evs, ok := r.dec.Finish()
	out.Events, out.Flush = append(out.Events, evs...), ir.HasContent(evs)
	return ok
}
func (r *testReader) Classify(e *convert.ErrReply) convert.Verdict {
	info := chat.ParseError(e.Status, e.Body)
	return convert.Verdict{Signal: convert.Signal{Then: convert.RetryOther, Reason: "test"},
		Failure: convert.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}}
}

var testDef = reg.Upstream[testOptions]{Name: "t-chat", Converter: testConv{}, Defaults: testDefaults, Platform: "t", Executor: "deepseek",
	Auth: reg.APIKey, BaseURL: "https://api.example.invalid"}

const chunk = `{"id":"c1","object":"chat.completion.chunk","created":1795491000,"model":"m1","choices":`

// fakeUp 是假上游：记下收到的请求，回 SSE（gz 为真时用 gzip 压）；路径不对回 404。
func fakeUp(gz bool, seen *http.Request, seenBody *[]byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = *r.Clone(r.Context())
		*seenBody, _ = io.ReadAll(r.Body)
		if r.URL.Path != "/v2/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"type":"rate_limit_error","message":"slow down"}}`))
			return
		}
		var b bytes.Buffer
		for _, c := range []string{`[{"index":0,"delta":{"role":"assistant","content":"你"},"finish_reason":null}]}`,
			`[{"index":0,"delta":{"content":"好"},"finish_reason":null}]}`, `[{"index":0,"delta":{},"finish_reason":"stop"}]}`} {
			b.WriteString("data: " + chunk + c + "\n\n")
		}
		b.WriteString("data: [DONE]\n\n")
		w.Header().Set("Content-Type", "text/event-stream")
		if gz {
			w.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(w)
			_, _ = zw.Write(b.Bytes())
			_ = zw.Close()
			return
		}
		_, _ = w.Write(b.Bytes())
	}))
}

func newHost(t *testing.T, base string, log *bytes.Buffer) *Host {
	t.Helper()
	h, err := New(Config{Conv: reg.OfUpstream(testDef), Options: []byte("path: /v2/chat/completions\npass_headers: [x-api-key, x-trace]\n"), Stored: cred.Stored{AccessToken: "sk-secret-123"},
		Auth: cred.AuthAPIKey, BaseURL: base, Log: slog.New(slog.NewTextHandler(log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestRoundTrip：调试宿主走一圈。claude 入口流式、非流式，responses、chat 入口；选项的覆盖层生效（路径）；凭据槽填上；
// 客户端带的 key 不转给上游；gzip 的回复解开；日志里凭据只打长度。
func TestRoundTrip(t *testing.T) {
	for _, gz := range []bool{false, true} {
		var seen http.Request
		var seenBody []byte
		up := fakeUp(gz, &seen, &seenBody)
		var log bytes.Buffer
		srv := httptest.NewServer(newHost(t, up.URL, &log))
		for _, c := range []struct{ name, path, body, want string }{
			{"claude 流式", "/v1/messages", `{"model":"m1","max_tokens":9,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, "event: content_block_delta"},
			{"claude 非流式", "/v1/messages", `{"model":"m1","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`, `"text":"你好"`},
			{"responses 流式", "/v1/responses", `{"model":"m1","stream":true,"input":"hi"}`, "response.output_text.delta"},
			{"chat 非流式", "/v1/chat/completions", `{"model":"m1","messages":[{"role":"user","content":"hi"}]}`, `"content":"你好"`},
		} {
			req, _ := http.NewRequest("POST", srv.URL+c.path, strings.NewReader(c.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Api-Key", "client-key") // 调用方的 key：不转给转换器
			req.Header.Set("X-Trace", "t1")           // pass_headers 写了：转给上游
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != 200 || !strings.Contains(string(b), c.want) {
				t.Fatalf("gzip=%v %s：状态 %d，没有 %q：%s", gz, c.name, res.StatusCode, c.want, b)
			}
			if seen.Header.Get("Authorization") != "Bearer sk-secret-123" || seen.Header.Get("User-Agent") != "t-cli/1.0" ||
				seen.Header.Get("X-Api-Key") != "" || seen.Header.Get("X-Trace") != "t1" || !bytes.Contains(seenBody, []byte(`"model":"m1"`)) {
				t.Fatalf("%s：上游收到的请求不对：%v", c.name, seen.Header)
			}
		}
		srv.Close()
		up.Close()
		if strings.Contains(log.String(), "sk-secret") || !strings.Contains(log.String(), "Authorization: <已隐去 20 字节>") {
			t.Fatalf("日志没隐去凭据：%s", log.String())
		}
	}
}

// TestUpstreamError：上游回错误时转换器 Classify，客户端拿到本格式的错误，日志里有转换器给的信号。
func TestUpstreamError(t *testing.T) {
	var seen http.Request
	var seenBody []byte
	up := fakeUp(false, &seen, &seenBody)
	defer up.Close()
	var log bytes.Buffer
	h, err := New(Config{Conv: reg.OfUpstream(testDef), Stored: cred.Stored{AccessToken: "k"}, Auth: cred.AuthAPIKey, BaseURL: up.URL,
		Log: slog.New(slog.NewTextHandler(&log, nil))}) // 默认路径 /chat/completions：假上游回 429
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"m1","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`)))
	if w.Code != 429 || !strings.Contains(w.Body.String(), `"type":"rate_limit_error"`) || !strings.Contains(log.String(), "换号再试（原因 test）") {
		t.Fatalf("状态 %d：%s\n日志：%s", w.Code, w.Body.String(), log.String())
	}
}

// TestPrepareAndChecks：Prepare 不发出去；凭据缺必填的槽、认证方式对不上、选项写错都报出来。
func TestPrepareAndChecks(t *testing.T) {
	h := newHost(t, "http://127.0.0.1:1/base", &bytes.Buffer{})
	p, err := h.Prepare(PathMessages, &convert.Req{Method: "POST", Path: "/v1/messages", Body: []byte(`{"model":"m1","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`)})
	if err != nil || p.Target != "/base/v2/chat/completions" || Redact(p.Header) != "User-Agent: t-cli/1.0 | Authorization: <已隐去 20 字节> | Content-Type: application/json" {
		t.Fatalf("%v %+v %s", err, p, Redact(p.Header))
	}
	empty, err := New(Config{Conv: reg.OfUpstream(testDef), Auth: cred.AuthAPIKey})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := empty.Prepare(PathMessages, &convert.Req{Body: []byte(`{"model":"m1","max_tokens":9,"messages":[]}`)}); err == nil || !strings.Contains(err.Error(), "必填的 Authorization") {
		t.Fatalf("没凭据：%v", err)
	}
	if _, err := New(Config{Conv: reg.OfUpstream(testDef), Auth: cred.AuthOAuth}); err == nil {
		t.Fatal("认证方式对不上也建成了")
	}
	if _, err := New(Config{Conv: reg.OfUpstream(testDef), Options: []byte("nope: 1\n")}); err == nil {
		t.Fatal("选项写了没有的字段也建成了")
	}
}
