import * as React from "react"
import { CheckIcon, CopyIcon } from "lucide-react"
import { toast } from "sonner"

import { Segmented } from "@/components/segmented"
import { Field, FieldLabel } from "@/components/ui/field"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"

/** 列表里的“使用密钥”：原文拿不回来（库里只有 sha256），填这个占位。 */
const secretPlaceholder = "<你的 API 密钥>"

type Client = "claude" | "codex" | "openai"
type Shell = "unix" | "powershell"
type Block = { title: string; text: string }

const clients = [
  { value: "claude", label: "Claude Code" },
  { value: "codex", label: "Codex CLI" },
  { value: "openai", label: "OpenAI 兼容" },
] as const
const shells = [
  { value: "unix", label: "macOS / Linux" },
  { value: "powershell", label: "Windows" },
] as const

/** 一条环境变量：macOS / Linux 写 export，Windows 写 PowerShell 的 $env:。 */
const env = (shell: Shell, name: string, value: string) => (shell === "unix" ? `export ${name}="${value}"` : `$env:${name}="${value}"`)

/**
 * 每个客户端要写的几段配置（照 sub2api frontend/src/components/keys/UseKeyModal.vue 的分法：环境变量、配置文件各一段）。
 * base 是本服务地址（不带末尾的 /），secret 是密钥原文或占位。模型名是例子：rosetta 按模型名找插件，写别家的模型就走别家。
 *   - Claude Code：先写 ~/.claude/settings.json 的 env（用户 11-27 定：配置文件为主，环境变量是“临时使用”）。ANTHROPIC_BASE_URL
 *     写根地址（Claude Code 自己加 /v1/messages）；密钥用 ANTHROPIC_AUTH_TOKEN（Authorization: Bearer 头，rosetta 也认），
 *     不用 ANTHROPIC_API_KEY（写在 settings.json 里时 Claude Code 首次启动会问要不要用这个 key）。
 *   - Codex CLI：自定义 model_provider，base_url 带 /v1（Codex 自己加 /responses），env_key 是装密钥的环境变量名。
 *   - OpenAI 兼容：base_url 带 /v1，Authorization: Bearer 密钥，发 /v1/chat/completions。
 */
function blocksOf(client: Client, shell: Shell, base: string, secret: string): Block[] {
  const win = shell === "powershell"
  switch (client) {
    case "claude":
      return [
        {
          title: win ? "%USERPROFILE%\\.claude\\settings.json" : "~/.claude/settings.json",
          text: `{
  "env": {
    "ANTHROPIC_BASE_URL": "${base}",
    "ANTHROPIC_AUTH_TOKEN": "${secret}"
  }
}`,
        },
        {
          title: "使用其他模型（可选，加进 env）",
          text: `"ANTHROPIC_MODEL": "gpt-6.2-sol",
"ANTHROPIC_DEFAULT_OPUS_MODEL": "gpt-6.2-sol",
"ANTHROPIC_DEFAULT_SONNET_MODEL": "gpt-6.2-sol",
"ANTHROPIC_DEFAULT_HAIKU_MODEL": "gpt-6.2-sol"`,
        },
        { title: "临时使用（环境变量）", text: [env(shell, "ANTHROPIC_BASE_URL", base), env(shell, "ANTHROPIC_AUTH_TOKEN", secret)].join("\n") },
      ]
    case "codex":
      return [
        {
          title: win ? "%USERPROFILE%\\.codex\\config.toml" : "~/.codex/config.toml",
          text: `model = "gpt-6.2-sol"
model_provider = "gateway"

[model_providers.gateway]
name = "gateway"
base_url = "${base}/v1"
env_key = "GATEWAY_API_KEY"
wire_api = "responses"`,
        },
        { title: "环境变量", text: env(shell, "GATEWAY_API_KEY", secret) },
      ]
    case "openai": {
      const body = `{"model": "gpt-6.2-sol", "messages": [{"role": "user", "content": "你好"}]}`
      return [
        { title: "接口设置", text: `base_url: ${base}/v1\nAuthorization: Bearer ${secret}` },
        win ? {
          title: "请求示例",
          text: `Invoke-RestMethod -Method Post -Uri "${base}/v1/chat/completions" \`
  -Headers @{ Authorization = "Bearer ${secret}" } \`
  -ContentType "application/json" \`
  -Body '${body}'`,
        } : {
          title: "请求示例",
          text: `curl ${base}/v1/chat/completions \\
  -H "Authorization: Bearer ${secret}" \\
  -H "Content-Type: application/json" \\
  -d '${body}'`,
        },
      ]
    }
  }
}

/** 一段配置：标题、等宽的正文、复制按钮。 */
function CodeBlock({ title, text }: Block) {
  const [done, setDone] = React.useState(false)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text)
      setDone(true)
      toast.success("已复制")
      window.setTimeout(() => setDone(false), 1500)
    } catch (err) {
      toast.error(err instanceof Error && err.message ? `复制失败：${err.message}` : "复制失败")
    }
  }
  return (
    <div className="grid gap-1" data-slot="usage-block">
      <div className="flex items-center justify-between gap-2">
        <span className="font-mono text-xs text-muted-foreground">{title}</span>
        <Button type="button" variant="ghost" size="icon-sm" aria-label={`复制${title}`} onClick={() => void copy()}>{done ? <CheckIcon /> : <CopyIcon />}</Button>
      </div>
      <div className="overflow-x-auto rounded-md bg-muted">
        <pre className="w-max min-w-full px-3 py-2 font-mono text-xs leading-relaxed">{text}</pre>
      </div>
    </div>
  )
}

/**
 * 密钥怎么用：本服务地址（默认浏览器当前的地址，能改）、客户端标签、系统，下面是要写的几段配置，每段能复制。
 * secret 是密钥原文（刚创建时）；没有时填占位。
 */
export function KeyUsage({ secret }: { secret?: string }) {
  const [base, setBase] = React.useState(() => window.location.origin)
  const [client, setClient] = React.useState<Client>("claude")
  const [shell, setShell] = React.useState<Shell>("unix")
  const root = base.trim().replace(/\/+$/, "") || window.location.origin
  return (
    <div className="grid min-w-0 gap-3">
      <Field>
        <FieldLabel htmlFor="usage-base">服务地址</FieldLabel>
        <Input id="usage-base" className="h-8 font-mono text-xs" spellCheck={false} value={base} onChange={(e) => setBase(e.target.value)} />
      </Field>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Segmented label="客户端" value={client} onChange={setClient} options={clients} />
        <Segmented label="系统" value={shell} onChange={setShell} options={shells} />
      </div>
      {blocksOf(client, shell, root, secret || secretPlaceholder).map((b) => <CodeBlock key={b.title} {...b} />)}
    </div>
  )
}

/** 密钥列表每行的“使用密钥”：说明对话框，密钥填占位。 */
export function UseKeyDialog({ open, onOpenChange, keyName }: { open: boolean; onOpenChange: (open: boolean) => void; keyName: string }) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>使用 API 密钥</DialogTitle>
          <DialogDescription>{keyName}</DialogDescription>
        </DialogHeader>
        <KeyUsage />
      </DialogContent>
    </Dialog>
  )
}
