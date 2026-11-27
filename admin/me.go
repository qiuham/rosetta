package admin

import (
	"net/http"

	"golang.org/x/crypto/bcrypt"

	"rosetta/store"
)

// changeMyPasswordBody 是 PUT /admin/api/me/password 的正文：旧密码和新密码。
type changeMyPasswordBody struct {
	OldPassword string `json:"old_password"`
	Password    string `json:"password"`
}

// changeMyPassword 是登录的人改自己的密码：先验旧密码，再存新密码，然后踢掉他的全部会话（含这一个）、清 cookie，
// 网页回登录页重新登录。照 sub2api 的 UserService.ChangePassword（internal/service/user_service.go:1019-1046：
// 验旧密码，改完让全部令牌失效）。
// 旧密码不对回 403，并和登录一样记一次失败：连续错 5 次锁 15 分钟，锁着时回 429。这样偷到会话的人也不能拿它猜密码。
// 新密码不合格（空的，或超过 72 个字节）回 400。
func (a *Admin) changeMyPassword(w http.ResponseWriter, r *http.Request) {
	var b changeMyPasswordBody
	if !readBody(w, r, &b, `{"old_password", "password"}`) {
		return
	}
	ctx, now, name := r.Context(), a.d.Now(), currentUser(r)
	u, err := a.d.Store.User(ctx, name)
	if err != nil {
		a.storeError(w, "读取用户", err)
		return
	}
	if u.LockedUntil.After(now) {
		writeError(w, http.StatusTooManyRequests, "密码连续错误 5 次，请于 "+u.LockedUntil.In(beijing).Format("01-02 15:04:05")+" 后重试")
		return
	}
	if u.PasswordHash == "" || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(b.OldPassword)) != nil {
		if _, err := a.d.Store.LoginFailed(ctx, name, now, MaxFailed, LockFor); err != nil {
			a.d.Log.Warn("记密码错误出错", "user", name, "err", err)
		}
		writeError(w, http.StatusForbidden, "当前密码错误")
		return
	}
	hash, err := store.HashPassword(b.Password)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.d.Store.SetPassword(ctx, name, hash, now); err != nil { // SetPassword 删掉他的全部会话
		a.storeError(w, "修改密码", err)
		return
	}
	setCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}
