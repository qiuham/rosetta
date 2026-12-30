package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"time"

	"golang.org/x/crypto/bcrypt"

	"rosetta/account"
)

// 本文件是命令行（rosetta account、key）和管理网页（包 admin）共用的几个函数。两边都只调这里，不各写一套。

// validName 是账号编号、key 名字的写法：字母或数字开头，后面是字母、数字、_ . -。
var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// CheckName 查账号编号、key 名字的写法。what 是错误里的叫法，例如“账号编号”。
func CheckName(what, s string) error {
	if !validName.MatchString(s) {
		return fmt.Errorf("%s %q 须以字母或数字开头，只能包含字母、数字、_ . -", what, s)
	}
	return nil
}

// CustomKeyMinLen 是自己输入的 API 密钥最少几个字符（照 sub2api backend/internal/service/api_key_service.go:404 ValidateCustomKey）。
const CustomKeyMinLen = 16

// validCustomKey 是自己输入的 API 密钥能用的字符：字母、数字、_ -（同 sub2api ValidateCustomKey）。
var validCustomKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// CheckCustomKey 查自己输入的 API 密钥：至少 16 个字符，只能有字母、数字、_ -。错误里不带密钥原文。
func CheckCustomKey(secret string) error {
	if len(secret) < CustomKeyMinLen {
		return fmt.Errorf("API 密钥至少 %d 个字符", CustomKeyMinLen)
	}
	if !validCustomKey.MatchString(secret) {
		return errors.New("API 密钥只能包含字母、数字、_ -")
	}
	return nil
}

// CreateKey 加一个 key，归到用户 user，把它的 sha256 写进 st，返回明文。
// custom 为空时生成随机 key（rk- 加 32 个随机字节的 base64url）；不为空时用它（自己输入的，先过 CheckCustomKey），
// 和已有的 key 一样时返回包着 ErrExists 的“API 密钥已存在”（照 sub2api api_key_service.go:546 先查重）。
// 不管哪种，库里都只有 sha256；明文只在这里出现一次，调用方给人看完就丢。
func CreateKey(ctx context.Context, st Store, name, user, custom string) (string, error) {
	if err := CheckName("API 密钥名称", name); err != nil {
		return "", err
	}
	if user == "" {
		return "", errors.New("key 要属于一个用户（--user）")
	}
	secret := custom
	if custom == "" {
		secret = "rk-" + randomText()
	} else if err := CheckCustomKey(custom); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(secret))
	if custom != "" {
		ks, err := st.Keys(ctx)
		if err != nil {
			return "", err
		}
		for _, k := range ks {
			if k.SHA256 == sum {
				return "", fmt.Errorf("API 密钥%w", ErrExists)
			}
		}
	}
	if err := st.AddKey(ctx, Key{Name: name, SHA256: sum, User: user}); err != nil {
		return "", fmt.Errorf("加 key %s：%w", name, err)
	}
	return secret, nil
}

// randomText 是 32 个随机字节的 base64url。
func randomText() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // crypto/rand.Read 不会出错（Go 1.24 起出错直接崩）
	return base64.RawURLEncoding.EncodeToString(raw)
}

// PasswordCost 是 bcrypt 的 cost。只有测试调低它（cost 12 算一次约 250 毫秒，-race 下更慢）。
var PasswordCost = 12

// HashPassword 查密码（不能为空，不限最短长度：用户 11-25 定），算 bcrypt 哈希（cost 是 PasswordCost）。
func HashPassword(pw string) (string, error) {
	if pw == "" {
		return "", errors.New("请输入密码")
	}
	if len(pw) > 72 {
		return "", errors.New("密码最长 72 个字节（bcrypt 的上限）")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), PasswordCost)
	return string(h), err
}

// CreateUser 加用户（rosetta user add 和网页的新建用户都用它）。admin 为真时 password 必填，存 bcrypt 哈希；
// 不是管理员时不能给密码。新用户是启用的。
func CreateUser(ctx context.Context, st Store, name string, admin bool, note, password string) error {
	if err := CheckName("用户名", name); err != nil {
		return err
	}
	u := User{Name: name, Admin: admin, Enabled: true, Note: note}
	switch {
	case admin:
		h, err := HashPassword(password)
		if err != nil {
			return err
		}
		u.PasswordHash, u.PasswordAt = h, time.Now()
	case password != "":
		return errors.New("只有管理员有密码")
	}
	if err := st.AddUser(ctx, u); err != nil {
		return fmt.Errorf("加用户 %s：%w", name, err)
	}
	return nil
}

// ChangePassword 改管理员的密码（rosetta user passwd 和网页的改密码都用它）：清掉锁，踢掉他的全部会话。
// 不是管理员时报错。
func ChangePassword(ctx context.Context, st Store, name, password string) error {
	u, err := st.User(ctx, name)
	if err != nil {
		return err
	}
	if !u.Admin {
		return fmt.Errorf("用户 %s 不是管理员，没有密码", name)
	}
	h, err := HashPassword(password)
	if err != nil {
		return err
	}
	return st.SetPassword(ctx, name, h, time.Now())
}

// newAdminHash 查 UpdateUser 的密码参数：只有从普通用户设成管理员时给密码，他以前没有密码就必须给。
// 给了就先算好哈希（不合格就什么都不改）。
func newAdminHash(u User, ch UserChange, password string) (string, error) {
	becomesAdmin := ch.Admin != nil && *ch.Admin && !u.Admin
	switch {
	case becomesAdmin && password == "" && u.PasswordHash == "":
		return "", fmt.Errorf("把 %s 设成管理员要同时给密码", u.Name)
	case password != "" && !becomesAdmin:
		return "", errors.New("只在设成管理员时给密码；改密码用 rosetta user passwd")
	case password == "":
		return "", nil
	}
	return HashPassword(password)
}

// UpdateUser 改用户的管理员标记、启用、备注（rosetta user set 和网页的编辑都用它）。
// 设成管理员时要给 password（他以前没有密码时）；去掉管理员标记时清掉密码。
func UpdateUser(ctx context.Context, st Store, name string, ch UserChange, password string) error {
	u, err := st.User(ctx, name)
	if err != nil {
		return err
	}
	hash, err := newAdminHash(u, ch, password)
	if err != nil {
		return err
	}
	if err := st.UpdateUser(ctx, name, ch); err != nil {
		return err
	}
	switch {
	case hash != "":
		return st.SetPassword(ctx, name, hash, time.Now())
	case ch.Admin != nil && !*ch.Admin && u.PasswordHash != "":
		return st.SetPassword(ctx, name, "", time.Time{})
	}
	return nil
}

// EnableAccount 启用账号（人工确认号没问题以后）：启用、清掉停用原因，再撤掉它的冷却（停用时记的 8 天冷却；
// 冷却到期时刻写成 now，别的工作进程 1 秒内看到）。命令行和管理接口都用它。
func EnableAccount(ctx context.Context, st Store, id string, _ time.Time) error {
	if err := st.SetAccountEnabled(ctx, id, true, ""); err != nil {
		return err
	}
	return st.ClearCooldowns(ctx, id, 0)
}

// AccountStatus 是一个账号给人看的状态：不含令牌。rosetta account list 和管理网页的账号页都用它。
type AccountStatus struct {
	Account
	CredState string        // 凭据状态；空的记成 StateOK；读不了凭据时为空
	ExpiresAt time.Time     // 访问令牌的过期时刻；零值表示不知道
	Email     string        // 账号的邮箱（凭据里的，只给人看）；不知道时为空
	KeyHint   string        // api key 号的密钥提示：前 3 位 + “…” + 末 4 位（例 sk-…a1b2），只给人看；不是 api key 号或密钥太短时为空
	Refreshed RefreshResult // 上次刷新令牌的结果
	// SubscriptionUntil 是订阅到期时刻（取自来源槽位的订阅快照 Plan.SubscriptionUntil）；零值表示不知道。
	SubscriptionUntil time.Time
	Cooldown          *Cooldown // now 时还没到期的冷却；没有时为 nil
	Usage             []Usage   // 每个窗口的最新用量（带看到的时刻），按 Scope、窗口长度排序
	Credits           Credits   // 重置卡、账户余额；没存过时 CardsAt、BalanceAt 是零值
	Plan              Plan      // 订阅套餐；没认出过时 Name 为空
	// Credentials 是这个号的全部凭据槽位（含主凭据），按槽位名排序。
	Credentials []CredentialBinding
}

// AccountStatuses 读全部账号的状态，按加入的先后。
func AccountStatuses(ctx context.Context, st Store, now time.Time) ([]AccountStatus, error) {
	accts, err := st.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	cools, err := st.Cooldowns(ctx, now)
	if err != nil {
		return nil, err
	}
	usage, err := st.Usage(ctx)
	if err != nil {
		return nil, err
	}
	credits, err := st.Credits(ctx)
	if err != nil {
		return nil, err
	}
	plans, err := planOf(ctx, st)
	if err != nil {
		return nil, err
	}
	out := make([]AccountStatus, len(accts))
	for i, a := range accts {
		s := AccountStatus{Account: a, Usage: []Usage{}}
		if cs, err := st.Credentials(ctx, a.ID); err == nil {
			s.Credentials = cs
			for _, c := range cs {
				if c.Slot == PrimarySlot {
					s.fromCredential(c.Credential)
					break
				}
			}
		}
		for _, c := range cools {
			if c.Account != a.ID {
				continue
			}
			if c.Model == "" || s.Cooldown == nil {
				s.Cooldown = &c
			}
			if c.Model == "" {
				break
			}
		}
		for _, u := range usage {
			if u.Account == a.ID {
				s.Usage = append(s.Usage, u)
			}
		}
		for _, c := range credits {
			if c.Account == a.ID {
				s.Credits = c
			}
		}
		s.Plan = plans[a.ID]
		if !s.Plan.SubscriptionUntil.IsZero() {
			s.SubscriptionUntil = s.Plan.SubscriptionUntil
		}
		out[i] = s
	}
	return out, nil
}

// planOf 是账号 → 订阅套餐。
func planOf(ctx context.Context, st Store) (map[string]Plan, error) {
	ps, err := st.Plans(ctx)
	m := make(map[string]Plan, len(ps))
	for _, p := range ps {
		m[p.Account] = p
	}
	return m, err
}

// Window 是 s 里管整个号（Scope 为空）、窗口长度为 minutes 的用量。没看到过时返回 false。
func (s AccountStatus) Window(minutes int) (UsageWindow, bool) {
	for _, u := range s.Usage {
		if u.Scope == "" && u.Minutes == minutes {
			return u.UsageWindow, true
		}
	}
	return UsageWindow{}, false
}

// fromCredential 填凭据里给人看的几项（不含令牌）；api key 号另填密钥提示。
func (s *AccountStatus) fromCredential(c Credential) {
	s.CredState, s.ExpiresAt, s.Email, s.Refreshed, s.SubscriptionUntil = c.State, c.ExpiresAt, c.Email, c.Refreshed, c.SubscriptionUntil
	if s.CredState == "" {
		s.CredState = StateOK
	}
	if s.Auth == account.AuthAPIKey {
		s.KeyHint = KeyHint(c.AccessToken)
	}
}

// KeyHint 把 api key 写成给人看的提示：前 3 位 + “…” + 末 4 位（例 sk-…a1b2）。
// 短于 12 个字符的不给提示（露出 7 位就太多了），返回空串。
func KeyHint(key string) string {
	if len(key) < 12 {
		return ""
	}
	return key[:3] + "…" + key[len(key)-4:]
}
