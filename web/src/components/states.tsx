import type * as React from "react"
import { CircleAlertIcon, InboxIcon } from "lucide-react"

import { Alert, AlertAction, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"

/** 加载失败：一行红字和“重试”。 */
export function LoadError({ message, onRetry }: { message: string; onRetry?: () => void }) {
  return (
    <Alert variant="destructive">
      <CircleAlertIcon />
      <AlertDescription className="break-words">加载失败：{message}</AlertDescription>
      {onRetry ? (
        <AlertAction>
          <Button variant="outline" size="xs" onClick={onRetry}>重试</Button>
        </AlertAction>
      ) : null}
    </Alert>
  )
}

/** 没有数据。title 说没有什么，children 一句补充，action 是一个按钮（例“加号”）。 */
export function EmptyState({ title, children, icon, action }: { title: string; children?: React.ReactNode; icon?: React.ReactNode; action?: React.ReactNode }) {
  return (
    <Empty className="border">
      <EmptyHeader>
        <EmptyMedia variant="icon">{icon ?? <InboxIcon />}</EmptyMedia>
        <EmptyTitle>{title}</EmptyTitle>
        {children ? <EmptyDescription>{children}</EmptyDescription> : null}
      </EmptyHeader>
      {action ? <EmptyContent>{action}</EmptyContent> : null}
    </Empty>
  )
}
