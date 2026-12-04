import { Btn } from '../../kit'
import { gb } from '../common/catalog'
import { nodePriceTag, nodeShopView, type NodeShopItem } from '../common/node-shop'
import { FactList, OfferCard } from '../common/PlanCard'
import { PickList } from './PickList'
import css from './Plans.module.css'

/** 要点：每月流量、放进哪里、用完怎样（与按时间、一次性卡片的对勾列表同一种） */
function nodeFacts(item: NodeShopItem) {
  return [
    item.traffic_bytes === null
      ? { key: 'traffic', content: <span>流量记在放它的那份订阅上</span> }
      : {
          key: 'traffic',
          content: (
            <span>
              每月 <b>{gb(item.traffic_bytes)}</b> 流量，不占订阅的流量
            </span>
          ),
        },
    { key: 'bind', content: <span>放进你的一份订阅里用</span> },
    ...(item.traffic_bytes === null ? [] : [{ key: 'stop', content: <span>用完只停这个节点</span> }]),
  ]
}

/**
 * 独立节点：与套餐同一种卡片（桌面三列、手机单选展开）。价格下写持有情况（用到 … / 长期有效 / 暂停销售），
 * 没买过的写清零规则；按钮「购买 / 续费」去 #/checkout?node=<商品>。买了放进自己的一份订阅里用，不能转给别人。
 */
export function NodeList({ items, timeZone }: { items: readonly NodeShopItem[]; timeZone?: string }) {
  const rows = items.map((item) => {
    const v = nodeShopView(item, timeZone)
    const alt = v.status ?? (item.traffic_bytes === null ? null : '每月流量按购买日清零')
    return { item, v, price: nodePriceTag(item), alt }
  })
  const button = (r: (typeof rows)[number], id: string) =>
    r.v.action ? (
      <Btn href={r.v.action.href} tone={r.item.held ? 'primary' : 'soft'} full id={id} aria-label={`${r.v.action.label}${r.item.name}`}>
        {r.v.action.label}
      </Btn>
    ) : null
  const badge = (item: NodeShopItem) => (item.held ? ({ text: '你在用', tone: 'soft' } as const) : null)
  const open = rows.find((r) => r.item.held) ?? rows[0]

  return (
    <>
      <div className={css.plans} aria-label="独立节点">
        {rows.map((r) => (
          <OfferCard
            key={r.item.id}
            id={`node-${r.item.id}`}
            title={r.item.name}
            badge={badge(r.item)}
            description={r.item.description}
            amount={r.price ? r.price.amount.replace(/^¥/, '') : null}
            unit={r.price?.per ?? ''}
            alt={r.alt}
            facts={<FactList items={nodeFacts(r.item)} />}
            action={button(r, `btn-node-${r.item.id}`)}
            note={r.v.note}
            current={r.item.held}
          />
        ))}
      </div>
      <PickList
        defaultOpen={open?.item.id ?? null}
        items={rows.map((r) => ({
          id: r.item.id,
          title: r.item.name,
          badge: badge(r.item),
          short: r.item.traffic_bytes === null ? '流量记在订阅上' : `每月 ${gb(r.item.traffic_bytes)}`,
          amount: r.price?.amount ?? '—',
          unit: r.price?.per ?? '',
          current: r.item.held,
          body: (
            <>
              {r.alt && <p className={css.pkAlt}>{r.alt}</p>}
              <FactList items={nodeFacts(r.item).slice(1)} />
              {r.v.action && <div className={css.pkAct}>{button(r, `btn-pick-node-${r.item.id}`)}</div>}
              {r.v.note && <p className={css.pkNote}>{r.v.note}</p>}
            </>
          ),
        }))}
      />
    </>
  )
}
