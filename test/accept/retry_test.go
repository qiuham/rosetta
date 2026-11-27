package accept_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"rosetta/testsupport/fakecodex"
)

// 验收第 3 条：每次重试都从客户端请求重新转换。选项 system_prompt.prepend 每转一次就在系统提示前面加一段，
// 要是在上一次的结果上接着改，就会越加越多；第 1 次 401（刷新令牌后同号重试）、第 2 次 429（换号）、第 3 次成功，
// 3 次发出的请求里这一段都只出现一次。同一个会话粘在哪个号上由散列定，所以只查前两次同号、第 3 次换了号。
func TestRetryReconverts(t *testing.T) {
	e := newEnv(t, envOpt{accounts: []string{"cx01", "cx02"}, options: "system_prompt: {prepend: [标记-prepend]}"})
	e.fc.Push(fakecodex.Unauthorized(),
		fakecodex.UsageLimit(http.StatusTooManyRequests, time.Now().Add(time.Hour), 0),
		fakecodex.Text("resp_1", "好的。"))
	e.fc.PushToken(fakecodex.Token("test-access-new", "test-refresh-new", "acct-new", time.Hour))
	m := stream(t, e.post(synthBody(t, "claude-sonnet-4-5")))
	if len(m.Content) != 1 || m.Content[0].Text != "好的。" {
		t.Fatalf("回复：%+v", m)
	}
	reqs := e.responses()
	if len(reqs) != 3 {
		t.Fatalf("上游应该收到 3 个请求，收到 %d 个", len(reqs))
	}
	first := bearerOf(reqs[0])
	if bearerOf(reqs[1]) != "test-access-new" {
		t.Errorf("第 2 次应该是刷新后同号重试")
	}
	t.Run("换号以后用新号的凭据", func(t *testing.T) {
		if third := bearerOf(reqs[2]); third == first || third == "test-access-new" {
			t.Errorf("第 3 次应该换另一个号、用它自己的令牌")
		}
	})
	for i, r := range reqs {
		if len(r.Body) == 0 {
			continue // WebSocket 握手就回了 401：这次尝试没发请求帧
		}
		ins, _ := officialSystem(upBody(t, r)).(string)
		if n := strings.Count(ins, "标记-prepend"); n != 1 {
			t.Errorf("第 %d 次尝试：标记-prepend 出现 %d 次，想要 1 次", i+1, n)
		}
		t.Logf("第 %d 次尝试 系统提示 = %q", i+1, ins)
	}
}
