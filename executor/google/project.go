package google

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	conv "rosetta/conv/antigravity"
	"rosetta/sdk/cred"
)

// 项目编号（plan-antigravity.md 4.3）。凭据里有就用；没有就在第一次 Build（或拉模型清单）时开通，写回数据库：
//  1. loadCodeAssist，回复里的 cloudaicompanionProject（字符串或 {"id":…}）就是项目编号；
//  2. 没有：从 allowedTiers 挑 isDefault 的 id，没有就用 currentTier.id，调 onboardUser；
//  3. onboardUser 回 done=false 时每 2 秒再问一次，最多 5 次；done=true 时取 response.cloudaicompanionProject；
//  4. SaveProjectID 只写项目编号一列。
//
// 照 CPA auth/antigravity/auth.go 第 97 到 135、320 到 404 行，sub2api pkg/antigravity/client.go 第 469 到 627 行。
// 同一个账号同时只开通一次；一次最多 30 秒，客户端断开不打断。
// 回 401 时强制刷新令牌、再开通一次。其余失败分两种：网络错、5xx、429 是普通错误（这次算 kind: net，下个请求再试）；
// 别的 4xx（例如 403 号没资格）
// 写 state=needs_human、返回 *AuthError：这个号要人工看，挑号时不会反复撞开通。
// 多副本时要先锁凭据行再开通（host.md 19.11），不靠“onboardUser 是幂等的”这个推断；现在只跑 1 个副本。

// provision 是一次正在进行的开通。
type provision struct {
	done    chan struct{}
	project string
	err     error
}

// project 返回账号的项目编号，没有就开通。c 是这次请求用的凭据（令牌能用）；开通的请求用 client 发（这个号自己的客户端）。
func (e *Executor) project(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored) (string, error) {
	if c.ProjectID != "" {
		return c.ProjectID, nil
	}
	e.mu.Lock()
	p, ok := e.projects[acct.ID]
	if !ok {
		p = &provision{done: make(chan struct{})}
		e.projects[acct.ID] = p
		go e.provision(context.WithoutCancel(ctx), client, acct, c, p)
	}
	e.mu.Unlock()
	select {
	case <-p.done:
		return p.project, p.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (e *Executor) provision(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored, p *provision) {
	ctx, cancel := context.WithTimeout(ctx, seconds(e.api(acct).ProvisionTimeout))
	defer cancel()
	p.project, p.err = e.provisionNow(ctx, client, acct, c)
	e.mu.Lock()
	delete(e.projects, acct.ID)
	e.mu.Unlock()
	close(p.done)
}

func (e *Executor) provisionNow(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored) (string, error) {
	if cur, err := e.opt.Creds.Credential(ctx, acct.ID, acct.Slot); err == nil && cur.ProjectID != "" {
		return cur.ProjectID, nil // 别的请求刚开通完
	}
	project, err := e.discover(ctx, client, acct, c, nil)
	if se, ok := errors.AsType[*statusError](err); ok && se.status == http.StatusUnauthorized {
		// 令牌被上游作废（还没到过期时刻）：强制刷新一次再开通。
		if rerr := e.tokens.RefreshVersion(ctx, acct, cred.VersionOf(c.AccessToken), client); rerr != nil {
			return "", rerr
		}
		if c, err = e.tokens.Usable(ctx, acct); err != nil {
			return "", err
		}
		project, err = e.discover(ctx, client, acct, c, nil)
	}
	if err != nil {
		var se *statusError
		if errors.As(err, &se) && se.status >= 400 && se.status < 500 && se.status != http.StatusTooManyRequests {
			c.State = cred.StateNeedsHuman
			if serr := e.opt.Creds.SaveTokens(ctx, acct.ID, acct.Slot, c); serr != nil {
				err = errors.Join(err, fmt.Errorf("state 也没写进数据库：%w", serr))
			}
			return "", &cred.AuthError{Account: acct.ID, Reason: cred.AuthNeedsHuman, Err: err}
		}
		return "", err
	}
	if err := e.opt.Creds.SaveProjectID(ctx, acct.ID, acct.Slot, project); err != nil {
		return "", fmt.Errorf("项目编号 %s 没写进数据库：%w", project, err)
	}
	return project, nil
}

// discover 调 loadCodeAssist，没有项目编号时调 onboardUser。plan 不为 nil 时顺路写进 loadCodeAssist 回复认出的订阅套餐
// （按号合并后的选项 plans 认，conv/antigravity PlanName；登录时用）。
func (e *Executor) discover(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored, plan *string) (string, error) {
	var load struct {
		Project      json.RawMessage `json:"cloudaicompanionProject"`
		CurrentTier  *tier           `json:"currentTier"`
		AllowedTiers []tier          `json:"allowedTiers"`
	}
	// 请求体照 agy 1.5.16 样本（tui-unset/two-turn/side/002 等）：只有 ideType（v3-credits 11-27 去掉了以前多发的 ideVersion、ideName）
	var raw json.RawMessage
	if err := e.post(ctx, client, acct, "loadCodeAssist", e.api(acct).LoadPath, e.headers(acct, c), string(e.opt.Settings(acct).LoadCodeAssistBody()), &raw); err != nil {
		return "", err
	}
	if err := json.Unmarshal(raw, &load); err != nil {
		return "", fmt.Errorf("loadCodeAssist 的回复不是想要的 JSON：%w", err)
	}
	if plan != nil {
		*plan = conv.PlanName(e.opt.Settings(acct).Plans, raw)
	}
	if p := projectOf(load.Project); p != "" {
		return p, nil
	}
	tierID := ""
	for _, t := range load.AllowedTiers {
		if t.IsDefault {
			tierID = t.ID
			break
		}
	}
	if tierID == "" && load.CurrentTier != nil {
		tierID = load.CurrentTier.ID
	}
	if tierID == "" {
		return "", &statusError{op: "loadCodeAssist", status: http.StatusForbidden, msg: "回复里没有项目编号，也没有能开通的等级（allowedTiers、currentTier）"}
	}
	return e.onboard(ctx, client, acct, c, tierID)
}

// tier 是 loadCodeAssist 回复里的一个等级。
type tier struct {
	ID        string `json:"id"`
	IsDefault bool   `json:"isDefault"`
}

// onboard 调 onboardUser 直到 done=true。请求头照 CPA（misc/antigravity_version.go 第 168 到 184 行、
// auth/antigravity/auth.go 第 343 到 347 行）：User-Agent 后面加 google-api-nodejs-client/10.3.0，
// 另发 X-Goog-Api-Client: gl-node/22.21.1、Accept: */*。
func (e *Executor) onboard(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored, tierID string) (string, error) {
	api := e.api(acct)
	h := e.headers(acct, c)
	h.Set("User-Agent", h.Get("User-Agent")+api.OnboardUserAgent)
	h.Set("X-Goog-Api-Client", api.OnboardAPIClient)
	h.Set("Accept", "*/*")
	body := `{"tierId":` + quote(tierID) + `,"metadata":{"ideType":"ANTIGRAVITY","platform":"PLATFORM_UNSPECIFIED","pluginType":"GEMINI"}}`
	wait := e.pollWait
	if wait == 0 {
		wait = seconds(api.OnboardWait)
	}
	for i := range api.OnboardPolls {
		if i > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		var r struct {
			Done     bool `json:"done"`
			Response struct {
				Project json.RawMessage `json:"cloudaicompanionProject"`
			} `json:"response"`
		}
		if err := e.post(ctx, client, acct, "onboardUser", api.OnboardPath, h, body, &r); err != nil {
			return "", err
		}
		if r.Done {
			if p := projectOf(r.Response.Project); p != "" {
				return p, nil
			}
			return "", &statusError{op: "onboardUser", status: http.StatusForbidden, msg: "开通完成但回复里没有项目编号"}
		}
	}
	return "", fmt.Errorf("onboardUser 问了 %d 次还没开通完，下个请求再试", api.OnboardPolls)
}

// projectOf 读项目编号：字符串，或 {"id": …}。
func projectOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &o)
	return o.ID
}

// statusError 是 v1internal 接口回的非 200。错误文字只带接口名、状态码和回复开头，不带令牌。
type statusError struct {
	op     string
	status int
	msg    string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s 回 %d：%s", e.op, e.status, e.msg)
}

// maxReply 是读 v1internal 接口回复体的上限：8 MB（模型清单带每个模型的说明，几十 KB）。
const maxReply = 8 << 20

// post 用 client 发 POST {号的地址}/v1internal:<op>，回 200 时把回复体解进 out。
func (e *Executor) post(ctx context.Context, client *http.Client, acct cred.Account, op, path string, h http.Header, body string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cred.Base(acct, e.opt.BaseURL)+path, bytes.NewReader([]byte(body)))
	if err != nil {
		return err
	}
	req.Header = h
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s：%w", op, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	if err != nil {
		return fmt.Errorf("%s 回复没读完：%w", op, err)
	}
	if resp.StatusCode != http.StatusOK {
		return &statusError{op: op, status: resp.StatusCode, msg: head(b)}
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s 的回复不是想要的 JSON：%w", op, err)
	}
	return nil
}

// head 是回复体的开头 300 字节，写进错误文字。
func head(b []byte) string {
	const n = 300
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	return string(b)
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
