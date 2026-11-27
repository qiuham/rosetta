import * as React from "react"
import { UploadIcon } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"

/** 上传一个文件的对话框（插件源码包）。onUpload 出错时对话框不关，错误写在里面。 */
export function UploadDialog({ open, onOpenChange, title, description, accept, onUpload }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description: React.ReactNode
  accept: string
  onUpload: (file: File) => Promise<void>
}) {
  const [file, setFile] = React.useState<File | null>(null)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const submit = async (event: React.FormEvent) => {
    event.preventDefault()
    if (!file) return
    setBusy(true)
    setError("")
    try {
      await onUpload(file)
      setFile(null)
      onOpenChange(false)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog open={open} onOpenChange={(next) => { setError(""); setFile(null); onOpenChange(next) }}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={submit} className="flex flex-col gap-4">
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>{description}</DialogDescription>
          </DialogHeader>
          <Input type="file" accept={accept} aria-label="选择文件" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
          {error ? <p className="text-sm break-words whitespace-pre-wrap text-destructive">{error}</p> : null}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>取消</Button>
            <Button type="submit" disabled={!file || busy}>{busy ? <Spinner data-icon="inline-start" /> : <UploadIcon data-icon="inline-start" />}上传</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
