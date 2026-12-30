package anthropic

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"

	conv "rosetta/conv/anthropic"
	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
)

// 订阅号装成官方 Claude Code 时号自己的身份（11-24 用户定）：metadata.user_id 里的 device_id、account_uuid 来自上游号本身，
// 不用客户端送来的（客户端登录的是它自己的号）。会话编号仍沿用客户端的。交给转换器：convert.Credential.Attrs 的
// conv.AttrDeviceID、conv.AttrAccountUUID（转换器在 Attempt.NodeAttrs 里看到）。账号层（cred.Account.Identity）的覆盖优先。
//
// account_uuid 照 CPA（internal/runtime/executor/claude_executor_auth.go 第 75–131 行 PrepareRequestAuth；11-24 用户定）：
//  1. 已有就用：刷新回复里的 account.uuid（oauth.go 记下）、导入时写的 account_id、账号层覆盖。
//  2. 没有：发请求前同步取一次 GET {base_url}/api/oauth/profile（CPA FetchOAuthProfile；头照官方样本
//     tui-official/two-turn/side/004-oauth_profile），成功就存账号编号，连同邮箱、组织编号和名字（CPA 同样存这四项）。
//  3. profile 回 403、或回来的 uuid 为空：用这个号的稳定种子派生一个固定的 UUID 存下（CPA StableClaudeCLIAccountUUID：
//     UUIDv5，命名空间 6ba7b812-9dad-11d1-80b4-00c04fd430c8，名字 "cpa-claude-code-cli-account|" + 种子；
//     种子 "auth-id|" + 账号编号，照 CPA ClaudeCLIAuthIdentitySeed）。
//  4. 别的失败（网络等）：这次取凭据失败（CPA 回错误；这里走设计稿 5.6 的凭据失败路径：节点摘除一会儿、换节点）。
//
// device_id：官方是 .claude.json 的 userID，第一次用时 32 个随机字节写成 64 位十六进制（源码 UU()：_c(32).toString("hex")）。
// 这里每个号第一次用时随机生成一次存下，之后固定。和 CPA 的差别：CPA 第一次用时也随机生成存下（EnsureClaudeCredentialDevicePool），
// 只有非 OAuth 凭据才按种子派生（StableClaudeCLIDeviceID）；订阅号这里照官方随机，存下以后效果和 CPA 一样固定。
//
// 导入已有 Claude Code 号：凭据 JSON 写 device_id（.claude.json 的 userID）、account_id（oauthAccount.accountUuid），就沿用
// （cred.Parse）。rosetta 没有读 .claude.json 的导入路径，只留这两个字段。

// Store 是执行器要的凭据存取：令牌（cred.Store），和号的身份几列。框架实现（rosetta/store.Store 满足它）。
type Store interface {
	cred.Store
	SaveClientIdentity(ctx context.Context, account, slot string, id cred.ClientIdentity) error
}

var deviceIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// cliIdentityNamespace 是 CPA claudeCLIIdentityNamespace（helps/claude_cli_identity_seed.go 第 17 行）。
var cliIdentityNamespace = [16]byte{0x6b, 0xa7, 0xb8, 0x12, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}

// stableAccountUUID 是 CPA StableClaudeCLIAccountUUID（UUIDv5）：种子 "auth-id|" + 账号编号。
func stableAccountUUID(accountID string) string {
	h := sha1.New()
	h.Write(cliIdentityNamespace[:])
	h.Write([]byte("cpa-claude-code-cli-account|auth-id|" + accountID))
	var b [16]byte
	copy(b[:], h.Sum(nil))
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	x := hex.EncodeToString(b[:])
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:]
}

// identityAttrs 是号的身份（覆盖优先，再是凭据里存的）。没有 device_id 时生成一个存下；没有账号编号时照 CPA 取（见文件开头）。
// 取不到账号编号（第 4 种）时返回错误：这次取凭据失败。取的时候刷新过令牌就返回新的凭据。
func (e *Executor) identityAttrs(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored) (convert.Attrs, cred.Stored, error) {
	dev, uuid := acct.Identity["device_id"], acct.Identity["account_uuid"]
	if dev == "" {
		dev = c.DeviceID
	}
	if uuid == "" {
		uuid = c.AccountID
	}
	var save cred.ClientIdentity
	if dev == "" {
		var b [32]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, c, err
		}
		dev = hex.EncodeToString(b[:])
		save.DeviceID = dev
	}
	if uuid == "" {
		var err error
		if uuid, c, err = e.accountUUID(ctx, client, acct, c, &save); err != nil {
			return nil, c, err
		}
	}
	if save != (cred.ClientIdentity{}) {
		if err := e.opt.Creds.SaveClientIdentity(ctx, acct.ID, acct.Slot, save); err != nil {
			return nil, c, fmt.Errorf("存订阅号 %s 的身份：%w", acct.ID, err)
		}
	}
	attrs := convert.Attrs{conv.AttrAccountUUID: uuid}
	if deviceIDPattern.MatchString(dev) {
		attrs[conv.AttrDeviceID] = dev
	}
	// 组织编号：用重置卡的地址要它（conv/anthropic credits.go）。登录、profile 同步时存下的；没有时不给（用卡时不发，说明要重新授权）
	if org := cmp.Or(save.OrganizationUUID, c.OrganizationUUID); org != "" {
		attrs[conv.AttrOrgUUID] = org
	}
	// 邮箱：给 key 登录的客户端补 userEmail 块（conv/anthropic extras.go）。覆盖优先，再是存下的（profile 同步、导入时写的）
	if email := cmp.Or(acct.Identity["email"], save.Email, c.Email); email != "" {
		attrs[conv.AttrEmail] = email
	}
	return attrs, c, nil
}

// accountUUID 照 CPA 取账号编号（文件开头第 2–4 种），要存的写进 save。令牌失效（profile 回 401）时先强制刷新一次再取
// （CPA 这时让请求失败、由它的刷新流程换令牌；这里核心见不到这个 401，执行器自己刷），返回刷新后的凭据。
func (e *Executor) accountUUID(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored, save *cred.ClientIdentity) (string, cred.Stored, error) {
	base := cred.Base(acct, e.opt.BaseURL)
	p, err := e.profile(ctx, client, acct, base, c.AccessToken)
	if errors.Is(err, errProfile401) {
		if err = e.tokens.RefreshVersion(ctx, acct, cred.VersionOf(c.AccessToken), client); err != nil {
			return "", c, err
		}
		if c, err = e.tokens.Token(ctx, acct, client); err != nil {
			return "", c, err
		}
		p, err = e.profile(ctx, client, acct, base, c.AccessToken)
	}
	uuid := p.Account.UUID
	switch {
	case errors.Is(err, errProfile403) || err == nil && uuid == "":
		uuid = stableAccountUUID(acct.ID)
	case err != nil:
		return "", c, fmt.Errorf("取订阅号 %s 的账号编号：%w", acct.ID, err)
	default:
		save.Email, save.OrganizationUUID, save.OrganizationName = p.Account.Email, p.Organization.UUID, p.Organization.Name
	}
	save.AccountID = uuid
	return uuid, c, nil
}

// errProfile401 是 profile 回 401（令牌失效）。
var errProfile401 = errors.New("profile 回 401")

// errProfile403 是 profile 回 403（令牌没有 user:profile 权限等；CPA isClaudeOAuthScope403）。
var errProfile403 = errors.New("profile 回 403")

// profileReply 是 /api/oauth/profile 的回复里用到的字段（CPA OAuthProfile）。
type profileReply struct {
	Account struct {
		UUID  string `json:"uuid"`
		Email string `json:"email"`
	} `json:"account"`
	Organization struct {
		UUID string `json:"uuid"`
		Name string `json:"name"`
	} `json:"organization"`
	raw []byte // 回复原文：认订阅套餐用（conv/anthropic PlanName）
}

// profile 取号的账号信息：GET {base}{profile_path}（选项，默认 /api/oauth/profile），超时是选项 profile_timeout，头照官方（样本 tui-official/two-turn/side/004-oauth_profile：Accept、Content-Type、
// User-Agent: claude-code/{版本}、Cache-Control: no-cache、Authorization）。
func (e *Executor) profile(ctx context.Context, client *http.Client, acct cred.Account, base, token string) (profileReply, error) {
	var p profileReply
	api := e.api(acct)
	ctx, cancel := context.WithTimeout(ctx, seconds(api.ProfileTimeout))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+api.ProfilePath, nil)
	if err != nil {
		return p, err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", cred.FillVersion(api.ProfileUserAgent, e.version(acct)))
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := client.Do(req)
	if err != nil {
		return p, err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	switch {
	case err != nil:
		return p, err
	case res.StatusCode == http.StatusForbidden:
		return p, errProfile403
	case res.StatusCode == http.StatusUnauthorized:
		return p, errProfile401
	case res.StatusCode != http.StatusOK:
		return p, fmt.Errorf("上游回 %d", res.StatusCode)
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("回复不是 JSON：%w", err)
	}
	p.raw = b
	return p, nil
}

// plan 刷新令牌以后认号的订阅套餐（cred.TokenRules.Plan）：照官方 Claude Code 刷新后取一次 profile（程序 Qfe() 调 C9n()，
// v4-plans 报告），回复按号合并后的选项 plans 认（conv/anthropic PlanName）。取不到、认不出时为空。
func (e *Executor) plan(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored) string {
	p, err := e.profile(ctx, client, acct, cred.Base(acct, e.opt.BaseURL), c.AccessToken)
	if err != nil {
		return ""
	}
	return conv.PlanName(e.opt.Settings(acct).Plans, p.raw)
}
