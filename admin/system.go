package admin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"rosetta/buildinfo"
	"rosetta/selfupdate"
)

// 版本号和更新（照 sub2api 的 /admin/system/...，system_handler.go）：
//
//	GET  /admin/api/system/version            版本号和装法（登录的人都能看；侧栏 logo 旁显示）
//	GET  /admin/api/system/check-updates      查最新版本（?force=true 不用记的结果；记 20 分钟）
//	POST /admin/api/system/update             换成最新版本（只有 GitHub Release 的程序包能换），换完要重启
//	GET  /admin/api/system/rollback-versions  能退回的版本（比现在旧的最近 3 个）
//	POST /admin/api/system/rollback           退回到 {"version":"v0.1.4"}，换完要重启
//	POST /admin/api/system/restart            重启：主进程用程序文件起新工作进程，旧的交班（core/master），不断连接
//
// 除了 version 都只给管理员。Deps.Updater 为 nil 时这几个接口（除了 version）回 404。

// systemUpdateTimeout 是更新、退回最多做多久（同 sub2api 的 15 分钟）。浏览器断开也接着做完。
const systemUpdateTimeout = 15 * time.Minute

// versionBody 是 GET /admin/api/system/version 的正文。例：{"version":"v0.1.5","install":"release"}。
type versionBody struct {
	Version string `json:"version"`
	// Install 是装法：release（GitHub Release 的程序包，能一键更新）、docker（镜像，用 docker compose pull）、
	// source（源码编的，用 git pull）。
	Install string `json:"install"`
}

// updatesBody 是 GET /admin/api/system/check-updates 的正文：selfupdate.Info 加上装法。
type updatesBody struct {
	selfupdate.Info
	Install string `json:"install"`
}

// updateBody 是 POST update、rollback 的正文：换上的版本，要不要重启；已是最新时 up_to_date 为真。
type updateBody struct {
	Version     string `json:"version"`
	NeedRestart bool   `json:"need_restart"`
	UpToDate    bool   `json:"up_to_date,omitempty"`
}

func (a *Admin) systemRoutes(api func(string, http.HandlerFunc)) {
	api("GET /admin/api/system/version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, versionBody{Version: buildinfo.Version(), Install: a.install()})
	})
	api("GET /admin/api/system/check-updates", a.system(func(w http.ResponseWriter, r *http.Request, u *selfupdate.Updater) {
		writeJSON(w, http.StatusOK, updatesBody{Info: u.Check(r.Context(), r.URL.Query().Get("force") == "true"), Install: a.install()})
	}))
	api("GET /admin/api/system/rollback-versions", a.system(func(w http.ResponseWriter, r *http.Request, u *selfupdate.Updater) {
		rs, err := u.Rollbacks(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Versions []selfupdate.Release `json:"versions"`
		}{append([]selfupdate.Release{}, rs...)})
	}))
	api("POST /admin/api/system/update", a.system(func(w http.ResponseWriter, r *http.Request, u *selfupdate.Updater) {
		if !a.releaseOnly(w) {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), systemUpdateTimeout)
		defer cancel()
		v, err := u.Update(ctx)
		switch {
		case errors.Is(err, selfupdate.ErrUpToDate):
			writeJSON(w, http.StatusOK, updateBody{Version: buildinfo.Version(), UpToDate: true})
		case err != nil:
			a.updateError(w, "更新", err)
		default:
			a.d.Log.Info("网页上更新了程序，重启后生效", "from", buildinfo.Version(), "to", v, "by", currentUser(r))
			writeJSON(w, http.StatusOK, updateBody{Version: v, NeedRestart: true})
		}
	}))
	api("POST /admin/api/system/rollback", a.system(func(w http.ResponseWriter, r *http.Request, u *selfupdate.Updater) {
		var b struct {
			Version string `json:"version"`
		}
		if !readBody(w, r, &b, `{"version"}`) || !a.releaseOnly(w) {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), systemUpdateTimeout)
		defer cancel()
		if err := u.Rollback(ctx, b.Version); err != nil {
			a.updateError(w, "回退", err)
			return
		}
		a.d.Log.Info("网页上回退了程序，重启后生效", "from", buildinfo.Version(), "to", b.Version, "by", currentUser(r))
		writeJSON(w, http.StatusOK, updateBody{Version: b.Version, NeedRestart: true})
	}))
	api("POST /admin/api/system/restart", a.system(func(w http.ResponseWriter, r *http.Request, _ *selfupdate.Updater) {
		if a.d.Restart == nil {
			writeError(w, http.StatusNotFound, "不支持在网页上重启")
			return
		}
		if err := a.d.Restart(); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		a.d.Log.Info("网页上要求重启：主进程换工作进程", "by", currentUser(r))
		w.WriteHeader(http.StatusAccepted)
	}))
}

// system 包一层：只给管理员；没有 Updater 时回 404。
func (a *Admin) system(h func(http.ResponseWriter, *http.Request, *selfupdate.Updater)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.adminOnly(w, r) {
			return
		}
		if a.d.Updater == nil {
			writeError(w, http.StatusNotFound, "不支持检查更新")
			return
		}
		h(w, r, a.d.Updater)
	}
}

func (a *Admin) install() string {
	if a.d.Install != "" {
		return a.d.Install
	}
	return buildinfo.Install()
}

// releaseOnly 只让 GitHub Release 的程序包在网页上换程序；镜像、源码编的回 400，说怎么更新。
func (a *Admin) releaseOnly(w http.ResponseWriter) bool {
	switch a.install() {
	case buildinfo.InstallRelease:
		return true
	case buildinfo.InstallDocker:
		writeError(w, http.StatusBadRequest, "Docker 部署请在服务器上运行 docker compose pull && docker compose up -d")
	default:
		writeError(w, http.StatusBadRequest, "源码构建请使用 git pull 更新")
	}
	return false
}

func (a *Admin) updateError(w http.ResponseWriter, what string, err error) {
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, selfupdate.ErrBusy):
		status = http.StatusConflict
	case errors.Is(err, selfupdate.ErrNotAllowed):
		status = http.StatusBadRequest
	}
	a.d.Log.Error("网页上"+what+"程序没成", "err", err)
	writeError(w, status, what+"失败："+err.Error())
}
