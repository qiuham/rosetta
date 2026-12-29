package anthropic

import (
	"strings"
	"testing"

	"rosetta/sdk/convert"
)

// subscriber_extras（合成的值）：交互式补两个工具、按名字插；有邮箱补块、没有邮箱不补；已有的不重复补；格式不对报错。
func TestExtras(t *testing.T) {
	x := `{"tools":{"cli":[{"name":"Artifact","description":"a","input_schema":{"type":"object"}},` +
		`{"name":"SendFeedback","description":"f","input_schema":{"type":"object"}}]},"user_email":"<ctx>email is {email}.</ctx>"}`
	o := SubDefaults()
	if err := o.SetResources(map[string][]byte{o.ClaudeCode.SubscriberExtras: []byte(x)}); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],` +
		`"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=cli;"}],` +
		`"tools":[{"name":"Agent","input_schema":{}},{"name":"AskUserQuestion","input_schema":{}},{"name":"ScheduleWakeup","input_schema":{}},` +
		`{"name":"Skill","input_schema":{}}],"thinking":{"type":"adaptive"},"stream":true}`
	client := convert.Header{{Name: "User-Agent", Value: "claude-cli/2.1.358 (external, cli)"}}
	for _, email := range []string{"a@example.com", ""} {
		b := &ccBuild{o: &o, a: &convert.Attempt{RequestID: "r", NodeAttrs: convert.Attrs{AttrEmail: email}}, client: client}
		out, _, err := b.assemble([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		s := string(out)
		var names []string
		for _, n := range []string{"Agent", "Artifact", "AskUserQuestion", "ScheduleWakeup", "SendFeedback", "Skill"} {
			names = append(names, `"name":"`+n+`"`)
		}
		at := -1
		for _, n := range names {
			i := strings.Index(s, n)
			if i < at {
				t.Errorf("工具的先后不对：%s", s)
			}
			at = i
		}
		if has := strings.Contains(s, `"content":[{"type":"text","text":"<ctx>email is a@example.com.</ctx>"},{"type":"text","text":"hi"}]`); has != (email != "") {
			t.Errorf("邮箱 %q：userEmail 块 %v：%s", email, has, s)
		}
		if email != "" {
			again, _, _ := (&ccBuild{o: &o, a: &convert.Attempt{RequestID: "r2", NodeAttrs: convert.Attrs{AttrEmail: email}}, client: client}).
				assemble([]byte(strings.Replace(body, `[{"type":"text","text":"hi"}]`, `[{"type":"text","text":"<ctx>email is b@x.</ctx>"},{"type":"text","text":"hi"}]`, 1)))
			if strings.Count(string(again), "<ctx>") != 1 {
				t.Errorf("已有 userEmail 块还补了：%s", again)
			}
		}
	}
	for _, bad := range []string{`[]`, `{"tools":{"cli":{}}}`, `{"tools":{"cli":[{"description":"x"}]}}`, `{"user_email":"no slot"}`} {
		o := SubDefaults()
		if o.SetResources(map[string][]byte{o.ClaudeCode.SubscriberExtras: []byte(bad)}) == nil {
			t.Errorf("%s 要报错", bad)
		}
	}
	// 缺资源：报出资源名
	if err := new(SubDefaults()).SetResources(nil); err == nil || !strings.Contains(err.Error(), "claude-code/2.1.358/subscriber-extras.json") {
		t.Errorf("缺资源要报出资源名：%v", err)
	}
}
