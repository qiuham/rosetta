// Package fakecodex 是测试用的假 Codex 服务（httptest）。它不连真实的 chatgpt.com、auth.openai.com。
//
// 事件名和字段按 CPA、sub2api 源码里解析的样子合成。2026-11-19 拿一条真上游的流对过三处并照改：
// message 项带 phase（最终回答 final_answer、中间解说 commentary）；output_text.done 之前有 response.metadata；
// 回复头有 x-codex-* 额度头（docs/host.md 第十八节）。别的地方没核对。
//
// 用法：
//
//	fc := fakecodex.New(t)
//	fc.Push(fakecodex.Text("resp_1", "你好"))            // 下一个 /responses 请求回这个
//	fc.Push(fakecodex.UsageLimit(429, time.Unix(1763600000, 0), 0))
//	... 把插件设置 plugin_settings.openai 的 base_url 设成 fc.URL，token_url 设成 fc.URL+"/oauth/token"
//	reqs := fc.Requests()                               // 断言收到的请求
//
// 路径按结尾认：
//   - /responses：模型请求（HTTP POST；WebSocket 升级见 ws.go）。请求的模型在模型清单里、而它的最低版本高于请求头 Version 时，
//     回 400 model_not_found（真上游的写法），不用排好的回复。
//   - /oauth/token：刷新令牌。
//   - /models：模型清单（GET，?client_version=x.y.z），只回最低版本不高于 client_version 的。
//   - /wham/usage：查额度（GET），回 WhamUsage。
//   - /wham/rate-limit-reset-credits：查重置卡（GET），回 ResetCredits；…/consume：用卡（POST），回 PushConsume 排好的，没排时回 code reset。
//
// 所以 base_url 写成 fc.URL+"/backend-api/codex" 也行。
package fakecodex

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// WhamUsage 是 /wham/usage 的回复：形状照官方 Codex 0.180.0 样本（side/*-wham_usage.resp.body），值是编的。
// 5 小时窗口用了 42%（1795976634 重置），7 天窗口用了 18.5%（1796000000 重置）。
const WhamUsage = `{"plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,` +
	`"primary_window":{"used_percent":42,"limit_window_seconds":18000,"reset_after_seconds":600,"reset_at":1795976634},` +
	`"secondary_window":{"used_percent":18.5,"limit_window_seconds":604800,"reset_after_seconds":6000,"reset_at":1796000000}},` +
	`"code_review_rate_limit":null,"additional_rate_limits":null,` +
	`"credits":{"has_credits":true,"unlimited":false,"overage_limit_reached":false,"balance":"62500.0000000000"}}`

// ResetCredits 是 /wham/rate-limit-reset-credits 的回复：形状照官方 Codex 0.180.0 样本（tui-unset/tool/side/004），值是编的。
// 两张能用的卡（cr_late 2099-12-12 到期、cr_soon 2099-12-01 到期；日期放远，不随运行时间过期），一张用过的（cr_used）。
const ResetCredits = `{"credits":[` +
	`{"id":"cr_late","reset_type":"codex_rate_limits","is_supported_by_plan":true,"status":"available","granted_at":"2026-11-12T22:29:08.063080Z","expires_at":"2099-12-12T22:29:08.063080Z","redeem_started_at":null,"redeemed_at":null,"title":"Full reset"},` +
	`{"id":"cr_soon","reset_type":"codex_rate_limits","is_supported_by_plan":true,"status":"available","granted_at":"2026-11-01T22:34:30.091427Z","expires_at":"2099-12-01T22:34:30.091427Z","redeem_started_at":null,"redeemed_at":null,"title":"Full reset"},` +
	`{"id":"cr_used","reset_type":"codex_rate_limits","is_supported_by_plan":true,"status":"redeemed","granted_at":"2026-10-01T00:00:00Z","expires_at":"2026-11-30T00:00:00Z","redeem_started_at":null,"redeemed_at":"2026-11-02T00:00:00Z","title":"Full reset"}],` +
	`"available_count":2,"total_earned_count":0,"immediate_reset_purchase_eligible":false,"history_enabled":true}`

// Server 是假 Codex 服务。
type Server struct {
	URL string // 例如 http://127.0.0.1:41234；/responses 和 /oauth/token 都在它下面

	srv *httptest.Server

	mu            sync.Mutex
	replies       []Reply
	tokens        []Reply
	consume       []Reply
	reqs          []Recorded
	wsConns       int // WebSocket 连接数（给连接编号）
	canceled      int
	models        []CatalogModel
	warmTurnState string // WebSocket 预热回复里 response.metadata 带的 x-codex-turn-state
}

// CatalogModel 是模型清单里的一项。字段名照真上游 /models 的回复（真回复还有很多别的字段）。
type CatalogModel struct {
	Slug       string `json:"slug"`
	Visibility string `json:"visibility"` // list 或 hide；hide 的也能调用
	Priority   int    `json:"priority"`
	MinVersion string `json:"minimal_client_version"`
}

// DefaultModels 是默认的合成模型清单。名字和最低版本照 2026-11-19 实测的真清单（docs/host.md 第十八节），
// 别的字段都没有。
var DefaultModels = []CatalogModel{
	{"gpt-6.2-sol", "list", 1, "0.166.0"},
	{"gpt-6.2-astra", "list", 2, "0.166.0"},
	{"gpt-6.1-terra", "list", 3, "0.153.0"},
	{"gpt-6.1-sol", "list", 5, "0.153.0"},
	{"gpt-6-astra", "list", 6, "0.153.0"},
	{"gpt-6-sol", "list", 7, "0.155.0"},
	{"gpt-6-luna", "list", 8, "0.155.0"},
	{"gpt-5.6-sol", "list", 9, "0.144.0"},
	{"gpt-5.6-terra", "list", 10, "0.144.0"},
	{"gpt-5.6-luna", "list", 11, "0.144.0"},
	{"codex-auto-review", "hide", 12, "0.98.0"},
}

// Reply 是一次回复。Status 是 200 时按 Events 写 SSE，否则写 Body。
type Reply struct {
	Status    int
	Header    http.Header
	Body      string  // 非流式回复体，例如 429 的错误 JSON
	Events    []Event // 流事件，按顺序写，每条 flush
	Hang      bool    // 写完 Events 后不结束流，等客户端断开（测断开取消）
	CloseCode int     // WebSocket 没有结束事件时关连接的关闭码；0 用 1000（例 1009 测消息过大）
	TurnState string  // 非空时：HTTP 响应头 / WS response.metadata 带 x-codex-turn-state
}

// Event 是一条 SSE 事件。
type Event struct {
	Name string // 例如 response.output_text.delta
	Data string // JSON
}

// Recorded 是收到的一个请求。
type Recorded struct {
	Path   string
	Header http.Header
	Body   []byte
	Conn   int // WebSocket：第几条连接（从 1 起）；HTTP 时 0
}

// New 起一个假服务，测试结束时关掉。
func New(t testing.TB) *Server {
	s := &Server{models: DefaultModels}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	s.URL = s.srv.URL
	t.Cleanup(s.srv.Close)
	return s
}

// Push 排几个 /responses 的回复，按顺序用完；排空了回 500。
func (s *Server) Push(r ...Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies = append(s.replies, r...)
}

// PushConsume 排几个用卡（…/rate-limit-reset-credits/consume）的回复。排空了回 {"code":"reset"}。
func (s *Server) PushConsume(r ...Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.consume = append(s.consume, r...)
}

// PushToken 排几个 /oauth/token 的回复。排空了回 500。
func (s *Server) PushToken(r ...Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = append(s.tokens, r...)
}

// SetModels 换掉模型清单。
func (s *Server) SetModels(m ...CatalogModel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.models = m
}

// SetWarmTurnState 设置 WebSocket 预热回复里 response.metadata 带的 x-codex-turn-state。
func (s *Server) SetWarmTurnState(ts string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.warmTurnState = ts
}

// Requests 返回收到的全部请求（含 /oauth/token），按到达顺序。
func (s *Server) Requests() []Recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Recorded(nil), s.reqs...)
}

// Canceled 返回有几个 Hang 的回复等到了客户端断开。测“客户端断开时取消上游请求”用。
func (s *Server) Canceled() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.canceled
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/responses") && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		s.serveWS(w, r) // ws.go
		return
	}
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.reqs = append(s.reqs, Recorded{Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
	var queue *[]Reply
	switch p := r.URL.Path; {
	case strings.HasSuffix(p, "/models"):
		out := s.listModels(r.URL.Query().Get("client_version"))
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"models": out})
		return
	case strings.HasSuffix(p, "/wham/rate-limit-reset-credits/consume"):
		if len(s.consume) == 0 {
			s.mu.Unlock()
			writeRaw(w, `{"code":"reset","credit":{"id":"x","status":"redeemed"},"windows_reset":2}`)
			return
		}
		queue = &s.consume
	case strings.HasSuffix(p, "/wham/rate-limit-reset-credits"):
		s.mu.Unlock()
		writeRaw(w, ResetCredits)
		return
	case strings.HasSuffix(p, "/wham/usage"):
		s.mu.Unlock()
		writeRaw(w, WhamUsage)
		return
	case strings.HasSuffix(p, "/responses"):
		if rep, ok := s.tooOld(body, r.Header.Get("Version")); ok {
			s.mu.Unlock()
			s.write(w, r, rep)
			return
		}
		queue = &s.replies
	case strings.HasSuffix(r.URL.Path, "/oauth/token"):
		queue = &s.tokens
	}
	var rep Reply
	ok := false
	if queue != nil && len(*queue) > 0 {
		rep, *queue = (*queue)[0], (*queue)[1:]
		ok = true
	}
	s.mu.Unlock()

	switch {
	case queue == nil:
		http.Error(w, `{"error":{"message":"假服务没有这个路径"}}`, http.StatusNotFound)
	case !ok:
		http.Error(w, `{"error":{"message":"假服务的回复排空了"}}`, http.StatusInternalServerError)
	default:
		s.write(w, r, rep)
	}
}

// writeRaw 回 200 和一段 JSON 原文。
func writeRaw(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

func (s *Server) write(w http.ResponseWriter, r *http.Request, rep Reply) {
	if rep.TurnState != "" {
		w.Header().Set("x-codex-turn-state", rep.TurnState)
	}
	for k, vs := range rep.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	status := rep.Status
	if status == 0 {
		status = http.StatusOK
	}
	if status != http.StatusOK || rep.Events == nil {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, rep.Body)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(status)
	fl, _ := w.(http.Flusher)
	for _, ev := range rep.Events {
		_, _ = io.WriteString(w, "event: "+ev.Name+"\ndata: "+ev.Data+"\n\n")
		if fl != nil {
			fl.Flush()
		}
	}
	if rep.Hang {
		<-r.Context().Done()
		s.mu.Lock()
		s.canceled++
		s.mu.Unlock()
	}
}

// listModels 回最低版本不高于 version 的模型。调用方持锁。
func (s *Server) listModels(version string) []CatalogModel {
	out := []CatalogModel{}
	for _, m := range s.models {
		if !newer(m.MinVersion, version) {
			out = append(out, m)
		}
	}
	return out
}

// tooOld：请求的模型在清单里、最低版本高于请求头 Version 时，回真上游那样的 400。调用方持锁。
// 没有 Version 头时不查（真上游这样：0.180.0 自定义 provider 不发 Version 头，请求 gpt-6.2-sol 照样 200，样本 exec-custom）。
func (s *Server) tooOld(body []byte, version string) (Reply, bool) {
	if version == "" {
		return Reply{}, false
	}
	var req struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &req)
	for _, m := range s.models {
		if m.Slug == req.Model && newer(m.MinVersion, version) {
			return errorReply(http.StatusBadRequest, map[string]any{
				"type": "invalid_request_error", "code": "model_not_found",
				"message": fmt.Sprintf("The '%s' model is not supported when using Codex with a ChatGPT account.", req.Model),
			}), true
		}
	}
	return Reply{}, false
}

// newer 报告版本号 a 是否高于 b。写法是 x.y.z；写不对的段当 0。
func newer(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(pa), len(pb)) {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x > y
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
