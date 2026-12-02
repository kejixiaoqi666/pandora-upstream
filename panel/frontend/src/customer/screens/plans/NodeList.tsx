import { Btn, Num } from '../../kit'
import { gbParts } from '../common/catalog'
import { nodePriceTag, nodeShopView, nodeTrafficText, type NodeShopItem } from '../common/node-shop'
import css from './Plans.module.css'

/**
 * 独立节点的行列表（与一次性套餐同一种行，样稿 .once 的 .on-row）：左边每月流量，中间名字、说明、流量怎么算与持有情况，
 * 右边价格与按钮。买了放进自己的一份订阅里用，不能转给别人。
 */
export function NodeList({ items, timeZone }: { items: readonly NodeShopItem[]; timeZone?: string }) {
  return (
    <div className={css.once} aria-label="独立节点">
      {items.map((item) => {
        const v = nodeShopView(item, timeZone)
        const price = nodePriceTag(item)
        const traffic = item.traffic_bytes === null ? null : gbParts(item.traffic_bytes)
        return (
          <section key={item.id} id={`node-${item.id}`} className={css.onRow} data-current={item.held ? 'true' : undefined}>
            <div className={css.onGb}>
              {traffic ? (
                <>
                  <Num className={css.gbNum}>{traffic.value}</Num>
                  <small className={css.gbUnit}>{traffic.unit} / 月</small>
                </>
              ) : (
                <Num className={css.gbNum}>不限</Num>
              )}
            </div>
            <div className={css.onT}>
              <h3 className={css.onName}>{item.name}</h3>
              {item.description && <small className={css.onSub}>{item.description}</small>}
              <small className={css.onSub}>
                {nodeTrafficText(item.traffic_bytes)}
                {v.status && ` · ${v.status}`}
              </small>
            </div>
            <div className={css.onP}>
              {price ? (
                <>
                  <Num className={css.pNum}>{price.amount}</Num>
                  <small className={css.pPer}>{price.per}</small>
                </>
              ) : (
                <Num className={css.pNum}>—</Num>
              )}
            </div>
            <div className={css.onA}>
              {v.action ? (
                <Btn size="sm" full href={v.action.href} tone={item.held ? 'hot' : 'primary'} id={`btn-node-${item.id}`}>
                  {v.action.label}
                </Btn>
              ) : null}
              {v.note && <p className={css.next}>{v.note}</p>}
            </div>
          </section>
        )
      })}
    </div>
  )
}
