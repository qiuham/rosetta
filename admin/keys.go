package admin

import (
	"encoding/json"
	"net/http"

	"rosetta/store"
)

// keyItem 是 GET /admin/api/keys 的一项。不含 sha256。
type keyItem struct {
	Name      string  `json:"name"`
	User      string  `json:"user"` // 主人；unassigned 是迁移时还没分配的
	CreatedAt *string `json:"created_at"`
}

func (a *Admin) keys(w http.ResponseWriter, r *http.Request) {
	ks, err := a.d.Store.Keys(r.Context())
	if err != nil {
		a.storeError(w, "读取 API 密钥", err)
		return
	}
	out := []keyItem{}
	for _, k := range ks {
		out = append(out, keyItem{Name: k.Name, User: k.User, CreatedAt: stamp(k.CreatedAt)})
	}
	writeJSON(w, http.StatusOK, map[string][]keyItem{"keys": out})
}

// addKeyBody 是 POST /admin/api/keys 的正文。user 必填。
// Key 是自己输入的密钥原文（暂定名）：空着由服务端生成；写了要过 store.CheckCustomKey，和已有的一样时回 409。
type addKeyBody struct {
	Name string `json:"name"`
	User string `json:"user"`
	Key  string `json:"key"`
}

// newKeyBody 是新建 key 的回复。Key 是明文，只在这一次回复里出现。
type newKeyBody struct {
	Name string `json:"name"`
	User string `json:"user"`
	Key  string `json:"key"`
}

// addKey 新建 key（同 rosetta key add），回 201 和明文（自己输入的也回，网页拿它填使用说明）。
func (a *Admin) addKey(w http.ResponseWriter, r *http.Request) {
	var b addKeyBody
	if !readBody(w, r, &b, `{"name", "user", "key"}`) {
		return
	}
	secret, err := store.CreateKey(r.Context(), a.d.Store, b.Name, b.User, b.Key)
	if err != nil {
		a.userError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, newKeyBody{Name: b.Name, User: b.User, Key: secret})
}

// updateKeyBody 是 PATCH /admin/api/keys/{name} 的正文：改归哪个用户。
type updateKeyBody struct {
	User string `json:"user"`
}

// updateKey 把 key 改归到另一个用户（同 rosetta key set --user）。
func (a *Admin) updateKey(w http.ResponseWriter, r *http.Request) {
	var b updateKeyBody
	if !readBody(w, r, &b, `{"user"}`) {
		return
	}
	if err := a.d.Store.SetKeyUser(r.Context(), r.PathValue("name"), b.User); err != nil {
		a.userError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteKey 删 key（同 rosetta key del）。
func (a *Admin) deleteKey(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := a.d.Store.DeleteKey(r.Context(), name); err != nil {
		a.storeError(w, "删除 API 密钥 "+name, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// readBody 读 JSON 正文到 v。读不了时回 400，说出要的样子 shape，返回 false。
func readBody(w http.ResponseWriter, r *http.Request, v any, shape string) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "正文要是 JSON："+shape)
		return false
	}
	return true
}

// userError 把共用函数（store.CreateKey、CreateUser 这些）的错误写成回复：
// 没有、已有照 storeError；别的是写法、长度这类说给人听的错，回 400。
func (a *Admin) userError(w http.ResponseWriter, err error) {
	if isStoreError(err) {
		a.storeError(w, "", err)
		return
	}
	writeError(w, http.StatusBadRequest, err.Error())
}
