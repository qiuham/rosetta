# 客户端接入

客户端 ID 就是请求记录里的 `harness`。按入口匹配，不按 User-Agent 识别或改写客户端归属。协议编解码在 `sdk/format`，平台和账号不决定入口。

| 客户端 | ID | 默认请求路径（POST） |
|---|---|---|
| Claude Code | `claude_code` | `/v1/messages`、`/v1/messages/count_tokens` |
| Codex | `codex_cli` | `/v1/responses`、`/responses` |
| Antigravity CLI | `antigravity_cli` | `/v1/chat/completions`、`/chat/completions` |

每个客户端用 `reg.Client` 静态登记。`clients.<客户端>` 的 `paths`、`key_from`、`models_paths` 覆盖内置默认值，例如：

```yaml
clients:
  codex_cli:
    paths: [POST /v1/responses, POST /responses]
    key_from:
      - {header: Authorization, scheme: Bearer}
      - {header: X-Api-Key}
    models_paths: [GET /v1/models, GET /models]
```

`app/clients.go` 按声明顺序建入口；重复路径、管理和网关保留路径、未声明的设置会让整份配置加载失败。模型列表允许多个客户端共用同一地址，此时由 `convert.ModelLister.Match` 决定列表的回复格式。入口设置支持热加载，修改方式见 [宿主层](host.md) 第二十五节。
