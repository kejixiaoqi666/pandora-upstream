import { useState, type ReactNode } from 'react'
import { Input, Tag } from '../../../ui'
import { Icon, Num, SectionTitle } from '../../kit'
import { gb } from '../common/catalog'
import { grantExpiry, nodePriceTag, nodeShopView, useMyNodeGrants, type MyNodeGrant, type NodeShopItem } from '../common/node-shop'
import { nodeSections } from './labels'
import css from './NodeList.module.css'

/** 节点总数到这么多才给搜索框：两三个一眼就看完了 */
const SEARCH_FROM = 6

/**
 * 独立节点页签（12-05 重排）：上面「我的节点」一眼看清自己有哪些（商店里持有的，加后台直接给的），
 * 下面其余节点一行一个（名字与说明、每月流量、价签），整行点进确认页；节点多时顶上给搜索。
 * 不画卡片框，分区靠留白与小标题、行与行之间一条细线。每月流量只在行上写一次，不再逐个列规则。
 */
export function NodeList({ items, timeZone }: { items: readonly NodeShopItem[]; timeZone?: string }) {
  const grants = useMyNodeGrants()
  const [query, setQuery] = useState('')
  // 后台直接给的不在商店里；读失败当作没有，不挡商店
  const allGifted = (grants.data ?? []).filter((g) => g.source !== 'order' && g.state !== 'ended')
  const { mine, gifted, rest } = nodeSections(items, allGifted, query)
  const mineCount = items.filter((i) => i.held).length + allGifted.length
  const found = mine.length + gifted.length + rest.length

  return (
    <div className={css.page}>
      {items.length + allGifted.length >= SEARCH_FROM && (
        <label className={css.search}>
          <Icon name="search" size={18} className={css.searchIc} />
          <Input type="search" size="sm" aria-label="搜索节点" placeholder="搜索节点" className={css.searchIn} value={query} onChange={(e) => setQuery(e.target.value)} />
        </label>
      )}
      {found === 0 && <p className={css.none}>没有找到「{query.trim()}」</p>}

      {mine.length + gifted.length > 0 && (
        <Section id="node-mine" title="我的节点" count={mine.length + gifted.length}>
          {mine.map((item) => (
            <MineRow key={item.id} item={item} timeZone={timeZone} />
          ))}
          {gifted.map((g) => (
            <GiftedRow key={g.id} g={g} timeZone={timeZone} />
          ))}
        </Section>
      )}

      {rest.length > 0 && (
        <Section id="node-rest" title={mineCount > 0 ? '更多节点' : '全部节点'} count={rest.length}>
          {rest.map((item) => (
            <ShopRow key={item.id} item={item} />
          ))}
        </Section>
      )}
    </div>
  )
}

function Section({ id, title, count, children }: { id: string; title: string; count: number; children: ReactNode }) {
  return (
    <section aria-labelledby={id}>
      <SectionTitle as="h3" className={css.title}>
        <span id={id}>{title}</span> <Num className={css.count}>{count}</Num>
      </SectionTitle>
      <ul className={css.list}>{children}</ul>
    </section>
  )
}

/** 流量：每月 100G；不限额的写「用订阅流量」 */
const trafficText = (bytes: number | null) => (bytes === null ? '用订阅流量' : `${gb(bytes)} / 月`)

/** 持有的：名字、「用到哪天 · 流量」，能续费的整行去续费确认页 */
function MineRow({ item, timeZone }: { item: NodeShopItem; timeZone?: string }) {
  const v = nodeShopView(item, timeZone)
  const body = (
    <>
      <span className={css.main}>
        <span className={css.name}>{item.name}</span>
        <small className={css.sub}>
          {v.status} · {trafficText(item.traffic_bytes)}
        </small>
      </span>
      <span className={css.end}>
        {v.action ? (
          <span className={css.go}>
            {v.action.label}
            <Icon name="chev" size={16} />
          </span>
        ) : v.status !== '长期有效' ? (
          <span className={css.muted}>不能续费</span>
        ) : null}
      </span>
    </>
  )
  return (
    <li>
      {v.action ? (
        <a className={css.row} data-mine="true" href={v.action.href} aria-label={`${v.action.label}${item.name}，${v.status}`}>
          {body}
        </a>
      ) : (
        <div className={css.row} data-mine="true">
          {body}
        </div>
      )}
    </li>
  )
}

/** 后台直接给的：只读，写到期、流量与暂停 */
function GiftedRow({ g, timeZone }: { g: MyNodeGrant; timeZone?: string }) {
  const paused = g.state === 'paused'
  return (
    <li>
      <div className={css.row} data-mine="true">
        <span className={css.main}>
          <span className={css.name}>{g.node_name}</span>
          <small className={css.sub}>
            {grantExpiry(g, timeZone)} · {trafficText(g.traffic?.limit_bytes ?? null)}
          </small>
        </span>
        <span className={css.end}>{paused && <Tag tone="warn">已暂停</Tag>}</span>
      </div>
    </li>
  )
}

/** 没持有的：名字与说明、每月流量、价签；能买的整行去确认页，暂停销售的不能点 */
function ShopRow({ item }: { item: NodeShopItem }) {
  const v = nodeShopView(item)
  const p = nodePriceTag(item)
  const traffic = trafficText(item.traffic_bytes)
  const body = (
    <>
      <span className={css.main}>
        <span className={css.name}>{item.name}</span>
        {/* 手机上流量并进这一行，桌面另占一格 */}
        <small className={css.sub} title={item.description || undefined}>
          <span className={css.subTraffic}>
            {traffic}
            {item.description && ' · '}
          </span>
          {item.description}
        </small>
      </span>
      <span className={css.traffic}>{traffic}</span>
      <span className={css.price}>
        {v.action && p ? (
          <>
            <Num as="b">{p.amount}</Num>
            <small>{p.per}</small>
          </>
        ) : (
          <small>{v.status}</small>
        )}
      </span>
      <span className={css.chev}>{v.action && <Icon name="chev" size={18} />}</span>
    </>
  )
  return (
    <li>
      {v.action ? (
        <a className={css.row} href={v.action.href} aria-label={`${v.action.label}${item.name}，${traffic}，${p ? `${p.amount} ${p.per}` : ''}`}>
          {body}
        </a>
      ) : (
        <div className={css.row} data-off="true">
          {body}
        </div>
      )}
    </li>
  )
}
