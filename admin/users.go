package admin

import (
	"net/http"

	"rosetta/store"
)

// userItem 是 GET /admin/api/users 的一项。不含密码哈希。
type userItem struct {
	Name        string  `json:"name"`
	Admin       bool    `json:"admin"`
	Enabled     bool    `json:"enabled"`
	Note        string  `json:"note"`
	Keys        int     `json:"keys"`         // 他有几个 key
	Sessions    int     `json:"sessions"`     // 没过期的网页会话数
	LockedUntil *string `json:"locked_until"` // 输错密码锁到何时；没锁是 null
	PasswordAt  *string `json:"password_at"`
	CreatedAt   *string `json:"created_at"`
}

func (a *Admin) users(w http.ResponseWriter, r *http.Request) {
	ctx, now := r.Context(), a.d.Now()
	us, err := a.d.Store.Users(ctx)
	if err != nil {
		a.storeError(w, "读取用户", err)
		return
	}
	ks, err := a.d.Store.Keys(ctx)
	if err != nil {
		a.storeError(w, "读取 API 密钥", err)
		return
	}
	sessions, err := a.d.Store.ActiveSessions(ctx, now)
	if err != nil {
		a.storeError(w, "读取会话", err)
		return
	}
	keys := map[string]int{}
	for _, k := range ks {
		keys[k.User]++
	}
	out := []userItem{}
	for _, u := range us {
		it := userItem{Name: u.Name, Admin: u.Admin, Enabled: u.Enabled, Note: u.Note, Keys: keys[u.Name], Sessions: sessions[u.Name],
			PasswordAt: stamp(u.PasswordAt), CreatedAt: stamp(u.CreatedAt)}
		if u.LockedUntil.After(now) {
			it.LockedUntil = stamp(u.LockedUntil)
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, map[string][]userItem{"users": out})
}

// addUserBody 是 POST /admin/api/users 的正文。admin 为真时 password 必填。
type addUserBody struct {
	Name     string `json:"name"`
	Admin    bool   `json:"admin"`
	Note     string `json:"note"`
	Password string `json:"password"`
}

// addUser 新建用户（同 rosetta user add）。成功回 201。
func (a *Admin) addUser(w http.ResponseWriter, r *http.Request) {
	var b addUserBody
	if !readBody(w, r, &b, `{"name", "admin", "note", "password"}`) {
		return
	}
	if err := store.CreateUser(r.Context(), a.d.Store, b.Name, b.Admin, b.Note, b.Password); err != nil {
		a.userError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"name": b.Name})
}

// updateUserBody 是 PATCH /admin/api/users/{name} 的正文：只改写了的字段。
// 设成管理员时，他以前没有密码就要给 password。
type updateUserBody struct {
	Admin    *bool   `json:"admin"`
	Enabled  *bool   `json:"enabled"`
	Note     *string `json:"note"`
	Password string  `json:"password"`
}

// updateUser 改用户（同 rosetta user set）。去掉管理员标记或停用时，他的网页会话都退出。
func (a *Admin) updateUser(w http.ResponseWriter, r *http.Request) {
	var b updateUserBody
	if !readBody(w, r, &b, `{"admin", "enabled", "note", "password"}`) {
		return
	}
	ch := store.UserChange{Admin: b.Admin, Enabled: b.Enabled, Note: b.Note}
	if err := store.UpdateUser(r.Context(), a.d.Store, r.PathValue("name"), ch, b.Password); err != nil {
		a.userError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// passwordBody 是 PUT /admin/api/users/{name}/password 的正文。
type passwordBody struct {
	Password string `json:"password"`
}

// changePassword 改管理员的密码（同 rosetta user passwd）：清锁，踢掉他的全部会话。改的是自己时，自己也要重新登录。
func (a *Admin) changePassword(w http.ResponseWriter, r *http.Request) {
	var b passwordBody
	if !readBody(w, r, &b, `{"password"}`) {
		return
	}
	if err := store.ChangePassword(r.Context(), a.d.Store, r.PathValue("name"), b.Password); err != nil {
		a.userError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteUser 删用户（同 rosetta user del），连同他的 key 和会话。删的是自己时，自己马上退出。
func (a *Admin) deleteUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := a.d.Store.DeleteUser(r.Context(), name); err != nil {
		a.storeError(w, "删除用户", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
