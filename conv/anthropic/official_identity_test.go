package anthropic_test

import (
	"encoding/json"
	"testing"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/testkit"
)

// TestOfficialOwnIdentity：metadata.user_id 的 device_id、account_uuid 来自上游号本身（节点的凭据 Attrs），同号内每个请求都一样；
// session_id 照客户端的（Claude 入口）。查 claude -p 的工具两段、交互式本机样本的 6 个请求、Responses 入口的两轮。
func TestOfficialOwnIdentity(t *testing.T) {
	var all []*testkit.Wire
	var clients []string
	_, ours, _ := sendChain(t, chain{parts: []string{"p-unset", "tool"}}, nil)
	all = append(all, ours...)
	_, _, raw, _ := sendTUI(t, oauthTUI)
	all = append(all, raw...)
	for range len(ours) + len(raw) {
		clients = append(clients, "client")
	}
	_, rs, _ := sendRespChain(t, chain{parts: []string{"p-unset", "two-turn"}, reqs: []string{"run-1/011-v1_messages", "run-2/015-v1_messages"}})
	all = append(all, rs...)
	for range rs {
		clients = append(clients, "")
	}
	n := 0
	for i, w := range all {
		b, err := jsonv.Parse(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		uid := b.Get("metadata").Get("user_id")
		if uid == nil {
			continue // 额度探测等没有 metadata 的不算（有的话也一样换）
		}
		var u map[string]string
		if err := json.Unmarshal([]byte(uid.Str()), &u); err != nil {
			t.Fatal(err)
		}
		if u["device_id"] != ownDevice || u["account_uuid"] != ownAccount {
			t.Errorf("第 %d 个请求：device_id、account_uuid 要是上游号自己的", i+1)
		}
		if clients[i] != "" && u["session_id"] != w.Header.Get("X-Claude-Code-Session-Id") {
			t.Errorf("第 %d 个请求：session_id 要照客户端的", i+1)
		}
		n++
	}
	if n == 0 {
		t.Skip("没有官方样本：没验证")
	}
}
