// 分销中心「兑换码」标签

import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Checkbox, Empty, FilterTabs, Input, Skeleton, Tag } from '../../../ui'
import { Btn, cx, Meta } from '../../kit'
import type { ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { formatDate } from '../common/traffic'
import { GIFT_STATUS_TEXT, GIFT_STATUS_TONE, giftAddress, giftGroup, giftCanCancel, giftMask, giftPickable, giftStatusText, giftTailQuery, giftWhen } from './gift-logic'
import { GiftDomain } from './GiftDomain'
import { GiftRefundSheet, GiftRevealSheet } from './GiftSheets'
import { useDomain, useGiftBatches, useGiftCards, useGiftLookup } from './queries'
import type { GiftCard, GiftStatus } from './schemas'
import css from './Reseller.module.css'
import g from './Gift.module.css'

const FILTERS: readonly (GiftStatus | '')[] = ['', 'stock', 'revealed', 'redeemed', 'voided']

export function GiftTab({ me, onOpen, onManage }: { me: ResellerMe; onOpen: () => void; onManage: (id: string) => void }) {
  const active = me.status === 'active'
  const domain = useDomain()
  const lookup = useGiftLookup()
  const [code, setCode] = useState('')
  const [status, setStatus] = useState<GiftStatus | ''>('')
  const [q, setQ] = useState('')
  const tail = giftTailQuery(q)
  const cards = useGiftCards({ status, tail }, true)
  const batches = useGiftBatches(true)
  const [sel, setSel] = useState<Set<string>>(new Set())
  const [revealing, setRevealing] = useState<GiftCard[] | null>(null)
  const [refunding, setRefunding] = useState<GiftCard[] | null>(null)
  const [help, setHelp] = useState(false)

  if (cards.isError) return <LoadError error={cards.error} what="兑换码" onRetry={() => void cards.refetch()} />
  if (cards.isPending) return <Skeleton height={240} radius="var(--radius-lg)" />
  const page = cards.data
  const all = Object.values(page.counts).reduce((a, n) => a + n, 0)
  const pickable = page.items.filter((c) => giftPickable(c.status))
  const picked = pickable.filter((c) => sel.has(c.id))
  const mode = picked[0] && giftGroup(picked[0])
  const url = domain.data?.redeem_url ?? page.redeem_url
  const entry = <GiftDomain active={active} url={url} platform={page.platform_redeem_url} query={domain} />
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
      <section className={cx(css.card, g.stack)} aria-label="兑换码">
        {entry}
        <h2 className={css.h}>还没有兑换码</h2>
        <p className={css.p}>兑换时才从你的余额扣款，未兑换的码可以作废。</p>
        <Btn tone="hot" disabled={!active || !me.enabled || !me.gift_released} onClick={onOpen}>
          生成第一批兑换码
        </Btn>
      </section>
    )
  }

  return (
    <div className={css.page}>
      <section className={cx(css.card, g.stack)} aria-label="兑换码">
        {entry}
        <p className={css.p}>仅限已兑换的「本店管理」码。密码卡由买家凭管理编号和密码找回链接。</p>
        <form className={g.line} onSubmit={(e) => {
          e.preventDefault()
          if (!code.trim() || lookup.isPending) return
          lookup.mutate(code.trim(), { onSuccess: (r) => onManage(r.subscription_id) })
        }}>
          <div className={g.main}>
            <Input aria-label="完整兑换码" placeholder="输入完整兑换码" autoComplete="off" value={code} disabled={lookup.isPending} onChange={(e) => { setCode(e.target.value); lookup.reset() }} />
          </div>
          <Btn type="submit" tone="soft" disabled={!code.trim()} busy={lookup.isPending}>查订阅</Btn>
        </form>
        {lookup.error && <p role="alert" className={css.error}>{lookup.error.message}</p>}
        <Input label="按尾号筛选兑换码" placeholder="如 GYEW" value={q} autoComplete="off" maxLength={4} onChange={(e) => { setQ(e.target.value); clear() }} />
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
          <div className={g.bar} role="toolbar" aria-label="勾选的兑换码">
            <span>已选 {picked.length} 张 · {mode}</span>
            <Btn size="sm" disabled={!active} onClick={() => setRevealing(picked)}>
              取出兑换码
            </Btn>
            <Btn size="sm" tone="danger" disabled={!active || !picked.every(giftCanCancel)} onClick={() => setRefunding(picked)}>
              {picked[0]?.pay_on_redeem ? '作废' : '退款'}
            </Btn>
            <Btn size="sm" tone="text" onClick={clear}>
              取消选择
            </Btn>
          </div>
        )}
        {page.items.length === 0 ? (
          <Empty title="没有匹配的兑换码" description={tail ? `没有尾号为 ${tail} 的兑换码。` : '换个状态看看。'} />
        ) : (
          <>
            {[...new Set(pickable.map(giftGroup))].map((kind) => {
              const group = pickable.filter((c) => giftGroup(c) === kind)
              const checked = group.every((c) => sel.has(c.id))
              return group.length > 0 && (
                <Checkbox key={kind} label={`全选可取出的${kind === '本店管理' ? '本店管理码' : kind}`} checked={checked}
                  disabled={mode !== undefined && mode !== kind} onChange={() => setSel(new Set(checked ? [] : group.map((c) => c.id)))} />
              )
            })}
            <ul className={g.list}>
              {page.items.map((c) => (
                <li key={c.id} className={g.row}>
                  <Checkbox aria-label={`选择 ${giftMask(page.prefix, c.tail)}`} checked={giftPickable(c.status) && sel.has(c.id)} disabled={!giftPickable(c.status) || (mode !== undefined && mode !== giftGroup(c))} onChange={() => toggle(c)} />
                  <div className={g.main}>
                    <div>
                      <span className={g.mono}>{giftMask(page.prefix, c.tail)}</span> <Tag tone={GIFT_STATUS_TONE[c.status]}>{giftStatusText(c.status, c.pay_on_redeem)}</Tag>
                    </div>
                    <Meta size="sm">
                      {c.plan_name} · {giftGroup(c)} · {c.pay_on_redeem && c.status !== 'redeemed' ? '未扣款' : `已扣 ${formatMoney(c.unit_price)}`} · {giftWhen(c, (iso) => formatDate(iso))}
                    </Meta>
                  </div>
                  <div className={g.acts}>
                    {!c.shop_managed && c.status === 'redeemed' && <Meta>买家自行管理</Meta>}
                    {c.shop_managed && c.status === 'redeemed' && c.subscription_id && (
                      <Btn size="sm" tone="soft" onClick={() => onManage(c.subscription_id!)}>管理订阅</Btn>
                    )}
                    {giftPickable(c.status) && (
                      <Btn size="sm" tone="soft" disabled={!active} onClick={() => setRevealing([c])}>
                        {c.status === 'stock' ? '取出兑换码' : '查看兑换码'}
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
          <button type="button" className={css.textBtn} onClick={() => setHelp((h) => !h)} aria-expanded={help}>
            买家来问怎么办
          </button>
        </p>
        {help && (
          <dl className={g.help}>
            <dt>本店管理的订阅丢了链接</dt>
            <dd>先核对购买记录，再用完整兑换码查订阅或点「管理订阅」，把链接重新发给买家。</dd>
            <dt>密码卡换手机、链接丢了</dt>
            <dd>密码卡只能在平台地址兑换，由买家用管理编号和密码自行找回或重置链接。</dd>
            <dt>密码卡管理密码忘了</dt>
            <dd>我们没法替他找回，也没法替他改。请他带上卡号末尾和购买记录提交工单，客服核实后处理。</dd>
            <dt>已取出的兑换码用不了</dt>
            <dd>先请买家核对兑换码。兑换时扣款的码还要检查你的余额、今日剩余额度和套餐是否在售。还不行，提交工单写明兑换码尾号，客服核查。</dd>
          </dl>
        )}
      </section>

      <section className={css.card} aria-label="生成记录">
        <h2 className={css.h}>生成记录</h2>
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
        redeemUrl={giftAddress(revealing ?? [], url, page.platform_redeem_url)}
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
