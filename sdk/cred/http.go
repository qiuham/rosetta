package cred

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// 执行器共用的发请求的部分：发 Build 构造的请求、拉 JSON。连接池由调用方的 client 带（NewClient）。

// maxJSONBody 是 GetJSON 读回复体的上限：8 MB（Codex 的真模型清单约 100 KB）。
const maxJSONBody = 8 << 20

// GetJSON 发 GET，回 200 时把回复体解进 out。错误文字只带地址（去掉查询串，不含令牌）、状态码和回复体开头 300 字节。
func GetJSON(ctx context.Context, client *http.Client, u string, h http.Header, out any) error {
	b, err := GetBody(ctx, client, u, h)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("GET %s 的回复不是想要的 JSON：%w", noQuery(u), err)
	}
	return nil
}

// GetBody 发 GET，回 200 时返回回复体。错误文字同 GetJSON。
func GetBody(ctx context.Context, client *http.Client, u string, h http.Header) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if h != nil {
		req.Header = h
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody))
	if err != nil {
		return nil, fmt.Errorf("GET %s 回复没读完：%w", noQuery(u), err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s 回 %d：%s", noQuery(u), resp.StatusCode, head(b))
	}
	return b, nil
}

// noQuery 去掉地址里的查询串，错误文字短一点。
func noQuery(u string) string {
	s, _, _ := strings.Cut(u, "?")
	return s
}

// head 是回复体的开头 300 字节，写进错误文字。
func head(b []byte) string {
	const n = 300
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	return string(b)
}
