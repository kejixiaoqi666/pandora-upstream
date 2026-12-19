import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, QueryView, TextArea, useToast } from '../../../ui'
import { clashMetaDNSError, subscriptionExtrasSchema, type SubscriptionExtras } from './subscription'
import { useFailure, useInvalidateSubscription, useSubscriptionExtras } from './subscription-queries'
import css from './subscription.module.css'

const PLACEHOLDER = `enhanced-mode: fake-ip
fake-ip-range: 198.18.0.1/16
default-nameserver: [223.5.5.5, 119.29.29.29]
nameserver: ["https://223.5.5.5/dns-query#DIRECT", "https://1.12.12.12/dns-query#DIRECT"]
fallback: ["https://1.1.1.1/dns-query#节点选择", "https://8.8.8.8/dns-query#节点选择"]
fallback-filter:
  geoip: true
  geoip-code: CN
proxy-server-nameserver: ["https://223.5.5.5/dns-query#DIRECT"]`

/** 模板与域名页的「Clash Meta 自定义 DNS」卡：填了就整段替换 Clash Meta 订阅的 dns 段，保存后下一次拉取生效 */
export function ClashMetaDNS() {
  const settings = useSubscriptionExtras()
  return (
    <QueryView query={settings} rows={4} empty={null}>
      {(saved) => <ClashMetaDNSForm key={saved.clash_meta_dns} saved={saved} />}
    </QueryView>
  )
}

function ClashMetaDNSForm({ saved }: { saved: SubscriptionExtras }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSubscription()
  const [text, setText] = useState(saved.clash_meta_dns)
  const [error, setError] = useState<string | undefined>()
  const [confirmReset, setConfirmReset] = useState(false)

  const save = useMutation({
    mutationFn: (value: string) => api.post('v1/settings/subscription', subscriptionExtrasSchema, { body: { clash_meta_dns: value } }),
    onSuccess: () => void invalidate(),
  })

  const send = (value: string, done: string) => {
    save.mutate(value, {
      onSuccess: () => toast(done),
      onError: (e) => {
        if (isApiError(e) && e.status === 422 && e.fields.clash_meta_dns) {
          setError(e.fields.clash_meta_dns)
          return
        }
        fail(e)
      },
    })
  }

  const submit = () => {
    const msg = clashMetaDNSError(text)
    if (msg) {
      setError(msg)
      return
    }
    setError(undefined)
    send(text, text.trim() === '' ? '已恢复内置模板' : '已保存，下一次拉取订阅生效')
  }

  const custom = saved.clash_meta_dns !== ''
  const busy = save.isPending

  return (
    <Card
      title="Clash Meta 自定义 DNS"
      subtitle={custom ? '正在用自定义 DNS 段，「Clash Meta 用 fake-ip」开关不起作用' : '留空用内置模板（由「Clash Meta 用 fake-ip」开关选）'}
      flush
      aria-label="Clash Meta 自定义 DNS"
    >
      <div className={css.extrasField}>
        <TextArea
          label="dns 段内容"
          hint="只写 dns: 下面的键"
          mono
          rows={14}
          spellCheck={false}
          placeholder={PLACEHOLDER}
          value={text}
          error={error}
          disabled={busy}
          onChange={(e) => {
            setText(e.target.value)
            if (error) setError(undefined)
          }}
        />
      </div>
      <div className={`${css.extrasField} ${css.inactFoot}`}>
        <span className={css.faint}>只影响 Clash Meta 订阅；enable、ipv6 由面板写，保存时会校验并整理格式</span>
        <span className={css.dnsActions}>
          {custom && (
            <Button size="sm" disabled={busy} onClick={() => setConfirmReset(true)}>
              恢复内置
            </Button>
          )}
          <Button variant="primary" size="sm" disabled={text === saved.clash_meta_dns || busy} busy={busy} onClick={submit}>
            保存
          </Button>
        </span>
      </div>
      <ConfirmModal
        open={confirmReset}
        title="恢复内置 DNS 模板？"
        body="清空自定义内容，Clash Meta 订阅改回内置模板（按「Clash Meta 用 fake-ip」开关选 A 或 B），下一次拉取生效。"
        confirmLabel="恢复内置"
        onConfirm={() => {
          setConfirmReset(false)
          setText('')
          send('', '已恢复内置模板')
        }}
        onCancel={() => setConfirmReset(false)}
      />
    </Card>
  )
}
