package main

import (
	"errors"
	"testing"

	"rosetta/app"
	"rosetta/official"
)

// rosetta official check 的参数：只有 check；多了、少了都是用法错误。
func TestOfficialCmdUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"check", "x"}, {"save"}, {"check", "--save", "y"}} {
		if err := officialCmd(args); !errors.Is(err, errUsage) {
			t.Errorf("%v：应回用法错误：%v", args, err)
		}
	}
}

// 契约：official.Defaults 里每个客户端都是 rosetta 照着组装请求的客户端（app.ClientVersion 查得到版本）。
// 客户端名两边要写同一种（客户端 ID，例 claude_code）；哪边改了名字这里会失败。
func TestOfficialDefaultsMatchRegistry(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range official.Defaults {
		if seen[s.Client] {
			t.Errorf("Defaults 里客户端 %s 重复", s.Client)
		}
		seen[s.Client] = true
		if v := app.ClientVersion(s.Client); v == "" {
			t.Errorf("没有平台模拟客户端 %s（app.ClientVersion 是空）：Defaults 和 reg.Platform.Client 写的名字对不上", s.Client)
		}
	}
}
