import { useEffect, useState } from 'react'
import { formatDate } from '../../core/format'
import { Segmented } from '../../ui/Segmented'
import { Tag } from '../../ui/Tag'
import { Btn } from '../kit/Btn'
import { Icon } from '../kit/Icon'
import { Row, Rows, SectionTitle } from '../kit/List'
import { call, ShopError, shopCode, withShop } from './api'
import { BuyTab } from './BuyTab'
import { money, orderHash, ordersOfShop, parseOrderHash, readOrders, safeUrl, STATUS_TEXT, STATUS_TONE, type OrderRef, type SavedOrder } from './logic'
import { OrderView } from './OrderView'
import { RedeemTab } from './RedeemTab'
import { RenewTab } from './RenewTab'
import { shopSchema, type PayMethod, type Shop } from './schemas'
import css from './Shop.module.css'

// 分销分站（GET /shop）：顶上店名、简介与 TG 群；三个标签：买套餐、续费、兑换码；下面是这台设备上下过的单，最后是店家说明。
// 样子照订阅导入页（灰底白卡、kit 的列表与按钮），两页同一份蓝色主题（../blue-theme.ts）。
// 页签写在地址的 tab 里；一张单的地址是 #order=<id>.<token>（付款回跳也回这里）。

const TABS = [
  { value: 'buy', label: '买套餐' },
  { value: 'renew', label: '续费' },
  { value: 'redeem', label: '兑换码' },
] as const
type Tab = (typeof TABS)[number]['value']

const tabOf = (search: string): Tab => TABS.find((t) => t.value === new URLSearchParams(search).get('tab'))?.value ?? 'buy'

function setUrl(tab: Tab, hash: string) {
  const q = new URLSearchParams(location.search)
  if (tab === 'buy') q.delete('tab')
  else q.set('tab', tab)
  const search = q.toString()
  history.replaceState(null, '', `${location.pathname}${search ? `?${search}` : ''}${hash}`)
}

export function ShopPage() {
  const s = shopCode()
  const [shop, setShop] = useState<Shop | null>(null)
  const [err, setErr] = useState<ShopError | null>(null)
  const [tries, setTries] = useState(0)
  const [tab, setTab] = useState<Tab>(() => tabOf(location.search))
  // 打开的那张单：地址里只有 order_id，token 按它从本机记的订单里取
  const [order, setOrder] = useState<{ id: string; payWith: PayMethod | null } | null>(() => {
    const id = parseOrderHash(location.hash)
    return id ? { id, payWith: null } : null
  })
  const [saved, setSaved] = useState<SavedOrder[]>(() => ordersOfShop(readOrders(), s))

  useEffect(() => {
    let live = true
    call(withShop('/v1/shop', s), shopSchema)
      .then((d) => {
        if (!live) return
        setShop(d)
        document.title = d.title
      })
      .catch((e: unknown) => live && setErr(e instanceof ShopError ? e : new ShopError(0, '小店没打开')))
    return () => {
      live = false
    }
  }, [s, tries])

  // 浏览器前进后退、手动改了 hash
  useEffect(() => {
    const onHash = () => {
      const id = parseOrderHash(location.hash)
      setOrder((cur) => (id ? (cur?.id === id ? cur : { id, payWith: null }) : null))
    }
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  }, [])

  const refreshSaved = () => setSaved(ordersOfShop(readOrders(), s))
  const openOrder = (ref: OrderRef, payWith: PayMethod | null = null) => {
    setUrl(tab, orderHash(ref.id))
    setOrder({ id: ref.id, payWith })
    refreshSaved()
    window.scrollTo({ top: 0 })
  }
  const closeOrder = () => {
    setUrl(tab, '')
    setOrder(null)
    refreshSaved()
  }

  if (err && !shop) {
    const gone = err.status === 404
    return (
      <main className={css.page}>
        <section className={css.card}>
          <h1 className={css.h2}>{gone ? '这家小店不存在或已关门' : '小店没打开'}</h1>
          <p className={css.muted}>{gone ? '请检查地址是否完整，或联系卖给你链接的店主。' : err.message}</p>
          {!gone && (
            <Btn tone="soft" full onClick={() => { setErr(null); setTries((n) => n + 1) }}>
              重新打开
            </Btn>
          )}
        </section>
      </main>
    )
  }

  const tg = shop ? safeUrl(shop.telegram_url, true) : null
  const token = order ? readOrders().find((o) => o.id === order.id)?.token : undefined
  return (
    <main className={css.page}>
      <header className={css.head}>
        <h1 className={css.title}>{shop?.title ?? ' '}</h1>
        {shop?.tagline && <p className={css.tagline}>{shop.tagline}</p>}
        {tg && (
          <Btn size="sm" tone="soft" className={css.join} href={tg} target="_blank" rel="noopener noreferrer">
            <Icon name="send" />
            {shop?.telegram_label || '加入 TG 群'}
          </Btn>
        )}
      </header>

      {order ? (
        <div key={order.id} className={`${css.panel} ${css.enter}`}>
          {token ? (
            <OrderView s={s} order={{ id: order.id, token }} payWith={order.payWith} onBack={closeOrder} onStatus={refreshSaved} />
          ) : (
            <NoToken hasOrders={saved.length > 0} onBack={closeOrder} />
          )}
        </div>
      ) : (
        <>
          <Segmented
            label="分站"
            className={css.tabs}
            options={TABS}
            value={tab}
            onChange={(t) => {
              setTab(t)
              setUrl(t, '')
            }}
          />
          <div key={tab} className={`${css.panel} ${css.enter}`} role="region" aria-label={TABS.find((t) => t.value === tab)!.label}>
            {tab === 'buy' && (shop ? <BuyTab shop={shop} s={s} onOrdered={openOrder} /> : <PlansLoading />)}
            {tab === 'renew' && <RenewTab s={s} onOrdered={openOrder} />}
            {tab === 'redeem' && <RedeemTab />}
          </div>
        </>
      )}

      {saved.length > 0 && <MyOrders list={saved} current={token ? (order?.id ?? null) : null} onOpen={(o) => openOrder(o)} />}

      {/* 店家说明放在最下面，同导入页：最多 500 字，放上面会把套餐推出屏幕 */}
      {shop?.intro && (
        <section aria-label="店家说明">
          <SectionTitle>店家说明</SectionTitle>
          <p className={css.intro}>{shop.intro}</p>
        </section>
      )}
    </main>
  )
}

/** 回跳地址里的单不是这个浏览器下的：本机没有它的 token，看不了 */
function NoToken({ hasOrders, onBack }: { hasOrders: boolean; onBack: () => void }) {
  return (
    <section className={css.card}>
      <h2 className={css.h2}>请在下单的那个浏览器里打开</h2>
      <p className={css.muted}>这张单只能在下单时用的浏览器里查看。{hasOrders ? '这个浏览器下过的单在下面「我的订单」里。' : ''}付过款还是找不到，请联系店主。</p>
      <Btn tone="soft" full onClick={onBack}>
        回到小店
      </Btn>
    </section>
  )
}

function PlansLoading() {
  return <div className={css.skel} aria-busy="true" aria-label="套餐加载中" />
}

/** 这台设备上下过的单（最近 5 张），点开接着付或看链接 */
function MyOrders({ list, current, onOpen }: { list: readonly SavedOrder[]; current: string | null; onOpen: (o: SavedOrder) => void }) {
  const rows = list.filter((o) => o.id !== current).slice(0, 5)
  if (rows.length === 0) return null
  return (
    <section aria-label="我的订单">
      <SectionTitle>我的订单</SectionTitle>
      <Rows>
        {rows.map((o) => (
          <Row
            key={o.id}
            title={`${o.kind === 'renewal' ? '续费 ' : ''}${o.plan_name}`}
            sub={`${formatDate(o.at)} · ${money(o.amount)}`}
            end={<Tag tone={STATUS_TONE[o.status]}>{STATUS_TEXT[o.status]}</Tag>}
            onClick={() => onOpen(o)}
          />
        ))}
      </Rows>
    </section>
  )
}
