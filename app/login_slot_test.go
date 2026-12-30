package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"rosetta/account"
	"rosetta/sdk/cred"
	"rosetta/store"
)

// 通用槽位授权接口的 FlowLogin 真实路径：用执行器登录换令牌、写回推理槽位；登成别的号报 ErrOtherAccount 且不改凭据。
func TestCredentialAuthorizeLoginFlow(t *testing.T) {
	ctx := context.Background()
	settings := `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token", models: ["claude-*"]}`
	e := newAPIEnv(t, settings, "", apiAccount{id: "cc01", auth: account.AuthOAuth})
	started, err := e.gw.CredentialAuthorizeStart(ctx, "cc01", "oauth", "state-1", "challenge-1", "")
	if err != nil || started.Flow != "login" || started.URL == "" || !strings.Contains(started.URL, "state=state-1") {
		t.Fatalf("start：%+v %v", started, err)
	}
	got, err := e.gw.CredentialAuthorizeFinish(ctx, "cc01", "oauth", "code-1", "verifier-1", "state-1", "")
	if err != nil || got.Email != "test@example.com" {
		t.Fatalf("finish：%+v %v", got, err)
	}
	c, err := e.gw.Store.Credential(ctx, "cc01", "oauth")
	if err != nil || c.AccessToken == "test-oauth-access-0" || !strings.HasPrefix(c.AccessToken, "test-oauth-access-") ||
		c.Email != "test@example.com" || c.State != store.StateOK {
		t.Fatalf("登录后的推理凭据：%+v %v", c, err)
	}

	// 原号有别的邮箱：换到的凭据是另一个号，拒绝修改原凭据。
	e2 := newAPIEnv(t, settings, "", apiAccount{id: "cc01", auth: account.AuthOAuth})
	if err := e2.gw.Store.SaveClientIdentity(ctx, "cc01", "oauth", store.ClientIdentity{Email: "other@example.com"}); err != nil {
		t.Fatal(err)
	}
	before, err := e2.gw.Store.Credential(ctx, "cc01", "oauth")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e2.gw.CredentialAuthorizeFinish(ctx, "cc01", "oauth", "code-2", "verifier-2", "state-2", "")
	if !errors.Is(err, cred.ErrOtherAccount) {
		t.Fatalf("登成别的号应返回 ErrOtherAccount：%v", err)
	}
	after, err := e2.gw.Store.Credential(ctx, "cc01", "oauth")
	if err != nil || after.AccessToken != before.AccessToken || after.Email != "other@example.com" {
		t.Fatalf("冲突不该改凭据：%+v %v", after, err)
	}
}
