package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"rosetta/store"
)

// 管理员登录（docs/host.md 20.2）：
//   - POST /admin/api/login 用用户名和密码换一个会话，放在 cookie 里；库里只存令牌的 sha256。
//   - 会话固定 7 天，不续期。同一个用户名连续错 5 次锁 15 分钟。
//   - 名字不存在、不是管理员、已停用时，也拿密码和一个假哈希比一次，回同样的话，看不出名字有没有。

// 登录的规矩。
const (
	SessionCookie = "rosetta_session"
	SessionTTL    = 7 * 24 * time.Hour
	MaxFailed     = 5
	LockFor       = 15 * time.Minute
)

// userCtx 是请求上下文里放当前管理员名字的键。
type userCtx struct{}

// currentUser 是这个请求登录的管理员。
func currentUser(r *http.Request) string {
	name, _ := r.Context().Value(userCtx{}).(string)
	return name
}

// auth 只放有效会话过去：没有 cookie、会话不存在或已过期回 401。
func (a *Admin) auth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(SessionCookie)
		if err != nil || c.Value == "" {
			writeError(w, http.StatusUnauthorized, "未登录")
			return
		}
		sum := sha256.Sum256([]byte(c.Value))
		s, err := a.d.Store.Session(r.Context(), sum)
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusUnauthorized, "登录已失效，请重新登录")
			return
		case err != nil:
			a.storeError(w, "查询会话", err)
			return
		case !a.d.Now().Before(s.ExpiresAt):
			_ = a.d.Store.DeleteSession(r.Context(), sum)
			writeError(w, http.StatusUnauthorized, "登录已过期，请重新登录")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userCtx{}, s.User)))
	})
}

// sameOrigin 挡跨站的写请求：POST、PUT、PATCH、DELETE 带了 Origin 头时，它的主机要和请求的主机相同，否则回 403。
// 没带 Origin 的放过（命令行工具不带；浏览器的跨站写请求都会带）。
func (a *Admin) sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			u, err := url.Parse(o)
			if err != nil || !strings.EqualFold(u.Host, r.Host) {
				writeError(w, http.StatusForbidden, "不接受跨站请求")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// setupBody 是 GET /admin/api/setup 的正文。不用登录：登录页用它判断要不要提示先用命令建管理员。
type setupBody struct {
	HasAdmin bool `json:"has_admin"`
}

func (a *Admin) setup(w http.ResponseWriter, r *http.Request) {
	us, err := a.d.Store.Users(r.Context())
	if err != nil {
		a.storeError(w, "读取用户", err)
		return
	}
	b := setupBody{}
	for _, u := range us {
		b.HasAdmin = b.HasAdmin || (u.Admin && u.Enabled)
	}
	writeJSON(w, http.StatusOK, b)
}

// loginBody 是 POST /admin/api/login 的正文。
type loginBody struct {
	Name     string `json:"name"`
	Password string `json:"password"`
}

// errBadLogin 是名字不存在、不是管理员、已停用、密码不对时同一句话。
const errBadLogin = "用户名或密码错误"

// login 用用户名和密码登录。成功回 204 和 Set-Cookie。
func (a *Admin) login(w http.ResponseWriter, r *http.Request) {
	var b loginBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "正文要是 JSON：{\"name\", \"password\"}")
		return
	}
	ctx, now := r.Context(), a.d.Now()
	u, err := a.d.Store.User(ctx, b.Name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		a.storeError(w, "读取用户", err)
		return
	}
	canLogin := err == nil && u.Admin && u.Enabled && u.PasswordHash != ""
	if canLogin && u.LockedUntil.After(now) {
		writeError(w, http.StatusTooManyRequests, "密码连续错误 5 次，请于 "+u.LockedUntil.In(beijing).Format("01-02 15:04:05")+" 后重试")
		return
	}
	hash := dummyHash()
	if canLogin {
		hash = u.PasswordHash
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(b.Password)) != nil || !canLogin {
		if canLogin {
			if _, err := a.d.Store.LoginFailed(ctx, u.Name, now, MaxFailed, LockFor); err != nil {
				a.d.Log.Warn("记登录失败出错", "user", u.Name, "err", err)
			}
		}
		writeError(w, http.StatusUnauthorized, errBadLogin)
		return
	}
	token := make([]byte, 32)
	_, _ = rand.Read(token) // crypto/rand.Read 不会出错
	secret := base64.RawURLEncoding.EncodeToString(token)
	s := store.Session{SHA256: sha256.Sum256([]byte(secret)), User: u.Name, CreatedAt: now, ExpiresAt: now.Add(SessionTTL)}
	if err := a.d.Store.StartSession(ctx, s); err != nil {
		a.storeError(w, "保存会话", err)
		return
	}
	setCookie(w, r, secret, SessionTTL)
	w.WriteHeader(http.StatusNoContent)
}

// logout 删掉这个会话，回一个过期的 cookie。没登录也回 204。
func (a *Admin) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
		if err := a.d.Store.DeleteSession(r.Context(), sha256.Sum256([]byte(c.Value))); err != nil {
			a.storeError(w, "删除会话", err)
			return
		}
	}
	setCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// setCookie 写会话 cookie：HttpOnly、SameSite=Strict、Path=/admin/；请求是 HTTPS 时加 Secure。ttl 小于 0 时删掉 cookie。
// X-Forwarded-Proto 只决定加不加 Secure：信错了最多是登录不上，不会放过坏人。
func setCookie(w http.ResponseWriter, r *http.Request, value string, ttl time.Duration) {
	c := &http.Cookie{Name: SessionCookie, Value: value, Path: "/admin/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")}
	if ttl < 0 {
		c.MaxAge = -1
	} else {
		c.MaxAge = int(ttl / time.Second)
	}
	http.SetCookie(w, c)
}

// dummyHashes 是名字不能登录时拿来比的假哈希，按 cost 存：和真哈希同样的 cost，比一次的用时一样。用到时才算。
var dummyHashes sync.Map // cost → 哈希

func dummyHash() string {
	cost := store.PasswordCost
	if h, ok := dummyHashes.Load(cost); ok {
		return h.(string)
	}
	h, err := store.HashPassword(base64.RawURLEncoding.EncodeToString(make([]byte, 24)))
	if err != nil {
		panic(err) // 32 个字符的密码，HashPassword 不会出错
	}
	dummyHashes.Store(cost, h)
	return h
}

// whoamiBody 是 GET /admin/api/whoami 的正文：当前登录的用户和他是不是管理员（照库里的用户）。
// 现在只有管理员能登录；取消管理员或停用时他的会话全失效（login_test.go TestSessionEnds），所以 admin 总是 true。网页按它选导航。
type whoamiBody struct {
	Name  string `json:"name"`
	Admin bool   `json:"admin"`
}

func (a *Admin) whoami(w http.ResponseWriter, r *http.Request) {
	u, err := a.d.Store.User(r.Context(), currentUser(r))
	if err != nil {
		a.storeError(w, "读取用户", err)
		return
	}
	writeJSON(w, http.StatusOK, whoamiBody{Name: u.Name, Admin: u.Admin})
}
