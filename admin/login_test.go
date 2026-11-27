package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"rosetta/store"
)

// 登录：cookie 的属性；名字不存在、不是管理员、密码不对回同一句话；登出以后会话没了。
func TestLogin(t *testing.T) {
	e := newBareEnv(t, nil, true)
	res, _, session := e.tryLogin("boss", adminPassword)
	if res.StatusCode != http.StatusNoContent || session == "" {
		t.Fatalf("登录：%d", res.StatusCode)
	}
	checkCookie(t, res.Cookies()[0])
	if code, b := e.do(http.MethodGet, "/admin/api/whoami", session, ""); code != http.StatusOK || b != `{"name":"boss","admin":true}`+"\n" {
		t.Fatalf("whoami：%d %q", code, b)
	}
	var bodies []string
	for _, who := range [][2]string{{"boss", "wrong password!"}, {"nobody", adminPassword}, {"tester", adminPassword}} {
		res, b, s := e.tryLogin(who[0], who[1])
		if res.StatusCode != http.StatusUnauthorized || s != "" {
			t.Fatalf("%s：%d %s", who[0], res.StatusCode, b)
		}
		bodies = append(bodies, b)
	}
	if bodies[0] != bodies[1] || bodies[1] != bodies[2] || !strings.Contains(bodies[0], "用户名或密码错误") {
		t.Fatalf("三种失败应回同一句话：%q", bodies)
	}
	if code, _ := e.do(http.MethodPost, "/admin/api/logout", session, ""); code != http.StatusNoContent {
		t.Fatalf("登出：%d", code)
	}
	if code, _ := e.do(http.MethodGet, "/admin/api/whoami", session, ""); code != http.StatusUnauthorized {
		t.Fatalf("登出以后：%d", code)
	}
}

// checkCookie：HttpOnly、SameSite=Strict、Path=/admin/、7 天；HTTP 时不加 Secure。
func checkCookie(t *testing.T, c *http.Cookie) {
	t.Helper()
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/admin/" || c.MaxAge != 7*24*3600 || c.Secure {
		t.Fatalf("cookie 的属性：%+v", c)
	}
}

// 经 HTTPS 反代（X-Forwarded-Proto: https）登录时 cookie 加 Secure。
func TestLoginSecureCookie(t *testing.T) {
	e := newBareEnv(t, nil, true)
	https, _ := e.send(http.MethodPost, "/admin/api/login", "", `{"name":"boss","password":"`+adminPassword+`"}`,
		map[string]string{"X-Forwarded-Proto": "https"})
	if cs := https.Cookies(); len(cs) != 1 || !cs[0].Secure {
		t.Fatalf("经 HTTPS 反代时 cookie 要加 Secure：%+v", cs)
	}
}

// 连续错 5 次锁 15 分钟，锁着时密码对也登不上；到期以后能登；登录成功清零错误次数。
func TestLoginLock(t *testing.T) {
	e := newBareEnv(t, nil, true)
	for range 4 {
		e.tryLogin("boss", "wrong password!")
	}
	e.login("boss", adminPassword) // 第 5 次之前登对了，清零
	for range 5 {
		e.tryLogin("boss", "wrong password!")
	}
	res, b, _ := e.tryLogin("boss", adminPassword)
	if res.StatusCode != http.StatusTooManyRequests || !strings.Contains(b, "11-20 10:45:00 后重试") {
		t.Fatalf("锁着时：%d %s", res.StatusCode, b)
	}
	e.clock.add(15 * time.Minute)
	e.login("boss", adminPassword)
}

// 会话固定 7 天，不续期；改密码踢掉会话；停用、去掉管理员标记踢掉会话。
func TestSessionEnds(t *testing.T) {
	e := newEnv(t, nil)
	e.clock.add(7*24*time.Hour - time.Second)
	if code, _ := e.do(http.MethodGet, "/admin/api/whoami", e.admin, ""); code != http.StatusOK {
		t.Fatalf("7 天之内：%d", code)
	}
	e.clock.add(time.Second)
	if code, b := e.do(http.MethodGet, "/admin/api/whoami", e.admin, ""); code != http.StatusUnauthorized || !strings.Contains(b, "过期") {
		t.Fatalf("7 天到了：%d %s", code, b)
	}
	e.admin = e.login("boss", adminPassword)
	other := e.login("boss", adminPassword)
	if code, b := e.do(http.MethodPut, "/admin/api/users/boss/password", e.admin, `{"password":"brand new password"}`); code != http.StatusNoContent {
		t.Fatalf("改密码：%d %s", code, b)
	}
	for _, s := range []string{e.admin, other} {
		if code, _ := e.do(http.MethodGet, "/admin/api/whoami", s, ""); code != http.StatusUnauthorized {
			t.Fatalf("改密码以后会话应全失效：%d", code)
		}
	}
	e.admin = e.login("boss", "brand new password")
	must(t, store.CreateUser(context.Background(), e.st, "amy", true, "", "amy password 123"))
	for _, patch := range []string{`{"enabled":false}`, `{"admin":false}`} {
		amy := e.login("amy", "amy password 123")
		if code, b := e.do(http.MethodPatch, "/admin/api/users/amy", e.admin, patch); code != http.StatusNoContent {
			t.Fatalf("%s：%d %s", patch, code, b)
		}
		if code, _ := e.do(http.MethodGet, "/admin/api/whoami", amy, ""); code != http.StatusUnauthorized {
			t.Fatalf("%s 以后 amy 的会话应失效：%d", patch, code)
		}
		if res, _, _ := e.tryLogin("amy", "amy password 123"); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s 以后 amy 不能登录：%d", patch, res.StatusCode)
		}
		pw := "" // 只有不是管理员了，设回管理员才要给密码
		if u, _ := e.st.User(context.Background(), "amy"); !u.Admin {
			pw = "amy password 123"
		}
		must(t, store.UpdateUser(context.Background(), e.st, "amy", store.UserChange{Admin: new(true), Enabled: new(true)}, pw))
	}
}

// 写请求带了别的站点的 Origin 回 403；同一个站点的、没带 Origin 的放过。登录也查。
func TestOrigin(t *testing.T) {
	e := newEnv(t, nil)
	evil := map[string]string{"Origin": "https://evil.example"}
	if res, _ := e.send(http.MethodPost, "/admin/api/keys", e.admin, `{"name":"x","user":"boss"}`, evil); res.StatusCode != http.StatusForbidden {
		t.Fatalf("跨站写：%d", res.StatusCode)
	}
	if res, _ := e.send(http.MethodPost, "/admin/api/login", "", `{"name":"boss","password":"`+adminPassword+`"}`, evil); res.StatusCode != http.StatusForbidden {
		t.Fatalf("跨站登录：%d", res.StatusCode)
	}
	same := map[string]string{"Origin": e.srv.URL}
	if res, b := e.send(http.MethodPost, "/admin/api/keys", e.admin, `{"name":"x","user":"boss"}`, same); res.StatusCode != http.StatusCreated {
		t.Fatalf("同站写：%d %s", res.StatusCode, b)
	}
	if res, _ := e.send(http.MethodGet, "/admin/api/keys", e.admin, "", evil); res.StatusCode != http.StatusOK {
		t.Fatalf("读请求不查 Origin：%d", res.StatusCode)
	}
}

// setup：库里没有管理员时回 has_admin false（不用登录），有了回 true。
func TestSetup(t *testing.T) {
	for _, withAdmin := range []bool{false, true} {
		e := newBareEnv(t, nil, withAdmin)
		code, b := e.do(http.MethodGet, "/admin/api/setup", "", "")
		var s struct {
			HasAdmin bool `json:"has_admin"`
		}
		if code != http.StatusOK || json.Unmarshal([]byte(b), &s) != nil || s.HasAdmin != withAdmin {
			t.Fatalf("有管理员 %v：%d %s", withAdmin, code, b)
		}
	}
}

type userList struct {
	Users []struct {
		Name           string
		Admin, Enabled bool
		Note           string
		Keys, Sessions int
		LockedUntil    *string `json:"locked_until"`
	}
}

// 用户：列表有 key 数和会话数；新建（管理员要密码）；停用以后他的 key 回 401；删用户连 key 一起删。
func TestUsers(t *testing.T) {
	e := newEnv(t, nil)
	var l userList
	raw := e.get("/admin/api/users", &l)
	if len(l.Users) != 2 || l.Users[0].Name != "boss" || !l.Users[0].Admin || l.Users[0].Sessions != 1 ||
		l.Users[1].Name != "tester" || l.Users[1].Keys != 1 || strings.Contains(raw, "$2a$") {
		t.Fatalf("用户列表：%s", raw)
	}
	for _, c := range []struct { // 按顺序：先建 bob，再建一次才是 409
		body string
		want int
	}{
		{`{"name":"bob","note":"新人"}`, 201},
		{`{"name":"bob"}`, 409},
		{`{"name":"amy","admin":true}`, 400},
		{`{"name":"amy","admin":true,"password":""}`, 400},
		{`{"name":"amy","password":"long enough password"}`, 400},
		{`{"name":"a b"}`, 400},
	} {
		if code, b := e.do(http.MethodPost, "/admin/api/users", e.admin, c.body); code != c.want {
			t.Errorf("%s：%d %s，要 %d", c.body, code, b, c.want)
		}
	}
	checkDisable(t, e)
	checkPromote(t, e)
	if code, b := e.do(http.MethodDelete, "/admin/api/users/tester", e.admin, ""); code != http.StatusNoContent {
		t.Fatalf("删用户：%d %s", code, b)
	}
	if ks, _ := e.st.Keys(context.Background()); len(ks) != 0 {
		t.Fatalf("删用户应连 key 一起删：%+v", ks)
	}
	if code, _ := e.do(http.MethodDelete, "/admin/api/users/tester", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("再删一次：%d", code)
	}
}

// checkDisable 停用 tester：他的 key 发模型请求回 401，说出是哪个用户。
func checkDisable(t *testing.T, e *env) {
	t.Helper()
	if code, b := e.do(http.MethodPatch, "/admin/api/users/tester", e.admin, `{"enabled":false}`); code != http.StatusNoContent {
		t.Fatalf("停用：%d %s", code, b)
	}
	res, b := e.send(http.MethodPost, "/v1/messages", "", `{"model":"gpt-6.1-sol","max_tokens":10,"messages":[]}`,
		map[string]string{"X-Api-Key": clientKey})
	if res.StatusCode != http.StatusUnauthorized || !strings.Contains(b, "用户 tester 已停用") {
		t.Fatalf("停用用户的 key：%d %s", res.StatusCode, b)
	}
}

// checkPromote 把 bob 设成管理员：不给密码不行，给了能登录；普通用户 tester 不能改密码。
func checkPromote(t *testing.T, e *env) {
	t.Helper()
	if code, b := e.do(http.MethodPatch, "/admin/api/users/bob", e.admin, `{"admin":true}`); code != http.StatusBadRequest || !strings.Contains(b, "密码") {
		t.Fatalf("设成管理员不给密码：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPatch, "/admin/api/users/bob", e.admin, `{"admin":true,"password":"bob password 123"}`); code != http.StatusNoContent {
		t.Fatalf("设成管理员：%d %s", code, b)
	}
	e.login("bob", "bob password 123")
	if code, b := e.do(http.MethodPut, "/admin/api/users/tester/password", e.admin, `{"password":"long enough password"}`); code != http.StatusBadRequest || !strings.Contains(b, "不是管理员") {
		t.Fatalf("普通用户改密码：%d %s", code, b)
	}
}

// 去掉管理员标记时清掉密码：以后再设成管理员要重新给密码。
func TestDemoteClearsPassword(t *testing.T) {
	e := newEnv(t, nil)
	must(t, store.CreateUser(context.Background(), e.st, "amy", true, "", "amy password 123"))
	if code, b := e.do(http.MethodPatch, "/admin/api/users/amy", e.admin, `{"admin":false}`); code != http.StatusNoContent {
		t.Fatalf("去掉管理员：%d %s", code, b)
	}
	if u, _ := e.st.User(context.Background(), "amy"); u.PasswordHash != "" {
		t.Fatal("去掉管理员应清掉密码")
	}
	if code, _ := e.do(http.MethodPatch, "/admin/api/users/amy", e.admin, `{"admin":true}`); code != http.StatusBadRequest {
		t.Fatalf("再设成管理员要给密码：%d", code)
	}
}

// 名字不存在时也比一次假哈希：用时和密码不对时差不多（各 5 次取最短，不到 3 倍）。
func TestLoginTimingSimilar(t *testing.T) {
	old := store.PasswordCost
	store.PasswordCost = 8 // 比 MinCost 慢一点，用时才量得出来
	t.Cleanup(func() { store.PasswordCost = old })
	e := newBareEnv(t, nil, false)
	must(t, store.CreateUser(context.Background(), e.st, "boss", true, "", adminPassword))
	e.tryLogin("nobody", "x") // 让假哈希先算好
	shortest := func(name string) time.Duration {
		best := time.Hour
		for range 5 {
			t0 := time.Now()
			e.tryLogin(name, "wrong password!")
			best = min(best, time.Since(t0))
		}
		return best
	}
	known, unknown := shortest("boss"), shortest("nobody")
	if unknown*3 < known || known*3 < unknown {
		t.Fatalf("用时差太多：名字存在 %v，不存在 %v", known, unknown)
	}
}
