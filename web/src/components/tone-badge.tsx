import type * as React from "react"

import { Badge } from "@/components/ui/badge"
import { cn } from "@/lib/utils"

import type { Tone } from "@/lib/tone"

const toneClasses: Record<Tone, string> = {
  green: "border-green-600/40 bg-green-500/10 text-green-700 dark:text-green-400",
  yellow: "border-yellow-600/40 bg-yellow-500/10 text-yellow-700 dark:text-yellow-400",
  red: "border-red-600/40 bg-red-500/10 text-red-600 dark:text-red-400",
  cyan: "border-cyan-600/40 bg-cyan-500/10 text-cyan-700 dark:text-cyan-400",
  dim: "border-border text-muted-foreground",
}

export function ToneBadge({ tone, className, title, children }: { tone: Tone; className?: string; title?: string; children: React.ReactNode }) {
  return <Badge variant="outline" title={title} className={cn(toneClasses[tone], className)}>{children}</Badge>
}
