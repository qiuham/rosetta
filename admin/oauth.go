package admin

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/store"
)

// 网页登录加号（POST /admin/api/oauth/start、finish）：
//  1. start：管理员选插件、填名字和号的设置（重新登录已有的号只给编号），这里生成 state 和 PKCE 的 verifier（存在内存里，10 分钟过期），
//     回授权地址；
//  2. 管理员在浏览器里登录上游，浏览器跳到打不开的 localhost 回调地址；
//  3. finish：管理员把回调地址贴回来，这里用 code 换令牌（执行器的 cred.Login.Redeem），存成号。
//
// 存法：
//   - 新号：和导入同一个函数（Deps.AddAccount，即 rosetta account add 的 app.AddAccount），回 201；
//   - 重新登录、或新登录的其实是已有的号：换掉那个号的令牌（Deps.Relogin），回 200。
//
// 同一个号重复登录怎么办照 CPA：CPA 按号的身份起文件名（邮箱加组织或账号编号的 hash，internal/auth/claude/filename.go
// 第 19 到 32 行、codex/filename.go 第 12 到 33 行、antigravity/filename.go 第 10 到 16 行），同一个身份写同一个文件，
// 等于更新凭据。这里编号由管理员起，所以按身份找：同一个插件里邮箱相同、账号编号和组织不冲突的 oauth 号就是同一个号
// （sameAccount），更新它的令牌，不新建。重新登录时登进去的是别的号（身份冲突）回 409，同 CPA 的 recovery target 检查
// （management/auth_files_provider_oauth.go 第 432 到 473 行）。
//
// 时长照前端约定 10 分钟（CPA 是 30 分钟，management/oauth_sessions.go 第 20 行，它要兼容设备码流程）。
// state、verifier 照 CPA：32 个随机字节、96 个随机字节，写成 base64url（claude/pkce.go 第 14 到 19、55 到 65 行）。

// loginTTL 是一次登录从 start 到 finish 的期限。
const loginTTL = 10 * time.Minute

// loginTimeout 是 finish 换令牌、取身份的上限（Google 取项目编号可能要 10 多秒）。
const loginTimeout = time.Minute

// pendingLogin 是一次还没完成的登录。
type pendingLogin struct {
	admin    string // 发起的管理员：别人不能完成
	plugin   string
	account  string
	settings accountSettingsBody // 新号的设置（备注、代理、地址、优先级……）；重新登录时不用
	relogin  bool                // 重新登录已有的号
	verifier string
	expires  time.Time
	login    cred.Login
	client   *http.Client // 这次登录自己的客户端（换令牌、取身份用）
}

// logins 是还没完成的登录，按 state。
type logins struct {
	mu sync.Mutex
	m  map[string]*pendingLogin
}

// add 记下一次登录，顺便清掉过期的。
func (l *logins) add(state string, p *pendingLogin, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]*pendingLogin{}
	}
	for s, x := range l.m {
		if !now.Before(x.expires) {
			delete(l.m, s)
		}
	}
	l.m[state] = p
}

// take 取出一次登录（只能取一次）。没有或过期返回 nil。
func (l *logins) take(state string, now time.Time) *pendingLogin {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := l.m[state]
	delete(l.m, state)
	if p == nil || !now.Before(p.expires) {
		return nil
	}
	return p
}

// put 把取出的登录放回去（不是发起的管理员来完成时，不让他把这次登录作废）。
func (l *logins) put(state string, p *pendingLogin) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.m[state] = p
}

// oauthStartBody 是 POST /admin/api/oauth/start 的正文：加新号写 plugin 和 account（还能写号的设置，同 POST /accounts）；
// 重新登录只写 account。proxy 是这次登录换令牌走的代理（新号也存成号的代理）；重新登录不写时用号的代理。
type oauthStartBody struct {
	Plugin  string `json:"plugin"`
	Account string `json:"account"`
	accountSettingsBody
}

type oauthStarted struct {
	URL       string  `json:"url"`
	State     string  `json:"state"`
	ExpiresAt *string `json:"expires_at"`
}

// oauthStart 开始一次登录，回授权地址。错误：400 编号写法、插件不支持网页登录、代理写错、号不是 oauth 号；404 重新登录的号没有；
// 409 加新号时编号已有。
func (a *Admin) oauthStart(w http.ResponseWriter, r *http.Request) {
	if a.d.Login == nil {
		writeError(w, http.StatusNotFound, "不支持浏览器授权")
		return
	}
	var b oauthStartBody
	if !readBody(w, r, &b, `{"plugin", "account", "proxy", …}`) {
		return
	}
	if b.Account == "" {
		writeError(w, http.StatusBadRequest, "请输入名称")
		return
	}
	if err := store.CheckName("名称", b.Account); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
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
	p := &pendingLogin{admin: currentUser(r), plugin: b.Plugin, account: b.Account, relogin: b.Plugin == "", settings: b.accountSettingsBody}
	if status, msg := p.check(have); status != 0 {
		writeError(w, status, msg)
		return
	}
	proxy := ""
	switch {
	case b.Proxy != nil:
		proxy = *b.Proxy
	case have != nil:
		proxy = have.Proxy
	}
	if p.login, p.client, err = a.d.Login(p.plugin, proxy); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	state, verifier := random(32), random(96)
	sum := sha256.Sum256([]byte(verifier))
	now := a.d.Now()
	p.verifier, p.expires = verifier, now.Add(loginTTL)
	a.logins.add(state, p, now)
	writeJSON(w, http.StatusOK, oauthStarted{URL: p.login.AuthURL(state, base64.RawURLEncoding.EncodeToString(sum[:])),
		State: state, ExpiresAt: stamp(p.expires)})
}

// check 对照库里已有的号 have（没有是 nil）查这次登录：重新登录要有这个号、是 oauth 号、迁移过（插件取号的）；
// 加新号时名字不能已有。不过时返回状态码和说给人听的原因。
func (p *pendingLogin) check(have *store.Account) (int, string) {
	switch {
	case p.relogin && have == nil:
		return http.StatusNotFound, "账号 " + p.account + " 不存在"
	case p.relogin && have.Auth == account.AuthAPIKey:
		return http.StatusBadRequest, "账号 " + p.account + " 是 API Key 账号，不支持授权"
	case p.relogin && have.Plugin == "":
		return http.StatusBadRequest, "账号 " + p.account + " 未迁移：请先运行 rosetta migrate <配置目录>"
	case p.relogin:
		p.plugin = have.Plugin
	case have != nil:
		return http.StatusConflict, "账号 " + p.account + " 已存在"
	}
	return 0, ""
}

// random 是 n 个随机字节写成的 base64url（不补 =）。
func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // Go 1.24 起 crypto/rand.Read 不返回错误
	return base64.RawURLEncoding.EncodeToString(b)
}

// oauthFinishBody 是 POST /admin/api/oauth/finish 的正文。callback 是浏览器地址栏里整段回调地址，也认只有查询串
// （code=…&state=…），或 Claude 回调页给的 code#state。
type oauthFinishBody struct {
	Callback string `json:"callback"`
}

type oauthFinished struct {
	Account string `json:"account"`
	Email   string `json:"email"`
	Plan    string `json:"plan"`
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
	q, err := parseCallback(b.Callback)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if e := q.Get("error"); e != "" {
		writeError(w, http.StatusBadRequest, "授权失败："+cmp.Or(q.Get("error_description"), e))
		return
	}
	code, state := q.Get("code"), q.Get("state")
	if c, s, ok := strings.Cut(code, "#"); ok && state == "" { // Claude 的回调页给 code#state
		code, state = c, s
	}
	if code == "" || state == "" {
		writeError(w, http.StatusBadRequest, "回调 URL 缺少 code 或 state")
		return
	}
	p := a.logins.take(state, a.d.Now())
	switch {
	case p == nil:
		writeError(w, http.StatusGone, "授权已过期或已完成，请重新开始")
		return
	case p.admin != currentUser(r):
		a.logins.put(state, p)
		writeError(w, http.StatusForbidden, "本次授权由 "+p.admin+" 发起，只能由其完成")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginTimeout)
	defer cancel()
	got, err := p.login.Redeem(ctx, p.client, code, p.verifier, state)
	if err != nil {
		status := http.StatusBadGateway
		if _, ok := errors.AsType[*cred.HTTPError](err); ok {
			status = http.StatusBadRequest
		}
		writeError(w, status, "授权失败："+err.Error())
		return
	}
	id, status, err := a.saveLogin(ctx, p, got.Credential)
	if err != nil {
		switch {
		case errors.Is(err, errOtherAccount):
			writeError(w, http.StatusConflict, "账号 "+p.account+" 保存失败："+err.Error())
		case isStoreError(err):
			a.storeError(w, "保存账号 "+p.account, err)
		default:
			writeError(w, http.StatusBadRequest, "保存账号 "+p.account+" 失败："+err.Error())
		}
		return
	}
	a.savePlan(ctx, id, got.Plan)
	a.d.Log.Info("网页登录加号", "account", id, "plugin", p.plugin, "status", status)
	writeJSON(w, status, oauthFinished{Account: id, Email: got.Credential.Email, Plan: got.Plan})
}

// savePlan 记下登录时认出的订阅套餐（插件选项 plans 的显示名；空时不记）。写不进不算登录失败：“查询额度”时还会再认。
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
func (a *Admin) saveLogin(ctx context.Context, p *pendingLogin, c store.Credential) (string, int, error) {
	if p.relogin {
		cur, err := a.d.Store.Credential(ctx, p.account)
		if err != nil {
			return "", 0, err
		}
		if conflict(cur, c) {
			return "", 0, errOtherAccount
		}
		return p.account, http.StatusOK, a.d.Relogin(ctx, p.account, c)
	}
	return a.saveCredential(ctx, p.plugin, p.account, account.AuthOAuth, p.settings, c)
}

// identity 是用来认号的几项：邮箱（不分大小写）、上游的账号编号、组织。
func identity(c store.Credential) [3]string {
	return [3]string{strings.ToLower(strings.TrimSpace(c.Email)), c.AccountID, c.OrganizationUUID}
}

// conflict 报告两份凭据是不是别的号：有一项两边都知道、而且不一样。
func conflict(a, b store.Credential) bool {
	x, y := identity(a), identity(b)
	for i := range x {
		if x[i] != "" && y[i] != "" && x[i] != y[i] {
			return true
		}
	}
	return false
}

// sameAccount 报告两份凭据是不是同一个号：邮箱都知道而且相同，别的项不冲突。
// 例：同一个邮箱在两个 Claude 组织里是两个号（组织不同）；Codex 同一个邮箱的个人号和 team 号是两个号（账号编号不同）。
func sameAccount(a, b store.Credential) bool {
	x, y := identity(a), identity(b)
	return x[0] != "" && x[0] == y[0] && !conflict(a, b)
}

// parseCallback 读回调地址的查询串：整段地址、只有查询串都认；没有 = 的整段当作 code（例 Claude 回调页给的 code#state）。
func parseCallback(s string) (url.Values, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("请粘贴回调 URL")
	}
	if i := strings.Index(s, "?"); i >= 0 {
		s = s[i+1:]
	} else if !strings.Contains(s, "=") {
		return url.Values{"code": {s}}, nil
	}
	q, err := url.ParseQuery(s)
	if err != nil {
		return nil, errors.New("回调 URL 格式错误")
	}
	return q, nil
}
