import { useState } from 'react'
import { Button, Checkbox, Input, PasswordInput, Select, TextArea } from '../../../ui'
import type { OutboundRow } from './logic'
import css from './outbound.module.css'
import { PROXY_KINDS, applyProxyForm, parseProxyLink, parseSettings, proxyFormFrom, proxyFormUsable, proxyKindOf, switchProxyKind, type ProxyForm, type ProxyKind } from './outboundProxy'

/**
 * 出站的填写区：标签 + 种类（SOCKS5 / HTTP / HTTPS / Shadowsocks）+ 服务器、端口、用户名、密码，
 * HTTPS 另有 SNI 与「跳过证书校验」；可以直接粘贴 socks5://用户:密码@主机:端口 一类的链接一键填好。
 * 数据仍是 OutboundRow（type + settings 文本），表单只是读写 settings 里节点端认的那几个键；
 * 别的键原样保留，要改它们或遇到表单表达不了的 settings（嵌套 tls、非法 JSON、Shadowsocks）用下面的 JSON 框。
 */
export function OutboundFields({
  row,
  disabled,
  error,
  tagPlaceholder,
  onChange,
}: {
  row: OutboundRow
  disabled: boolean
  error?: string
  tagPlaceholder?: string
  onChange: (patch: Partial<OutboundRow>) => void
}) {
  const [link, setLink] = useState('')
  const [linkError, setLinkError] = useState<string | null>(null)
  const [jsonOpen, setJsonOpen] = useState(false)
  const settings = parseSettings(row.settings)
  const kind = proxyKindOf(row.type, settings)
  const formKind: ProxyKind | null = kind && kind !== 'shadowsocks' && proxyFormUsable(settings) ? kind : null
  const form = formKind && settings ? proxyFormFrom(settings) : null

  const edit = (patch: Partial<ProxyForm>) => {
    if (!formKind || !settings || !form) return
    onChange({ settings: JSON.stringify(applyProxyForm(formKind, { ...form, ...patch }, settings), null, 2) })
  }

  const applyLink = () => {
    const r = parseProxyLink(link)
    if (!r.ok) return setLinkError(r.error)
    const base = parseSettings(row.settings) ?? {}
    const next = applyProxyForm(r.kind, r.form, base)
    onChange({ type: r.kind === 'socks5' ? 'socks' : 'http', settings: JSON.stringify(next, null, 2), ...(r.name && !row.tag.trim() ? { tag: r.name } : {}) })
    setLink('')
    setLinkError(null)
  }

  const kindOptions: Array<{ value: string; label: string }> = PROXY_KINDS.map(([value, label]) => ({ value, label }))
  if (kind === null) kindOptions.unshift({ value: row.type, label: `${row.type}（节点端不支持）` })

  return (
    <div className={css.fields}>
      <Input label="标签" mono value={row.tag} disabled={disabled} placeholder={tagPlaceholder ?? '如 US-LAX-01'} onChange={(e) => onChange({ tag: e.target.value })} />
      <Select
        label="类型"
        value={kind ?? row.type}
        disabled={disabled}
        onChange={(e) => {
          const next = PROXY_KINDS.find(([k]) => k === e.target.value)
          if (next) onChange(switchProxyKind(next[0], row.settings))
        }}
        options={kindOptions}
      />
      {form && formKind && (
        <>
          <div className={css.linkRow}>
            <Input
              label="粘贴代理链接，一键填好"
              mono
              value={link}
              disabled={disabled}
              error={linkError ?? undefined}
              placeholder="socks5://用户:密码@主机:端口　或 http:// 、https://"
              onChange={(e) => (setLink(e.target.value), setLinkError(null))}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && link.trim()) {
                  e.preventDefault()
                  applyLink()
                }
              }}
            />
            <Button size="md" disabled={disabled || !link.trim()} onClick={applyLink}>
              识别
            </Button>
          </div>
          <Input label="服务器" mono value={form.server} disabled={disabled} placeholder="proxy.example.com 或 IP" onChange={(e) => edit({ server: e.target.value })} />
          <Input label="端口" mono inputMode="numeric" value={form.port} disabled={disabled} placeholder="1080" onChange={(e) => edit({ port: e.target.value })} />
          <Input label="用户名（选填）" mono value={form.username} disabled={disabled} autoComplete="off" onChange={(e) => edit({ username: e.target.value })} />
          <PasswordInput label="密码（选填）" mono value={form.password} disabled={disabled} autoComplete="new-password" onChange={(e) => edit({ password: e.target.value })} />
          {formKind === 'https' && (
            <>
              <Input label="SNI（选填）" mono value={form.sni} disabled={disabled} placeholder="不填就用服务器地址" onChange={(e) => edit({ sni: e.target.value })} />
              <Checkbox label="跳过证书校验（只给自签证书的代理用）" checked={form.insecure} disabled={disabled} onChange={(e) => edit({ insecure: e.target.checked })} />
            </>
          )}
        </>
      )}
      {!form && kind !== 'shadowsocks' && kind !== null && <div className={css.note}>这份 settings 里有表单管不了的设置（如自带证书的 tls），请直接改下面的 JSON。</div>}
      {kind === null && <div className={css.note}>节点端不支持这种出站，保存会被拒绝。请删除这一条，或改成上面的类型。</div>}
      {form ? (
        <div className={css.json}>
          <Button size="xs" variant="ghost" onClick={() => setJsonOpen(!jsonOpen)} aria-expanded={jsonOpen}>
            {jsonOpen ? '收起高级设置（JSON）' : '高级设置（JSON）'}
          </Button>
          {jsonOpen && <TextArea label="settings（JSON）" mono rows={5} value={row.settings} disabled={disabled} onChange={(e) => onChange({ settings: e.target.value })} />}
        </div>
      ) : (
        <div className={css.json}>
          <TextArea label="settings（JSON）" mono rows={5} value={row.settings} disabled={disabled} placeholder='{"server": "proxy.example.com", "server_port": 8388, "method": "aes-256-gcm", "password": "…"}' onChange={(e) => onChange({ settings: e.target.value })} />
        </div>
      )}
      {error && <div className={css.error} role="alert">{error}</div>}
    </div>
  )
}
