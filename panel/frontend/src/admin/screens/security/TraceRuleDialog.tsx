import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, Select, useToast } from '../../../ui'
import { useInvalidateGuard } from '../guard/queries'
import { EXPIRY_OPTIONS, SCOPE_LABEL } from '../guard/logic'
import { RULE_SCOPES, type RuleAction, type RuleScope } from '../guard/schemas'
import { useFailure } from './queries'
import { traceRuleResponse } from './trace'
import css from './security.module.css'

const SCOPE_OPTIONS = RULE_SCOPES.map((v) => ({ value: v, label: SCOPE_LABEL[v] }))
const ACTION_OPTIONS: { value: RuleAction; label: string }[] = [
  { value: 'deny', label: '拦截' },
  { value: 'allow', label: '放行' },
]

/** 溯源页某个 IP 加入防御名单：只带「显示」令牌，明文 IP 由后端取，不回前端；缺省拦截 7 天 */
export function TraceRuleDialog({ token, ipText, onClose, onDone }: { token: string; ipText: string; onClose: () => void; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const [action, setAction] = useState<RuleAction>('deny')
  const [scope, setScope] = useState<RuleScope>('all')
  const [expires, setExpires] = useState('10080')
  const [note, setNote] = useState('')
  const [reason, setReason] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const word = action === 'deny' ? '拦截' : '放行'
  const add = useMutation({
    mutationFn: () =>
      api.post('v1/trace/rules', traceRuleResponse, {
        body: { token, action, scope, note: note.trim(), reason: reason.trim(), expires_minutes: Number(expires) },
      }),
    onSuccess: (r) => {
      toast(r.existing ? `${word}名单里本来就有这个 IP` : `已加入${word}名单`)
      void invalidate('rules')
      onDone()
    },
    onError: (e) => fail(e, setErrors),
  })
  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!add.isPending}
      size="md"
      title={`把 ${ipText} 加入名单`}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={add.isPending}>
            取消
          </Button>
          <Button size="dialog" variant={action === 'deny' ? 'danger' : 'primary'} busy={add.isPending} onClick={() => add.mutate()}>
            加入{word}名单
          </Button>
        </>
      }
    >
      {errors.token && <p className={css.fieldError}>{errors.token}</p>}
      <div className={css.formRow}>
        <Select label="动作" options={ACTION_OPTIONS} value={action} onChange={(e) => setAction(e.target.value as RuleAction)} error={errors.action} />
        <Select label="范围" options={SCOPE_OPTIONS} value={scope} onChange={(e) => setScope(e.target.value as RuleScope)} error={errors.scope} />
        <Select label="有效期" options={EXPIRY_OPTIONS} value={expires} onChange={(e) => setExpires(e.target.value)} error={errors.expires_minutes} />
      </div>
      <Input label="备注（选填）" value={note} onChange={(e) => setNote(e.target.value)} error={errors.note} />
      <Input label="修改原因（选填，写进审计）" value={reason} onChange={(e) => setReason(e.target.value)} error={errors.reason} />
    </Modal>
  )
}
