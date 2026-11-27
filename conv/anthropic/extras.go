package anthropic

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"rosetta/sdk/jsonv"
)

// 订阅登录的 Claude Code 才发、用 key 登录时不发的客户端内容（样本 p-local-key、tui-local-key 对 p-local、tui-local；
// 11-24 用户定：照 OAuth 直连官方的样本补上）：
//   - 工具：交互式（cc_entrypoint=cli）多 Artifact、SendFeedback、ShareOnboardingGuide，claude -p（sdk-cli）多
//     ShareOnboardingGuide（样本 tui-unset、p-unset）；
//   - 第一条用户消息开头的 userEmail 上下文块，邮箱用上游号自己的（AttrEmail：profile 存下的、导入时写的或账号层覆盖的；
//     号没有邮箱时不补这块）。
//
// claude.ai 连接器的工具不补。客户端调到补上的工具时（它自己没有）回 is_error 的 tool_result
// （"No such tool available: Artifact …"）接着跑，不会坏（11-24 用 2.1.331 对本机假上游验过：claude -p 和交互式都是）。
// 只补主请求、下一句建议（带完整历史、工具表的两种）；子代理、起标题、额度探测不补（推断：子代理的工具表官方样本里没有）。
//
// 内容是官方提示原文，不进仓库：选项 claude_code.subscriber_extras（暂定）写资源名（第 1 层默认
// claude-code/2.1.331/subscriber-extras.json），原文是配置目录 resources/ 下的这个文件，运维用 scripts/cc-subscriber-extras.py
// 从自己录的官方样本生成；加载配置时读，缺了加载报错（设计稿 6.4“私有的长文本放哪”）。文件的格式：
//
//	{"tools": {"cli": [<工具定义>…], "sdk-cli": [<工具定义>…]}, "user_email": "<块的文字，邮箱写成 {email}>"}
//
// 工具定义照样本原样（name、description、input_schema 的键和先后），不带 eager_input_streaming（网关自己加）。
//
// 三样内容也能在选项里改（11-27 用户定）：claude_code.extra_tools_cli、extra_tools_sdk（工具定义的 JSON 数组）、
// user_email_block（含 {email}）。空着用资源里的原文；写了就用写的（Originals 交出原文给网页“载入原文”）。
type extras struct {
	tools     map[string][]*jsonv.Node // cc_entrypoint → 要有的工具
	userEmail string                   // 含 {email}
	raw       map[string]string        // 原文（网页看的写法）：选项字段名 → 文字
}

const emailSlot = "{email}"

// 入口（cc_entrypoint）和它的工具在选项里的字段。
const (
	epCLI = "cli"
	epSDK = "sdk-cli"
)

// parseExtras 读 subscriber_extras（见上）。
func parseExtras(b []byte) (*extras, error) {
	n, err := jsonv.Parse(b)
	if err != nil || n.Kind() != jsonv.KindObject {
		return nil, errors.New("claude_code.subscriber_extras 要是 JSON 对象")
	}
	x := &extras{tools: map[string][]*jsonv.Node{}, raw: map[string]string{}}
	if t := n.Get("tools"); t != nil {
		if t.Kind() != jsonv.KindObject {
			return nil, errors.New("claude_code.subscriber_extras.tools 要是对象（键是 cc_entrypoint）")
		}
		for i := range t.Len() {
			ep, defs := t.Key(i), t.Index(i)
			if x.tools[ep], err = parseTools("claude_code.subscriber_extras.tools."+ep, defs); err != nil {
				return nil, err
			}
		}
	}
	if e := n.Get("user_email"); e != nil {
		x.userEmail = str(e)
		if !strings.Contains(x.userEmail, emailSlot) {
			return nil, errors.New("claude_code.subscriber_extras.user_email 里要有 {email}")
		}
		x.raw["user_email_block"] = x.userEmail
	}
	var raw struct {
		Tools map[string]json.RawMessage `json:"tools"`
	}
	if json.Unmarshal(b, &raw) == nil {
		for ep, field := range map[string]string{epCLI: "extra_tools_cli", epSDK: "extra_tools_sdk"} {
			var buf bytes.Buffer
			if json.Indent(&buf, raw.Tools[ep], "", "  ") == nil {
				x.raw[field] = buf.String()
			}
		}
	}
	return x, nil
}

// parseTools 读工具定义的数组（每项是带 name 的对象）。
func parseTools(field string, defs *jsonv.Node) ([]*jsonv.Node, error) {
	if defs == nil || defs.Kind() != jsonv.KindArray {
		return nil, fmt.Errorf("%s 要是数组", field)
	}
	var out []*jsonv.Node
	for j := range defs.Len() {
		d := defs.Index(j)
		if d.Kind() != jsonv.KindObject || str(d.Get("name")) == "" {
			return nil, fmt.Errorf("%s[%d] 要是带 name 的工具定义", field, j)
		}
		out = append(out, d)
	}
	return out, nil
}

// parseExtraFields 读选项里写的三样（extra_tools_cli、extra_tools_sdk、user_email_block）；没写的不管。
// 工具的 JSON 先压紧（网页上的原文是缩进的写法），载入原文不改就和资源发出的字节相同。
func (cc *CCValues) parseExtraFields() error {
	cc.own = nil
	if cc.ExtraToolsCLI == "" && cc.ExtraToolsSDK == "" && cc.UserEmailBlock == "" {
		return nil
	}
	x := &extras{tools: map[string][]*jsonv.Node{}}
	var errs []error
	for _, f := range []struct{ ep, field, text string }{{epCLI, "extra_tools_cli", cc.ExtraToolsCLI}, {epSDK, "extra_tools_sdk", cc.ExtraToolsSDK}} {
		if f.text == "" {
			continue
		}
		var buf bytes.Buffer
		if err := json.Compact(&buf, []byte(f.text)); err != nil {
			errs = append(errs, fmt.Errorf("claude_code.%s 要是 JSON 数组：%w", f.field, err))
			continue
		}
		n, err := jsonv.Parse(buf.Bytes())
		if err == nil {
			x.tools[f.ep], err = parseTools("claude_code."+f.field, n)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	if cc.UserEmailBlock != "" && !strings.Contains(cc.UserEmailBlock, emailSlot) {
		errs = append(errs, errors.New("claude_code.user_email_block 里要有 {email}"))
	}
	x.userEmail = cc.UserEmailBlock
	if err := errors.Join(errs...); err != nil {
		return err
	}
	cc.own = x
	return nil
}

// effectiveExtras 是生效的三样：选项里写了的用写的，别的用资源的。都没有时 nil。
func (cc *CCValues) effectiveExtras() *extras {
	res, own := cc.extras, cc.own
	if own == nil {
		return res
	}
	x := &extras{tools: map[string][]*jsonv.Node{}}
	if res != nil {
		x.userEmail = res.userEmail
		for ep, t := range res.tools {
			x.tools[ep] = t
		}
	}
	for ep, t := range own.tools {
		x.tools[ep] = t
	}
	if own.userEmail != "" {
		x.userEmail = own.userEmail
	}
	return x
}

// addExtras 给 key 登录的 Claude Code 的请求补上订阅登录才有的工具、userEmail 块（见文件开头）。已经有的不补（订阅登录的客户端
// 原样）。在算 thread 之前补：每个请求补得一样，历史的前缀照样对得上。
func (b *ccBuild) addExtras(n *jsonv.Node) *jsonv.Node {
	x := b.o.ClaudeCode.effectiveExtras() // 没经业务包加载资源、选项里也没写的（转换器的单测）没有
	if x == nil || b.cloaked || b.class != classMain && b.class != classFollowup {
		return n
	}
	if defs := x.tools[b.billing.entrypoint]; len(defs) > 0 {
		if tl := n.Get("tools"); tl != nil && tl.Kind() == jsonv.KindArray && tl.Len() > 0 {
			n = n.SetKey("tools", insertTools(tl, defs))
		}
	}
	if email := b.a.NodeAttrs[AttrEmail]; email != "" && x.userEmail != "" {
		if ms := n.Get("messages"); ms != nil && ms.Kind() == jsonv.KindArray && ms.Len() > 0 {
			if m := withEmailBlock(ms.Index(0), x.userEmail, email); m != nil {
				n = n.SetKey("messages", ms.SetIndex(0, m))
			}
		}
	}
	return n
}

// insertTools 把客户端没有的工具插进去：官方的工具表按名字排（Agent、Artifact、AskUserQuestion、Bash…；
// DeferredToolPlaceholder、Write、服务端工具在最后），每个插在第一个名字比它大的工具前面，没有就放最后。
// 例：[Agent, AskUserQuestion, …, ScheduleWakeup, Skill] 插 Artifact、SendFeedback →
// [Agent, Artifact, AskUserQuestion, …, ScheduleWakeup, SendFeedback, Skill]。
func insertTools(tl *jsonv.Node, defs []*jsonv.Node) *jsonv.Node {
	out := make([]*jsonv.Node, 0, tl.Len()+len(defs))
	have := map[string]bool{}
	for i := range tl.Len() {
		out = append(out, tl.Index(i))
		have[str(tl.Index(i).Get("name"))] = true
	}
	added := false
	for _, d := range defs {
		name := str(d.Get("name"))
		if have[name] {
			continue
		}
		at := len(out)
		for i, t := range out {
			if t.Get("type") == nil && str(t.Get("name")) > name {
				at = i
				break
			}
		}
		out = append(out[:at], append([]*jsonv.Node{d}, out[at:]...)...)
		have[name], added = true, true
	}
	if !added {
		return tl
	}
	return jsonv.NewArray(out)
}

// withEmailBlock 是第一条用户消息开头加上 userEmail 块（{"type":"text","text":…}）的样子；不是用户消息、内容不是数组、
// 已经有这一块时返回 nil。
func withEmailBlock(m *jsonv.Node, tmpl, email string) *jsonv.Node {
	c := m.Get("content")
	if str(m.Get("role")) != "user" || c == nil || c.Kind() != jsonv.KindArray {
		return nil
	}
	head, _, _ := strings.Cut(tmpl, emailSlot)
	if c.Len() > 0 && strings.HasPrefix(str(c.Index(0).Get("text")), head) {
		return nil
	}
	blk := jsonv.NewObject([]string{"type", "text"}, []*jsonv.Node{jsonv.NewString("text"),
		jsonv.NewString(strings.ReplaceAll(tmpl, emailSlot, email))})
	vals := make([]*jsonv.Node, 0, c.Len()+1)
	vals = append(vals, blk)
	for i := range c.Len() {
		vals = append(vals, c.Index(i))
	}
	return m.SetKey("content", jsonv.NewArray(vals))
}
