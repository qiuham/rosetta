package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// 重置卡和点数（v3-credits，11-27）。
//
// 查卡（类别 llm.ClassCardQuery）：照交互式 Codex 0.180.0 启动时发的 GET https://chatgpt.com/backend-api/wham/rate-limit-reset-credits
// （样本 tui-unset、tui-openai 的 */side/*-wham_rate-limit-reset-credits，共 4 个；codex exec 不发）。头照样本：user-agent（交互式的）、authorization、
// chatgpt-account-id、accept: */*、accept-encoding: zstd,gzip（和 wham/usage 比少 x-openai-codex-luna-reserve）。cookie 不写（同查额度）。
// 回复（样本 resp.body）：
//
//	{"credits":[{"id":…,"reset_type":"codex_rate_limits","is_supported_by_plan":true,"status":"available",
//	  "granted_at":"2026-10-31T20:01:40.126491Z","expires_at":"2026-11-30T20:01:40.126491Z","redeemed_at":null,…}],
//	 "available_count":3,"total_earned_count":0,…}
//
// status 是 available、is_supported_by_plan 不是 false 的算一张能用的卡，按到期早晚排（先用快到期的，同 sub2api 自动用卡
// openai_quota_auto_reset.go “最早到期的可用卡”）。
//
// 用卡（类别 llm.ClassCardUse）：POST https://chatgpt.com/backend-api/wham/rate-limit-reset-credits/consume。没有抓包样本，照
// codex 0.180.0 程序里的字符串写：地址 “/wham/rate-limit-reset-credits/consume”，请求体字段 credit_id、redeem_request_id
// （程序里这两个名字挨在一起，另有 “creditId must not be empty”）。体是 {"credit_id":卡的编号,"redeem_request_id":这次的编号}；
// 字段的先后是推断（HTTP/2 下头的顺序也由 x/net/http2 定）。头同查卡，加 content-type: application/json（推断：reqwest 发 JSON 体时加；
// 同一个程序发的 analytics-events 样本里有）。
// 回复 {"code": "reset" | "already_redeemed" | "nothing_to_reset", "credit": {…}, "windows_reset": N}（code 的写法：程序字符串里有
// already_redeemed、nothing_to_reset；reset 和整个形状照 sub2api openai_quota_service.go OpenAIQuotaResetResult）。
// 对成用卡的 6 种结果：reset → reset，already_redeemed → already_used，nothing_to_reset → not_limited，别的 → unavailable。
//
// 点数余额（wham/usage 的 credits、对话回复头 x-codex-credits-*、codex.rate_limits 消息的 credits）用户 11-27 定不要了，不读。
//
// 两个请求的错误回复不按对话的错误表处理：不摘除这个号。

// consumeSuffix 接在查卡路径（选项 credits_path）后面是用卡的路径。
const consumeSuffix = "/consume"

// sideRequest 组装业务包自己发的请求：查额度（quota.go）、查卡、用卡。别的类别 ok 为假。
func sideRequest(o *Options, a *convert.Attempt, raw *convert.Req) (*convert.OutRequest, convert.UpstreamReader[ir.Event], bool, error) {
	switch a.Class {
	case llm.ClassQuotaQuery:
		out, rd, err := quotaRequest(o, a, raw)
		return out, rd, true, err
	case llm.ClassCardQuery, llm.ClassCardUse:
		out, rd, err := creditRequest(o, a, raw, a.Class == llm.ClassCardUse)
		return out, rd, true, err
	}
	return nil, nil, false, nil
}

// creditRequest 组装查卡（use 为假）或用卡的请求。节点地址不是 …/codex 结尾时发不了。
func creditRequest(o *Options, a *convert.Attempt, raw *convert.Req, use bool) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	var client convert.Header
	if raw != nil {
		client = raw.Header
	}
	base, ok := strings.CutSuffix(strings.TrimRight(a.BaseURL, "/"), "/codex")
	if !ok {
		return nil, nil, fmt.Errorf("号 %s 的地址不是 …/backend-api/codex，查不了重置卡", a.Node)
	}
	h := make(convert.Header, 0, 8)
	if !o.ReplaceHeaders {
		h = append(h, field("user-agent", headers{o: o, orig: o.TUIOriginator}.userAgent()))
	}
	h = append(h, convert.Field{Name: "authorization", Slot: convert.SlotRequired}, convert.Field{Name: "chatgpt-account-id", Slot: convert.SlotOptional})
	out := &convert.OutRequest{Transport: convert.TransportHTTP, Method: "GET", Base: base, Path: o.CreditsPath, TLS: o.TLS}
	rd := sideReader(cardsMeters)
	if use {
		card, id := a.RouteAttrs[llm.AttrCardID], a.RouteAttrs[llm.AttrUseID]
		if card == "" || id == "" {
			return nil, nil, errors.New("没有卡的编号或这次的编号，没有发")
		}
		body, err := json.Marshal(struct {
			CreditID string `json:"credit_id"`
			RedeemID string `json:"redeem_request_id"`
		}{card, id})
		if err != nil {
			return nil, nil, err
		}
		out.Method, out.Path, out.Body = "POST", o.CreditsPath+consumeSuffix, body
		h = append(h, field("content-type", "application/json"))
		rd = sideReader(consumeMeters)
	}
	h = append(h, field("accept", "*/*"), field("accept-encoding", o.AcceptEncoding))
	out.Header = o.Apply(o.Pass(h, client))
	return out, rd, nil
}

// sideReader 是查卡、用卡的读者（ir.SideReader）：read 读回复体成计量；出错时照原状态码，文字取错误体，不给信号。
func sideReader(read func([]convert.Meter, []byte) []convert.Meter) *ir.SideReader {
	return &ir.SideReader{Read: read, Parse: responses.ParseError}
}

// cardsMeters 读查卡的回复：卡交成计量。回复写不成 JSON 时什么都不交（不改存的卡）。
func cardsMeters(ms []convert.Meter, body []byte) []convert.Meter {
	var v struct {
		Credits []struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			Supported *bool  `json:"is_supported_by_plan"`
			ExpiresAt string `json:"expires_at"`
		} `json:"credits"`
	}
	if json.Unmarshal(body, &v) != nil {
		return ms
	}
	var cards []llm.Card
	for _, c := range v.Credits {
		if c.ID == "" || c.Status != "available" || c.Supported != nil && !*c.Supported {
			continue
		}
		card := llm.Card{ID: c.ID, Left: 1}
		if t, err := time.Parse(time.RFC3339Nano, c.ExpiresAt); err == nil {
			card.ExpiresAt = t.Unix()
		}
		cards = append(cards, card)
	}
	slices.SortStableFunc(cards, func(x, y llm.Card) int {
		switch {
		case x.ExpiresAt == y.ExpiresAt:
			return 0
		case x.ExpiresAt == 0:
			return 1
		case y.ExpiresAt == 0 || x.ExpiresAt < y.ExpiresAt:
			return -1
		}
		return 1
	})
	return llm.AppendCards(ms, cards)
}

// consumeMeters 读用卡的回复：code 对成 6 种结果之一交成计量。回复读不懂时什么都不交（业务包当结果不明）。
func consumeMeters(ms []convert.Meter, body []byte) []convert.Meter {
	var v struct {
		Code *string `json:"code"`
	}
	if json.Unmarshal(body, &v) != nil || v.Code == nil {
		return ms
	}
	r := llm.UseUnavailable
	switch *v.Code {
	case "reset":
		r = llm.UseReset
	case "already_redeemed":
		r = llm.UseAlreadyUsed
	case "nothing_to_reset":
		r = llm.UseNotLimited
	}
	return llm.AppendUseResult(ms, r)
}
