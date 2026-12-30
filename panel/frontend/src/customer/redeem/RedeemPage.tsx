import { useState, type FormEvent } from 'react'
import { copyText } from '../../core/clipboard'
import { Input } from '../../ui/Input'
import { Btn } from '../kit/Btn'
import css from './RedeemPage.module.css'
import { holdingStatus, normalize, post, RedeemError, shopDestination, shopRequest, type Holding, type Preview } from './logic'

// 分销兑换页：输入兑换码，确认套餐后兑换，直接打开导入页。长相同导入页与分站（蓝色一套，.agents/rules/design-spec-blue.md）。已兑换的码再输一次就取回那份订阅的链接（xiaobai 12-20 定）。

type Done = ReturnType<typeof shopDestination> & { plan: string; status: string }
type Found = { code: string; preview: Preview; recovered?: Done }

const doneOf = (h: Holding): Done => ({ ...shopDestination(h), plan: h.plan_name, status: holdingStatus(h) })

export function RedeemPage() {
  const [shop, setShop] = useState<Found | null>(null)
  return (
    <main className={css.page}>
      <h1 className={css.h1}>兑换订阅</h1>
      <p className={css.sub}>不用注册。兑换后直接拿到订阅链接。</p>
      {shop ? <ShopCard {...shop} reset={() => setShop(null)} /> : <Redeem onShop={setShop} />}
    </main>
  )
}

function Err({ text }: { text: string | null }) {
  return text ? (
    <p className={css.err} role="alert">
      {text}
    </p>
  ) : null
}

function ShopCard({ code, preview, recovered, reset }: Found & { reset: () => void }) {
  const [request] = useState(() => shopRequest(code))
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [done, setDone] = useState<Done | null>(recovered ?? null)
  const c = useCopy()

  async function confirm() {
    setBusy(true)
    setErr(null)
    try {
      const result = doneOf(await post<Holding>('/v1/redeem', request))
      setDone(result)
      location.assign(result.href)
    } catch (x) {
      setErr((x as Error).message)
    } finally {
      setBusy(false)
    }
  }

  if (done)
    return (
      <section className={css.card}>
        <h2 className={css.h2}>{recovered ? '这个兑换码已经兑换过' : '兑换成功'}</h2>
        <p className={css.muted}>{recovered ? '下面是你的订阅，没有重新扣费。' : '页面没打开？可以重新打开，或复制订阅链接到 App，无需再次兑换。'}</p>
        <div className={css.ok}>
          <b>{done.plan}</b>
          <br />
          {done.status}
        </div>
        <Btn full href={done.href}>
          {recovered ? '打开添加页面' : '重新打开'}
        </Btn>
        <Btn full tone="soft" onClick={() => void c.copy(done.link, '订阅链接')}>
          复制订阅链接
        </Btn>
        {c.note && (
          <p role="status" className={css.note}>
            {c.note}
          </p>
        )}
        {recovered && (
          <Btn tone="text" onClick={reset}>
            换个兑换码
          </Btn>
        )}
      </section>
    )
  return (
    <section className={css.card}>
      <h2 className={css.h2}>确认套餐</h2>
      <div className={css.ok}>
        <b>{preview.plan_name}</b>
        <br />
        {preview.permanent ? '长期有效' : 'App 第一次连上后才开始计时'}
      </div>
      <p className={css.body}>卖家可以查看和重置你的订阅链接，也可以停止服务。链接丢了，回这个页面再输一次兑换码就能找回。</p>
      <Err text={err} />
      <Btn full busy={busy} onClick={() => void confirm()}>
        {err ? '重试' : '确认兑换'}
      </Btn>
      <Btn tone="text" disabled={busy} onClick={reset}>
        换个兑换码
      </Btn>
    </section>
  )
}

// 导入页过期（10 分钟、只在兑换的那个浏览器里）时服务端跳回 /redeem#expired
const expired = () => location.hash === '#expired'

function Redeem({ onShop }: { onShop: (card: Found) => void }) {
  const [code, setCode] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)

  async function next(e: FormEvent) {
    e.preventDefault()
    if (normalize(code).length < 16) return setErr('兑换码是 16 位字母和数字，请核对')
    setBusy(true)
    setErr(null)
    try {
      const preview = await post<Preview>('/v1/redeem/preview', { code })
      // 已兑换的码：直接取回那份订阅的链接，不再扣款
      onShop({ code, preview, recovered: preview.redeemed ? doneOf(await post<Holding>('/v1/redeem', shopRequest(code))) : undefined })
    } catch (x) {
      setErr((x as RedeemError).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className={css.card} onSubmit={next}>
      {expired() && (
        <p role="status" className={css.ok}>
          刚才的页面已过期。你的订阅还在，再输一次兑换码就能重新拿到订阅链接。
        </p>
      )}
      <Input label="兑换码" mono disabled={busy} autoComplete="off" autoCapitalize="characters" spellCheck={false} placeholder="XXXX-XXXX-XXXX-XXXX" value={code} onChange={(e) => setCode(e.target.value)} hint="空格、横线、大小写都没关系" error={err} />
      <Btn tone="hot" full busy={busy} type="submit">
        下一步
      </Btn>
    </form>
  )
}

function useCopy() {
  const [note, setNote] = useState<string | null>(null)
  return {
    note,
    copy: async (text: string, what: string) => setNote((await copyText(text)) ? `已复制${what}` : '复制失败，请长按选中复制'),
  }
}
