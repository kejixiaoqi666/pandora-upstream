import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, Switch, TextArea, useToast } from '../../../ui'
import { useFailure } from '../../actions'
import css from './Composer.module.css'

const SETTINGS_KEY = ['admin', 'tickets', 'settings'] as const

const supportSchema = z.object({
  wait_for_reply: z.boolean(),
  max_open_tickets: z.number().int(),
  // 旧后端没有这个字段：按空串，保存时也照样带上（后端不认识的字段会忽略）
  form_notice: z.string().optional().default(''),
})

/** 与后端 settings 的 SupportFormNoticeMax 一致（按字符数） */
const NOTICE_MAX = 1000
const NOTICE_PLACEHOLDER = '节点连不上？提交前先试试这三步\n1. 不支持校园网，请换手机流量或家里宽带再试；\n2. 客户端请更新到最新版本；\n3. 在客户端点「更新订阅」，看到更新成功后重启内核。'

type Support = z.output<typeof supportSchema>

export function TicketSettingsDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  // 关着时不挂载：每次打开都从已保存的值重新开始，不用在 effect 里重置草稿
  return open ? <TicketSettingsForm onClose={onClose} /> : null
}

function TicketSettingsForm({ onClose }: { onClose: () => void }) {
  const api = useApi()
  const client = useQueryClient()
  const toast = useToast()
  const fail = useFailure()
  const q = useQuery({
    queryKey: SETTINGS_KEY,
    queryFn: ({ signal }) => api.get('v1/settings/support', supportSchema, { signal }),
  })
  const [draft, setDraft] = useState<Support | null>(null)
  const [errors, setErrors] = useState<Record<string, string>>({})

  const save = useMutation({
    mutationFn: (body: Support) => api.post('v1/settings/support', supportSchema, { body }),
    onSuccess: () => {
      toast('工单设置已保存')
      void client.invalidateQueries({ queryKey: SETTINGS_KEY })
      onClose()
    },
    onError: (e) => fail(e, (f) => setErrors(f)),
  })

  const form = draft ?? q.data ?? null
  const submit = () => {
    if (!form) return
    const local: Record<string, string> = {}
    const m = form.max_open_tickets
    if (!Number.isInteger(m) || m < 1 || m > 50) local.max_open_tickets = '同时打开的工单上限要在 1 到 50 之间'
    if ([...form.form_notice].length > NOTICE_MAX) local.form_notice = `工单页提示最多 ${NOTICE_MAX} 个字`
    if (Object.keys(local).length) return setErrors(local)
    setErrors({})
    save.mutate(form)
  }

  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!save.isPending}
      title="工单设置"
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={save.isPending}>取消</Button>
          <Button size="dialog" variant="primary" busy={save.isPending} disabled={!form} onClick={submit}>保存</Button>
        </>
      }
    >
      {!form ? (
        <p>加载中…</p>
      ) : (
        <div className={css.macroForm}>
          <Switch
            label="用户须等客服回复后才能继续发送"
            checked={form.wait_for_reply}
            disabled={save.isPending}
            onChange={(e) => setDraft({ ...form, wait_for_reply: e.target.checked })}
          />
          <Input
            label="每人同时打开的工单上限"
            inputMode="numeric"
            value={String(form.max_open_tickets)}
            error={errors.max_open_tickets}
            disabled={save.isPending}
            onChange={(e) => {
              const n = Number.parseInt(e.target.value, 10)
              setDraft({ ...form, max_open_tickets: Number.isNaN(n) ? 0 : n })
            }}
          />
          <TextArea
            label="新建工单页提示（留空不显示）"
            hint="首行作标题，下面每行一条"
            rows={5}
            maxLength={NOTICE_MAX}
            placeholder={NOTICE_PLACEHOLDER}
            value={form.form_notice}
            error={errors.form_notice}
            disabled={save.isPending}
            onChange={(e) => setDraft({ ...form, form_notice: e.target.value })}
          />
        </div>
      )}
    </Modal>
  )
}
