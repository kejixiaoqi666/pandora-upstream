// 分销中心「礼品卡」标签：卡列表（按卡号末尾找、按状态筛、勾选后吸顶操作条）、开卡记录、买家来问怎么办

import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Checkbox, Empty, FilterTabs, Input, Skeleton, Tag } from '../../../ui'
import { Btn, cx, Meta } from '../../kit'
import type { ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { formatDate } from '../common/traffic'
import { GIFT_STATUS_TEXT, GIFT_STATUS_TONE, giftCanCancel, giftMask, giftPickable, giftStatusText, giftTailQuery, giftWhen } from './gift-logic'
import { GiftRefundSheet, GiftRevealSheet } from './GiftSheets'
import { useGiftBatches, useGiftCards } from './queries'
import type { GiftCard, GiftStatus } from './schemas'
import css from './Reseller.module.css'
import g from './Gift.module.css'

const FILTERS: readonly (GiftStatus | '')[] = ['', 'stock', 'revealed', 'redeemed', 'voided']

export function GiftTab({ me, onOpen }: { me: ResellerMe; onOpen: () => void }) {
  const active = me.status === 'active'
  const [status, setStatus] = useState<GiftStatus | ''>('')
  const [q, setQ] = useState('')
  const tail = giftTailQuery(q)
  const cards = useGiftCards({ status, tail }, true)
  const batches = useGiftBatches(true)
  const [sel, setSel] = useState<Set<string>>(new Set())
  const [revealing, setRevealing] = useState<GiftCard[] | null>(null)
  const [refunding, setRefunding] = useState<GiftCard[] | null>(null)
  const [help, setHelp] = useState(false)

  if (cards.isError) return <LoadError error={cards.error} what="礼品卡" onRetry={() => void cards.refetch()} />
  if (cards.isPending) return <Skeleton height={240} radius="var(--radius-lg)" />
  const page = cards.data
  const all = Object.values(page.counts).reduce((a, n) => a + n, 0)
  const pickable = page.items.filter((c) => giftPickable(c.status))
  const picked = pickable.filter((c) => sel.has(c.id))
  const mode = picked[0]?.pay_on_redeem
  const clear = () => setSel(new Set())
  const toggle = (c: GiftCard) =>
    setSel((s) => {
      const n = new Set(s)
      if (n.has(c.id)) n.delete(c.id)
      else n.add(c.id)
      return n
    })

  if (all === 0) {
    return (
      <section className={css.card} aria-label="礼品卡">
        <h2 className={css.h}>还没有礼品卡</h2>
        <p className={css.p}>把卡密卖给客户，客户在兑换页兑换后拿到订阅链接。开卡不扣款，兑换时才从你的余额扣款。未兑换的卡可以作废。</p>
        <Btn tone="hot" disabled={!active || !me.enabled || !me.gift_released} onClick={onOpen}>
          开第一批礼品卡
        </Btn>
      </section>
    )
  }

  return (
    <div className={css.page}>
      <section className={cx(css.card, g.stack)} aria-label="礼品卡">
        <p className={css.p}>新卡按兑换时的价格和折扣扣款，占用当天额度。套餐停售时暂停兑换。未兑换的卡即使已取出也能作废，不退款。</p>
        {page.items.some((c) => !c.pay_on_redeem) && <p className={css.p}>旧卡开卡时已扣款，只有没取出的能退款。新旧卡请分开勾选。</p>}
        <Input label="按卡号末尾找" placeholder="如 GYEW" value={q} autoComplete="off" onChange={(e) => { setQ(e.target.value); clear() }} />
        <FilterTabs
          label="按状态"
          value={status}
          onChange={(v) => {
            setStatus(v)
            clear()
          }}
          items={FILTERS.map((f) => ({ value: f, label: f ? GIFT_STATUS_TEXT[f] : '全部', count: f ? (page.counts[f] ?? 0) : all }))}
        />
        {picked.length > 0 && (
          <div className={g.bar} role="toolbar" aria-label="勾选的卡">
            <span>已选 {picked.length} 张{mode ? '新卡' : '旧卡'}</span>
            <Btn size="sm" disabled={!active} onClick={() => setRevealing(picked)}>
              取卡密
            </Btn>
            <Btn size="sm" tone="danger" disabled={!active || !picked.every(giftCanCancel)} onClick={() => setRefunding(picked)}>
              {mode ? '作废' : '退款'}
            </Btn>
            <Btn size="sm" tone="text" onClick={clear}>
              取消选择
            </Btn>
          </div>
        )}
        {page.items.length === 0 ? (
          <Empty title="没有对得上的卡" description={tail ? `卡号末尾是 ${tail} 的卡不在这里。` : '换个状态看看。'} />
        ) : (
          <>
            {[true, false].map((pay) => {
              const group = pickable.filter((c) => c.pay_on_redeem === pay)
              const checked = group.every((c) => sel.has(c.id))
              return group.length > 0 && (
                <Checkbox key={String(pay)} label={`全选这里能取卡密的${pay ? '新卡' : '旧卡'}`} checked={checked}
                  disabled={mode !== undefined && mode !== pay} onChange={() => setSel(new Set(checked ? [] : group.map((c) => c.id)))} />
              )
            })}
            <ul className={g.list}>
              {page.items.map((c) => (
                <li key={c.id} className={g.row}>
                  <Checkbox aria-label={`选择 ${giftMask(page.prefix, c.tail)}`} checked={giftPickable(c.status) && sel.has(c.id)} disabled={!giftPickable(c.status) || (mode !== undefined && mode !== c.pay_on_redeem)} onChange={() => toggle(c)} />
                  <div className={g.main}>
                    <div>
                      <span className={g.mono}>{giftMask(page.prefix, c.tail)}</span> <Tag tone={GIFT_STATUS_TONE[c.status]}>{giftStatusText(c.status, c.pay_on_redeem)}</Tag>
                    </div>
                    <Meta size="sm">
                      {c.plan_name} · {c.pay_on_redeem ? (c.status === 'redeemed' ? `兑换实扣 ${formatMoney(c.unit_price)}` : '新卡未扣款') : `旧卡开卡扣款 ${formatMoney(c.unit_price)}`} · {giftWhen(c, (iso) => formatDate(iso))}
                    </Meta>
                  </div>
                  <div className={g.acts}>
                    {giftPickable(c.status) && (
                      <Btn size="sm" tone="soft" disabled={!active} onClick={() => setRevealing([c])}>
                        {c.status === 'stock' ? '取卡密' : '看卡密'}
                      </Btn>
                    )}
                    {giftCanCancel(c) && (
                      <Btn size="sm" tone="danger" disabled={!active} onClick={() => setRefunding([c])}>
                        {c.pay_on_redeem ? '作废' : '退款'}
                      </Btn>
                    )}
                  </div>
                </li>
              ))}
            </ul>
            {page.total > page.items.length && <Meta size="sm">只显示最新的 {page.items.length} 张，按卡号末尾找能找到更早的。</Meta>}
          </>
        )}
        <p className={css.p}>
          已兑换的卡由客户自己管理。{' '}
          <button type="button" className={css.textBtn} onClick={() => setHelp((h) => !h)} aria-expanded={help}>
            买家来问怎么办
          </button>
        </p>
        {help && (
          <dl className={g.help}>
            {page.redeem_url && (
              <>
                <dt>兑换页</dt>
                <dd className={g.mono}>{page.redeem_url}</dd>
              </>
            )}
            <dt>换手机、链接丢了</dt>
            <dd>让买家打开兑换页，点「找回已兑换的」，用兑换时给他的管理编号和他设的密码找回链接；在那里也能换新链接，让旧手机不能再用。</dd>
            <dt>管理密码忘了</dt>
            <dd>我们没法替他找回，也没法替他改。请他带上卡号末尾和购买记录提交工单，客服核实后处理。</dd>
            <dt>已取出、还没兑换的卡说用不了</dt>
            <dd>先请买家核对卡密。新卡还要检查你的余额、今日剩余额度和套餐是否在售。还不行，提交工单写明卡号末尾，客服核查。</dd>
          </dl>
        )}
      </section>

      <section className={css.card} aria-label="开卡记录">
        <h2 className={css.h}>开卡记录</h2>
        {batches.isPending ? (
          <Skeleton height={80} />
        ) : (
          <ul className={g.list}>
            {(batches.data?.items ?? []).map((b) => (
              <li key={b.id} className={g.row}>
                <div className={g.main}>
                  <div>
                    {b.plan_name} × {b.count} · <b>{b.pay_on_redeem ? '兑换时扣款' : `旧卡开卡扣款 ${formatMoney(b.total)}`}</b>
                  </div>
                  <Meta size="sm">
                    {formatDate(b.created_at)} · {b.pay_on_redeem ? '开卡时参考价' : '开卡单价'} {formatMoney(b.unit_price)}/张 ·{' '}
                    {(['stock', 'revealed', 'redeemed', 'voided'] as const)
                      .filter((k) => b[k] > 0)
                      .map((k) => `${giftStatusText(k, b.pay_on_redeem)} ${b[k]}`)
                      .join(' · ')}
                  </Meta>
                </div>
              </li>
            ))}
          </ul>
        )}
      </section>

      <GiftRevealSheet
        cards={revealing}
        redeemUrl={page.redeem_url}
        onClose={() => {
          setRevealing(null)
          clear()
        }}
      />
      <GiftRefundSheet
        cards={refunding}
        onClose={() => {
          setRefunding(null)
          clear()
        }}
      />
    </div>
  )
}
