// Package fakeapi 是测试用的假上游（httptest）：Anthropic Messages 和 OpenAI Responses 两种格式，
// Anthropic 的 api key 号和 OAuth 订阅号都能接。它不连真实的 api.anthropic.com、platform.claude.com、
// api.deepseek.com。回复全是合成的，令牌和 key 全是假值。
//
// 路径按结尾认，所以 base_url 带前缀也行（例如 DeepSeek 的 /anthropic）：
//   - POST …/v1/messages：claude 格式的模型请求。排了回复就按顺序用；没排时按请求的 stream 回一条合成的回复
//     （流式 ClaudeStream、非流式 ClaudeMessage），文字是“你好”。
//   - POST …/v1/messages/count_tokens：数 token，回 {"input_tokens":42}（排了回复就用排的）。
//   - POST …/responses：responses 格式的模型请求。没排回复时回 ResponsesStream。
//   - POST …/chat/completions：chat 格式的模型请求。没排回复时按请求的 stream 回 ChatStream 或 ChatCompletion，文字是“你好”。
//   - GET …/v1/models：claude 格式的模型清单，按 limit、after_id 翻页（每页最多 PageSize 个）。
//   - GET …/models：responses 格式的模型清单 {"object":"list","data":[…]}。
//   - POST …/v1/oauth/token：Claude 的令牌刷新（JSON 请求体，grant_type=refresh_token）和网页登录换令牌
//     （grant_type=authorization_code）。refresh token 只能用一次：换出新的一对令牌
//     （test-oauth-access-<n>、test-oauth-refresh-<n>），旧的 refresh token 作废，再用回 400 invalid_grant。
//     PushToken 能先排几个别的回复（例如 429 带 Retry-After）。
//   - GET …/api/oauth/profile：Claude 订阅号的账号信息，Authorization: Bearer 是有效的 OAuth 令牌时回
//     {"account":{"uuid": AccountUUID, …}}，不对回 401。刷新令牌的回复里也带 account.uuid（照 CPA 的 tokenResponse）。
//
// 鉴权：模型请求和清单都要带 x-api-key 或 Authorization: Bearer。值是 New 给的 key，或 AddOAuth 加的 access token；
// 用 OAuth 令牌时 anthropic-beta 里还要有 oauth-2025-04-20。不对就回 401（Anthropic 的错误体）。
// OAuth 令牌回 401 时的文字照 Anthropic 的样子写（推断，没抓过真包）。
package fakeapi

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

// Server 是假上游。
type Server struct {
	URL string

	srv *httptest.Server

	mu       sync.Mutex
	keys     map[string]bool
	access   map[string]bool // OAuth access token
	refresh  map[string]bool // 还能用的 refresh token
	issued   int             // 刷新换出了几对令牌
	tokReply []Reply         // 排好的刷新回复，见 PushToken
	replies  []Reply
	reqs     []Recorded
	models   []string
	pageSize int
	profile  *Reply // 排好的 profile 回复，见 SetProfile；nil 时回 AccountUUID
}

// SetProfile 让 GET /api/oauth/profile 一直回 rp（例：403、uuid 为空、500）。
func (s *Server) SetProfile(rp Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.profile = &rp
}

// Reply 是一次回复。Body 以 "event:" 或 "data:" 开头时按 SSE 写（Content-Type: text/event-stream），否则按 JSON 写。
type Reply struct {
	Status int
	Header http.Header
	Body   string
}

// Recorded 是收到的一个请求。
type Recorded struct {
	Method string
	Path   string // 含查询串
	Header http.Header
	Body   []byte
}

// DefaultModels 是默认的合成模型清单。
var DefaultModels = []string{"claude-opus-4-6", "claude-sonnet-4-5", "claude-haiku-4-5"}

// New 起一个假服务，认 keys 里的 key。测试结束时关掉。
func New(t testing.TB, keys ...string) *Server {
	s := &Server{keys: map[string]bool{}, access: map[string]bool{}, refresh: map[string]bool{}, models: DefaultModels, pageSize: 1000}
	for _, k := range keys {
		s.keys[k] = true
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	s.URL = s.srv.URL
	t.Cleanup(s.srv.Close)
	return s
}

// Push 排几个模型请求的回复，按顺序用完。
func (s *Server) Push(r ...Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies = append(s.replies, r...)
}

// SetModels 换模型清单；pageSize 是 /v1/models 每页最多几个（测翻页）。
func (s *Server) SetModels(pageSize int, ids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.models, s.pageSize = ids, pageSize
}

// AddOAuth 加一个 OAuth 号的令牌：access 能发请求，refresh 能换一次新令牌。
func (s *Server) AddOAuth(access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access[access], s.refresh[refresh] = true, true
}

// PushToken 排几个刷新接口的回复（例如 429），按顺序用完；用完以后照常换令牌。排的回复不用掉 refresh token。
func (s *Server) PushToken(r ...Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokReply = append(s.tokReply, r...)
}

// Expire 让 access token 失效（之后用它回 401），模拟令牌过期。
func (s *Server) Expire(access string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.access, access)
}

// Issued 是刷新换出了几对令牌。
func (s *Server) Issued() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issued
}

// Requests 是收到的全部请求，按先后。
func (s *Server) Requests() []Recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Recorded(nil), s.reqs...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.reqs = append(s.reqs, Recorded{Method: r.Method, Path: r.URL.RequestURI(), Header: r.Header.Clone(), Body: b})
	s.mu.Unlock()
	p := r.URL.Path
	if s.oauth(w, r, b) {
		return
	}
	if rp, ok := s.auth(r.Header); !ok {
		write(w, rp)
		return
	}
	if s.account(w, r.Method, p) {
		return
	}
	if r.Method == http.MethodGet {
		s.listModels(w, r)
		return
	}
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/v1/messages/count_tokens"):
		write(w, s.next(func() Reply { return Reply{Status: 200, Body: `{"input_tokens":42}`} }))
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/v1/messages"):
		write(w, s.next(func() Reply { return defaultClaude(b) }))
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/chat/completions"):
		write(w, s.next(func() Reply { return defaultChat(b) }))
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/responses"):
		write(w, s.next(func() Reply { return Reply{Status: 200, Body: ResponsesStream("resp_1", "你好")} }))
	default:
		http.NotFound(w, r)
	}
}

// listModels 是 GET …/v1/models（claude 格式）和 GET …/models（responses 格式）。
func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	switch p := r.URL.Path; {
	case strings.HasSuffix(p, "/v1/models"):
		s.claudeModels(w, r)
	case strings.HasSuffix(p, "/models"):
		s.responsesModels(w)
	default:
		http.NotFound(w, r)
	}
}

// auth 查鉴权头：api key（x-api-key 或 Bearer），或 OAuth access token（Bearer，且 anthropic-beta 带 oauth-2025-04-20）。
func (s *Server) auth(h http.Header) (Reply, bool) {
	bearer := strings.TrimPrefix(h.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.keys[h.Get("X-Api-Key")] || s.keys[bearer]:
		return Reply{}, true
	case s.access[bearer] && strings.Contains(h.Get("Anthropic-Beta"), "oauth-2025-04-20"):
		return Reply{}, true
	case s.access[bearer]:
		return ClaudeError(http.StatusUnauthorized, "authentication_error", "OAuth authentication is currently not supported."), false
	case strings.HasPrefix(bearer, "test-oauth-"):
		return ClaudeError(http.StatusUnauthorized, "authentication_error", "OAuth token has expired. Please obtain a new token or refresh your existing token."), false
	}
	return Unauthorized(), false
}

// token 是 POST /v1/oauth/token：refresh token 对就换一对新令牌，旧的 refresh token 作废。
func (s *Server) token(w http.ResponseWriter, body []byte) {
	var req struct {
		GrantType    string `json:"grant_type"`
		RefreshToken string `json:"refresh_token"`
		Code         string `json:"code"`
		ClientID     string `json:"client_id"`
	}
	_ = json.Unmarshal(body, &req)
	s.mu.Lock()
	if len(s.tokReply) > 0 {
		rp := s.tokReply[0]
		s.tokReply = s.tokReply[1:]
		s.mu.Unlock()
		write(w, rp)
		return
	}
	code := req.GrantType == "authorization_code" && req.ClientID != "" && req.Code != ""
	if !code && (req.GrantType != "refresh_token" || req.ClientID == "" || !s.refresh[req.RefreshToken]) {
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"Refresh token not found or invalid"}`)
		return
	}
	if !code {
		delete(s.refresh, req.RefreshToken)
	}
	s.issued++
	n := strconv.Itoa(s.issued)
	access, refresh := "test-oauth-access-"+n, "test-oauth-refresh-"+n
	s.access[access], s.refresh[refresh] = true, true
	s.mu.Unlock()
	writeJSON(w, map[string]any{"token_type": "Bearer", "access_token": access, "refresh_token": refresh, "expires_in": 28800,
		"scope": "user:inference user:profile", "account": map[string]string{"uuid": AccountUUID, "email_address": "test@example.com"},
		"organization": map[string]string{"uuid": "00000000-0000-4000-8000-0000000000b1", "name": "Test Org"}})
}

// AccountUUID 是假上游里 OAuth 号的账号编号（假值）。
const AccountUUID = "00000000-0000-4000-8000-0000000000a1"

// profile 是 GET /api/oauth/profile。
// oauth 回刷新令牌、取 profile（不查鉴权头）。别的路径返回 false。
func (s *Server) oauth(w http.ResponseWriter, r *http.Request, b []byte) bool {
	switch p := r.URL.Path; {
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/v1/oauth/token"):
		s.token(w, b)
	case r.Method == http.MethodGet && strings.HasSuffix(p, "/api/oauth/profile"):
		s.profileReply(w, r.Header)
	default:
		return false
	}
	return true
}

// account 回订阅号的查额度、用卡（v3-credits）：排好的回复，没排时查额度回没有窗口、没有卡，用卡回 reset。别的路径返回 false。
func (s *Server) account(w http.ResponseWriter, method, p string) bool {
	switch {
	case method == http.MethodGet && strings.HasSuffix(p, "/api/oauth/usage"):
		write(w, s.next(func() Reply {
			return Reply{Status: 200, Body: `{"five_hour":null,"seven_day":null,"cedar_ember":null}`}
		}))
	case method == http.MethodPost && strings.HasSuffix(p, "/reset_rate_limits"):
		write(w, s.next(func() Reply {
			return Reply{Status: 200, Body: `{"result":"reset","resets_left":0,"cleared":["five_hour"]}`}
		}))
	default:
		return false
	}
	return true
}

func (s *Server) profileReply(w http.ResponseWriter, h http.Header) {
	s.mu.Lock()
	ok := s.access[strings.TrimPrefix(h.Get("Authorization"), "Bearer ")]
	rp := s.profile
	s.mu.Unlock()
	if rp != nil {
		write(w, *rp)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	writeJSON(w, map[string]any{"account": map[string]any{"uuid": AccountUUID, "email": "test@example.com"},
		"organization": map[string]any{"uuid": "00000000-0000-4000-8000-0000000000b2", "name": "test-org"}})
}

// next 取排好的下一个回复；没排时用 def。
func (s *Server) next(def func() Reply) Reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.replies) == 0 {
		return def()
	}
	rp := s.replies[0]
	s.replies = s.replies[1:]
	return rp
}

// defaultClaude 按请求的 stream 回合成的回复。
func defaultClaude(body []byte) Reply {
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &req)
	if req.Stream {
		return Reply{Status: 200, Body: ClaudeStream("msg_1", req.Model, "你好")}
	}
	return Reply{Status: 200, Body: ClaudeMessage("msg_1", req.Model, "你好")}
}

// defaultChat 按请求的 stream 回合成的 chat 回复。
func defaultChat(body []byte) Reply {
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &req)
	if req.Stream {
		return Reply{Status: 200, Body: ChatStream("chatcmpl-1", req.Model, "你好")}
	}
	return Reply{Status: 200, Body: ChatCompletion("chatcmpl-1", req.Model, "你好")}
}

func write(w http.ResponseWriter, rp Reply) {
	for k, vs := range rp.Header {
		w.Header()[k] = vs
	}
	ct := "application/json"
	if strings.HasPrefix(rp.Body, "event:") || strings.HasPrefix(rp.Body, "data:") {
		ct = "text/event-stream; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(rp.Status)
	_, _ = io.WriteString(w, rp.Body)
}

// claudeModels 照 Anthropic 的 GET /v1/models：{"data":[…],"has_more","first_id","last_id"}。
func (s *Server) claudeModels(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ids, size := s.models, s.pageSize
	s.mu.Unlock()
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n < size {
		size = n
	}
	start := 0
	if after := r.URL.Query().Get("after_id"); after != "" {
		for i, id := range ids {
			if id == after {
				start = i + 1
			}
		}
	}
	end := min(start+size, len(ids))
	data := []map[string]any{}
	for _, id := range ids[start:end] {
		data = append(data, map[string]any{"type": "model", "id": id, "display_name": id, "created_at": "2026-01-01T00:00:00Z"})
	}
	body := map[string]any{"data": data, "has_more": end < len(ids), "first_id": nil, "last_id": nil}
	if len(data) > 0 {
		body["first_id"], body["last_id"] = ids[start], ids[end-1]
	}
	writeJSON(w, body)
}

// responsesModels 照 OpenAI 的 GET /models。
func (s *Server) responsesModels(w http.ResponseWriter) {
	s.mu.Lock()
	ids := s.models
	s.mu.Unlock()
	data := []map[string]any{}
	for _, id := range ids {
		data = append(data, map[string]any{"id": id, "object": "model", "owned_by": "fake"})
	}
	writeJSON(w, map[string]any{"object": "list", "data": data})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// quote 写 JSON 字符串。
func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// ClaudeStream 是一条合成的 Anthropic 流：一个文字块，停止原因 end_turn。
func ClaudeStream(id, model, text string) string {
	return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":" + quote(id) + ",\"type\":\"message\",\"role\":\"assistant\",\"model\":" + quote(model) +
		",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":12,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: ping\ndata: {\"type\": \"ping\"}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":" + quote(text) + "}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":5}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
}

// ClaudeMessage 是一条合成的 Anthropic 非流式回复。
func ClaudeMessage(id, model, text string) string {
	return `{"id":` + quote(id) + `,"type":"message","role":"assistant","model":` + quote(model) +
		`,"content":[{"type":"text","text":` + quote(text) + `}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":5}}`
}

// ClaudeError 是 Anthropic 的错误回复，例如 ClaudeError(429, "rate_limit_error", "slow down")。
func ClaudeError(status int, typ, message string) Reply {
	return Reply{Status: status, Body: `{"type":"error","error":{"type":` + quote(typ) + `,"message":` + quote(message) + `}}`}
}

// Unauthorized 是 key 不对时的 401。
func Unauthorized() Reply {
	return ClaudeError(http.StatusUnauthorized, "authentication_error", "invalid x-api-key")
}

// ResponsesStream 是一条合成的 Responses 流：一条消息，文字 text。
func ResponsesStream(id, text string) string {
	item := `{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":` + quote(text) + `,"annotations":[]}]}`
	resp := func(status, output string) string {
		return `{"id":` + quote(id) + `,"object":"response","status":"` + status + `","output":` + output +
			`,"usage":{"input_tokens":12,"output_tokens":5,"total_tokens":17}}`
	}
	ev := func(name, data string) string { return fmt.Sprintf("event: %s\ndata: %s\n\n", name, data) }
	return ev("response.created", `{"type":"response.created","response":`+resp("in_progress", "[]")+`}`) +
		ev("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`) +
		ev("response.content_part.added", `{"type":"response.content_part.added","item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`) +
		ev("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":`+quote(text)+`}`) +
		ev("response.output_text.done", `{"type":"response.output_text.done","item_id":"msg_1","output_index":0,"content_index":0,"text":`+quote(text)+`}`) +
		ev("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":`+item+`}`) +
		ev("response.completed", `{"type":"response.completed","response":`+resp("completed", "["+item+"]")+`}`)
}

// ChatStream 是一条合成的 chat 流（照 OpenAI 文档的例子）：角色、文字 text、结束块、用量块（include_usage）、[DONE]。
// 用量：prompt 12（缓存 2）、completion 5。
func ChatStream(id, model, text string) string {
	head := `{"id":` + quote(id) + `,"object":"chat.completion.chunk","created":1795491000,"model":` + quote(model) + `,"choices":`
	d := func(s string) string { return "data: " + s + "\n\n" }
	return d(head+`[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`) +
		d(head+`[{"index":0,"delta":{"content":`+quote(text)+`},"finish_reason":null}]}`) +
		d(head+`[{"index":0,"delta":{},"finish_reason":"stop"}]}`) +
		d(head+`[],"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"prompt_tokens_details":{"cached_tokens":2}}}`) +
		d("[DONE]")
}

// ChatCompletion 是一条合成的非流式 chat 回复。
func ChatCompletion(id, model, text string) string {
	return `{"id":` + quote(id) + `,"object":"chat.completion","created":1795491000,"model":` + quote(model) +
		`,"choices":[{"index":0,"message":{"role":"assistant","content":` + quote(text) + `},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}}`
}
