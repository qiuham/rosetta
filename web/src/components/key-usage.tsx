import * as React from "react"
import { CheckIcon, CopyIcon } from "lucide-react"
import { toast } from "sonner"

import { Segmented } from "@/components/segmented"
import { Field, FieldLabel } from "@/components/ui/field"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import type { HarnessDoc } from "@/api/client"
import { useHarnesses } from "@/lib/harness"

/** 列表里的“使用密钥”：原文拿不回来（库里只有 sha256），填这个占位。 */
const secretPlaceholder = "<你的 API 密钥>"

type Shell = "unix" | "powershell"
type Block = { title: string; text: string }
/** 一个客户端：客户端目录里的名字、显示名、接它的客户端插件吃的格式（GET /api/harnesses）。 */
type Client = Pick<HarnessDoc, "name" | "title" | "format">

/** 客户端目录还没读到时先列这两个（内置客户端插件接的）。 */
const fallback: Client[] = [{ name: "claude_code", title: "Claude Code", format: "claude" }, { name: "codex", title: "Codex", format: "responses" }]
const shells = [
  { value: "unix", label: "macOS / Linux" },
  { value: "powershell", label: "Windows" },
] as const

/** 一条环境变量：macOS / Linux 写 export，Windows 写 PowerShell 的 $env:。 */
const env = (shell: Shell, name: string, value: string) => (shell === "unix" ? `export ${name}="${value}"` : `$env:${name}="${value}"`)

/**
 * 每个客户端要写的几段配置（照 sub2api frontend/src/components/keys/UseKeyModal.vue 的分法：环境变量、配置文件各一段）。
 * 客户端从客户端目录来（11-30，用户定）：有客户端插件接的才列。Claude Code、Codex 有专门的写法；别的按接它的插件吃的格式给通用写法
 * （chat：OpenAI 兼容的接口设置和请求示例；claude：Anthropic 的地址和密钥；responses：Responses 的地址和密钥）。
 * base 是本服务地址（不带末尾的 /），secret 是密钥原文或占位。模型名是例子：rosetta 按模型名找插件，写别家的模型就走别家。
 *   - Claude Code：先写 ~/.claude/settings.json 的 env（用户 11-27 定：配置文件为主，环境变量是“临时使用”）。ANTHROPIC_BASE_URL
 *     写根地址（Claude Code 自己加 /v1/messages）；密钥用 ANTHROPIC_AUTH_TOKEN（Authorization: Bearer 头，rosetta 也认），
 *     不用 ANTHROPIC_API_KEY（写在 settings.json 里时 Claude Code 首次启动会问要不要用这个 key）。
 *   - Codex CLI：自定义 model_provider，base_url 写根地址（Codex 只补 /responses，发 /responses；rosetta 的 Codex 客户端插件
 *     /responses、/v1/responses 都接，docs/plan-inbound.md），env_key 是装密钥的环境变量名。
 *   - OpenAI 兼容：base_url 写根地址（发 /chat/completions，同上两个都接），Authorization: Bearer 密钥。
 *   三个客户端都填同一个根地址（用户 11-30 定）。
 */
function blocksOf(client: Client, shell: Shell, base: string, secret: string): Block[] {
  const win = shell === "powershell"
  switch (client.name === "claude_code" || client.name === "codex" ? client.name : client.format) {
    case "claude_code":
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
base_url = "${base}"
env_key = "GATEWAY_API_KEY"
wire_api = "responses"`,
        },
        { title: "环境变量", text: env(shell, "GATEWAY_API_KEY", secret) },
      ]
    case "claude":
      return [{ title: "接口设置", text: `base_url: ${base}\nx-api-key: ${secret}\n（客户端自己补 /v1/messages）` }]
    case "responses":
      return [{ title: "接口设置", text: `base_url: ${base}\nAuthorization: Bearer ${secret}\n接口格式：OpenAI Responses（发 /responses）` }]
    default: {
      const body = `{"model": "gpt-6.2-sol", "messages": [{"role": "user", "content": "你好"}]}`
      return [
        { title: "接口设置", text: `base_url: ${base}\nAuthorization: Bearer ${secret}` },
        win ? {
          title: "请求示例",
          text: `Invoke-RestMethod -Method Post -Uri "${base}/chat/completions" \`
  -Headers @{ Authorization = "Bearer ${secret}" } \`
  -ContentType "application/json" \`
  -Body '${body}'`,
        } : {
          title: "请求示例",
          text: `curl ${base}/chat/completions \\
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
  const served = useHarnesses().filter((h) => h.format)
  const list: Client[] = served.length ? served : fallback
  const [picked, setPicked] = React.useState("claude_code")
  const client = list.find((c) => c.name === picked) ?? list[0]
  const [shell, setShell] = React.useState<Shell>("unix")
  const root = base.trim().replace(/\/+$/, "") || window.location.origin
  return (
    <div className="grid min-w-0 gap-3">
      <Field>
        <FieldLabel htmlFor="usage-base">服务地址</FieldLabel>
        <Input id="usage-base" className="h-8 font-mono text-xs" spellCheck={false} value={base} onChange={(e) => setBase(e.target.value)} />
      </Field>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Segmented label="客户端" value={client.name} onChange={setPicked} options={list.map((c) => ({ value: c.name, label: c.title }))} />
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
