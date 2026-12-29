package anthropic_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"rosetta/conv/anthropic"
	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/testkit"
)

// 交互式的第四关：输入是交互式 Claude Code 指向本机时真的发出的请求（样本 tui-local，11-24 补录；说明见
// rosetta-experiments/（不在仓库里）capture-real-report.md 第二节），答案是直连官方的交互式样本 tui-unset 里同一种请求。
//
// 两边不是同一段对话（问的话、会话号、历史长度不同），所以按“结构”比（tuiSkeleton）：
//   - 请求头：名字、顺序、大小写逐个比；值除了下面的允许清单都逐个比（beta、请求种类、dispatch、User-Agent 等）；
//   - 请求体：顶层键和顺序、模型、max_tokens、thinking、output_config、context_management、thread、diagnostics 的键和类型
//     都照比；billing 块按项比；messages 只比每条的角色和各块的种类（带不带缓存标记）；system 只比每块带不带缓存标记、scope；
//     tools 比个数、名字和键；safeguards 只比种类（里面是客户端的环境）。
//   - 内容不同的叶子进下面 tuiAllow（每行有原因）。
// 一段对话共用一个核心，假上游照本机样本的 forwarded-upstream 回（官方真回的），网关记的会话状态和真实情况一样。
// 数 token 另比（TestOfficialTUICountTokens）。

// tuiPair 是一对：本机样本里的请求、它发出去时官方回的回复、直连官方时同一种请求。
type tuiPair struct {
	local, reply, off string
	// history：只比 messages 的条数以外的东西（下一句建议发完整历史，两段对话的历史长度不同，官方样本里没有一样长的）
	history bool
}

// tuiSet 是一份交互式本机样本：目录、配对；key 为真时客户端用 key 登录（答案先去掉 key 登录的客户端不发的内容，见 keyClient）。
type tuiSet struct {
	dir   string
	pairs []tuiPair
	key   bool
}

var oauthTUI = tuiSet{dir: "tui-local", pairs: tuiPairs}

var tuiPairs = []tuiPair{
	{"startup/L001-local_v1_messages", "startup/forwarded-upstream/005-v1_messages", "tui-unset/two-turn/009-v1_messages", false}, // 额度探测
	{"turn1/L002-local_v1_messages", "turn1/forwarded-upstream/001-v1_messages", "tui-unset/two-turn/022-v1_messages", false},     // 起标题
	{"turn1/L003-local_v1_messages", "turn1/forwarded-upstream/002-v1_messages", "tui-unset/two-turn/023-v1_messages", false},     // 第 1 轮主请求（create）
	{"turn2/L004-local_v1_messages", "turn2/forwarded-upstream/001-v1_messages", "tui-unset/two-turn/026-v1_messages", false},     // 第 2 轮主请求（continue）
	{"turn2/L005-local_v1_messages", "turn2/forwarded-upstream/002-v1_messages", "tui-unset/tool/023-v1_messages", false},         // 工具结果（continue）
	{"turn2/L006-local_v1_messages", "turn2/forwarded-upstream/003-v1_messages", "tui-unset/tool/025-v1_messages", true},          // 下一句建议
}

// tuiAllow 是结构对照里内容本来就不同的叶子（两段对话不同），加在 official-allow.yaml 的后面。
var tuiAllow = []testkit.Allow{
	{Path: "body.system[0].text#cc_version", Compare: "type", Reason: "版本号后面的 3 位指纹按第一句用户的话算，两段对话不同"},
	{Path: "body.system[0].text#cc_prev_req", Compare: "type", Reason: "编号：上一个回复的请求编号（base62，形状按十六进制比不了）"},
	{Path: "body.system[0].text#cc_prompt_index", Compare: "type", Reason: "第几个回合：两段对话不同（算法在 claude -p 的逐字节对照里验）"},
	{Path: "body.system[0].text#cc_turn_index", Compare: "type", Reason: "同上"},
	{Path: "body.thread.previous_message_id", Compare: "type", Reason: "编号：上一个回复的编号（base62）"},
	{Path: "body.diagnostics.previous_message_id", Compare: "type", Reason: "编号：同上"},
	{Path: "header.x-claude-code-prev-tool-durations", Compare: "type", Reason: "时间：工具耗时"},
}

// tuiSkip：官方样本里有、两段对话的客户端状态不同才有的头（anthropic-usage-limit 只在 tui-unset/tool/023 出现，客户端照
// 额度状态带；本机样本这一个请求没带，网关照转客户端的）。
var tuiSkip = []string{"anthropic-usage-limit"}

func localDir(dir, p string) string {
	return ccDir(append([]string{dir}, strings.Split(p, "/")...)...)
}

// loadLocal 读本机样本的一个请求：.req.wire 的头（去掉传输和凭据的头），.req.body 的体。
func loadLocal(t *testing.T, dir, name string) (http.Header, []byte) {
	t.Helper()
	raw, err := os.ReadFile(localDir(dir, name) + ".req.wire")
	if err != nil {
		t.Skipf("没有交互式本机样本 %s：第四关没验证", dir)
	}
	w, err := testkit.ParseWire(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(localDir(dir, name) + ".req.body")
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	for _, f := range w.Header {
		if !contains(transportHeaders, strings.ToLower(f.Name)) {
			h.Add(f.Name, f.Value)
		}
	}
	return h, body
}

// localReply 是上游对这个请求回的（状态、Content-Type、request-id、回复体）：官方真回的，key 登录的样本是假上游回的。
func localReply(t *testing.T, dir, name string) (int, []byte) {
	t.Helper()
	rh, err := os.ReadFile(localDir(dir, name) + ".resp.headers")
	if err != nil {
		t.Fatal(err)
	}
	rb, _ := os.ReadFile(localDir(dir, name) + ".resp.body")
	lines := strings.Split(string(rh), "\n")
	status := strings.Fields(lines[0])[0]
	var b bytes.Buffer
	b.WriteString("HTTP/1.1 " + status + " X\r\nConnection: close\r\n")
	for _, l := range lines[1:] {
		k, v, ok := strings.Cut(l, ":")
		if ok && (strings.EqualFold(k, "Content-Type") || strings.EqualFold(k, "request-id")) {
			b.WriteString(k + ":" + v + "\r\n")
		}
	}
	b.WriteString("\r\n")
	b.Write(rb)
	n := 0
	for _, c := range status {
		n = n*10 + int(c-'0')
	}
	return n, b.Bytes()
}

// tuiSkeleton 把请求体换成结构（见文件开头）。billing 块先按项拆（splitBilling）。
func tuiSkeleton(t *testing.T, w *testkit.Wire) *testkit.Wire {
	t.Helper()
	w = splitBilling(t, w)
	n, err := jsonv.Parse(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	sig := func(a *jsonv.Node, f func(x *jsonv.Node) string) *jsonv.Node {
		var vals []*jsonv.Node
		for i := range a.Len() {
			vals = append(vals, jsonv.NewString(f(a.Index(i))))
		}
		return jsonv.NewArray(vals)
	}
	cacheOf := func(b *jsonv.Node) string {
		if c := b.Get("cache_control"); c != nil {
			return "+cache" + string(c.Encode(nil))
		}
		return ""
	}
	if ms := n.Get("messages"); ms != nil {
		n = n.SetKey("messages", sig(ms, func(m *jsonv.Node) string {
			s := str(m.Get("role")) + ":"
			c := m.Get("content")
			if c.Kind() == jsonv.KindString {
				return s + "str"
			}
			for i := range c.Len() {
				s += str(c.Index(i).Get("type")) + cacheOf(c.Index(i)) + ","
			}
			return s
		}))
	}
	if sys := n.Get("system"); sys != nil && sys.Len() > 1 {
		rest := sig(sys, func(b *jsonv.Node) string { return "text" + cacheOf(b) })
		n = n.SetKey("system", rest.SetIndex(0, sys.Index(0)))
	}
	if tl := n.Get("tools"); tl != nil {
		n = n.SetKey("tools", sig(tl, func(x *jsonv.Node) string {
			if x.Get("type") != nil {
				return string(x.Encode(nil)) // 服务端工具（advisor）整个比
			}
			var ks []string
			for i := range x.Len() {
				ks = append(ks, x.Key(i))
			}
			return str(x.Get("name")) + "|" + strings.Join(ks, ",")
		}))
	}
	if sg := n.Get("safeguards"); sg != nil {
		n = n.SetKey("safeguards", sig(sg, func(x *jsonv.Node) string { return str(x.Get("type")) }))
	}
	c := *w
	c.Body = n.Encode(nil)
	return &c
}

// dropMessages 去掉请求体的 messages（只给下一句建议用，见 tuiPair.history）。
func dropMessages(t *testing.T, w *testkit.Wire) *testkit.Wire {
	t.Helper()
	n, err := jsonv.Parse(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	c := *w
	c.Body = n.SetKey("messages", jsonv.NewArray(nil)).Encode(nil)
	return &c
}

func tuiRules(t *testing.T) testkit.Rules {
	r := rules(t)
	r.Allow = append(append([]testkit.Allow(nil), r.Allow...), tuiAllow...)
	r.SkipHeaders = tuiSkip
	return r
}

// sendTUI 按顺序把一份本机样本的对话请求发出；返回（官方的结构，我们的结构，名字）和我们发出的原样请求。
func sendTUI(t *testing.T, set tuiSet) (offs, ours, raw []*testkit.Wire, names []string) {
	t.Helper()
	now := time.Date(2026, 11, 24, 8, 36, 42, 0, time.UTC)
	var opts *anthropic.SubOptions
	if set.key {
		opts = keyOpts(t)
	}
	r := runner(&now, opts)
	defer r.Close()
	for _, p := range set.pairs {
		h, body := loadLocal(t, set.dir, p.local)
		status, rep := localReply(t, set.dir, p.reply)
		parts := strings.Split(p.off, "/")
		off := loadReq(t, parts[2], parts[0], parts[1])
		if set.key {
			off.wire = keyClient(t, off.wire)
		}
		now = now.Add(2 * time.Second)
		r.Cred = convert.Header{{Name: "Authorization", Value: off.wire.Header.Get("Authorization")}}
		r.Reply = rep
		w, got, _ := r.Send(t, "POST /v1/messages", h, body)
		if got != status {
			t.Fatalf("%s：客户端收到 %d，上游回的是 %d", p.local, got, status)
		}
		o, g := tuiSkeleton(t, off.wire), tuiSkeleton(t, w)
		if p.history {
			o, g = dropMessages(t, o), dropMessages(t, g)
		}
		offs, ours, raw = append(offs, o), append(ours, g), append(raw, w)
		names = append(names, set.dir+"/"+p.local+" 对 "+p.off)
	}
	return offs, ours, raw, names
}

// TestOfficialTUI：交互式本机样本的 6 个请求（额度探测、起标题、两个主请求、工具结果、下一句建议）按结构和直连官方的比，
// 允许清单外 0 差异。另查两处按本机历史能算准的值：第 2 轮的 cc_prompt_index、cc_turn_index 是 2、2；额度探测、起标题换回
// 官方的模型。
func TestOfficialTUI(t *testing.T) {
	offs, ours, raw, names := sendTUI(t, oauthTUI)
	r := tuiRules(t)
	for i := range offs {
		var keep []testkit.Diff
		for _, x := range testkit.Compare(offs[i], ours[i], r) {
			if x.Kind != "允许清单这一行没用上" {
				keep = append(keep, x)
			}
		}
		report(t, names[i], keep)
	}
	for i, want := range map[int]string{3: "cc_prompt_index=2; cc_turn_index=2;", 4: "cc_prompt_index=2; cc_turn_index=2;"} {
		if !bytes.Contains(raw[i].Body, []byte(want)) {
			t.Errorf("%s：billing 要有 %s", names[i], want)
		}
	}
	for i, want := range map[int]string{0: `"model":"claude-haiku-4-5-20251001"`, 1: `"model":"claude-haiku-5-5"`} {
		if !bytes.Contains(raw[i].Body, []byte(want)) {
			t.Errorf("%s：模型要换成官方的 %s", names[i], want)
		}
	}
}

// TestOfficialTUICountTokens：/context 触发的 15 个数 token，本机样本（tui-local/context/L007–L021）对直连官方的
// tui-unset/two-turn/029–043 按先后配对：头逐个比（允许清单外 0 差异）；请求体照本机样本原样发。
func TestOfficialTUICountTokens(t *testing.T) { countTokens(t, "tui-local", false) }

// countTokens 比一份本机样本的数 token（见 TestOfficialTUICountTokens）。some 为真时本机样本可以比官方的少（key 登录的客户端
// 工具少，/context 数的次数少：14 个对官方 15 个），按先后和官方的前几个配对，只比头。
func countTokens(t *testing.T, dir string, some bool) {
	locals, _ := filepath.Glob(filepath.Join(ccDir(dir, "context"), "L*-local_messages_count_tokens.req.wire"))
	offs, _ := filepath.Glob(filepath.Join(ccDir("tui-unset", "two-turn"), "*-messages_count_tokens.req.headers"))
	sort.Strings(locals)
	sort.Strings(offs)
	if len(locals) == 0 || len(locals) > len(offs) || !some && len(locals) != len(offs) {
		t.Skipf("数 token 的本机样本 %d 个、官方样本 %d 个：第四关没验证", len(locals), len(offs))
	}
	r := tuiRules(t)
	// 数 token 的 x-stainless-timeout 是客户端按请求体大小算的（20–22 秒）：key 登录的工具比 OAuth 少一个，
	// 同一组（工具多时）算出来不同；请求体本来就照本机样本原样发，这个头只比类型。
	r.Allow = append(append([]testkit.Allow(nil), r.Allow...),
		testkit.Allow{Path: "header.x-stainless-timeout", Compare: "type", Reason: "客户端按请求体大小算的超时；key 的工具数比 OAuth 少"})
	now := time.Date(2026, 11, 24, 8, 38, 0, 0, time.UTC)
	run := runner(&now, nil)
	defer run.Close()
	for i, l := range locals {
		name := "context/" + strings.TrimSuffix(filepath.Base(l), ".req.wire")
		h, body := loadLocal(t, dir, name)
		off := loadReq(t, strings.TrimSuffix(filepath.Base(offs[i]), ".req.headers"), "tui-unset", "two-turn")
		run.Cred = convert.Header{{Name: "Authorization", Value: off.wire.Header.Get("Authorization")}}
		run.Reply = off.reply
		w, status, _ := run.Send(t, "POST /v1/messages/count_tokens", h, body)
		if status != 200 || !bytes.Equal(w.Body, body) {
			t.Fatalf("%s/%s：状态 %d，请求体要照本机样本原样发", dir, name, status)
		}
		ow, ww := *off.wire, *w
		ow.Body, ww.Body = nil, nil
		for _, d := range testkit.Compare(&ow, &ww, r) {
			if d.Kind != "允许清单这一行没用上" {
				t.Errorf("%s/%s：%s", dir, name, d)
			}
		}
	}
}

// headerLines 把头写成“名字: 值”（去掉凭据；会话号、长度、Host 的值清空）。localize 为真时先照反推规则去掉第一方的头、beta。
func headerLines(h convert.Header, localize bool) []string {
	var out []string
	for _, f := range h {
		l := strings.ToLower(f.Name)
		if l == "authorization" || localize && contains(firstPartyHeaders, l) {
			continue
		}
		v := f.Value
		switch {
		case localize && l == "anthropic-beta":
			v = localHeaders(convert.Header{f}).Get(f.Name)
		case l == "x-claude-code-session-id" || l == "content-length" || l == "host":
			v = ""
		}
		out = append(out, f.Name+": "+v)
	}
	return out
}

// TestLocalizeMatchesLocalTUI：反推规则（localHeaders、localBody，claude -p 的逐字节对照用的）对交互式真本机样本也核一遍：
// 直连官方的 tui-unset/two-turn/023（第 1 轮主请求）反推出的本机形状，和真的本机样本 tui-local/turn1/L003 的头名、顺序、beta、
// 请求体结构相同（两段对话不同：只比结构）。safeguards、thinking.display、tool_addition 两边都有（反推不去掉它们是对的）。
func TestLocalizeMatchesLocalTUI(t *testing.T) {
	raw, err := os.ReadFile(localDir("tui-local", "turn1/L003-local_v1_messages") + ".req.wire")
	if err != nil {
		t.Skip("没有交互式本机样本 tui-local")
	}
	lw, err := testkit.ParseWire(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, body := loadLocal(t, "tui-local", "turn1/L003-local_v1_messages")
	off := loadReq(t, "023-v1_messages", "tui-unset", "two-turn")
	// 头：反推（去掉第一方的头和 beta）以后，名字、顺序、大小写和值都和本机样本相同；会话号、长度、Host 两段对话本来不同
	want := headerLines(off.wire.Header, true)
	got := headerLines(lw.Header, false)
	if strings.Join(want, "\n") != strings.Join(got, "\n") {
		t.Errorf("反推的交互式本机头和真的不一样：\n%s\n对\n%s", strings.Join(want, "\n"), strings.Join(got, "\n"))
	}
	r := tuiRules(t)
	gw := tuiSkeleton(t, &testkit.Wire{Line: lw.Line, Body: localBody(t, off.wire.Body, &conv{})})
	lb := tuiSkeleton(t, &testkit.Wire{Line: lw.Line, Body: body})
	for _, d := range testkit.Compare(gw, lb, r) {
		if d.Kind == "允许清单这一行没用上" || d.Path == "body.metadata.user_id#session_id" {
			continue
		}
		t.Errorf("反推的交互式本机请求体和真的不一样：%s", d)
	}
}
