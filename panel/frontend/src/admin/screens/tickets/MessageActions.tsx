import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Modal, TextArea } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { okSchema, useInvalidateTickets, type Message } from './queries'

export function MessageActions({ ticketId, message }: { ticketId: string; message: Message }) {
  const api = useApi()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateTickets()
  const [mode, setMode] = useState<'edit' | 'withdraw' | null>(null)
  const [body, setBody] = useState('')
  const [error, setError] = useState<string | undefined>()
  const [busy, setBusy] = useState(false)
  // 打开时冻结期望版本，实时刷新不能悄悄把旧草稿升级成覆盖新消息的请求。
  const [version, setVersion] = useState(message.version)
  if (message.author_kind !== 'agent' || message.withdrawn) return null
  const open = (next: 'edit' | 'withdraw') => {
    setVersion(message.version)
    setBody(message.body)
    setError(undefined)
    setMode(next)
  }
  // 成功返回 true；撤回走长按确认，失败要让按钮复原（见下方 onConfirm）
  async function submit() {
    if (busy || !mode) return false
    const payload = mode === 'edit' ? { body: body.trim(), version } : { version }
    const path = `v1/tickets/${encodeURIComponent(ticketId)}/messages/${encodeURIComponent(message.id)}${mode === 'withdraw' ? '/withdraw' : ''}`
    setBusy(true)
    try {
      await api.request(path, okSchema, { method: mode === 'edit' ? 'PATCH' : 'POST', body: payload, idempotencyKey: intent.keyFor([path, payload]) })
      intent.reset()
      setMode(null)
      return true
    } catch (e) {
      fail(e, { fields: (f) => setError(f.body ?? f.version ?? Object.values(f)[0]), intent })
      return false
    } finally {
      setBusy(false)
      void invalidate()
    }
  }
  return <>
    <Button size="sm" variant="secondary" onClick={() => open('edit')}>编辑</Button>
    <Button size="sm" variant="secondary" onClick={() => open('withdraw')}>撤回</Button>
    <Modal open={mode === 'edit'} onClose={() => setMode(null)} title="编辑客服消息" size="md" dismissible={!busy}
      actions={<><Button size="dialog" disabled={busy} onClick={() => setMode(null)}>取消</Button><Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>保存修改</Button></>}>
      <TextArea label="消息内容" rows={6} value={body} error={error} onChange={(e) => { setBody(e.target.value); setError(undefined) }} />
    </Modal>
    <ConfirmModal open={mode === 'withdraw'} title="撤回这条客服消息？" body="撤回后正文与图片不再显示，不能恢复。" confirmLabel="撤回消息" tone="danger" onConfirm={async () => {
        if (!(await submit())) throw new Error('withdraw failed')
      }} onCancel={() => setMode(null)} />
  </>
}
