import { useState, type FormEvent } from 'react'
import { Input } from '../../ui/Input'
import { Btn } from '../kit/Btn'
import { call, ShopError } from './api'
import { Checkout } from './Checkout'
import { expiryText, isExpired, type OrderRef } from './logic'
import { lookupSchema, type Lookup, type PayMethod } from './schemas'
import css from './Shop.module.css'

// 「续费」：粘贴订阅链接 → 查到这份订阅 → 买多久与付款方式 → 去付款。链接不变，付完自动续上。

export function RenewTab({ s, onOrdered }: { s: string; onOrdered: (ref: OrderRef, method: PayMethod) => void }) {
  const [link, setLink] = useState('')
  const [found, setFound] = useState<{ link: string; sub: Lookup } | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)

  async function lookup(e: FormEvent) {
    e.preventDefault()
    const l = link.trim()
    if (!/^https?:\/\/\S+$/i.test(l)) return setErr('请粘贴完整的订阅链接，以 https:// 开头')
    setBusy(true)
    setErr(null)
    try {
      setFound({ link: l, sub: await call('/v1/shop/renew/lookup', lookupSchema, { method: 'POST', body: { s, link: l } }) })
    } catch (x) {
      setErr(x instanceof ShopError ? x.message : '没查到，请再试一次')
    } finally {
      setBusy(false)
    }
  }

  if (found) {
    const { sub } = found
    const expired = isExpired(sub.expires_at)
    return (
      <div className={`${css.panel} ${css.enter}`}>
        <Btn tone="text" size="sm" className={css.back} onClick={() => setFound(null)}>
          ‹ 换一条链接
        </Btn>
        <section className={css.card} aria-label="续费">
          <div>
            <h2 className={css.h2}>{sub.plan_name}</h2>
            <p className={css.muted}>
              {expired ? '已到期，续费后链接自动恢复' : expiryText(sub)} · 链接尾号 <span className={css.mono}>{found.link.slice(-6)}</span>
            </p>
          </div>
          {!(sub.renewable && sub.prices.length > 0) && <p className={css.note}>这份订阅不能在这里续费。一次性套餐可以在「买套餐」里另买一份，有问题请联系店主。</p>}
        </section>
        {sub.renewable && sub.prices.length > 0 && <Checkout s={s} prices={sub.prices} link={found.link} onOrdered={onOrdered} />}
      </div>
    )
  }

  return (
    <form className={css.card} onSubmit={(e) => void lookup(e)} aria-label="续费">
      <Input
        label="订阅链接"
        mono
        disabled={busy}
        autoComplete="off"
        autoCapitalize="off"
        spellCheck={false}
        inputMode="url"
        placeholder="https://…"
        value={link}
        onChange={(e) => setLink(e.target.value)}
        hint="在 App 的订阅里复制，或找店主要。链接不变，续完自动生效。"
        error={err}
      />
      <Btn tone="hot" full busy={busy} type="submit">
        查一下
      </Btn>
    </form>
  )
}
