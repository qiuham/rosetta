package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// 余额查询（名字暂定，v4-billing，用户 11-27 提）：API key 号查平台账户余额的接口。
//
// 转换器的选项 balance（例 deepseek 三种格式的转换器都有，默认值在转换器的 official.yaml，照平台官方文档；v5-deepseek 起不在平台上）。
// 路径是空串时这个号没有余额查询，网页不显示“查询额度”。
// 请求固定是 GET {地址的协议和主机}{路径}，头 Authorization: Bearer {key}、Accept: application/json（DeepSeek 官方文档的写法，
// executor/deepseek balance.go）。
//
// 例：DeepSeek {path: /user/balance, field: balance_infos.0.total_balance, currency_field: balance_infos.0.currency, currency: CNY}。

// BalanceQuery 是余额查询的选项。
type BalanceQuery struct {
	// Path 是余额接口：接在号地址的协议和主机后面（例 /user/balance）；写完整的 https://… 时直接用它。
	Path string `yaml:"path" jsonschema:"title=余额接口,description=例 /user/balance"`
	// Field 是回复里余额的取法：点分的字段路径，数组写下标；可以写“甲 - 乙”（两个字段相减）。
	// 例 balance_infos.0.total_balance；data.total_credits - data.total_usage。值是数或数字字符串。
	Field string `yaml:"field" jsonschema:"title=余额字段,description=点分路径，可写 a - b"`
	// Currency 是币种（ISO 4217，例 CNY、USD）；回复里有币种字段时写 CurrencyField，读到的优先。
	Currency      string `yaml:"currency" jsonschema:"title=币种,description=例 CNY、USD"`
	CurrencyField string `yaml:"currency_field" jsonschema:"title=币种字段,description=读到时优先于币种"`
	// WarnBelow、LowBelow 是余额偏低（标黄）、余额不足（标红）的界线：余额低于它时标色。0 不标。
	WarnBelow float64 `yaml:"warn_below" jsonschema:"title=余额偏低,description=低于此值标黄"`
	LowBelow  float64 `yaml:"low_below" jsonschema:"title=余额不足,description=低于此值标红"`
	// Every 是后台自动查余额的间隔（秒）：存的余额比这旧就再查一次，新加、新导入的号没存过，半分钟内查（app/balance.go）。
	// 0 不自动查，只手动查。上游的回复里没有余额（DeepSeek 两种接口的回复头和正文 11-29 实测都没有），只能定时查。
	Every int `yaml:"every" jsonschema:"title=自动查询间隔（秒）,description=0 表示只手动查"`
}

// BalanceOptions 由带余额查询的选项结构实现（例 转换器 deepseek 的三个转换器）。
type BalanceOptions interface{ BalanceOptions() *BalanceQuery }

// URL 是号地址 base 下的余额接口地址：取 base 的协议和主机，接上 Path。Path 是完整地址时直接用。
// 例：base https://api.deepseek.com/anthropic、Path /user/balance → https://api.deepseek.com/user/balance。
func (q BalanceQuery) URL(base string) (string, error) {
	if strings.HasPrefix(q.Path, "https://") || strings.HasPrefix(q.Path, "http://") {
		return q.Path, nil
	}
	scheme, rest, ok := strings.Cut(base, "://")
	if !ok || rest == "" {
		return "", fmt.Errorf("地址 %q 格式错误", base)
	}
	host, _, _ := strings.Cut(rest, "/")
	return scheme + "://" + host + "/" + strings.TrimLeft(q.Path, "/"), nil
}

// Parse 从回复正文读余额和币种。字段没有、不是数时返回错误。
func (q BalanceQuery) Parse(body []byte) (float64, string, error) {
	var v any
	d := json.NewDecoder(strings.NewReader(string(body)))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return 0, "", errors.New("回复不是 JSON")
	}
	if q.Field == "" {
		return 0, "", errors.New("未设置余额字段")
	}
	total := 0.0
	for i, part := range strings.Split(q.Field, " - ") {
		x, err := number(lookup(v, strings.TrimSpace(part)))
		if err != nil {
			return 0, "", fmt.Errorf("回复里的 %s %w", strings.TrimSpace(part), err)
		}
		if i == 0 {
			total = x
		} else {
			total -= x
		}
	}
	cur := q.Currency
	if q.CurrencyField != "" {
		if s, ok := lookup(v, q.CurrencyField).(string); ok && s != "" {
			cur = s
		}
	}
	return total, strings.ToUpper(cur), nil
}

// lookup 按点分路径取值；数组的段写下标。取不到时返回 nil。
func lookup(v any, path string) any {
	for seg := range strings.SplitSeq(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[seg]
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(x) {
				return nil
			}
			v = x[i]
		default:
			return nil
		}
	}
	return v
}

// number 把数或数字字符串（例 DeepSeek 的 "110.00"）读成数。
func number(v any) (float64, error) {
	switch x := v.(type) {
	case json.Number:
		return x.Float64()
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, errors.New("不是数")
		}
		return f, nil
	case nil:
		return 0, errors.New("没有值")
	}
	return 0, errors.New("不是数")
}
