// 分销商的自定义线路：后台能看、能改、能清（用户 12-11 定）。分销商填的字会原样出现在客户的 App 里，不合适的后台直接改掉或清空。
// 校验与分销商自己改同一口径（Go reseller customLines）：最多 3 条、每条 30 字、不重复，空格子不算。

import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, useToast } from '../../../ui'
import { CUSTOM_LINE_MAX, CUSTOM_LINES_MAX } from './logic'
import { useFailure, useInvalidateReseller, type Reseller } from './queries'
import css from './reseller.module.css'

export function LinesDialog({ reseller, onClose }: { reseller: Reseller | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const [values, setValues] = useState(() => Array.from({ length: CUSTOM_LINES_MAX }, (_, i) => reseller?.custom_lines[i] ?? ''))
  const [error, setError] = useState<string | undefined>()
  const save = useMutation({
    mutationFn: (lines: string[]) => api.request(`v1/resellers/${reseller!.user_id}`, z.undefined(), { method: 'PATCH', body: { custom_lines: lines } }),
    onSuccess: (_, lines) => {
      toast(lines.length ? '已保存，客户更新订阅后生效' : '已清空，客户的订阅里不再显示')
      void invalidate()
      onClose()
    },
    onError: (e) => {
      if (!fail(e, (f) => setError(f.custom_lines))) onClose()
    },
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    save.mutate(values.map((v) => v.trim()).filter((v) => v !== ''))
  }
  return (
    <Modal
      open={reseller !== null}
      onClose={onClose}
      dismissible={!save.isPending}
      title="自定义线路"
      subtitle={reseller?.email}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={save.isPending}>
            取消
          </Button>
          <Button size="dialog" variant="primary" type="submit" form="reseller-lines" busy={save.isPending}>
            保存
          </Button>
        </>
      }
    >
      <form id="reseller-lines" className={css.stack} onSubmit={submit} noValidate>
        <p className={css.sub}>
          分销商卖出的订阅里会多出这几条线路，只显示名字、连不上。{reseller?.status === 'suspended' && '暂停期间客户看不到。'}
        </p>
        {values.map((v, i) => (
          <Input
            key={i}
            label={`第 ${i + 1} 条`}
            value={v}
            maxLength={CUSTOM_LINE_MAX}
            onChange={(e) => setValues((old) => old.map((x, j) => (j === i ? e.target.value : x)))}
            error={i === 0 ? error : undefined}
            hint={i === values.length - 1 ? `每条最多 ${CUSTOM_LINE_MAX} 字，全部留空就是清掉` : undefined}
            data-autofocus={i === 0 ? '' : undefined}
          />
        ))}
      </form>
    </Modal>
  )
}
