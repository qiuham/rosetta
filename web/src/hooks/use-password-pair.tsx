import * as React from "react"

import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"

/** 两遍密码输入框。两遍不一样时 mismatch 为真。 */
export function usePasswordPair() {
  const [first, setFirst] = React.useState("")
  const [again, setAgain] = React.useState("")
  const mismatch = again !== "" && first !== again
  const ready = first !== "" && first === again
  const fields = (id: string) => (
    <>
      <Field>
        <FieldLabel htmlFor={`${id}-1`}>新密码</FieldLabel>
        <Input id={`${id}-1`} type="password" autoComplete="new-password" value={first} onChange={(e) => setFirst(e.target.value)} />
      </Field>
      <Field>
        <FieldLabel htmlFor={`${id}-2`}>确认新密码</FieldLabel>
        <Input id={`${id}-2`} type="password" autoComplete="new-password" aria-invalid={mismatch} value={again} onChange={(e) => setAgain(e.target.value)} />
        {mismatch ? <p className="text-xs text-destructive">两次密码不一致</p> : null}
      </Field>
    </>
  )
  return { password: first, ready, fields }
}

