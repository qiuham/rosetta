package admin

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/store"
)

// 网页登录加号（POST /api/oauth/start、finish）：
//  1. start：管理员选平台、填名字和号的设置（重新登录已有的号只给编号），这里生成 state 和 PKCE 的 verifier（和这次登录一起存在
//     库里 oauth_logins，10 分钟过期，重启、多副本都能接着完成），回授权地址；
//  2. 管理员在浏览器里登录上游，浏览器跳到打不开的 localhost 回调地址；
//  3. finish：管理员把回调地址贴回来，这里用 code 换令牌（执行器的 cred.Login.Redeem），存成号。
//
// 存法：
//   - 新号：和导入同一个函数（Deps.AddAccount，即 rosetta account add 的 app.AddAccount），回 201；
//   - 重新登录、或新登录的其实是已有的号：换掉那个号的令牌（Deps.Relogin），回 200。
//
// 同一个号重复登录怎么办照 CPA：CPA 按号的身份起文件名（邮箱加组织或账号编号的 hash，internal/auth/claude/filename.go
// 第 19 到 32 行、codex/filename.go 第 12 到 33 行、antigravity/filename.go 第 10 到 16 行），同一个身份写同一个文件，
// 等于更新凭据。这里编号由管理员起，所以按身份找：同一个平台里邮箱相同、账号编号和组织不冲突的 oauth 号就是同一个号
// （sameAccount），更新它的令牌，不新建。重新登录时登进去的是别的号（身份冲突）回 409，同 CPA 的 recovery target 检查
// （management/auth_files_provider_oauth.go 第 432 到 473 行）。
//
// 时长照前端约定 10 分钟（CPA 是 30 分钟，management/oauth_sessions.go 第 20 行，它要兼容设备码流程）。
// state、verifier 照 CPA：32 个随机字节、96 个随机字节，写成 base64url（claude/pkce.go 第 14 到 19、55 到 65 行）。

// loginTTL 是一次登录从 start 到 finish 的期限。
const loginTTL = 10 * time.Minute

// loginTimeout 是 finish 换令牌、取身份的上限（Google 取项目编号可能要 10 多秒）。
const loginTimeout = time.Minute

// checkLogin 对照库里已有的号 have（没有是 nil）查这次登录：重新登录要有这个号、是 oauth 号（平台取号的）；
// 加新号时名字不能已有。不过时返回状态码和说给人听的原因。
func checkLogin(l *store.OAuthLogin, have *store.Account) (int, string) {
	switch {
	case l.Relogin && have == nil:
		return http.StatusNotFound, "账号 " + l.Account + " 不存在"
	case l.Relogin && have.Auth == account.AuthAPIKey:
		return http.StatusBadRequest, "账号 " + l.Account + " 是 API Key 账号，不支持授权"
	case l.Relogin:
		l.Platform = have.Platform
	case have != nil:
		return http.StatusConflict, "账号 " + l.Account + " 已存在"
	}
	return 0, ""
}

// oauthStartBody 是 POST /api/oauth/start 的正文：加新号写 platform 和 account（还能写号的设置，同 POST /accounts）；
// 重新登录只写 account。proxy 是这次登录换令牌走的代理（新号也存成号的代理）；重新登录不写时用号的代理。
type oauthStartBody struct {
	Platform string `json:"platform"`
	Account  string `json:"account"`
	accountSettingsBody
}

type oauthStarted struct {
	URL       string  `json:"url"`
	State     string  `json:"state"`
	ExpiresAt *string `json:"expires_at"`
	Flow      string  `json:"flow,omitempty"`      // 查询凭据设备码授权：device；不写按回调方式
	UserCode  string  `json:"user_code,omitempty"` // 设备码授权给用户看的用户码
}

// oauthStart 开始一次登录，回授权地址。错误：400 编号写法、平台不支持网页登录、代理写错、号不是 oauth 号；404 重新登录的号没有；
// 409 加新号时编号已有。
func (a *Admin) oauthStart(w http.ResponseWriter, r *http.Request) {
	if a.d.Login == nil {
		writeError(w, http.StatusNotFound, "不支持浏览器授权")
		return
	}
	var b oauthStartBody
	if !readBody(w, r, &b, `{"platform", "account", "proxy", …}`) {
		return
	}
	a.d.Log.Info("网页登录请求", "op", "start", "account", b.Account, "platform", b.Platform)
	if b.Account == "" {
		a.oauthFail(w, http.StatusBadRequest, "请输入名称")
		return
	}
	if err := store.CheckName("名称", b.Account); err != nil {
		a.oauthFail(w, http.StatusBadRequest, err.Error())
		return
	}
	accts, err := a.d.Store.Accounts(r.Context())
	if err != nil {
		a.storeError(w, "读取账号", err)
		return
	}
	var have *store.Account
	for i := range accts {
		if accts[i].ID == b.Account {
			have = &accts[i]
		}
	}
	p := &store.OAuthLogin{Platform: b.Platform, Slot: store.PrimarySlot, Account: b.Account, Relogin: b.Platform == "", User: currentUser(r)}
	if status, msg := checkLogin(p, have); status != 0 {
		a.oauthFail(w, status, msg)
		return
	}
	if b.Platform != "" && a.d.CheckNew != nil { // 新号：设置和加号同一套检查，别等换完令牌才在 AddAccount 报错
		x := store.Account{ID: b.Account, Platform: b.Platform, Auth: account.AuthOAuth}
		b.accountSettingsBody.apply(&x)
		ps, err := a.d.CheckNew(r.Context(), x, b.Preset != nil)
		if err != nil {
			if isStoreError(err) {
				a.storeError(w, "检查账号 "+b.Account, err)
			} else {
				a.oauthFail(w, http.StatusBadRequest, "检查账号 "+b.Account+" 失败："+err.Error())
			}
			return
		}
		if len(ps) > 0 {
			a.oauthFail(w, http.StatusBadRequest, ps[0].Message)
			return
		}
	}
	proxy := ""
	switch {
	case b.Proxy != nil:
		proxy = *b.Proxy
	case have != nil:
		proxy = have.Proxy
	}
	login, _, err := a.d.Login(p.Platform, proxy)
	if err != nil {
		a.oauthFail(w, http.StatusBadRequest, err.Error())
		return
	}
	settings, err := json.Marshal(b.accountSettingsBody)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "登录设置写不成 JSON")
		return
	}
	state, verifier := random(32), random(96)
	sum := sha256.Sum256([]byte(verifier))
	now := a.d.Now()
	p.State, p.Verifier, p.Settings, p.Proxy = state, verifier, string(settings), proxy
	p.CreatedAt, p.ExpiresAt = now, now.Add(loginTTL)
	if err := a.d.Store.SaveOAuthLogin(r.Context(), *p, now); err != nil {
		a.storeError(w, "保存登录状态", err)
		return
	}
	a.d.Log.Info("网页登录开始", "account", p.Account, "platform", p.Platform, "relogin", p.Relogin)
	writeJSON(w, http.StatusOK, oauthStarted{URL: login.AuthURL(state, base64.RawURLEncoding.EncodeToString(sum[:])),
		State: state, ExpiresAt: stamp(p.ExpiresAt)})
}

// random 是 n 个随机字节写成的 base64url（不补 =）。
func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // Go 1.24 起 crypto/rand.Read 不返回错误
	return base64.RawURLEncoding.EncodeToString(b)
}

// oauthFinishBody 是 POST /api/oauth/finish 的正文。callback 是浏览器地址栏里整段回调地址，也认只有查询串
// （code=…&state=…），或 Claude 回调页给的 code#state。
type oauthFinishBody struct {
	Callback string `json:"callback"`
	State    string `json:"state"` // 查询凭据的设备码授权用：start 返回的 state；callback 方式不用
}

type oauthFinished struct {
	Account string `json:"account"`
	Email   string `json:"email"`
	Plan    string `json:"plan"`
	Pending bool   `json:"pending,omitempty"` // 设备码授权：用户还没在授权页确认
}

// oauthFail 写错误回复，并记一行 Warn（只记状态码和给人看的原因，不记回调地址、code、state、verifier）。
func (a *Admin) oauthFail(w http.ResponseWriter, status int, msg string, kv ...any) {
	a.d.Log.Warn("网页登录失败", append([]any{"status", status, "reason", msg}, kv...)...)
	writeError(w, status, msg)
}

// oauthFinish 完成一次登录：换令牌、存成号。新号 201，更新已有的号 200。
// 错误：400 地址不对、带 error（正文是 error_description 原文）、authorization code 不对；403 不是发起的管理员；
// 409 重新登录登进去的是别的号，或新号的编号这时已经有了；410 没有这次登录（过期了、已经完成、state 不对）；
// 502 换令牌的请求没拿到上游的回复。
func (a *Admin) oauthFinish(w http.ResponseWriter, r *http.Request) {
	var b oauthFinishBody
	if !readBody(w, r, &b, `{"callback"}`) {
		return
	}
	a.d.Log.Info("网页登录请求", "op", "finish", "callback_len", len(b.Callback))
	q, err := parseCallback(b.Callback)
	if err != nil {
		a.oauthFail(w, http.StatusBadRequest, err.Error())
		return
	}
	if e := q.Get("error"); e != "" {
		a.oauthFail(w, http.StatusBadRequest, "授权失败："+cmp.Or(q.Get("error_description"), e))
		return
	}
	code, state := q.Get("code"), q.Get("state")
	if c, s, ok := strings.Cut(code, "#"); ok { // Claude 的回调页给 code#state
		code = c
		if s != "" {
			if state != "" && state != s {
				a.oauthFail(w, http.StatusBadRequest, "回调 URL 的 code 和 state 不一致")
				return
			}
			state = s
		}
	}
	if code == "" || state == "" {
		a.oauthFail(w, http.StatusBadRequest, "回调 URL 缺少 code 或 state")
		return
	}
	p, forbidden, err := a.d.Store.TakeOAuthLogin(r.Context(), state, currentUser(r), a.d.Now())
	if err != nil {
		a.storeError(w, "读取登录状态", err)
		return
	}
	switch {
	case forbidden && p != nil:
		a.oauthFail(w, http.StatusForbidden, "本次授权由 "+p.User+" 发起，只能由其完成", "account", p.Account, "platform", p.Platform)
		return
	case p == nil:
		a.oauthFail(w, http.StatusGone, "授权已过期或已完成，请重新开始", "code_len", len(code), "state_len", len(state))
		return
	case p.Platform == credentialOAuthPlatform || (p.Slot != "" && p.Slot != store.PrimarySlot):
		if serr := a.d.Store.SaveOAuthLogin(r.Context(), *p, a.d.Now()); serr != nil {
			a.d.Log.Warn("恢复授权状态失败", "account", p.Account, "err", serr)
		}
		a.oauthFail(w, http.StatusBadRequest, "这是凭据槽位授权，请用凭据槽位接口完成", "account", p.Account)
		return
	}
	login, client, err := a.d.Login(p.Platform, p.Proxy)
	if err != nil {
		a.oauthFail(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginTimeout)
	defer cancel()
	got, err := login.Redeem(ctx, client, code, p.Verifier, state)
	if err != nil {
		status := http.StatusBadGateway
		if _, ok := errors.AsType[*cred.HTTPError](err); ok {
			status = http.StatusBadRequest
		}
		a.oauthFail(w, status, "授权失败："+err.Error(), "account", p.Account, "platform", p.Platform)
		return
	}
	id, status, err := a.saveLogin(ctx, p, got.Credential)
	if err != nil {
		switch {
		case errors.Is(err, errOtherAccount):
			a.oauthFail(w, http.StatusConflict, "账号 "+p.Account+" 保存失败："+err.Error(), "platform", p.Platform)
		case isStoreError(err):
			a.storeError(w, "保存账号 "+p.Account, err)
		default:
			a.oauthFail(w, http.StatusBadRequest, "保存账号 "+p.Account+" 失败："+err.Error(), "platform", p.Platform)
		}
		return
	}
	a.savePlan(ctx, id, got.Plan)
	a.d.Log.Info("网页登录加号", "account", id, "platform", p.Platform, "status", status)
	writeJSON(w, status, oauthFinished{Account: id, Email: got.Credential.Email, Plan: got.Plan})
}

// savePlan 记下登录时认出的订阅套餐（平台选项 plans 的显示名；空时不记）。写不进不算登录失败：“查询额度”时还会再认。
func (a *Admin) savePlan(ctx context.Context, id, plan string) {
	if plan == "" {
		return
	}
	if err := a.d.Store.SavePlans(ctx, []store.Plan{{Account: id, Name: plan, SeenAt: a.d.Now()}}); err != nil {
		a.d.Log.Warn("记登录时认出的套餐", "account", id, "err", err)
	}
}

// errOtherAccount 是重新登录登进去的是别的号。
var errOtherAccount = errors.New("登录的不是原账号，未修改")

// saveLogin 存换到的凭据，返回号的编号和回复的状态码（新号 201，更新已有的号 200）。
func (a *Admin) saveLogin(ctx context.Context, p *store.OAuthLogin, c store.Credential) (string, int, error) {
	if p.Relogin {
		cur, err := a.d.Store.Credential(ctx, p.Account)
		if err != nil {
			return "", 0, err
		}
		if conflict(cur, c) {
			return "", 0, errOtherAccount
		}
		return p.Account, http.StatusOK, a.d.Relogin(ctx, p.Account, c)
	}
	var settings accountSettingsBody
	if p.Settings != "" {
		if err := json.Unmarshal([]byte(p.Settings), &settings); err != nil {
			return "", 0, errors.New("登录设置解析失败：" + err.Error())
		}
	}
	return a.saveCredential(ctx, p.Platform, p.Account, account.AuthOAuth, settings, c)
}

// identity 是用来认号的几项：邮箱（不分大小写）、上游的账号编号、组织。
func identity(c store.Credential) [3]string {
	return [3]string{strings.ToLower(strings.TrimSpace(c.Email)), c.AccountID, c.OrganizationUUID}
}

// conflict 报告重新登录登进去的是不是别的号：原号知道的每一项（邮箱、账号编号、组织），新凭据都要知道而且一样；
// 新凭据缺了原号知道的项也算别的号（照 CPA 的 recovery target 检查：target 有 Email/AccountID/OrganizationID 时，
// 新凭据缺这个字段一律拒绝，免得邮箱取不到时静默覆盖成别的号）。
func conflict(cur, next store.Credential) bool {
	x, y := identity(cur), identity(next)
	for i := range x {
		if x[i] != "" && x[i] != y[i] {
			return true
		}
	}
	return false
}

// sameAccount 报告两份凭据是不是同一个号：邮箱都知道而且相同，别的项不冲突（两边都知道时不一样才算）。
// 例：同一个邮箱在两个 Claude 组织里是两个号（组织不同）；Codex 同一个邮箱的个人号和 team 号是两个号（账号编号不同）。
func sameAccount(a, b store.Credential) bool {
	x, y := identity(a), identity(b)
	if x[0] == "" || x[0] != y[0] {
		return false
	}
	for i := range x {
		if x[i] != "" && y[i] != "" && x[i] != y[i] {
			return false
		}
	}
	return true
}

// parseCallback 读回调地址的查询串：整段地址、只有查询串都认；没有 = 的整段当作 code（例 Claude 回调页给的 code#state）。
// 服务端自己按 plan-web-v2 5.5 校验：最长 4 KB、同一个参数出现两次回 400；只取 code/state/error/error_description
// （别的参数如 scope、iss 忽略）。整段地址的 #fragment 不用；只有 query 里 code 没有 state 时，fragment 当作 Claude 的
// code#state 那一半。
func parseCallback(s string) (url.Values, error) {
	const maxLen = 4096
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("请粘贴回调 URL")
	}
	if len(s) > maxLen {
		return nil, errors.New("回调 URL 太长（最多 4 KB）")
	}
	if i := strings.Index(s, "?"); i >= 0 {
		s = s[i+1:]
	} else if !strings.Contains(s, "=") {
		return url.Values{"code": {s}}, nil
	}
	fragment := ""
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s, fragment = s[:i], s[i+1:]
	}
	q, err := url.ParseQuery(s)
	if err != nil {
		return nil, errors.New("回调 URL 格式错误")
	}
	for k, vs := range q {
		if len(vs) > 1 {
			return nil, errors.New("回调 URL 的参数 " + k + " 出现了两次")
		}
	}
	if q.Get("state") == "" && q.Get("code") != "" && fragment != "" && !strings.Contains(fragment, "=") {
		q.Set("state", fragment)
	}
	return q, nil
}
