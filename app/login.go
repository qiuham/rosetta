package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/core"
	"rosetta/store"
)

// login 是管理网页的网页登录用的执行器（admin.Deps.Login）：平台要收 oauth 号，执行器能网页登录
// （anthropic、openai、google）。执行器是启动时建的那一个（和刷新令牌同一个，同一套头和连接做法）。
// proxy 是这次登录换令牌、取资料走的代理（号的代理，用户 11-26 定：号的所有请求都走它）；空表示不走代理。
func (g *Gateway) login(platform, proxy string) (cred.Login, *http.Client, error) {
	if platform == "" {
		return nil, nil, fmt.Errorf("要写 platform（平台名）")
	}
	e, err := converterOf(account.Account{Platform: platform, Auth: account.AuthOAuth})
	if err != nil {
		return nil, nil, err
	}
	if err := checkProxy(proxy); err != nil {
		return nil, nil, err
	}
	l, ok := g.executors[platform].(cred.Login)
	if !ok {
		return nil, nil, fmt.Errorf("平台 %s 不能网页登录", platforms[platform].Title)
	}
	return l, g.loginClient(core.Endpoint{HTTP1Only: e.HTTP1, Proxy: proxy}), nil
}

// loginClient 是一次网页登录自己的客户端：新号还没有节点，就从发上游用的客户端（newClients，按平台的转换器要不要只走
// HTTP/1.1、号的代理）复制一份连接池，和核心给每个节点复制客户端的做法一样（core.Server.client），不和别的号共用连接。
func (g *Gateway) loginClient(e core.Endpoint) *http.Client {
	base := g.clients(e)
	c := &http.Client{Transport: base.Transport, CheckRedirect: base.CheckRedirect, Jar: base.Jar, Timeout: base.Timeout}
	if t, ok := base.Transport.(*http.Transport); ok {
		c.Transport = t.Clone()
	}
	return c
}

// Relogin 把网页登录换到的凭据 c 写进已有的号 id 的指定槽位 slot（admin.Deps.Relogin）：
//   - 令牌几列（SaveTokens，按库里的版本比较并交换；State 写 ok）；账号编号、邮箱、组织有值才改（SaveClientIdentity）；
//     项目编号有值才改（SaveProjectID）。device_id、账号层的覆盖、请求头这些不动。
//   - 重拼快照：拼的时候“令牌不可用”冷却中的号凭据能用了就撤掉冷却（relieved）。SaveTokens 不改修订号，
//     不重拼的话要等下次重拼或冷却到期才会再挑这个号。
func (g *Gateway) Relogin(ctx context.Context, id, slot string, c store.Credential) error {
	var err error
	for range 3 {
		var cur store.Credential
		cur, err = g.Store.Credential(ctx, id, slot)
		if err != nil {
			return err
		}
		next := cur
		next.AccessToken, next.RefreshToken, next.IDToken, next.ExpiresAt, next.State = c.AccessToken, c.RefreshToken, c.IDToken, c.ExpiresAt, store.StateOK
		if c.AccountID != "" {
			next.AccountID = c.AccountID
		}
		if !c.SubscriptionUntil.IsZero() {
			next.SubscriptionUntil = c.SubscriptionUntil
		}
		err = g.Store.SaveTokens(ctx, id, slot, next)
		if !errors.Is(err, store.ErrConflict) {
			break
		}
	}
	if err != nil {
		return err
	}
	if err := g.Store.SaveClientIdentity(ctx, id, slot, store.ClientIdentity{AccountID: c.AccountID, Email: c.Email,
		OrganizationUUID: c.OrganizationUUID, OrganizationName: c.OrganizationName}); err != nil {
		return err
	}
	if c.ProjectID != "" {
		if err := g.Store.SaveProjectID(ctx, id, slot, c.ProjectID); err != nil {
			return err
		}
	}
	return g.Refresh()
}
