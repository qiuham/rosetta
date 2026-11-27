package deepseek_test

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"rosetta/sdk/cred"

	"rosetta/executor/deepseek"
	"rosetta/sdk/llm"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeapi"
)

// 测试里的 key 全是假值。

func newStore(t *testing.T) (store.Store, cred.Account) {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	a := store.Account{ID: "ds01", Plugin: "deepseek", Auth: cred.AuthAPIKey, Enabled: true}
	if err := st.AddAccount(context.Background(), a, store.Credential{AccessToken: "test-ds-key", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	return st, cred.Account{ID: a.ID, Auth: a.Auth}
}

// DeepSeek 的两种格式（号上选格式）：claude 格式的凭据槽是 X-Api-Key，responses 格式是 Authorization: Bearer。
// 模型清单分别是 {base}/anthropic/v1/models 和 {base}/models。发请求归转换器，见 test/compare*。
func TestTwoFormats(t *testing.T) {
	fa := fakeapi.New(t, "test-ds-key")
	st, a := newStore(t)
	for _, c := range []struct {
		format       llm.Format
		base, models string
		auth, value  string
	}{
		{llm.FormatClaude, fa.URL + "/anthropic/", "/anthropic/v1/models?limit=1000", "X-Api-Key", "test-ds-key"},
		{llm.FormatResponses, fa.URL, "/models", "Authorization", "Bearer test-ds-key"},
	} {
		ex := deepseek.New(deepseek.Options{Creds: st})
		a := a
		a.BaseURL, a.Format = c.base, string(c.format)
		got, err := ex.Credential(context.Background(), a, http.DefaultClient)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Header) != 1 || got.Header[0].Name != c.auth || got.Header[0].Value != c.value {
			t.Errorf("%s：凭据槽不对，名字 %v", c.format, len(got.Header) == 1 && got.Header[0].Name == c.auth)
		}
		if got.Version != cred.VersionOf("test-ds-key") {
			t.Errorf("%s：版本号不对", c.format)
		}
		ms, err := ex.Models(context.Background(), a, http.DefaultClient)
		if err != nil || len(ms) != len(fakeapi.DefaultModels) {
			t.Errorf("%s：模型清单 %v %v", c.format, ms, err)
		}
		last := fa.Requests()[len(fa.Requests())-1]
		if last.Path != c.models {
			t.Errorf("%s：模型清单地址 %s", c.format, last.Path)
		}
		if (c.format == llm.FormatClaude) != (last.Header.Get("Anthropic-Version") != "") {
			t.Errorf("%s：anthropic-version 只在 claude 格式写", c.format)
		}
	}
}

// api key 不会刷新；凭据在库里时 Check 通过。
func TestRefreshAndCheck(t *testing.T) {
	st, a := newStore(t)
	ex := deepseek.New(deepseek.Options{Creds: st})
	if ae, ok := cred.IsAuth(ex.RefreshVersion(context.Background(), a, 0, http.DefaultClient)); !ok || ae.Reason != cred.AuthRelogin {
		t.Error("api key 的 RefreshVersion 应回 relogin")
	}
	if err := ex.Check(a); err != nil {
		t.Fatal(err)
	}
}
