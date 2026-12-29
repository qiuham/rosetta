package anthropic

import (
	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
)

// 额度探测（类别 llm.ClassQuotaProbe）照官方组装：交互式 Claude Code 2.1.358 启动时发的那一个（源码 qt()，source "quota_check"；
// 样本 tui-unset/two-turn/009）。请求体只有四个键，不流式：
//
//	{"model":"claude-haiku-4-5-20251001","max_tokens":1,"messages":[{"role":"user","content":"quota"}],
//	 "metadata":{"user_id":"{\"device_id\":…,\"account_uuid\":…,\"session_id\":…}"}}
//
// 模型用 quota_model；问的话照请求里的（客户端发的、应用层造的都是 "quota"）；metadata 用号自己的身份和会话号。
// 头：客户端是 Claude Code 时照它的头（照官方顺序），不是时（应用层自己造、客户端不是 Claude Code）照交互式 Claude Code 的值
// 装（User-Agent 的入口是 cli）；anthropic-beta 是官方额度探测那一串（quota_betas）。
// 回复不管流式不流式都原样读（rawReader）。

// buildQuota 组装额度探测。
func (b *ccBuild) buildQuota(in convert.Input[ir.Request], out *convert.OutRequest, sig claude.Signaler) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	b.class, b.cloaked = classQuota, !b.o.isClaudeCode(b.client)
	b.session, b.toolsHdr = sessionOf(b.client, b.a), "[]"
	var raw []byte
	if rawInput(in, b.a) {
		raw = in.Raw.Body
	} else {
		mid, err := in.Request()
		if err != nil {
			return nil, nil, err
		}
		if raw, _, err = (claude.Codec{}).EncodeRequest(mid, claude.EncodeOptions{MaxTokens: b.o.MaxTokens}); err != nil {
			return nil, nil, err
		}
	}
	text := "quota"
	model := b.o.ClaudeCode.QuotaModel
	if n, err := jsonv.Parse(raw); err == nil && n.Kind() == jsonv.KindObject {
		if t := firstUserText(n.Get("messages")); t != "" {
			text = t
		}
		if model == "" {
			model = str(n.Get("model"))
		}
	}
	body := jsonw.AppendQuoted([]byte(`{"model":`), model)
	body = jsonw.AppendQuoted(append(body, `,"max_tokens":1,"messages":[{"role":"user","content":`...), text)
	body = jsonw.AppendQuoted(append(body, `}],"metadata":{"user_id":`...), b.userID())
	body = append(body, "}}"...)
	out.Body = body
	out.Header = b.headers(false)
	out.UpstreamStream = false
	return out, &rawReader{RawReader: claude.RawReader{Sig: sig, HeadHook: replyHead(b.o.ReplyHeaders)}}, nil
}
