package cred

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 凭据 JSON 的读法（rosetta account add --credentials 的文件、管理网页导入、调试宿主 sdk/devhost 的凭据文件共用；
// v4-devkit 从 rosetta/store 搬来）。

// credentialJSON 是凭据 JSON 的格式（docs/host.md 第七节）。api key 号只写 api_key 一项。
type credentialJSON struct {
	APIKey       string    `json:"api_key"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	IDToken      string    `json:"id_token"`
	AccountID    string    `json:"account_id"`
	ExpiresAt    time.Time `json:"expires_at"`
	State        string    `json:"state"`
	ProjectID    string    `json:"project_id"` // Antigravity 号的项目编号，可以不写（第一次用时开通）
	Email        string    `json:"email"`
	// DeviceID 是官方客户端的设备编号，可以不写（第一次用时生成）。导入已有 Claude Code 号时写它 .claude.json 的 userID；
	// 账号编号写 account_id（.claude.json 的 oauthAccount.accountUuid）。
	DeviceID string `json:"device_id"`
	// QueryAccessKeyID、QuerySecretAccessKey 是可选额度查询凭据（阿里云 AK/SK），只能和 api_key 一起写。
	QueryAccessKeyID     string `json:"query_access_key_id"`
	QuerySecretAccessKey string `json:"query_secret_access_key"`
}

// Parse 读凭据 JSON（rosetta account add --credentials 的文件内容，或管理网页导入的内容），返回凭据和凭据类型。
// 两种写法：OAuth 令牌 {"access_token", "refresh_token", …}（oauth）；api key {"api_key": "sk-…"}（apikey）。
// api key 存进 Credential.AccessToken：它就是写进鉴权头的那个值，和 OAuth 令牌存在同一处。
// 错误说出坏在哪，不带 JSON 原文（它含令牌）。例子：“第 3 行不是合法的 JSON”、“缺 refresh_token”。
func Parse(b []byte) (Stored, Auth, error) {
	var f credentialJSON
	if err := json.Unmarshal(b, &f); err != nil {
		return Stored{}, "", jsonError(b, err)
	}
	if f.APIKey != "" {
		if f.AccessToken != "" || f.RefreshToken != "" || f.IDToken != "" || f.AccountID != "" || !f.ExpiresAt.IsZero() ||
			f.State != "" || f.ProjectID != "" || f.Email != "" || f.DeviceID != "" {
			return Stored{}, "", errors.New("写了 api_key 就不能再写别的字段：api key 号只写 api_key，以及可选的查询凭据")
		}
		if (f.QueryAccessKeyID == "") != (f.QuerySecretAccessKey == "") {
			return Stored{}, "", errors.New("查询 AccessKey ID 和查询密钥要一起写")
		}
		if strings.ContainsAny(f.APIKey, "\r\n") {
			return Stored{}, "", errors.New("api_key 里不能有换行")
		}
		if strings.ContainsAny(f.QueryAccessKeyID, "\r\n") || strings.ContainsAny(f.QuerySecretAccessKey, "\r\n") {
			return Stored{}, "", errors.New("查询凭据里不能有换行")
		}
		return Stored{AccessToken: f.APIKey, State: StateOK, QueryAccessKeyID: f.QueryAccessKeyID, QuerySecretAccessKey: f.QuerySecretAccessKey}, AuthAPIKey, nil
	}
	if f.QueryAccessKeyID != "" || f.QuerySecretAccessKey != "" {
		return Stored{}, "", errors.New("查询凭据只能和 api_key 一起写")
	}
	var missing []string
	if f.AccessToken == "" {
		missing = append(missing, "access_token")
	}
	if f.RefreshToken == "" {
		missing = append(missing, "refresh_token")
	}
	if len(missing) > 0 {
		return Stored{}, "", fmt.Errorf("缺 %s（api key 号写 {\"api_key\": \"…\"}）", strings.Join(missing, "、"))
	}
	switch f.State {
	case "", StateOK, StateRelogin, StateNeedsHuman:
	default:
		return Stored{}, "", fmt.Errorf("state 要写 ok、relogin 或 needs_human，不能写 %q", f.State)
	}
	return Stored{AccessToken: f.AccessToken, RefreshToken: f.RefreshToken, IDToken: f.IDToken,
			AccountID: f.AccountID, ExpiresAt: f.ExpiresAt, State: f.State, ProjectID: f.ProjectID, Email: f.Email, DeviceID: f.DeviceID},
		AuthOAuth, nil
}

// jsonError 说出 JSON 坏在第几行、哪个字段类型不对。不带 json 包的原文：它可能引用内容。
func jsonError(b []byte, err error) error {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	var pe *time.ParseError
	switch {
	case errors.As(err, &se):
		line := 1 + bytes.Count(b[:min(int(se.Offset), len(b))], []byte("\n"))
		return fmt.Errorf("第 %d 行不是合法的 JSON（例如少了逗号、引号或括号）", line)
	case errors.As(err, &te) && te.Field != "":
		return fmt.Errorf("%s 类型不对，要写成字符串", te.Field)
	case errors.As(err, &pe):
		return errors.New("expires_at 要写成 RFC 3339 时刻，例如 2026-11-21T10:00:00Z")
	}
	return errors.New("不是合法的 JSON 对象")
}
