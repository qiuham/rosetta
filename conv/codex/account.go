package codex

import "rosetta/sdk/opt"

// AccountAPI 是替号发的请求（网页登录、刷新令牌、拉模型清单）用的值（暂定名）：执行器 executor/openai 从这个号合并后的选项读
// （app 交进去），默认值在 official.yaml，出处见那里的注释。
type AccountAPI struct {
	TokenURL    string `yaml:"token_url" jsonschema:"title=令牌地址,description=换取和刷新令牌,section=auth,order=10"`
	AuthURL     string `yaml:"auth_url" jsonschema:"title=授权地址,description=网页登录打开的地址,section=auth,order=12"`
	RedirectURI string `yaml:"redirect_uri" jsonschema:"title=回调地址,description=登录完成后跳转的地址,section=auth,order=14"`
	ClientID    string `yaml:"client_id" jsonschema:"title=Client ID,section=auth,order=20"`
	AuthScope   string `yaml:"auth_scope" jsonschema:"title=授权范围,description=登录时申请的权限,section=auth,order=24"`
	// RefreshScope 是刷新令牌表单里的 scope。
	RefreshScope string `yaml:"refresh_scope" jsonschema:"title=刷新范围,description=刷新令牌时的 scope,section=auth,order=26"`
	// RefreshHeaders 是刷新令牌、登录换令牌的请求头（值里能写 {version}）。
	RefreshHeaders []opt.Header `yaml:"refresh_headers" jsonschema:"title=刷新请求头,description=刷新令牌时发送,section=auth,order=30"`
	// RefreshSkew 是离过期不到多久就刷新，秒。
	RefreshSkew int `yaml:"refresh_skew" jsonschema:"title=提前刷新,description=到期前多久刷新,unit=秒,minimum=0,section=auth,order=40"`
	// APIHeaders 是拉模型清单的请求头（值里能写 {version}）。
	APIHeaders map[string]string `yaml:"api_headers" jsonschema:"title=接口请求头,description=拉取模型列表时发送,keytitle=名称,valuetitle=值,section=model,order=64"`
	ModelsPath string            `yaml:"models_path" jsonschema:"title=模型列表路径,description=拉取模型列表的路径,section=model,order=60"`
}

// HasAccountAPI 见 cred.AccountOptions：嵌了 AccountAPI 的选项都有它。
func (*AccountAPI) HasAccountAPI() {}

// API 返回替号发请求用的值（执行器读）。
func (o *Options) API() *AccountAPI { return &o.AccountAPI }
