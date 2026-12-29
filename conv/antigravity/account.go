package antigravity

import "rosetta/sdk/opt"

// AccountAPI 是替号发的请求（网页登录、刷新令牌、开通项目、拉模型清单）用的值（暂定名）：执行器 executor/google 从这个号
// 合并后的选项读（app 交进去），默认值在 official.yaml，出处见那里的注释。
type AccountAPI struct {
	TokenURL     string `yaml:"token_url" jsonschema:"title=令牌地址,description=换取和刷新令牌,section=auth,order=10"`
	AuthURL      string `yaml:"auth_url" jsonschema:"title=授权地址,description=网页登录打开的地址,section=auth,order=12"`
	RedirectURI  string `yaml:"redirect_uri" jsonschema:"title=回调地址,description=登录完成后跳转的地址,section=auth,order=14"`
	UserInfoURL  string `yaml:"userinfo_url" jsonschema:"title=邮箱地址,description=登录后取邮箱的地址,section=auth,order=16"`
	ClientID     string `yaml:"client_id" jsonschema:"title=Client ID,section=auth,order=20"`
	ClientSecret string `yaml:"client_secret" jsonschema:"title=Client Secret,secret,section=auth,order=22"`
	AuthScope    string `yaml:"auth_scope" jsonschema:"title=授权范围,description=登录时申请的权限,section=auth,order=24"`
	// RefreshHeaders 是刷新令牌、登录换令牌的请求头，按这个先后写；Host、Content-Length 的值由传输写（写了也不用）。
	RefreshHeaders []opt.Header `yaml:"refresh_headers" jsonschema:"title=刷新请求头,description=刷新令牌时按此顺序发送,section=auth,order=30"`
	// RefreshSkew 是离过期不到多久就刷新，秒；TokenLife 是回复没写 expires_in 时令牌的寿命，秒。
	RefreshSkew int `yaml:"refresh_skew" jsonschema:"title=提前刷新,description=到期前多久刷新,unit=秒,minimum=0,section=auth,order=40"`
	TokenLife   int `yaml:"token_life" jsonschema:"title=令牌寿命,description=回复未给有效期时使用,unit=秒,minimum=1,section=auth,order=42"`
	// APIHeaders 是开通项目、拉模型清单、取邮箱的请求头（值里能写 {version}）。
	APIHeaders map[string]string `yaml:"api_headers" jsonschema:"title=接口请求头,description=拉取模型列表等请求发送,keytitle=名称,valuetitle=值,section=model,order=64"`
	// 开通项目（loadCodeAssist、onboardUser）：路径接在号的地址后面。
	LoadPath         string `yaml:"load_path" jsonschema:"title=项目查询路径,description=查询项目编号的路径,section=auth,order=60"`
	OnboardPath      string `yaml:"onboard_path" jsonschema:"title=开通路径,description=开通项目的路径,section=auth,order=62"`
	OnboardUserAgent string `yaml:"onboard_user_agent" jsonschema:"title=开通 UA 后缀,description=开通时接在 User-Agent 后,section=auth,order=64"`
	OnboardAPIClient string `yaml:"onboard_api_client" jsonschema:"title=开通客户端头,description=开通时的客户端标识头,section=auth,order=66"`
	OnboardPolls     int    `yaml:"onboard_polls" jsonschema:"title=开通查询次数,description=最多问几次,minimum=1,section=auth,order=68"`
	OnboardWait      int    `yaml:"onboard_wait" jsonschema:"title=开通查询间隔,description=两次查询之间等多久,unit=秒,minimum=0,section=auth,order=70"`
	ProvisionTimeout int    `yaml:"provision_timeout" jsonschema:"title=开通超时,description=开通项目的总时长上限,unit=秒,minimum=1,section=auth,order=72"`
	ModelsPath       string `yaml:"models_path" jsonschema:"title=模型列表路径,description=拉取模型列表的路径,section=model,order=60"`
}

// HasAccountAPI 见 cred.AccountOptions：嵌了 AccountAPI 的选项都有它。
func (*AccountAPI) HasAccountAPI() {}

// API 返回替号发请求用的值（执行器读）。
func (o *Options) API() *AccountAPI { return &o.AccountAPI }
