package admin

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"rosetta/account"
	"rosetta/catalog"
	"rosetta/config"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/store"
	"rosetta/store/sqlite"
)

func init() { store.PasswordCost = bcrypt.MinCost } // 测试里不花 cost 12 的时间

// unit 是不经过组装根的管理接口：真的 SQLite 和配置文件，平台、客户端用假的。
type unit struct {
	t    *testing.T
	h    http.Handler
	st   store.Store
	file string // rosetta.yaml
}

const unitSession = "test-session-boss"

// 假的类型：平台 p1（两种认证、两种格式，有模型目录）、p2（只收 key、一种格式），客户端 c1。库里有平台 p1 的号 a1、停用的 a2。
func newUnit(t *testing.T, yaml string, edit func(*Deps)) *unit {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	u := &unit{t: t, file: filepath.Join(dir, config.File)}
	if err := os.WriteFile(u.file, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, filepath.Join(dir, "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	u.st = st
	now := time.Now()
	for _, err := range []error{
		store.CreateUser(ctx, st, "boss", true, "", "test-admin-password"),
		st.StartSession(ctx, store.Session{SHA256: sha256.Sum256([]byte(unitSession)), User: "boss", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}),
		st.AddAccount(ctx, store.Account{ID: "a1", Platform: "p1", Auth: account.AuthAPIKey, Enabled: true}, store.Credential{AccessToken: "test-key-1"}),
		st.AddAccount(ctx, store.Account{ID: "a2", Platform: "p1", Auth: account.AuthAPIKey}, store.Credential{AccessToken: "test-key-2"}),
		st.SaveAccountModels(ctx, store.AccountModels{Account: "a1", FetchedAt: now, Models: []byte(`[{"slug":"m-old"},{"slug":"m-new"}]`)}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	l, err := config.NewLoader(dir, config.Wiring{Platforms: map[string][]llm.Format{"p1": {llm.FormatClaude, llm.FormatChat}, "p2": {llm.FormatChat}},
		Clients: map[string]bool{"c1": true}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cat := catalog.New(st, func() []account.Account { return []account.Account{{ID: "a1", Platform: "p1"}} }, nil, nil, nil)
	cat.Add(ctx, "p1", noLister{})
	d := Deps{Loader: l, Store: st, Catalog: cat,
		Types: func() []TypeDoc {
			return []TypeDoc{
				{Kind: KindClient, Name: "c1", Title: "客户端一", Formats: []string{"claude"}, Paths: []string{"POST /v1/messages"}},
				{Kind: KindPlatform, Name: "p1", Title: "平台一", Formats: []string{"claude", "chat"}, Auths: []account.Auth{account.AuthOAuth, account.AuthAPIKey},
					BaseURLs: map[string]string{"claude": "https://p1.example.invalid"}, Simulates: "Client One"},
				{Kind: KindPlatform, Name: "p2", Title: "平台二", Formats: []string{"chat"}, Auths: []account.Auth{account.AuthAPIKey}},
			}
		},
		Converters: []Converter{
			{Name: "p1-claude", Platform: "p1", Auth: account.AuthAPIKey, Format: "claude",
				Schema:   json.RawMessage(`{"type":"object","properties":{"models":{"type":"object","x-catalog":true}}}`),
				Defaults: json.RawMessage(`{"client_version":"1.0.0","models":{"m-old":{}}}`)},
			{Name: "p2-chat", Platform: "p2", Auth: account.AuthAPIKey, Format: "chat", Schema: emptySchema, Defaults: json.RawMessage(`{}`)},
			{Name: "c1", Client: "c1", Format: "claude", Schema: emptySchema, Defaults: json.RawMessage(`{}`)},
		}}
	if edit != nil {
		edit(&d)
	}
	u.h = New(d).Handler()
	return u
}

// noLister 是不该被调到的清单执行器：测试里的清单都在库里。
type noLister struct{ cred.ModelLister }

// do 用管理员的会话发一个请求，状态码要是 want；out 不为 nil 时把正文解进去。返回正文。
func (u *unit) do(method, path, body string, want int, out any) string {
	u.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: unitSession})
	w := httptest.NewRecorder()
	u.h.ServeHTTP(w, req)
	b, _ := io.ReadAll(w.Body)
	if w.Code != want {
		u.t.Fatalf("%s %s %s：%d %s，要 %d", method, path, body, w.Code, b, want)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			u.t.Fatalf("%s %s 的正文：%v\n%s", method, path, err, b)
		}
	}
	return string(b)
}
