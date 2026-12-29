package anthropic_test

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"rosetta/conv/anthropic"
	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/testkit"
)

// 用 key 登录的 Claude Code（rosetta 的真实用户：ANTHROPIC_API_KEY=<rosetta key>）指向本机时发的样子。样本 p-local-key、
// tui-local-key（11-24 用 2.1.331 对本机假上游录，0 个真实请求）对 OAuth 登录的 p-local、tui-local 多出的差别：
//   - 头：x-api-key 代替 Authorization（位置在 anthropic-version 后面）；anthropic-beta 少 loginBetas 这 4 个；
//   - 缓存标记都不写 ttl（OAuth 登录的写 "ttl":"1h"）；
//   - 客户端的内容：没有 userEmail 上下文块、Artifact、SendFeedback、ShareOnboardingGuide 三个工具（keyInput 去掉）；
//     没有 claude.ai 连接器的工具（role=system 消息里的 tool_addition 块、宣布它们的文字块）；消息里只在最后一块带缓存标记
//     （keyClient 去掉）；
//   - 没有额度探测、下一句建议（起标题有）。
// 网关补回头、缓存标记（official.go firstPartyBetas、assemble.go cacheTTL）、三个工具和 userEmail 块（extras.go，选项
// subscriber_extras 从官方样本抽：keyOpts）；连接器的工具、缓存标记的个数不补，第四关的答案先去掉它们（keyClient）。

// loginBetas 是 key 登录时比 OAuth 登录（都指向本机）少的 beta。
var loginBetas = []string{"oauth-2025-04-20", "inline-tools-2026-09-15", "advisor-tool-2026-03-01", "extended-cache-ttl-2025-04-11"}

// keyOnlyTools 是 OAuth 登录的客户端才有的工具（key 登录的样本没有）。
var keyOnlyTools = []string{"Artifact", "SendFeedback", "ShareOnboardingGuide"}

const (
	userEmailCtx = "<system-reminder>\nAs you answer the user's questions, you can use the following context:\n# userEmail"
	connectorsTo = "The following tools just became available"
)

// keyHeaders 是 key 登录的客户端发到本机的头：localHeaders 再去掉 loginBetas，加 x-api-key（rosetta 的 key，核心不转）。
func keyHeaders(off convert.Header) http.Header {
	h := localHeaders(off)
	var keep []string
	for _, b := range strings.Split(h.Get("Anthropic-Beta"), ",") {
		if !contains(loginBetas, b) {
			keep = append(keep, b)
		}
	}
	h.Set("Anthropic-Beta", strings.Join(keep, ","))
	h.Set("X-Api-Key", "rk-test")
	return h
}

// keyBody 是 key 登录的客户端发到本机的请求体：localBody 再去掉缓存标记的 ttl。body 要先过 keyClient、keyInput。
func keyBody(t *testing.T, body []byte, c *conv) []byte {
	t.Helper()
	n, err := jsonv.Parse(localBody(t, body, c))
	if err != nil {
		t.Fatal(err)
	}
	strip := func(a *jsonv.Node) *jsonv.Node {
		if a == nil || a.Kind() != jsonv.KindArray {
			return a
		}
		vals := make([]*jsonv.Node, a.Len())
		for i := range a.Len() {
			b := a.Index(i)
			if cc := b.Get("cache_control"); cc != nil {
				b = b.SetKey("cache_control", cc.DelKey("ttl"))
			}
			vals[i] = b
		}
		return jsonv.NewArray(vals)
	}
	for _, k := range []string{"system", "tools"} {
		if v := n.Get(k); v != nil && v.Kind() == jsonv.KindArray {
			n = n.SetKey(k, strip(v))
		}
	}
	if ms := n.Get("messages"); ms != nil {
		vals := make([]*jsonv.Node, ms.Len())
		for i := range ms.Len() {
			m := ms.Index(i)
			if c := m.Get("content"); c != nil && c.Kind() == jsonv.KindArray {
				m = m.SetKey("content", strip(c))
			}
			vals[i] = m
		}
		n = n.SetKey("messages", jsonv.NewArray(vals))
	}
	return n.Encode(nil)
}

// keyClient 是官方请求去掉网关不补的、key 登录的客户端不发的内容（连接器的工具、多的缓存标记，见文件开头）：第四关拿它当
// 答案，反推 key 登录的输入也从它出发（再过 keyInput）。
func keyClient(t *testing.T, w *testkit.Wire) *testkit.Wire {
	t.Helper()
	n, err := jsonv.Parse(w.Body)
	if err != nil || n.Kind() != jsonv.KindObject {
		return w
	}
	if tl := n.Get("tools"); tl != nil && tl.Kind() == jsonv.KindArray {
		var vals []*jsonv.Node
		for i := range tl.Len() {
			if x := tl.Index(i); !(x.Get("type") == nil && str(x.Get("name")) == "RemoteTrigger") {
				vals = append(vals, x)
			}
		}
		n = n.SetKey("tools", jsonv.NewArray(vals))
	}
	if ms := n.Get("messages"); ms != nil && ms.Kind() == jsonv.KindArray {
		n = n.SetKey("messages", keyMessages(ms))
	}
	c := *w
	c.Body = n.Encode(nil)
	return &c
}

// keyMessages：去掉连接器的工具（tool_addition 和宣布它们的文字），空了的消息整条去掉；role=system 的消息只剩
// 一块文字时写成字符串；缓存标记只留一个，放在最后一条消息的最后一块（照官方原来的标记）。
func keyMessages(ms *jsonv.Node) *jsonv.Node {
	var mark *jsonv.Node
	var out []*jsonv.Node
	for i := range ms.Len() {
		m := ms.Index(i)
		c := m.Get("content")
		if c == nil || c.Kind() != jsonv.KindArray {
			out = append(out, m)
			continue
		}
		var keep []*jsonv.Node
		for j := range c.Len() {
			b := c.Index(j)
			if cc := b.Get("cache_control"); cc != nil {
				mark, b = cc, b.DelKey("cache_control")
			}
			if !keyOnlyBlock(str(m.Get("role")), b) {
				keep = append(keep, b)
			}
		}
		if len(keep) > 0 {
			out = append(out, m.SetKey("content", jsonv.NewArray(keep)))
		}
	}
	return jsonv.NewArray(placeMark(out, mark))
}

// placeMark 把缓存标记放在最后一条消息的最后一块；别的 role=system 消息只剩一块文字时写成字符串（客户端的写法）。
func placeMark(out []*jsonv.Node, mark *jsonv.Node) []*jsonv.Node {
	for i, m := range out {
		c := m.Get("content")
		switch {
		case i == len(out)-1 && mark != nil && c.Kind() == jsonv.KindArray:
			k := c.Len() - 1
			out[i] = m.SetKey("content", c.SetIndex(k, c.Index(k).SetKey("cache_control", mark)))
		case str(m.Get("role")) == "system" && c.Kind() == jsonv.KindArray && c.Len() == 1 && str(c.Index(0).Get("type")) == "text":
			out[i] = m.SetKey("content", c.Index(0).Get("text"))
		}
	}
	return out
}

// keyOnlyBlock 报告消息里的这一块是 OAuth 登录的客户端才发、网关不补的（claude.ai 连接器的工具和宣布它们的文字）。
func keyOnlyBlock(role string, b *jsonv.Node) bool {
	typ, text := str(b.Get("type")), str(b.Get("text"))
	return role == "system" && (typ == "tool_addition" || typ == "text" && strings.HasPrefix(text, connectorsTo))
}

// keyInput 是 key 登录的客户端发的内容：keyClient 的结果再去掉三个工具（keyOnlyTools）和第一条用户消息开头的 userEmail 块
// （网关补回的两样）。
func keyInput(t *testing.T, w *testkit.Wire) *testkit.Wire {
	t.Helper()
	n, err := jsonv.Parse(w.Body)
	if err != nil || n.Kind() != jsonv.KindObject {
		return w
	}
	if tl := n.Get("tools"); tl != nil && tl.Kind() == jsonv.KindArray {
		var vals []*jsonv.Node
		for i := range tl.Len() {
			if x := tl.Index(i); !(x.Get("type") == nil && (contains(keyOnlyTools, str(x.Get("name"))) || str(x.Get("name")) == "RemoteTrigger")) {
				vals = append(vals, x)
			}
		}
		n = n.SetKey("tools", jsonv.NewArray(vals))
	}
	if ms := n.Get("messages"); ms != nil && ms.Len() > 0 {
		m := ms.Index(0)
		if c := m.Get("content"); c != nil && c.Kind() == jsonv.KindArray && c.Len() > 0 &&
			strings.HasPrefix(str(c.Index(0).Get("text")), userEmailCtx) {
			var rest []*jsonv.Node
			for i := 1; i < c.Len(); i++ {
				rest = append(rest, c.Index(i))
			}
			n = n.SetKey("messages", ms.SetIndex(0, m.SetKey("content", jsonv.NewArray(rest))))
		}
	}
	c := *w
	c.Body = n.Encode(nil)
	return &c
}

// sampleEmail 是官方样本里打了码的邮箱（样本的邮箱换成了它）：测试里当上游号的邮箱，补出的块和样本逐字相同。
const sampleEmail = "<REDACTED:len26>"

// keyOpts 是 key 登录用的选项：subscriber_extras 从官方样本抽（照 scripts/cc-subscriber-extras.py 的做法）——交互式的
// 三个工具取 tui-unset/two-turn/023，claude -p 的取 p-unset/plain/027，userEmail 块取 p-unset/plain/027 第一条用户消息的
// 第一块（邮箱换成 {email}）。工具去掉 eager_input_streaming（网关自己加）。
func keyOpts(t *testing.T) *anthropic.SubOptions {
	t.Helper()
	pick := func(file string, parts ...string) []string {
		var out []string
		n := jsonv.MustParse(string(loadReq(t, file, parts...).wire.Body))
		tl := n.Get("tools")
		for i := range tl.Len() {
			if x := tl.Index(i); contains(keyOnlyTools, str(x.Get("name"))) {
				out = append(out, string(x.DelKey("eager_input_streaming").Encode(nil)))
			}
		}
		return out
	}
	p := jsonv.MustParse(string(loadReq(t, "027-v1_messages", "p-unset", "plain").wire.Body))
	email := str(p.Get("messages").Index(0).Get("content").Index(0).Get("text"))
	if !strings.HasPrefix(email, userEmailCtx) || !strings.Contains(email, sampleEmail) {
		t.Fatal("p-unset/plain/027 第一条用户消息的第一块不是 userEmail 块")
	}
	x := `{"tools":{"cli":[` + strings.Join(pick("023-v1_messages", "tui-unset", "two-turn"), ",") + `],"sdk-cli":[` +
		strings.Join(pick("027-v1_messages", "p-unset", "plain"), ",") + `]},"user_email":` +
		string(jsonv.NewString(strings.ReplaceAll(email, sampleEmail, "{email}")).Encode(nil)) + `}`
	o := anthropic.SubDefaults()
	if err := o.SetResources(map[string][]byte{o.ClaudeCode.SubscriberExtras: []byte(x)}); err != nil {
		t.Fatal(err)
	}
	return &o
}

// keyChains 是 key 登录的 claude -p 对话（输入从 p-unset 反推）。
func keyChains() []chain {
	return []chain{
		{parts: []string{"p-unset", "plain"}, key: true},
		{parts: []string{"p-unset", "tool"}, key: true},
		{parts: []string{"p-unset", "two-turn"}, reqs: []string{"run-1/011-v1_messages", "run-2/015-v1_messages"},
			gaps: []time.Duration{0, 10 * time.Minute}, key: true},
	}
}

// TestOfficialKey：key 登录的 claude -p（plain、tool、two-turn），网关发出的和官方的（去掉客户端内容）允许清单外 0 差异。
func TestOfficialKey(t *testing.T) {
	r := rules(t)
	for _, c := range keyChains() {
		offs, ours, names := sendChain(t, c, keyOpts(t))
		for i := range offs {
			var keep []testkit.Diff
			for _, x := range testkit.Compare(offs[i], ours[i], r) {
				if x.Kind != "允许清单这一行没用上" {
					keep = append(keep, x)
				}
			}
			report(t, "key:"+names[i], keep)
		}
	}
}

// TestLocalizeKeyMatchesLocal：key 登录的反推规则（keyClient、keyHeaders、keyBody）用在 p-unset 上，和真的 key 登录本机样本
// p-local-key 只差对话内容和编号：头名、顺序、beta、请求体的结构相同（照 TestLocalizeMatchesLocal）。
func TestLocalizeKeyMatchesLocal(t *testing.T) {
	for _, p := range [][2]string{{"p-unset/plain/027-v1_messages", "p-local-key/plain/000-local_v1_messages"},
		{"p-unset/tool/014-v1_messages", "p-local-key/tool/000-local_v1_messages"},
		{"p-unset/two-turn/run-1/011-v1_messages", "p-local-key/two-turn/run-1/000-local_v1_messages"}} {
		parts := strings.Split(p[0], "/")
		off := loadReq(t, parts[len(parts)-1], parts[:len(parts)-1]...)
		lp := strings.Split(p[1], "/")
		raw, err := os.ReadFile(ccDir(lp...) + ".req.wire")
		if err != nil {
			t.Skip("没有 key 登录的本机样本 p-local-key")
		}
		local, err := testkit.ParseWire(raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		if local.Body, err = os.ReadFile(ccDir(lp...) + ".req.body"); err != nil {
			t.Fatal(err)
		}
		kc := keyInput(t, keyClient(t, off.wire))
		kh := keyHeaders(kc.Header)
		var got convert.Header
		for _, f := range off.wire.Header {
			l := strings.ToLower(f.Name)
			switch {
			case contains(firstPartyHeaders, l) || l == "authorization":
				continue
			case l == "anthropic-beta":
				got = append(got, convert.Field{Name: f.Name, Value: kh.Get(f.Name)})
			default:
				got = append(got, f)
			}
			if l == "anthropic-version" {
				got = append(got, convert.Field{Name: "x-api-key", Value: "rk-0123456789abcdef0123456789abcdef01234567"})
			}
		}
		r := testkit.Rules{ShapeOnly: true, JSONStrings: []string{"body.metadata.user_id"}}
		lw := &testkit.Wire{Line: local.Line, Header: local.Header, Body: local.Body}
		gw := &testkit.Wire{Line: local.Line, Header: got, Body: keyBody(t, kc.Body, &conv{})}
		for _, d := range testkit.Compare(lw, gw, r) {
			if d.Path == "header.host" || d.Path == "header.content-length" || d.Path == "header.x-api-key" {
				continue // 本机地址、长度；key 打码了
			}
			t.Errorf("%s：反推的 key 登录本机形状和真的不一样：%s", p[1], d)
		}
		if b := kh.Get("Anthropic-Beta"); b != local.Header.Get("anthropic-beta") {
			t.Errorf("%s：anthropic-beta 反推得不对：\n%s\n%s", p[1], b, local.Header.Get("anthropic-beta"))
		}
	}
}

// keyTUI 是 key 登录的交互式本机样本：起标题、第 1 轮主请求（create）、第 2 轮主请求（continue）、工具结果（continue）。
// 回复是假上游回的（fake-upstream/）。
var keyTUI = tuiSet{dir: "tui-local-key", key: true, pairs: []tuiPair{
	{"turn1/L001-local_v1_messages", "turn1/fake-upstream/L001-local_v1_messages", "tui-unset/two-turn/022-v1_messages", false},
	{"turn1/L002-local_v1_messages", "turn1/fake-upstream/L002-local_v1_messages", "tui-unset/two-turn/023-v1_messages", false},
	{"turn2/L003-local_v1_messages", "turn2/fake-upstream/L003-local_v1_messages", "tui-unset/two-turn/026-v1_messages", false},
	{"turn2/L004-local_v1_messages", "turn2/fake-upstream/L004-local_v1_messages", "tui-unset/tool/023-v1_messages", false},
}}

// TestOfficialTUIKey：key 登录的交互式本机样本按结构和直连官方的（去掉客户端内容）比，允许清单外 0 差异；起标题换回官方的
// 模型；第 2 轮的 cc_prompt_index、cc_turn_index 是 2、2。
func TestOfficialTUIKey(t *testing.T) {
	offs, ours, raw, names := sendTUI(t, keyTUI)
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
	if !strings.Contains(string(raw[0].Body), `"model":"claude-haiku-5-5"`) {
		t.Errorf("%s：起标题要换成官方的模型", names[0])
	}
	for _, i := range []int{2, 3} {
		if !strings.Contains(string(raw[i].Body), "cc_prompt_index=2; cc_turn_index=2;") {
			t.Errorf("%s：billing 要有 cc_prompt_index=2; cc_turn_index=2;", names[i])
		}
	}
}

// TestOfficialTUIKeyCountTokens：key 登录的 /context 数 token（14 个），头和官方的前 14 个逐个比。
func TestOfficialTUIKeyCountTokens(t *testing.T) { countTokens(t, "tui-local-key", true) }
