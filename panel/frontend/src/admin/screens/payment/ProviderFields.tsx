import { Input } from '../../../ui'
import css from '../billing/Billing.module.css'
import type { ProviderForm } from '../billing/model'

export function FeeFields({
  form,
  errors,
  set,
}: {
  form: ProviderForm
  errors: Record<string, string>
  set: <K extends keyof ProviderForm>(key: K, value: ProviderForm[K]) => void
}) {
  return (
    <>
      <div className={css.grid2}>
        <Input
          label="固定手续费" suffix="元"
          inputMode="decimal"
          value={form.fee_fixed}
          onChange={(e) => set('fee_fixed', e.target.value)}
          error={errors.fee_fixed}
        />
        <Input
          label="比例手续费" suffix="%"
          inputMode="decimal"
          value={form.fee_percent}
          onChange={(e) => set('fee_percent', e.target.value)}
          error={errors.fee_percent}
        />
      </div>
      <p className={css.small}>向用户加收，结账页按渠道显示手续费与合计；用余额付不收。两项都填 0 = 不收。</p>
    </>
  )
}

export function BTCPayNote({ notifyUrl }: { notifyUrl: string }) {
  return (
    <div className={css.stack}>
      <p className={css.small}>
        到 BTCPay「Settings › Webhooks」新建：地址填下面这个，勾选 Invoice settled / expired / invalid，密钥与这里相同。
      </p>
      {notifyUrl ? <span className={css.mono}>{notifyUrl}</span> : <span className={css.small}>建好后在列表「⋯」里复制回调地址</span>}
    </div>
  )
}

export function CoinbaseNote({ notifyUrl }: { notifyUrl: string }) {
  return (
    <div className={css.stack}>
      <p className={css.small}>
        到 Coinbase Commerce「Settings › Webhook subscriptions」添加下面的地址，Shared secret 填到 Webhook 密钥。
      </p>
      {notifyUrl ? <span className={css.mono}>{notifyUrl}</span> : <span className={css.small}>建好后在列表「⋯」里复制回调地址</span>}
    </div>
  )
}

export function CoinPaymentsNote() {
  return (
    <p className={css.small}>
      在 CoinPayments 商户后台关闭「接受部分付款」，少付容差设为 0。
    </p>
  )
}
