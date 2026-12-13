// 分销中心「礼品卡」标签：卡列表（按卡号末尾找、按状态筛、勾选后吸顶操作条）、开卡记录、买家来问怎么办

import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Checkbox, Empty, FilterTabs, Input, Skeleton, Tag } from '../../../ui'
import { Btn, cx, Meta } from '../../kit'
import type { ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { formatDate } from '../common/traffic'
import { GIFT_STATUS_TEXT, GIFT_STATUS_TONE, giftMask, giftPickable, giftTailQuery, giftWhen } from './gift-logic'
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
  const [sel, setSel] = useState<Map<string, GiftCard>>(new Map())
  const [revealing, setRevealing] = useState<GiftCard[] | null>(null)
  const [refunding, setRefunding] = useState<GiftCard[] | null>(null)
  const [help, setHelp] = useState(false)

  if (cards.isError) return <LoadError error={cards.error} what="礼品卡" onRetry={() => void cards.refetch()} />
  if (cards.isPending) return <Skeleton height={240} radius="var(--radius-lg)" />
  const page = cards.data
  const all = Object.values(page.counts).reduce((a, n) => a + n, 0)
  const picked = [...sel.values()]
  const pickedStock = picked.filter((c) => c.status === 'stock')
  const clear = () => setSel(new Map())
  const toggle = (c: GiftCard) =>
    setSel((s) => {
      const n = new Map(s)
      if (n.has(c.id)) n.delete(c.id)
      else n.set(c.id, c)
      return n
    })
  const pickable = page.items.filter((c) => giftPickable(c.status))
  const allPicked = pickable.length > 0 && pickable.every((c) => sel.has(c.id))

  if (all === 0) {
    return (
      <section className={css.card} aria-label="礼品卡">
        <h2 className={css.h}>还没有礼品卡</h2>
        <p className={css.p}>礼品卡是一张卡密：你开好卡，把卡密卖给客户；客户在兑换页自己兑换，拿到订阅链接。没取出过的卡可以随时退款，按开卡时付的钱原数退回余额。</p>
        <Btn tone="hot" disabled={!active || !me.enabled || !me.gift_released} onClick={onOpen}>
          开第一批礼品卡
        </Btn>
      </section>
    )
  }

  return (
    <div className={css.page}>
      <section className={cx(css.card, g.stack)} aria-label="礼品卡">
        <p className={css.p}>没取出的卡能退款，开卡时付的钱原数退回余额。卡密第一次显示、复制或下载后就不能自助退款了，所以要卖几张取几张。</p>
        <Input label="按卡号末尾找" placeholder="如 GYEW" value={q} autoComplete="off" onChange={(e) => setQ(e.target.value)} />
        <FilterTabs
          label="按状态"
          value={status}
          onChange={(v) => {
            setStatus(v)
            clear()
          }}
          items={FILTERS.map((f) => ({ value: f, label: f ? GIFT_STATUS_TEXT[f] : '全部', count: f ? (page.counts[f] ?? 0) : all }))}
        />
        {sel.size > 0 && (
          <div className={g.bar} role="toolbar" aria-label="勾选的卡">
            <span>已选 {sel.size} 张</span>
            <Btn size="sm" disabled={!active} onClick={() => setRevealing(picked)}>
              取卡密
            </Btn>
            <Btn size="sm" tone="danger" disabled={!active || pickedStock.length === 0} onClick={() => setRefunding(pickedStock)}>
              {pickedStock.length ? `退款（${pickedStock.length} 张没取出的）` : '退款'}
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
            <Checkbox
              label="全选这里能取卡密的"
              checked={allPicked}
              disabled={pickable.length === 0}
              onChange={() => setSel(allPicked ? new Map() : new Map(pickable.map((c) => [c.id, c])))}
            />
            <ul className={g.list}>
              {page.items.map((c) => (
                <li key={c.id} className={g.row}>
                  <Checkbox aria-label={`选择 ${giftMask(page.prefix, c.tail)}`} checked={sel.has(c.id)} disabled={!giftPickable(c.status)} onChange={() => toggle(c)} />
                  <div className={g.main}>
                    <div>
                      <span className={g.mono}>{giftMask(page.prefix, c.tail)}</span> <Tag tone={GIFT_STATUS_TONE[c.status]}>{GIFT_STATUS_TEXT[c.status]}</Tag>
                    </div>
                    <Meta size="sm">
                      {c.plan_name} · {giftWhen(c, (iso) => formatDate(iso))}
                    </Meta>
                  </div>
                  <div className={g.acts}>
                    {c.status === 'stock' && (
                      <>
                        <Btn size="sm" tone="soft" disabled={!active} onClick={() => setRevealing([c])}>
                          取卡密
                        </Btn>
                        <Btn size="sm" tone="danger" disabled={!active} onClick={() => setRefunding([c])}>
                          退款
                        </Btn>
                      </>
                    )}
                    {c.status === 'revealed' && (
                      <Btn size="sm" tone="soft" disabled={!active} onClick={() => setRevealing([c])}>
                        看卡密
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
          已兑换的卡由客户自己管理，这里只显示兑换时间。{' '}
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
            <dd>先请买家核对是否输错。还不行，提交工单写明卡号末尾，客服核查。</dd>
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
                    {b.plan_name} × {b.count} · <b>{formatMoney(b.total)}</b>
                  </div>
                  <Meta size="sm">
                    {formatDate(b.created_at)} · 每张 {formatMoney(b.unit_price)} ·{' '}
                    {(['stock', 'revealed', 'redeemed', 'voided'] as const)
                      .filter((k) => b[k] > 0)
                      .map((k) => `${GIFT_STATUS_TEXT[k]} ${b[k]}`)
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
