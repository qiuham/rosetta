// Package fakeag 是测试用的假 Antigravity 服务（httptest）。它不连真实的 cloudcode-pa.googleapis.com、
// oauth2.googleapis.com。回复全是合成的，令牌全是假值。
//
// 字段名照 sub2api、CPA 源码合成（docs/plan-antigravity.md 第二、四节），不是真实抓包：真上游验收（第 6 批）以后照真回复改。
//
// 路径按结尾认：
//   - POST …/v1internal:streamGenerateContent?alt=sse：对话。排了回复（Push）就按顺序用；没排时回一段文字“你好”。
//     系统提示里有 Claude Code 的两句触发句（TriggerPhrases）时回假 429：RESOURCE_EXHAUSTED、没有 details（本机 11-15、11-19 实测的样子）。
//   - POST …/v1internal:loadCodeAssist：有项目编号（SetProject）时回它；没有时回 allowedTiers（free-tier 是默认）。
//   - POST …/v1internal:onboardUser：先回 done=false（OnboardPending 次），再回 done=true 和项目编号 OnboardProject。
//   - POST …/v1internal:fetchAvailableModels：请求体要有 project；回 Models 里的模型，每个带 quotaInfo。
//   - POST …/v1internal:retrieveUserQuotaSummary：回 QuotaSummary。
//   - POST …/token：Google 的令牌刷新（表单）。refresh token 对就换一个新的 access token（test-ag-access-<n>），
//     不给新的 refresh token（Google 的样子）；不对回 400 invalid_grant。PushToken 能先排几个别的回复。
//
// 鉴权：v1internal 接口都要 Authorization: Bearer <AddToken 加的 access token>，不对回 401（Google 的错误体）。
// 收到的请求都记下来（Requests），含协议版本，测试能查是不是 HTTP/1.1。
package fakeag

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TriggerPhrases 是 Claude Code 系统提示里会让 Antigravity 回假 429 的两处（docs/plan-antigravity.md 5.1）。
var TriggerPhrases = []string{"Dual-use security tools", "<pasted_content>"}

// Prompt 是合成的 antigravity 资源 agy.prompt（conv/antigravity/agy.go 的 prompt；真的原文是 agy 的官方提示，不进仓库）。
// 测试把它交给选项（Options.SetResources），或写进配置目录 resources/ 下第 1 层默认的资源名。
const Prompt = `{"system":"synthetic agy system; workspace {{workspace}}; home {{home}}; conversation {{conversation_id}}",` +
	`"metadata":"The current local time is: {{time}}.","settings_change":"Model set to {{model}}.",` +
	`"system_message":"<SYSTEM_MESSAGE>restart at {{timestamp}}</SYSTEM_MESSAGE>","title":"synthetic title prompt",` +
	`"workspace":"/home/user/project","home":"/home/user"}`

// Server 是假 Antigravity 服务。
type Server struct {
	URL string

	srv *httptest.Server

	mu             sync.Mutex
	access         map[string]bool
	refresh        map[string]bool
	issued         int
	tokReply       []Reply
	replies        []Reply
	reqs           []Recorded
	project        string
	onboardPending int
	onboardProject string
	loadReply      *Reply
	onboardReply   *Reply
	models         []string
}

// Reply 是一次回复。Status 是 200 且 Events 不空时按 SSE 写（每个事件一行 data），否则写 Body。
type Reply struct {
	Status int
	Header http.Header
	Body   string
	Events []string // 每个元素是一个 SSE 事件的 data（JSON）
}

// Recorded 是收到的一个请求。
type Recorded struct {
	Method string
	Path   string // 含查询串
	Proto  string // 例如 HTTP/1.1
	Header http.Header
	Body   []byte
}

// DefaultModels 是默认的合成模型清单。
var DefaultModels = []string{"gemini-4-neon-high", "gemini-4-neon-low", "claude-opus-4-6-thinking"}

// New 起一个假服务，测试结束时关掉。默认没有项目编号（第一次用时要开通），开通出来的是 proj-onboarded。
func New(t testing.TB) *Server {
	s := &Server{access: map[string]bool{}, refresh: map[string]bool{}, models: DefaultModels,
		onboardProject: "proj-onboarded"}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	s.URL = s.srv.URL
	t.Cleanup(s.srv.Close)
	return s
}

// AddToken 加一个号的令牌：access 能发请求，refresh 能换新的 access token（能用多次）。
func (s *Server) AddToken(access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access[access], s.refresh[refresh] = true, true
}

// Expire 让 access token 失效（之后用它回 401）。
func (s *Server) Expire(access string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.access, access)
}

// Push 排几个对话请求的回复，按顺序用完。
func (s *Server) Push(r ...Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies = append(s.replies, r...)
}

// PushToken 排几个刷新接口的回复，按顺序用完；用完以后照常换令牌。
func (s *Server) PushToken(r ...Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokReply = append(s.tokReply, r...)
}

// SetProject 设 loadCodeAssist 回的项目编号；空串表示没有项目（要 onboardUser）。
func (s *Server) SetProject(p string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.project = p
}

// SetOnboard 设 onboardUser 先回几次 done=false，和开通出来的项目编号。
func (s *Server) SetOnboard(pending int, project string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onboardPending, s.onboardProject = pending, project
}

// FailLoad、FailOnboard 让 loadCodeAssist、onboardUser 回 r（例如 403、503）。
func (s *Server) FailLoad(r Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadReply = &r
}

// FailOnboard 见 FailLoad。
func (s *Server) FailOnboard(r Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onboardReply = &r
}

// SetModels 换模型清单。
func (s *Server) SetModels(ids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.models = ids
}

// Issued 是刷新换出了几个 access token。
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

// Calls 是收到的某个 v1internal 接口的请求，例如 Calls("streamGenerateContent")。
func (s *Server) Calls(op string) []Recorded {
	var out []Recorded
	for _, r := range s.Requests() {
		if strings.Contains(r.Path, "/v1internal:"+op) {
			out = append(out, r)
		}
	}
	return out
}

// QuotaSummary 是 retrieveUserQuotaSummary 的回复：形状照 agy 1.5.16 样本（tui-unset/two-turn/side/006），值是编的。
// Gemini Models 组 5 小时用了 25%、一周用了 10%；Claude and GPT models 组 5 小时用了 0%。
const QuotaSummary = `{"groups":[{"buckets":[` +
	`{"bucketId":"gemini-weekly","displayName":"Weekly Limit Remaining","window":"weekly","resetTime":"2026-12-01T04:49:33Z","remainingFraction":0.9},` +
	`{"bucketId":"gemini-5h","displayName":"Five Hour Limit Remaining","window":"5h","resetTime":"2026-11-24T22:09:36Z","remainingFraction":0.75}],` +
	`"displayName":"Gemini Models"},` +
	`{"buckets":[{"bucketId":"3p-5h","window":"5h","resetTime":"2026-11-24T22:24:40Z","remainingFraction":1}],"displayName":"Claude and GPT models"}]}`

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.reqs = append(s.reqs, Recorded{Method: r.Method, Path: r.URL.RequestURI(), Proto: r.Proto, Header: r.Header.Clone(), Body: b})
	s.mu.Unlock()
	p := r.URL.Path
	if r.Method == http.MethodPost && strings.HasSuffix(p, "/token") {
		s.token(w, b)
		return
	}
	if !s.authorized(r.Header) {
		write(w, GoogleError(http.StatusUnauthorized, "UNAUTHENTICATED", "Request had invalid authentication credentials.", ""))
		return
	}
	op := p[strings.LastIndex(p, ":")+1:]
	switch {
	case r.Method != http.MethodPost || !strings.Contains(p, "/v1internal:"):
		http.NotFound(w, r)
	case op == "streamGenerateContent":
		write(w, s.chat(b))
	case op == "loadCodeAssist":
		s.load(w)
	case op == "onboardUser":
		s.onboard(w)
	case op == "fetchAvailableModels":
		s.fetchModels(w, b)
	case op == "retrieveUserQuotaSummary":
		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
		_, _ = io.WriteString(w, QuotaSummary)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) authorized(h http.Header) bool {
	tok, ok := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	defer s.mu.Unlock()
	return ok && s.access[tok]
}

// chat 是对话：触发句回假 429；排了回复用排的；否则回一段文字。
func (s *Server) chat(body []byte) Reply {
	for _, p := range TriggerPhrases {
		if strings.Contains(string(body), p) {
			return GoogleError(http.StatusTooManyRequests, "RESOURCE_EXHAUSTED", "Resource has been exhausted (e.g. check quota).", "")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.replies) == 0 {
		return Text("你好")
	}
	rp := s.replies[0]
	s.replies = s.replies[1:]
	return rp
}

func (s *Server) load(w http.ResponseWriter) {
	s.mu.Lock()
	fail, project := s.loadReply, s.project
	s.mu.Unlock()
	switch {
	case fail != nil:
		write(w, *fail)
	case project != "":
		// paidTier 照 agy 1.5.16 样本（side/002-v1internal:loadCodeAssist），余额是编的（v3-credits）
		writeJSON(w, map[string]any{"cloudaicompanionProject": project, "currentTier": map[string]any{"id": "standard-tier"},
			"paidTier": map[string]any{"id": "g1-ultra-tier", "availableCredits": []any{map[string]any{"creditType": "GOOGLE_ONE_AI",
				"creditAmount": "1200", "minimumCreditAmountForUsage": "50"}}}})
	default:
		writeJSON(w, map[string]any{"currentTier": map[string]any{"id": "free-tier"},
			"allowedTiers": []any{map[string]any{"id": "legacy-tier"}, map[string]any{"id": "free-tier", "isDefault": true}}})
	}
}

func (s *Server) onboard(w http.ResponseWriter) {
	s.mu.Lock()
	fail := s.onboardReply
	pending := s.onboardPending > 0
	if pending {
		s.onboardPending--
	}
	project := s.onboardProject
	s.mu.Unlock()
	switch {
	case fail != nil:
		write(w, *fail)
	case pending:
		writeJSON(w, map[string]any{"name": "operations/onboard-1", "done": false})
	default:
		writeJSON(w, map[string]any{"name": "operations/onboard-1", "done": true,
			"response": map[string]any{"cloudaicompanionProject": map[string]any{"id": project, "name": project}}})
	}
}

func (s *Server) fetchModels(w http.ResponseWriter, body []byte) {
	var req struct {
		Project string `json:"project"`
	}
	if json.Unmarshal(body, &req) != nil || req.Project == "" {
		write(w, GoogleError(http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid project resource name projects/", ""))
		return
	}
	s.mu.Lock()
	ids := s.models
	s.mu.Unlock()
	models := map[string]any{}
	for _, id := range ids {
		models[id] = map[string]any{"displayName": id, "quotaInfo": map[string]any{"remainingFraction": 0.8, "resetTime": "2026-11-20T15:00:00Z"}}
	}
	writeJSON(w, map[string]any{"models": models, "deprecatedModelIds": map[string]any{"gemini-old": map[string]any{"newModelId": ids[0]}}})
}

// token 是 Google 的令牌刷新：refresh token 对就换新的 access token，不给新的 refresh token。
func (s *Server) token(w http.ResponseWriter, body []byte) {
	form, _ := url.ParseQuery(string(body))
	s.mu.Lock()
	if len(s.tokReply) > 0 {
		rp := s.tokReply[0]
		s.tokReply = s.tokReply[1:]
		s.mu.Unlock()
		write(w, rp)
		return
	}
	if form.Get("grant_type") != "refresh_token" || form.Get("client_id") == "" || form.Get("client_secret") == "" ||
		!s.refresh[form.Get("refresh_token")] {
		s.mu.Unlock()
		write(w, Reply{Status: http.StatusBadRequest, Body: `{"error":"invalid_grant","error_description":"Bad Request"}`})
		return
	}
	s.issued++
	access := "test-ag-access-" + strconv.Itoa(s.issued)
	s.access[access] = true
	s.mu.Unlock()
	writeJSON(w, map[string]any{"access_token": access, "expires_in": 3599, "token_type": "Bearer",
		"scope": "https://www.googleapis.com/auth/cloud-platform"})
}

func write(w http.ResponseWriter, rp Reply) {
	for k, vs := range rp.Header {
		w.Header()[k] = vs
	}
	status := rp.Status
	if status == 0 {
		status = http.StatusOK
	}
	if status != http.StatusOK || rp.Events == nil {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, rp.Body)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(status)
	fl, _ := w.(http.Flusher)
	for _, d := range rp.Events {
		_, _ = io.WriteString(w, "data: "+d+"\r\n\r\n")
		if fl != nil {
			fl.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// ---- 合成回复 ----

// Chunk 是一个流事件的 data：{"response":{"candidates":[{"content":{"role":"model","parts":[parts]},"finishReason"?}],
// "usageMetadata"?,"responseId","modelVersion"},"traceId"}。parts 是 part 的 JSON，逗号分隔。
func Chunk(parts, finish, usage string) string {
	c := `{"content":{"role":"model","parts":[` + parts + `]}`
	if finish != "" {
		c += `,"finishReason":"` + finish + `"`
	}
	c += `}`
	r := `{"response":{"candidates":[` + c + `]`
	if usage != "" {
		r += `,"usageMetadata":` + usage
	}
	return r + `,"responseId":"ag-resp-1","modelVersion":"gemini-4-neon-high"},"traceId":"trace-1"}`
}

// Usage 是一段合成的 usageMetadata。
const Usage = `{"promptTokenCount":12,"candidatesTokenCount":5,"totalTokenCount":17}`

// Stream 把几个 data 拼成 200 的 SSE 回复。
func Stream(events ...string) Reply { return Reply{Status: http.StatusOK, Events: events} }

// Text 回一段文字，停在 STOP。
func Text(text string) Reply {
	return Stream(Chunk(`{"text":`+quote(text)+`}`, "", ""), Chunk(`{"text":""}`, "STOP", Usage))
}

// ThinkCall 回思考（带签名）、一段文字（带签名）、一次工具调用（带签名），停在 STOP。
func ThinkCall(thought, text, callID, name, args string) Reply {
	return Stream(
		Chunk(`{"text":`+quote(thought)+`,"thought":true,"thoughtSignature":"sig-think"}`, "", ""),
		Chunk(`{"text":`+quote(text)+`,"thoughtSignature":"sig-text"}`, "", ""),
		Chunk(`{"functionCall":{"id":`+quote(callID)+`,"name":`+quote(name)+`,"args":`+args+`},"thoughtSignature":"sig-call"}`, "STOP", Usage))
}

// GoogleError 是 Google 的错误回复 {"error":{"code","message","status","details"?}}。details 是 JSON 数组原文，空串表示没有。
func GoogleError(status int, code, message, details string) Reply {
	b := fmt.Sprintf(`{"error":{"code":%d,"message":%s,"status":%s`, status, quote(message), quote(code))
	if details != "" {
		b += `,"details":` + details
	}
	return Reply{Status: status, Body: b + "}}"}
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
