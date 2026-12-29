package anthropic

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// 两个转换器的请求里随官方变的值（清单 A，11-27 用户定：值都做成选项，结构留代码）。默认值在 official.yaml。
// 路径、补的 max_tokens（claude.Wire）和 API key 的默认身份（claude.KeyWire）在 SDK 的 rosetta/sdk/format/claude。

// Relay 是 anthropic-sub、anthropic-key 转给上游、转回客户端的头（白名单）。claude 格式的通用上游（claude.Upstream）不转
// （只转 pass_headers 挑的，回复头全转）。
//
// 从客户端请求转给上游的头：盖过默认身份，headers 选项写了同名的就用选项的。名字取两家的并集（docs/host.md 21.3）：
//   - CPA 按前缀转 anthropic-*、x-stainless-*、x-claude-code-*、x-claude-remote-*，和 user-agent、x-app、
//     x-client-request-id、x-client-app、x-anthropic-additional-protection（claude_executor_request.go 第 1133 到 1148 行
//     copyClaudeCallerFingerprintHeaders；第 1565 到 1590 行转子代理、环境头）；
//   - sub2api 的白名单（gateway_service.go 第 429 到 451 行 allowedHeaders）比 CPA 多 accept-language、sec-fetch-mode。
//
// 不转 accept、accept-encoding、content-type：Accept、Content-Type 是固定头；Accept-Encoding 没写时转换器补（fixed）。
//
// 回复头：回复直通时能转给客户端的上游回复头（convert.Head.Keep）。只留客户端要用、又说不出是哪个号的头：Content-Type（分流式和
// 整包）、Cache-Control（流式回复的 no-cache）、Retry-After、Retry-After-Ms、X-Should-Retry（官方 SDK 按它们决定重不重试）。
// 别的全去（Request-Id、Anthropic-Organization-Id、Anthropic-Ratelimit-*、Cf-Ray 等）。用白名单不用黑名单：上游以后加新的身份头
// 也不会漏出去。做法同 sub2api（internal/util/responseheaders 的 defaultAllowed）。逐跳的头和长度、压缩由核心另外去。
type Relay struct {
	ForwardPrefixes []string `yaml:"forward_prefixes" jsonschema:"title=转发头前缀,description=按前缀转发客户端的头,section=header,order=20"`
	ForwardHeaders  []string `yaml:"forward_headers" jsonschema:"title=转发请求头,description=转发客户端的这些头,section=header,order=22"`
	ReplyHeaders    []string `yaml:"reply_headers" jsonschema:"title=回复头,description=转给客户端的回复头,section=header,order=24"`
}

// forwarded 报告规范写法的头名 name 是不是从客户端请求转给上游的头。例子：X-Stainless-Os 是，X-Api-Key 不是。
// 前缀不分大小写。
func (r *Relay) forwarded(name string) bool {
	for _, p := range r.ForwardPrefixes {
		if len(name) >= len(p) && strings.EqualFold(name[:len(p)], p) {
			return true
		}
	}
	return slices.ContainsFunc(r.ForwardHeaders, func(n string) bool { return strings.EqualFold(n, name) })
}

// fillVersion 把模板里的 {version} 换成版本号。
func fillVersion(tmpl, ver string) string { return strings.ReplaceAll(tmpl, "{version}", ver) }

// cchSeed 读 claude_code.cch_seed（十六进制，不带 0x）。
func (cc *CCValues) cchSeed() uint64 {
	v, _ := strconv.ParseUint(cc.CCHSeed, 16, 64) // Validate 查过
	return v
}

// validateValues 查清单 A 加进 claude_code 的值。
func (cc *CCValues) validateValues() error {
	var errs []error
	if _, err := strconv.ParseUint(cc.CCHSeed, 16, 64); err != nil || len(cc.CCHSeed) != 16 {
		errs = append(errs, errors.New("claude_code.cch_seed 要是 16 位十六进制"))
	}
	if len(cc.HeaderOrder) == 0 {
		errs = append(errs, errors.New("claude_code.header_order 不能为空"))
	}
	for _, k := range classKinds {
		if cc.RequestClass[k] == "" || cc.FirstPartyClass[k] == "" {
			errs = append(errs, fmt.Errorf("claude_code.request_class、first_party_class 要写 %s", k))
		}
	}
	if !strings.HasSuffix(cc.BillingPrefix, ":") {
		errs = append(errs, errors.New("claude_code.billing_prefix 要以冒号结尾"))
	}
	if !strings.Contains(cc.ResetPath, "{org}") {
		errs = append(errs, errors.New("claude_code.reset_path 里要有 {org}"))
	}
	for _, p := range []struct{ k, v string }{{"usage_path", cc.UsagePath}, {"reset_path", cc.ResetPath}} {
		if !strings.HasPrefix(p.v, "/") {
			errs = append(errs, fmt.Errorf("claude_code.%s 要以 / 开头", p.k))
		}
	}
	if err := cc.parseExtraFields(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
