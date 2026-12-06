import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { href } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Input, QueryView, Select, useToast } from '../../../ui'
import {
  domainRoles,
  domainsSchema,
  hostOf,
  NODE_TRANSPORTS,
  type NodeTransport,
  nodeUrlProblem,
  paymentBaseSchema,
  simpleSubscription,
  subscriptionHosts,
  subscriptionHostsSchema,
  subscriptionSaveBody,
  transportOrderWithPrimary,
  type SubscriptionGroups,
} from './domainsModel'
import { useFailure, useSiteSettings } from './queries'
import { siteSettingsSchema } from './schemas'
import css from './theme.module.css'

const DOMAINS_KEY = ['admin', 'content', 'domains'] as const
const SUBS_KEY = ['admin', 'content', 'domains', 'subscription'] as const
const PAY_KEY = ['admin', 'content', 'domains', 'payment'] as const

/** 「域名分工」：官网、订阅、通信、支付四类域名各管各的，四类都能在这里改 */
export function DomainsCard() {
  const api = useApi()
  const site = useSiteSettings()
  const domains = useQuery({
    queryKey: DOMAINS_KEY,
    queryFn: ({ signal }) => api.get('v1/settings/domains', domainsSchema, { signal }),
  })
  const subs = useQuery({
    queryKey: SUBS_KEY,
    queryFn: ({ signal }) => api.get('v1/subscription-domains', subscriptionHostsSchema, { signal }),
  })
  const pay = useQuery({
    queryKey: PAY_KEY,
    queryFn: ({ signal }) => api.get('v1/payment-settings', paymentBaseSchema, { signal }),
  })
  return (
    <Card data-focus="domains" title="域名分工" subtitle="每类域名只做自己的事，用错域名的请求一律 404">
      <QueryView query={domains} rows={4} empty={null}>
        {(d) => (
          <DomainsBody
            node={d.node}
            transport={d.transport_order}
            site={site.data ? { stored: site.data.url, fallback: site.data.url_fallback } : null}
            groups={subs.data?.groups ?? null}
            payment={pay.data ? { stored: pay.data.notify_base_url, effective: pay.data.effective_base } : null}
          />
        )}
      </QueryView>
    </Card>
  )
}

interface BodyProps {
  node: { stored: string; fallback: string }
  transport: NodeTransport[]
  site: { stored: string; fallback: string } | null
  groups: SubscriptionGroups | null
  payment: { stored: string; effective: string } | null
}

function DomainsBody({ node, transport, site, groups, payment }: BodyProps) {
  const api = useApi()
  const qc = useQueryClient()
  const refresh = () => qc.invalidateQueries({ queryKey: ['admin'] })
  const siteUrl = site ? site.stored || site.fallback : ''
  const subHosts = subscriptionHosts(groups ?? [])
  const roles = domainRoles(siteUrl, subHosts, node.stored || node.fallback, payment?.stored ?? '')
  const sub = groups ? simpleSubscription(groups) : null

  return (
    <div className={css.stack}>
      <div className={css.hint}>
        官网域名只开放用户端和后台，订阅域名只开放订阅链接与导入页，通信域名只开放节点一键安装的下载，支付域名只收支付渠道的回调。
        {roles.same ? '现在四类用的是同一个域名，所以没有区别；分开以后，用错域名的请求直接 404。' : '四类域名已经分开，用错域名的请求直接 404。'}
        改的是线上设置，新域名要先解析到本机并配好证书再填。
      </div>

      {site && (
        <DomainEditor
          label="官网域名"
          hint={`用户端、后台、邮件里的链接、付完款的回跳地址。留空用安装时的地址${site.fallback ? ` ${site.fallback}` : ''}。保存前会检查新地址能不能打开本面板。`}
          saved={site.stored}
          placeholder={site.fallback || 'https://www.example.com'}
          save={(v) => api.post('v1/settings/site', siteSettingsSchema, { body: { url: v } })}
          done={(v) => (v ? `官网域名已改为 ${hostOf(v)}` : '官网域名已恢复为安装时的地址')}
          after={refresh}
        />
      )}

      {sub && groups && sub.editable && (
        <DomainEditor
          label="订阅域名"
          hint="订阅链接与一键导入页用它。留空就沿用官网域名。要按用户组分配、放多个域名或调权重，到「订阅下发」。"
          saved={sub.baseUrl}
          placeholder={siteUrl || 'https://sub.example.com'}
          save={(v) => api.put('v1/subscription-domains', subscriptionHostsSchema, { body: subscriptionSaveBody(groups, v) })}
          done={(v) => (v ? `订阅域名已改为 ${hostOf(v)}` : '订阅域名已清掉，订阅链接沿用官网域名')}
          after={refresh}
        />
      )}
      {sub && !sub.editable && (
        <dl className={css.facts}>
          <dt>订阅域名</dt>
          <dd>
            <code>{subHosts.join('、')}</code>
            <span className={css.faint}>
              有多个分组或多个域名，到 <a href={href('/subscription')}>订阅下发</a> 里管理，可按用户组分配、调权重。
            </span>
          </dd>
        </dl>
      )}

      <DomainEditor
        label="通信域名"
        hint={`节点一键安装命令里的下载地址用它，安装脚本只在它上面开放；节点连面板的 gRPC 地址不跟它走，所以它可以走 CDN 代理。留空就用安装时的地址${node.fallback ? ` ${node.fallback}` : ''}。已装好的节点不受影响。`}
        saved={node.stored}
        placeholder={node.fallback || 'https://node.example.com'}
        save={(v) => api.post('v1/settings/domains', domainsSchema, { body: { node_url: v } })}
        done={(v) => (v ? `通信域名已改为 ${hostOf(v)}，新签发的安装命令用它` : '通信域名已恢复为安装时的地址')}
        after={refresh}
      />

      <TransportPicker order={transport} after={refresh} />

      {payment && (
        <DomainEditor
          label="支付域名"
          hint="支付渠道的异步通知打到这里，只开放回调路径，用户付款后的回跳仍回官网域名。留空就用官网域名。改了以后新发起的支付用新地址，之前发起还没回调的支付仍回调到原地址，原地址这段时间要继续能访问；渠道后台（如 BTCPay 的 Webhook）里登记的地址要同步改。"
          saved={payment.stored}
          placeholder={siteUrl || 'https://pay.example.com'}
          save={(v) => api.put('v1/payment-settings', paymentBaseSchema, { body: { notify_base_url: v } })}
          done={(v) => (v ? `支付域名已改为 ${hostOf(v)}` : '支付域名已清掉，回调沿用官网域名')}
          after={refresh}
        />
      )}
    </div>
  )
}

/** 节点通道的主用传输：选中即存；其余两条按缺省顺序兜底，节点下一次建流（重连）时按新顺序走 */
function TransportPicker({ order, after }: { order: NodeTransport[]; after: () => unknown }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const [error, setError] = useState('')
  const primary = order[0] ?? 'grpc'
  const mutation = useMutation({
    mutationFn: (p: NodeTransport) =>
      api.post('v1/settings/domains', domainsSchema, { body: { transport_order: transportOrderWithPrimary(p) } }),
    onSuccess: async (_r, p) => {
      toast(`节点主用通道已改为 ${NODE_TRANSPORTS.find((t) => t.value === p)?.label ?? p}，各节点重连后生效`)
      setError('')
      await after()
    },
    onError: (e) => fail(e, (f) => setError(f.transport_order ?? Object.values(f)[0] ?? '')),
  })
  const fallback = order
    .slice(1)
    .map((v) => NODE_TRANSPORTS.find((t) => t.value === v)?.label ?? v)
    .join(' → ')
  return (
    <Select
      label="节点主用通道"
      hint={`节点连面板先走这条，不通时依次换到：${fallback}。三条通道互备，面板侧都在监听；改了以后各节点下一次建流时生效。WebSocket 可以经 CDN 代理（CDN 只见密文，鉴权在内层）。`}
      options={NODE_TRANSPORTS.map((t) => ({ value: t.value, label: `${t.label} — ${t.hint}` }))}
      value={primary}
      error={error}
      status={mutation.isPending ? '保存中…' : undefined}
      disabled={mutation.isPending}
      onChange={(e) => {
        const v = e.target.value as NodeTransport
        if (v !== primary) mutation.mutate(v)
      }}
    />
  )
}

interface EditorProps {
  label: string
  hint: string
  /** 后台存的值；空 = 用缺省 */
  saved: string
  placeholder: string
  save: (value: string) => Promise<unknown>
  done: (value: string) => string
  after: () => unknown
}

/** 一类域名的输入框与保存按钮：本地先校验格式，服务端的字段错误显示在输入框下面 */
function DomainEditor({ label, hint, saved, placeholder, save, done, after }: EditorProps) {
  const toast = useToast()
  const fail = useFailure()
  const [draft, setDraft] = useState<string | null>(null)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const value = draft ?? saved
  const dirty = draft !== null && draft.trim() !== saved
  const error = errors.url ?? errors.node_url ?? errors.notify_base_url ?? errors.base_url ?? Object.values(errors)[0]

  const mutation = useMutation({
    mutationFn: (v: string) => save(v),
    onSuccess: (_r, v) => {
      toast(done(v))
      setDraft(null)
      setErrors({})
      void after()
    },
    onError: (e) => fail(e, (f) => setErrors(f)),
  })

  const submit = () => {
    const msg = nodeUrlProblem(value)
    if (msg) {
      setErrors({ url: msg })
      return
    }
    setErrors({})
    mutation.mutate(value.trim())
  }

  return (
    <div className={css.stack}>
      <Input
        label={label}
        placeholder={placeholder}
        hint={hint}
        value={value}
        inputMode="url"
        spellCheck={false}
        error={error}
        disabled={mutation.isPending}
        onChange={(e) => {
          setDraft(e.target.value)
          if (error) setErrors({})
        }}
      />
      <div>
        <Button variant="primary" size="sm" disabled={!dirty} busy={mutation.isPending} onClick={submit}>
          保存{label}
        </Button>
      </div>
    </div>
  )
}
