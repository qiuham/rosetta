package anthropic

import (
	"errors"
	"fmt"
	"strings"

	"rosetta/sdk/opt"
)

// AccountAPI 是替号发的请求（网页登录、刷新令牌、取账号资料、拉模型清单）用的值（暂定名）：执行器 executor/anthropic 从这个号
// 合并后的选项读（app 交进去），默认值在 official.yaml，出处见那里的注释。
type AccountAPI struct {
	TokenURL    string `yaml:"token_url" jsonschema:"title=令牌地址,description=换取和刷新令牌,section=auth,order=10"`
	AuthURL     string `yaml:"auth_url" jsonschema:"title=授权地址,description=网页登录打开的地址,section=auth,order=12"`
	RedirectURI string `yaml:"redirect_uri" jsonschema:"title=回调地址,description=登录完成后跳转的地址,section=auth,order=14"`
	ClientID    string `yaml:"client_id" jsonschema:"title=Client ID,section=auth,order=20"`
	AuthScope   string `yaml:"auth_scope" jsonschema:"title=授权范围,description=登录时申请的权限,section=auth,order=24"`
	// RefreshScope 是刷新令牌请求体里的 scope。
	RefreshScope string `yaml:"refresh_scope" jsonschema:"title=刷新范围,description=刷新令牌时的 scope,section=auth,order=26"`
	// RefreshHeaders 是刷新令牌、登录换令牌的请求头（值里能写 {version}）。
	RefreshHeaders []opt.Header `yaml:"refresh_headers" jsonschema:"title=刷新请求头,description=刷新令牌时发送,section=auth,order=30"`
	// RefreshSkew 是离过期不到多久就刷新，秒。
	RefreshSkew int `yaml:"refresh_skew" jsonschema:"title=提前刷新,description=到期前多久刷新,unit=秒,section=auth,order=40"`
	// RefreshWaitMin、RefreshWaitMax：刷新回 429 以后等多久再刷（Retry-After 夹在这两个之间），秒。
	RefreshWaitMin int `yaml:"refresh_wait_min" jsonschema:"title=限流最短等待,description=刷新被限流后至少等多久,unit=秒,section=auth,order=44"`
	RefreshWaitMax int `yaml:"refresh_wait_max" jsonschema:"title=限流最长等待,description=刷新被限流后最多等多久,unit=秒,section=auth,order=46"`
	// ProfilePath 是取账号资料的路径（接在号的地址后面）；ProfileUserAgent 是它的 User-Agent（{version} 换成版本号）。
	ProfilePath      string `yaml:"profile_path" jsonschema:"title=资料路径,description=取账号资料的路径,section=auth,order=50"`
	ProfileUserAgent string `yaml:"profile_user_agent" jsonschema:"title=资料 UA,description=取账号资料的 User-Agent,section=auth,order=52"`
	ProfileTimeout   int    `yaml:"profile_timeout" jsonschema:"title=资料超时,description=取账号资料的超时,unit=秒,section=auth,order=54"`
	// APIHeaders 是订阅号拉模型清单的请求头（值里能写 {version}）。
	APIHeaders  map[string]string `yaml:"api_headers" jsonschema:"title=接口请求头,description=拉取模型列表时发送,keytitle=名称,valuetitle=值,section=model,order=64"`
	ModelsPath  string            `yaml:"models_path" jsonschema:"title=模型列表路径,description=拉取模型列表的路径,section=model,order=60"`
	ModelsPages int               `yaml:"models_pages" jsonschema:"title=模型列表页数,description=最多拉取几页,section=model,order=62"`
}

// HasAccountAPI 见 cred.AccountOptions：嵌了 AccountAPI 的选项都有它。
func (*AccountAPI) HasAccountAPI() {}

// API 返回替号发请求用的值（执行器读）。
func (o *SubOptions) API() *AccountAPI { return &o.AccountAPI }

// validate 查写法：数不能是负数，限流最长等待不能比最短的短，请求头要有名字。
func (a *AccountAPI) validate() error {
	var errs []error
	if a.RefreshSkew < 0 || a.ProfileTimeout < 0 || a.ModelsPages < 0 || a.RefreshWaitMin < 0 || a.RefreshWaitMax < a.RefreshWaitMin {
		errs = append(errs, errors.New("refresh_skew、profile_timeout、models_pages、refresh_wait_min 不能是负数，refresh_wait_max 不能小于 refresh_wait_min"))
	}
	for i, h := range a.RefreshHeaders {
		if strings.TrimSpace(h.Name) == "" {
			errs = append(errs, fmt.Errorf("refresh_headers[%d]：name 不能为空", i))
		}
	}
	return errors.Join(errs...)
}
