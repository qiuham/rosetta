package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"rosetta/admin"
	"rosetta/conv/anthropic"
	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/store"
)

// 重置卡（v3-credits，用户 11-27 批）。订阅号的点数（Codex 的 credits 余额、Antigravity 的 AI 点数）用户 11-27 定不要了。
//
// 查：号卡片上点“查询额度”时一起查（probe.go 的 Probe）。每家只发官方客户端自己发的请求，先后照官方启动时的先后：
//   - Claude 订阅号：GET /api/oauth/usage?cedar_ember=1&skip_spend=1 一个请求，额度窗口和重置卡都在回复里（conv/anthropic credits.go）；
//   - Codex：先 GET wham/rate-limit-reset-credits（卡），再 GET wham/usage（窗口）。
// 转换器把读到的卡交成计量（llm.Cards），reporter.Meter 记进数据库（store.Credits 的卡）。核心不认识这些。
// store.Credits 另一半是 API key 号的账户余额（balance.go，不经计量，查到直接写）。
//
// 用：号卡片“更多”菜单的“使用重置卡”（POST /admin/api/accounts/{id}/use-card，UseCard）。挑存下的第一张还能用的卡
// （转换器排好的：Claude 是上游说的下一张，Codex 是最早到期的），只发一次，失败不自动重试。
// 这次的编号照 Claude Code 2.1.332（程序里 import{randomUUID as Fr}from"crypto"，用卡时 Nn()：同一张卡上次结果不明、
// 10 分钟内（zr=600000）再用时拿上次的编号，否则新生成）：随机 UUID v4；Codex 的 redeem_request_id 也这样生成（上游按它去重）。
// 结果明确后（6 种之一）再查一次额度，刷新卡和窗口（同 codex：“Usage reset. Checking your remaining resets...”）。

// cardUseWait 是用卡最多等多久（Claude Code 的 ie=25000）。
const cardUseWait = 25 * time.Second

// unsettledFor 是结果不明的编号留多久（Claude Code 的 zr=600000）。
const unsettledFor = 10 * time.Minute

// cardClass 是能用卡的转换器。Antigravity 没有重置卡。
var cardClass = map[string]bool{anthropic.NameSub: true, codex.Name: true}

// cardUses 是结果不明的用卡：号、卡 → 这次的编号、时刻。只在内存里（同 Claude Code）。
type cardUses struct {
	mu sync.Mutex
	m  map[[2]string]unsettled
}

type unsettled struct {
	id string
	at time.Time
}

// useID 是号 acct 用卡 card 的编号：10 分钟内结果不明的沿用，否则新生成一个。
func (u *cardUses) useID(acct, card string, now time.Time) (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if x, ok := u.m[[2]string{acct, card}]; ok && now.Sub(x.at) < unsettledFor {
		return x.id, nil
	}
	return newUUID()
}

// settle 记下这次的结果：unknown 时留着编号（下次沿用），否则删掉。
func (u *cardUses) settle(acct, card, id string, unknown bool, now time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	k := [2]string{acct, card}
	if !unknown {
		delete(u.m, k)
		return
	}
	if u.m == nil {
		u.m = map[[2]string]unsettled{}
	}
	if x, ok := u.m[k]; !ok || x.id != id {
		u.m[k] = unsettled{id: id, at: now}
	}
}

// newUUID 是随机的 UUID v4（同 crypto.randomUUID）。
func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	x := hex.EncodeToString(b[:])
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:], nil
}

// creditsRow 从计量里认出号 node 的卡；回复没说卡时返回 false。卡的来源平台记号的平台名（例 anthropic、openai）。
func (g *Gateway) creditsRow(node string, seen time.Time, ms []core.Meter) (store.Credits, bool) {
	c := store.Credits{Account: node}
	cards, said := llm.Cards(ms)
	if !said {
		return c, false
	}
	source := ""
	if m := g.nodes.Load(); m != nil {
		a := (*m)[node].acct
		if p, ok := pluginOf(g.Loader.Current(), a.Plugin); ok {
			source = platformOf(p, a)
		}
	}
	c.CardsAt, c.Cards = seen, []store.Card{}
	for _, k := range cards {
		sc := store.Card{ID: k.ID, Left: k.Left, Source: source}
		if k.ExpiresAt > 0 {
			sc.ExpiresAt = time.Unix(k.ExpiresAt, 0)
		}
		c.Cards = append(c.Cards, sc)
	}
	return c, true
}

// UseCard 在号 id 上用一张重置卡（见文件开头）。号没有卡、不能用卡时返回 admin.ErrCardUnsupported。
func (g *Gateway) UseCard(ctx context.Context, id string) (admin.CardResult, error) {
	var info nodeInfo
	ok := false
	if m := g.nodes.Load(); m != nil {
		info, ok = (*m)[id]
	}
	if !ok {
		return admin.CardResult{}, fmt.Errorf("%w：账号 %s 不可用", admin.ErrCardUnsupported, id)
	}
	if e, err := converterOf(g.Loader.Current(), info.acct); err != nil || !cardClass[e.Name] {
		return admin.CardResult{}, fmt.Errorf("%w：账号 %s 没有重置卡", admin.ErrCardUnsupported, id)
	}
	card, err := g.firstCard(ctx, id)
	if err != nil {
		return admin.CardResult{}, err
	}
	now := g.now()
	use, err := g.cardUses.useID(id, card, now)
	if err != nil {
		return admin.CardResult{}, err
	}
	sctx, cancel := context.WithTimeout(ctx, cardUseWait)
	defer cancel()
	res, sendErr := g.Core.Send(sctx, core.Side[ir.Request, ir.Event]{Node: id, Mid: &ir.Request{}, Class: llm.ClassCardUse,
		Caller: core.Caller{Name: "admin"}, Attrs: core.Attrs{llm.AttrCardID: card, llm.AttrUseID: use}})
	if errors.Is(sendErr, core.ErrNoNode) {
		return admin.CardResult{}, fmt.Errorf("%w：账号 %s 不可用", admin.ErrCardUnsupported, id)
	}
	out := admin.CardResult{Result: llm.UseResult(res.Meter)}
	switch {
	case sendErr != nil:
		out.Error = sendErr.Error()
		// 上游明说拒了（4xx）：没扣卡。没回（0）、5xx：不知道扣没扣，留着编号
		out.Unknown = res.Status == 0 || res.Status >= http.StatusInternalServerError
	case out.Result == "":
		out.Unknown, out.Error = true, "回复读不懂"
	}
	g.cardUses.settle(id, card, use, out.Unknown, now)
	g.log.Info("用重置卡", "account", id, "status", res.Status, "result", out.Result, "unknown", out.Unknown)
	if out.Result != "" {
		if _, err := g.Probe(ctx, id); err != nil { // 刷新卡和窗口；查不到不影响用卡的结果
			g.log.Warn("用卡后查询额度失败", "account", id, "err", err)
		}
	}
	return out, nil
}

// firstCard 是号 id 存下的第一张还能用的卡（还有次数、没到期）的编号。
func (g *Gateway) firstCard(ctx context.Context, id string) (string, error) {
	cs, err := g.Store.Credits(ctx)
	if err != nil {
		return "", err
	}
	now := g.now()
	for _, c := range cs {
		if c.Account != id {
			continue
		}
		for _, k := range c.Cards {
			if k.Left > 0 && (k.ExpiresAt.IsZero() || k.ExpiresAt.After(now)) {
				return k.ID, nil
			}
		}
	}
	return "", fmt.Errorf("%w：账号 %s 没有能用的重置卡（先查询额度）", admin.ErrCardUnsupported, id)
}
