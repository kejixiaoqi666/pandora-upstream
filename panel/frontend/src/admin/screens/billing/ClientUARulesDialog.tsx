import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Modal, TextArea, useToast } from '../../../ui'
import { useFailure } from '../../actions'
import { CLIENT_UA_RULE_MAX, clientUARuleServerError, formatClientUARules, parseClientUARules } from './logic'
import billingCss from './Billing.module.css'
import css from './Orders.module.css'
import { orderSourceSettingsSchema, type OrderSourceSettings } from './schemas'

// 放在 billing 前缀下：useInvalidateBilling 整段失效时一并刷新
const ORDER_SOURCE_KEY = ['admin', 'billing', 'order-source'] as const

/** 订单列表页头「客户端识别」：维护按 UA 认客户端的规则，只影响之后新下的单的「来源」 */
export function ClientUARulesDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  return open ? <ClientUARulesForm onClose={onClose} /> : null
}

function ClientUARulesForm({ onClose }: { onClose: () => void }) {
  const api = useApi()
  const client = useQueryClient()
  const toast = useToast()
  const fail = useFailure()
  const q = useQuery({
    queryKey: ORDER_SOURCE_KEY,
    queryFn: ({ signal }) => api.get('v1/settings/order-source', orderSourceSettingsSchema, { signal }),
  })
  // 存文本框原文；保存前再拆成规则
  const [draft, setDraft] = useState<string | null>(null)
  const [error, setError] = useState('')

  const save = useMutation({
    mutationFn: (body: OrderSourceSettings) => api.post('v1/settings/order-source', orderSourceSettingsSchema, { body }),
    onSuccess: () => {
      toast('客户端识别规则已保存')
      void client.invalidateQueries({ queryKey: ORDER_SOURCE_KEY })
      onClose()
    },
    onError: (e) => fail(e, (f) => setError(clientUARuleServerError(f))),
  })

  const text = draft ?? (q.data ? formatClientUARules(q.data.client_ua_rules) : null)
  const submit = () => {
    if (text === null) return
    const parsed = parseClientUARules(text)
    if (parsed.error) return setError(parsed.error)
    setError('')
    save.mutate({ client_ua_rules: parsed.rules })
  }

  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!save.isPending}
      title="客户端识别"
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={save.isPending}>取消</Button>
          <Button size="dialog" variant="primary" busy={save.isPending} disabled={text === null} onClick={submit}>保存</Button>
        </>
      }
    >
      {text === null ? (
        <p>加载中…</p>
      ) : (
        <div className={billingCss.dialogBody}>
          <p>按 UA 认出下单的客户端：不分大小写，从上往下第一条命中的算数，最多 {CLIENT_UA_RULE_MAX} 条。</p>
          <TextArea
            label="UA 规则"
            hint="每行一条：名称=UA 关键字"
            mono
            rows={8}
            spellCheck={false}
            placeholder={'Clash Verge=clash-verge\nShadowrocket=shadowrocket'}
            value={text}
            error={error}
            disabled={save.isPending}
            onChange={(e) => {
              setDraft(e.target.value)
              if (error) setError('')
            }}
          />
          <p className={css.small}>
            下单请求的 UA 命中规则时，订单来源记为「客户端 · 名称」；没命中但带了来源页的记为「网页 · 域名」，都没有的记为「接口」。
            只是记录，不影响价格和开通；改了只对之后新下的单生效。
          </p>
        </div>
      )}
    </Modal>
  )
}
