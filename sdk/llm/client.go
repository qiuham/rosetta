package llm

import (
	"errors"
	"fmt"
	"strings"
)

// ClientCommon 是每个客户端都有的选项（和平台转换器的 Common 对称）：客户端从哪些地址进来、密钥从哪里读、
// 模型列表在哪个地址。客户端的选项结构嵌它（写 yaml:",inline"），网页上就自动有这几项。
// 网关按它拼入口（一个地址一个入口），不看转换器别的选项。
type ClientCommon struct {
	// Paths 是这个客户端的请求从哪些地址进来，http.ServeMux 的写法“方法 路径”。
	// 例：Codex 填根地址时发 POST /responses，填到 /v1 时发 POST /v1/responses，两个都写上两种填法都能用。
	Paths []string `yaml:"paths" jsonschema:"title=地址,description=例 POST /v1/responses,section=connection,order=10,ordered"`
	// KeyFrom 是 rosetta 的密钥从哪里读，按先后找，找到第一个不空的就用。
	// 例：Claude Code 用 X-Api-Key 头或 Authorization: Bearer；Gemini 格式的客户端用 x-goog-api-key 头或 ?key= 参数。
	KeyFrom []KeySource `yaml:"key_from" jsonschema:"title=密钥位置,description=读 rosetta 密钥的位置，按先后找,section=connection,order=20"`
	// ModelsPaths 是模型列表的地址（只认 GET）。例：GET /v1/models、GET /models。
	// 几个客户端写了同一个地址时，按请求认是哪个客户端（转换器实现 convert.ModelLister 的 Match），都不认时用声明的默认列表格式。
	ModelsPaths []string `yaml:"models_paths" jsonschema:"title=模型列表地址,description=例 GET /v1/models,section=model,order=10,ordered"`
}

// KeySource 是密钥的一个位置：请求头或查询参数，写一样。
type KeySource struct {
	Header string `yaml:"header" jsonschema:"title=请求头,description=例 X-Api-Key"`
	// Scheme 是请求头里密钥前面的字（不分大小写），例 Bearer：Authorization: Bearer <密钥>。空表示整个头就是密钥。
	Scheme string `yaml:"scheme" jsonschema:"title=前缀,description=例 Bearer；空是整个头"`
	Query  string `yaml:"query" jsonschema:"title=查询参数,description=例 key"`
}

// ClientOptions 让业务包从任何嵌了 ClientCommon 的选项结构拿到它。
func (c *ClientCommon) ClientOptions() *ClientCommon { return c }

// Validate 查地址的写法：要写方法（例 POST），路径以 / 开头；密钥位置每项只写请求头或查询参数之一。
// 地址重不重复、和别的地址撞没撞由网关拼完全部入口再查。
func (c *ClientCommon) Validate() error {
	var errs []error
	check := func(what string, ps []string, method string) {
		for _, p := range ps {
			m, path, ok := strings.Cut(p, " ")
			switch {
			case !ok || m == "" || !strings.HasPrefix(path, "/"):
				errs = append(errs, fmt.Errorf("%s %q 要写成“方法 路径”，例 %s /v1/xxx", what, p, method))
			case method == "GET" && m != "GET":
				errs = append(errs, fmt.Errorf("%s %q 只能是 GET", what, p))
			}
		}
	}
	check("地址", c.Paths, "POST")
	check("模型列表地址", c.ModelsPaths, "GET")
	for i, k := range c.KeyFrom {
		if (k.Header == "") == (k.Query == "") {
			errs = append(errs, fmt.Errorf("密钥位置第 %d 项要写请求头或查询参数之一", i+1))
		}
	}
	return errors.Join(errs...)
}

// Key 按 KeyFrom 的先后从请求头 h、查询参数 q 读密钥；都没有时返回空串。
func (c *ClientCommon) Key(header func(string) string, query func(string) string) string {
	for _, k := range c.KeyFrom {
		if k.Query != "" {
			if v := query(k.Query); v != "" {
				return v
			}
			continue
		}
		v := strings.TrimSpace(header(k.Header))
		if k.Scheme != "" {
			n := len(k.Scheme)
			if len(v) <= n || !strings.EqualFold(v[:n], k.Scheme) || v[n] != ' ' {
				continue
			}
			v = strings.TrimSpace(v[n+1:])
		}
		if v != "" {
			return v
		}
	}
	return ""
}
