package apikey_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"rosetta/executor/apikey"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/store"
	"rosetta/store/sqlite"
)

func newStore(t *testing.T) (store.Store, cred.Account) {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	a := store.Account{ID: "k01", Platform: "moonshot", Auth: cred.AuthAPIKey, Format: "claude", Enabled: true}
	if err := st.AddAccount(context.Background(), a, store.Credential{AccessToken: "test-key", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	return st, cred.Account{ID: a.ID, Auth: a.Auth, Slot: "api_key"}
}

// 所有格式都走 Authorization: Bearer；RefreshVersion 回 relogin。
func TestCredential(t *testing.T) {
	st, a := newStore(t)
	ex := apikey.New(apikey.Options{Creds: st, Platform: "moonshot"})
	for _, f := range []llm.Format{llm.FormatClaude, llm.FormatChat, llm.FormatResponses} {
		a := a
		a.Format = string(f)
		got, err := ex.Credential(context.Background(), a, http.DefaultClient)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Header) != 1 || got.Header[0].Name != "Authorization" || got.Header[0].Value != "Bearer test-key" || got.Version != cred.VersionOf("test-key") {
			t.Errorf("%s：凭据槽不对：%+v", f, got)
		}
	}
	if ae, ok := cred.IsAuth(ex.RefreshVersion(context.Background(), a, 0, http.DefaultClient)); !ok || ae.Reason != cred.AuthRelogin {
		t.Error("api key 的 RefreshVersion 应回 relogin")
	}
}

// 模型清单地址按平台和格式拼；data[].id 和 models[].slug 都认。
func TestModelsURLAndShape(t *testing.T) {
	var gotPath string
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		if r.URL.Path == "/api/v1/models" {
			_, _ = w.Write([]byte(`{"models":[{"slug":"glm-5.4"},{"slug":"glm-5.3"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"k3.1-pro"}]}`))
	}))
	defer srv.Close()
	st, a := newStore(t)
	for _, c := range []struct {
		platform, format, base, path string
		want                         []string
	}{
		{"moonshot", "claude", srv.URL + "/coding", "/coding/v1/models", []string{"k3.1-pro"}},
		{"moonshot", "chat", srv.URL + "/coding/v1", "/coding/v1/models", []string{"k3.1-pro"}},
		{"minimax", "claude", srv.URL + "/anthropic", "/v1/models", []string{"k3.1-pro"}},
		{"minimax", "chat", srv.URL + "/v1", "/v1/models", []string{"k3.1-pro"}},
		{"zai", "claude", srv.URL + "/api/anthropic", "/api/anthropic/v1/models", []string{"k3.1-pro"}},
		{"zai", "responses", srv.URL + "/api/v1", "/api/v1/models", []string{"glm-5.4", "glm-5.3"}},
		{"aliyun", "claude", srv.URL + "/apps/anthropic", "/compatible-mode/v1/models", []string{"k3.1-pro"}},
		{"aliyun", "chat", srv.URL + "/compatible-mode/v1", "/compatible-mode/v1/models", []string{"k3.1-pro"}},
	} {
		a := a
		a.Format, a.BaseURL = c.format, c.base
		ms, err := apikey.New(apikey.Options{Creds: st, Platform: c.platform}).Models(context.Background(), a, srv.Client())
		if err != nil {
			t.Fatalf("%s/%s：%v", c.platform, c.format, err)
		}
		if gotPath != c.path || gotAuth != "Bearer test-key" {
			t.Errorf("%s/%s：请求 %s %s，要 %s Bearer", c.platform, c.format, gotPath, gotAuth, c.path)
		}
		if len(ms) != len(c.want) {
			t.Errorf("%s/%s：模型 %v，要 %v", c.platform, c.format, ms, c.want)
			continue
		}
		for i := range ms {
			if ms[i].Slug != c.want[i] {
				t.Errorf("%s/%s：模型 %v，要 %v", c.platform, c.format, ms, c.want)
			}
		}
	}
}
