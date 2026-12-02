import { href } from '../../../core/router'
import { Btn, Chip, Num } from '../../kit'
import { nodeShopTraffic, nodeShopView, type NodeShopItem } from '../common/nodeShop'
import { moneyShort, periodLabel } from '../common/purchase'
import { isLive } from '../common/subscriptions'
import type { Holdings } from '../common/holdings'
import css from './Plans.module.css'

/** 价格档按时长排：月、季、半年、年 */
const months = (p: NodeShopItem['prices'][number]) => (p.interval === 'year' ? 12 : 1) * p.interval_count

/** 持有的节点放在哪一份（续费沿用这一份）；还没放进任何一份时写出来，去我的套餐换一份放 */
function placedIn(item: NodeShopItem, h: Holdings): string {
  const s = item.bound_subscription_id ? h.subs.data?.find((x) => x.id === item.bound_subscription_id) : undefined
  if (s) return `放在「${h.naming.sn(s)}」，续费后还在这一份`
  return item.bound_subscription_id === null ? '还没放进任何一份套餐，到我的套餐里选一份放' : '放在一份已经停用的套餐里，到我的套餐里换一份放'
}

/**
 * 独立节点：单独买一个节点，放进自己的一份套餐（线路与流量都跟那一份走），到期自动消失。需要有一份生效的套餐（一次性也算，2026-12-02）；带每月流量的节点单独计流量、不扣套餐；不能赠送。
 * 版式同按时间套餐的卡片：自适应网格，宽屏一排三张、窄了两张、手机一张（用户 12-02「一排三个自适应」）。
 */
export function NodeList({ items, h }: { items: readonly NodeShopItem[]; h: Holdings }) {
  const hasLiveSub = h.held.some(isLive)
  return (
    <div className={css.nodeGrid}>
      {items.map((item) => {
        const v = nodeShopView(item, hasLiveSub)
        const [first, ...rest] = [...item.prices].sort((a, b) => months(a) - months(b))
        const note = [item.held ? placedIn(item, h) : '', v.note ?? ''].filter(Boolean).join('；')
        return (
          <section key={item.id} id={`node-${item.id}`} className={css.nodeCard} data-current={item.held ? 'true' : undefined}>
            <div className={css.nodeTop}>
              <h3 className={css.nodeName}>{item.name}</h3>
              <Chip tone={item.held ? 'solid' : 'soft'} className={css.nodeChip}>
                {v.status}
              </Chip>
            </div>
            <div className={css.nodePrice}>
              <Num className={css.nodeNum}>{first ? moneyShort(first.amount) : '—'}</Num>
              {first && <small className={css.pUnit}>/ {periodLabel(first.interval, first.interval_count)}</small>}
            </div>
            {rest.length > 0 && (
              <small className={css.nodeAlt}>{rest.map((p) => `${periodLabel(p.interval, p.interval_count)} ${moneyShort(p.amount)}`).join(' · ')}</small>
            )}
            <small className={css.nodeAlt}>{nodeShopTraffic(item)}</small>
            {item.description && <p className={css.nodeDesc}>{item.description}</p>}
            {note && <small className={css.nodeNote}>{note}</small>}
            {v.action && hasLiveSub && (
              <div className={css.nodeAct}>
                <Btn full href={href('/checkout', { node: item.id })} tone={item.held ? 'soft' : 'primary'} id={`btn-node-${item.id}`}>
                  {v.action.label}
                </Btn>
              </div>
            )}
          </section>
        )
      })}
    </div>
  )
}
