import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { filenameFromDisposition, saveFile } from '../../../core/download'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, useToast } from '../../../ui'
import local from './Gifts.module.css'
import { batchFileName, batchLabel, buildGenerateRequest, codeFilterQuery, codesReportFileName, type GenerateForm } from './giftModel'
import type { FieldErrors } from './logic'
import css from './marketing.module.css'
import { useFailure, useIntentKey, useInvalidateMarketing } from './queries'
import { codesGenerated, type CodesGenerated, type GiftTemplate } from './schemas'

/** 一次性导出：成功即存文件；409（已导出）等失败也刷新批次，让按钮变成「已导出过」 */
export function useBatchExport(onDone?: () => void) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()
  const intent = useIntentKey()
  return useMutation({
    mutationFn: async (batchId: string) => {
      const res = await api.requestRaw(`v1/gift-cards/batches/${batchId}/export`, { method: 'POST', body: {}, idempotencyKey: intent.keyFor(batchId) })
      saveFile(await res.blob(), filenameFromDisposition(res.headers.get('Content-Disposition'), batchFileName(batchId)))
    },
    onSuccess: () => {
      intent.reset()
      toast('卡码已导出，文件请妥善保存：完整卡码不会再显示')
      void invalidate()
      onDone?.()
    },
    onError: (error) => {
      fail(error, { intent })
      void invalidate()
    },
  })
}

/**
 * 按筛选导出掩码报表：GET v1/gift-cards/codes/report，与列表同一份查询串；只读、可重复导出，
 * 不带幂等键。reauth 由 api 层弹框后重放；超过 5 万行的 422 原样 Toast
 */
export function useCodesReport() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  return useMutation({
    mutationFn: async (query: ReturnType<typeof codeFilterQuery>) => {
      const res = await api.requestRaw('v1/gift-cards/codes/report', { query })
      saveFile(await res.blob(), filenameFromDisposition(res.headers.get('Content-Disposition'), codesReportFileName(query.batch_id)))
    },
    onSuccess: () => {
      toast('卡码报表已导出（仅掩码）')
    },
    onError: (error) => {
      fail(error)
    },
  })
}

export function GenerateModal({ template, onClose, onGenerated }: { template: GiftTemplate | null; onClose: () => void; onGenerated: (result: CodesGenerated) => void }) {
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()
  const intent = useIntentKey()
  const [form, setForm] = useState<GenerateForm>({ count: '100', prefix: '', expiresAt: '' })
  const [errors, setErrors] = useState<FieldErrors>({})

  const generate = useMutation({
    mutationFn: (body: object) => api.post(`v1/gift-cards/${template!.id}/codes`, codesGenerated, { body, idempotencyKey: intent.keyFor([template!.id, body]) }),
    onSuccess: (result) => {
      intent.reset()
      void invalidate()
      setForm({ count: '100', prefix: '', expiresAt: '' })
      onGenerated(result)
    },
    onError: (error) => fail(error, { fields: setErrors, intent }),
  })

  const submit = (event: FormEvent) => {
    event.preventDefault()
    const built = buildGenerateRequest(form)
    if (!built.ok) return setErrors(built.errors)
    setErrors({})
    generate.mutate(built.body)
  }

  return (
    <Modal
      open={template !== null}
      onClose={onClose}
      dismissible={!generate.isPending}
      title="生成卡码"
      subtitle={template?.name ?? ''}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={generate.isPending}>
            取消
          </Button>
          <Button size="dialog" variant="primary" type="submit" form="gift-generate" busy={generate.isPending}>
            生成
          </Button>
        </>
      }
    >
      <form id="gift-generate" className={css.stack} onSubmit={submit} noValidate>
        <div className={css.muted}>生成后只显示前 4 张作样例，完整卡码只能一次性导出。</div>
        <Input label="数量（1–5000）" mono inputMode="numeric" value={form.count} onChange={(e) => setForm({ ...form, count: e.target.value })} error={errors.count} data-autofocus="" />
        <Input label="前缀（可选）" mono maxLength={8} value={form.prefix} onChange={(e) => setForm({ ...form, prefix: e.target.value.toUpperCase() })} error={errors.prefix} placeholder="大写字母和数字，最多 8 位" />
        <Input label="有效期至（可选）" type="datetime-local" value={form.expiresAt} onChange={(e) => setForm({ ...form, expiresAt: e.target.value })} error={errors.expires_at} hint="留空则长期有效" />
      </form>
    </Modal>
  )
}

/** 设计稿 genDone：eyebrow「仅此一次可见」，title「已生成 N 张卡码」，subtitle「批次 <batchLabel>」 */
export function OneTimeModal({ result, onClose }: { result: CodesGenerated | null; onClose: () => void }) {
  const exporter = useBatchExport(onClose)
  return (
    <Modal
      open={result !== null}
      onClose={onClose}
      dismissible={!exporter.isPending}
      eyebrow="仅此一次可见"
      title={result ? `已生成 ${result.count} 张卡码` : ''}
      subtitle={result ? `批次 ${batchLabel(result.batch)}` : ''}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={exporter.isPending}>
            稍后再导出
          </Button>
          <Button size="dialog" variant="primary" busy={exporter.isPending} onClick={() => result && exporter.mutate(result.batch_id)} data-autofocus="">
            导出 CSV
          </Button>
        </>
      }
    >
      {result && (
        <div className={css.stack}>
          <div>
            <div className={local.secTitle}>样例</div>
            <div className={local.sampleGrid}>
              {result.sample.map((code, i) => (
                <div key={code} className={local.sampleRow}>
                  <span className={css.muted}>#{i + 1}</span>
                  <span className={css.mono}>{code}</span>
                </div>
              ))}
            </div>
          </div>
          <div className={css.muted}>关闭后完整卡码不再显示，只能看到掩码；批次在导出前还能从「批次与卡码」里一次性导出。</div>
        </div>
      )}
    </Modal>
  )
}
