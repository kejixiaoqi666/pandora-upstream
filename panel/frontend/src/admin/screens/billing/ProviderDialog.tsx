import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Checkbox, Input, Modal, Select, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { providerWrittenSchema, useInvalidateBilling, useTestProvider, type Provider } from './api'
import css from './Billing.module.css'
import {
  PROVIDER_ADAPTERS,
  adapterLabel,
  credentialLabels,
  emptyProviderForm,
  methodLabel,
  minAmountHint,
  providerBody,
  providerFormFrom,
  providerProblems,
  providerTestText,
  secretLine,
  switchAdapter,
  setMethodsText,
  type ProviderForm,
} from './model'
import { BTCPayNote, CoinbaseNote, CoinPaymentsNote, FeeFields } from './ProviderFields'

/** 新建（editing 为空）或编辑在线渠道。每次打开都是一张新表单，也是一次新的写意图 */
export function ProviderDialog({ open, editing, onClose }: { open: boolean; editing: Provider | null; onClose: () => void }) {
  return open ? <ProviderFormModal key={editing?.id ?? 'new'} editing={editing} onClose={onClose} /> : null
}

function ProviderFormModal({ editing, onClose }: { editing: Provider | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateBilling()
  const mode = editing ? 'edit' : 'create'
  const [form, setForm] = useState<ProviderForm>(() => (editing ? providerFormFrom(editing) : emptyProviderForm()))
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const testProvider = useTestProvider()
  const [testing, setTesting] = useState(false)
  const [tested, setTested] = useState<ReturnType<typeof providerTestText> | null>(null)
  const set = <K extends keyof ProviderForm>(key: K, value: ProviderForm[K]) => {
    setForm((f) => ({ ...f, [key]: value }))
    setErrors({})
    setTested(null)
  }

  // 用表单里的值（含没保存的）测一次连通；只在编辑已有渠道时有，新建要先保存
  const test = async () => {
    if (!editing) return
    setTesting(true)
    setTested(null)
    try {
      setTested(providerTestText(await testProvider(editing.code, providerBody(form, 'edit'))))
    } catch (e) {
      fail(e, { fields: setErrors })
    } finally {
      setTesting(false)
    }
  }

  const submit = async () => {
    const problems = providerProblems(
      form,
      mode,
      editing ? { hasCredentials: editing.has_credentials, hasWebhookSecret: editing.has_webhook_secret, baseURL: editing.base_url } : undefined,
    )
    if (Object.keys(problems).length) return setErrors(problems)
    const body = providerBody(form, mode)
    setBusy(true)
    try {
      if (editing) {
        const r = await api.put(`v1/payment-providers/${encodeURIComponent(editing.code)}`, providerWrittenSchema, {
          body,
          idempotencyKey: intent.keyFor([editing.code, body]),
        })
        toast(r.credentials_changed ? `${form.display_name.trim()} 已保存，凭据已更新` : `${form.display_name.trim()} 已保存`)
      } else {
        const r = await api.post('v1/payment-providers', providerWrittenSchema, { body, idempotencyKey: intent.keyFor(body) })
        toast(`渠道 ${r.code} 已创建，核对无误后在卡片上打开「收新单」`)
      }
      intent.reset()
      onClose()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
      void invalidate()
    }
  }

  const cred = credentialLabels(form.adapter)
  const baseLabel = form.adapter === 'btcpay' ? 'BTCPay 服务地址' : form.adapter === 'coinpayments' || form.adapter === 'coinbase' ? 'API 地址' : '站点地址'
  const basePlaceholder =
    form.adapter === 'btcpay' ? 'https://btcpay.example.com' : form.adapter === 'coinpayments' ? 'https://a-api.coinpayments.net' : 'https://pay.example.com'
  const baseHint = form.adapter === 'coinpayments' || form.adapter === 'coinbase' ? '留空用官方地址' : undefined

  return (
    <Modal
      open
      size="md"
      onClose={onClose}
      dismissible={!busy}
      title={editing ? `编辑 ${editing.display_name}` : `新建${adapterLabel(form.adapter)}渠道`}
      subtitle={editing ? '商户号与密钥按现值显示，改完保存即生效' : '保存后默认不收新单，确认无误再打开'}
      actions={
        <>
          {editing && (
            <Button size="dialog" variant="ghost" busy={testing} disabled={busy} onClick={() => void test()}>
              测试连通
            </Button>
          )}
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            {editing ? '保存' : '创建'}
          </Button>
        </>
      }
    >
      <div className={css.dialogBody}>
        {!editing && (
          <Select
            label="渠道类型"
            options={PROVIDER_ADAPTERS.map((a) => ({ value: a.value, label: a.label }))}
            value={form.adapter}
            onChange={(e) => setForm((f) => switchAdapter(f, e.target.value as ProviderForm['adapter']))}
          />
        )}
        <div className={css.grid2}>
          <Input
            label="渠道编码"
            mono
            placeholder="如 epay2"
            hint={editing ? '建后不可改' : '回调地址里用它，建后不可改'}
            value={form.code}
            onChange={(e) => set('code', e.target.value)}
            error={errors.code}
            disabled={editing !== null}
            data-autofocus={editing ? undefined : ''}
          />
          <Input label="名称" value={form.display_name} onChange={(e) => set('display_name', e.target.value)} error={errors.display_name} />
        </div>
        <Input
          label={baseLabel}
          mono
          placeholder={basePlaceholder}
          hint={baseHint}
          value={form.base_url}
          onChange={(e) => set('base_url', e.target.value)}
          error={errors.base_url}
        />
        <Input
          label="通知域名"
          mono
          placeholder="https://pay-cb.example.com"
          hint="可不填，沿用「回调地址」卡里的全局前缀。渠道把付款结果通知到这个域名；要在渠道后台加白的域名就填这里，只写 https://域名，不带路径"
          value={form.notify_domain}
          onChange={(e) => set('notify_domain', e.target.value)}
          error={errors.notify_domain}
        />
        {form.adapter === 'epay' && (
          <>
            <div className={css.grid2}>
              <Input label="下单路径" mono value={form.submit_path} onChange={(e) => set('submit_path', e.target.value)} error={errors.submit_path} />
              <Input label="查询接口路径" mono value={form.api_path} onChange={(e) => set('api_path', e.target.value)} error={errors.api_path} />
            </div>
            <Input
              label="支付类型"
              mono
              autoComplete="off"
              placeholder="alipay, wxpay"
              hint="发给支付网关的 type，多个用逗号分隔，结账页按这个顺序列出。如 alipay、wxpay、qqpay；接 GMPay 填 usdt.binance, usdt.polygon"
              value={form.methods_text}
              onChange={(e) => {
                setForm((f) => setMethodsText(f, e.target.value))
                setErrors({})
              }}
              error={errors.methods}
            />
            <Select
              label="默认方式"
              hint="用户没选方式时用它"
              options={form.methods.map((m) => ({ value: m, label: methodLabel(m) }))}
              value={form.default_method}
              onChange={(e) => set('default_method', e.target.value)}
              error={errors.default_method}
              disabled={form.methods.length === 0}
            />
          </>
        )}
        <div className={css.grid2}>
          {cred.merchant !== '' && (
            <Input
              label={cred.merchant}
              mono
              autoComplete="off"
              value={form.merchant_id}
              onChange={(e) => set('merchant_id', e.target.value)}
              error={errors.merchant_id}
            />
          )}
          <Input
            label={cred.key}
            mono
            type="password"
            autoComplete="new-password"
            placeholder={editing?.has_credentials ? '留空表示不改' : undefined}
            hint={secretLine(editing?.key_info ?? null)}
            value={form.key}
            onChange={(e) => set('key', e.target.value)}
            error={errors.key}
          />
        </div>
        {(form.adapter === 'btcpay' || form.adapter === 'coinbase') && (
          <Input
            label="Webhook 密钥"
            mono
            type="password"
            autoComplete="new-password"
            placeholder={editing?.has_webhook_secret ? '留空表示不改' : undefined}
            hint={secretLine(editing?.webhook_secret_info ?? null)}
            value={form.webhook_secret}
            onChange={(e) => set('webhook_secret', e.target.value)}
            error={errors.webhook_secret}
          />
        )}
        {form.adapter === 'btcpay' && <BTCPayNote notifyUrl={editing?.notify_url ?? ''} />}
        {form.adapter === 'coinbase' && <CoinbaseNote notifyUrl={editing?.notify_url ?? ''} />}
        {form.adapter === 'coinpayments' && <CoinPaymentsNote />}
        <FeeFields form={form} errors={errors} set={set} />
        <Input
          label="最低付款额（元）"
          inputMode="decimal"
          mono
          placeholder={editing ? '留空表示不改' : '留空按 1.00'}
          hint={minAmountHint(mode)}
          value={form.min_amount}
          onChange={(e) => set('min_amount', e.target.value)}
          error={errors.min_amount}
        />
        <Checkbox
          label="允许内网或 http 地址（仅开发环境，生产会被拒绝）"
          checked={form.allow_private_host}
          onChange={(e) => set('allow_private_host', e.target.checked)}
        />
        {errors.allow_private_host && <span className={`${css.small} ${css.tone_danger}`}>{errors.allow_private_host}</span>}
        {tested && (
          <p role="status" className={`${css.small} ${tested.tone === 'ok' ? css.tone_ok : css.tone_danger}`}>
            {tested.text}
          </p>
        )}
        <p className={css.small}>
          {editing ? '「测试连通」用表单里现在的值（含没保存的）向渠道发一个只读请求，不会保存。' : ''}
          保存前会按渠道规则试连一次地址（须为 https 公网地址）。凭据加密保存、不回显。改动在用户端结账页最多 5 分钟后生效（各网关的渠道缓存）。
          {editing ? '' : '新建的渠道先处于「暂停收新单」，核对无误后在卡片上打开。'}
        </p>
      </div>
    </Modal>
  )
}
