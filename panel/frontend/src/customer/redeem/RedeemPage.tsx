import { useState, type FormEvent } from 'react'
import { copyText } from '../../core/clipboard'
import { saveFile } from '../../core/download'
import { Segmented } from '../../ui/Segmented'
import { Btn } from '../kit/Btn'
import css from './RedeemPage.module.css'
import { holdingText, normalize, passwordProblem, post, RedeemError, shopDestination, shopRequest, stateText, trafficText, type Holding, type Preview } from './logic'

// 礼品卡的公共兑换页（GET /redeem，在分销专用订阅域名上；无品牌、免注册）。
// 兑换：输卡密 → 看套餐 → 设管理密码 → 当场拿链接与管理编号（原卡密失效）。卡已兑换过（误关页、换机）就输当时的密码取回。
// 找回：管理编号 + 密码查看、复制、换新链接。网络断了只提示再点一次：服务端认同一卡密 + 同一密码，不会重复兑换。

type Tab = 'redeem' | 'manage'

export function RedeemPage() {
  const [tab, setTab] = useState<Tab>('redeem')
  const [shop, setShop] = useState<{ code: string; preview: Preview } | null>(null)
  return (
    <main className={css.page}>
      <h1 className={css.h1}>兑换礼品卡</h1>
      <p className={css.sub}>不用注册。兑换后直接拿到订阅链接。</p>
      {!shop && document.documentElement.dataset.shop !== '1' && (
        <Segmented
          className={css.seg}
          label="兑换或找回"
          value={tab}
          onChange={setTab}
          options={[
            { value: 'redeem', label: '兑换卡密' },
            { value: 'manage', label: '找回已兑换的' },
          ]}
        />
      )}
      {shop ? <ShopCard {...shop} reset={() => setShop(null)} /> : tab === 'redeem' ? <Redeem onShop={setShop} /> : <Manage />}
    </main>
  )
}

function Field({ label, hint, ...rest }: { label: string; hint?: string } & React.InputHTMLAttributes<HTMLInputElement>) {
  return (
    <label className={css.field}>
      <span>{label}</span>
      <input {...rest} />
      {hint && <small>{hint}</small>}
    </label>
  )
}

function Err({ text }: { text: string | null }) {
  return text ? (
    <p className={css.err} role="alert">
      {text}
    </p>
  ) : null
}

function ShopCard({ code, preview, reset }: { code: string; preview: Preview; reset: () => void }) {
  const [request] = useState(() => shopRequest(code))
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [done, setDone] = useState<ReturnType<typeof shopDestination> | null>(null)
  const c = useCopy()

  async function confirm() {
    setBusy(true)
    setErr(null)
    try {
      const result = shopDestination(await post('/v1/redeem', request))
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
        <h2 className={css.h2}>兑换成功</h2>
        <p className={css.muted}>页面没打开？可以重新打开，或复制订阅链接到 App，无需再次兑换。</p>
        <Btn full href={done.href}>
          重新打开
        </Btn>
        <Btn full tone="soft" onClick={() => void c.copy(done.link, '订阅链接')}>
          复制订阅链接
        </Btn>
        {c.note && (
          <p role="status" className={css.note}>
            {c.note}
          </p>
        )}
      </section>
    )
  return (
    <section className={css.card}>
      {preview.redeemed ? (
        <p role="status">这张卡已经兑换过了。要找回订阅链接，请联系卖家。</p>
      ) : (
        <>
          <h2 className={css.h2}>确认套餐</h2>
          <div className={css.ok}>
            <b>{preview.plan_name}</b>
            <br />
            {preview.permanent ? '长期有效' : 'App 第一次连上后才开始计时'}
          </div>
          <p>卖家可以查看和重置你的订阅链接，也可以停止服务。链接丢失后，请联系卖家找回。</p>
          <Err text={err} />
          <Btn full busy={busy} onClick={() => void confirm()}>
            {err ? '重试' : '确认兑换'}
          </Btn>
        </>
      )}
      <Btn tone="text" disabled={busy} onClick={reset}>
        换一张卡
      </Btn>
    </section>
  )
}

function Redeem({ onShop }: { onShop: (card: { code: string; preview: Preview }) => void }) {
  const [code, setCode] = useState('')
  const [preview, setPreview] = useState<Preview | null>(null)
  const [p1, setP1] = useState('')
  const [p2, setP2] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [done, setDone] = useState<Holding | null>(null)

  async function next(e: FormEvent) {
    e.preventDefault()
    if (normalize(code).length < 16) return setErr('卡密是 16 位字母和数字，请核对')
    setBusy(true)
    setErr(null)
    try {
      const card = await post<Preview>('/v1/redeem/preview', { code })
      if (card.shop_managed) onShop({ code, preview: card })
      else setPreview(card)
    } catch (x) {
      setErr((x as RedeemError).message)
    } finally {
      setBusy(false)
    }
  }

  async function redeem(e: FormEvent) {
    e.preventDefault()
    const problem = preview?.redeemed ? (p1 ? null : '请输入兑换时设的管理密码') : passwordProblem(p1, p2)
    if (problem) return setErr(problem)
    setBusy(true)
    setErr(null)
    try {
      setDone(await post<Holding>('/v1/redeem', { code, password: p1 }))
    } catch (x) {
      const r = x as RedeemError
      setErr(r.fields.password ?? r.message)
    } finally {
      setBusy(false)
    }
  }

  if (done) return <Done h={done} fresh={!preview?.redeemed} />
  if (!preview)
    return (
      <form className={css.card} onSubmit={next}>
        <Field label="卡密" disabled={busy} className={css.mono} autoComplete="off" autoCapitalize="characters" placeholder="XXXX-XXXX-XXXX-XXXX" value={code} onChange={(e) => setCode(e.target.value)} hint="空格、横线、大小写都没关系" />
        <Err text={err} />
        <Btn tone="hot" full busy={busy} type="submit">
          下一步
        </Btn>
      </form>
    )
  return (
    <form className={css.card} onSubmit={redeem}>
      <div className={css.ok}>
        <b>{preview.plan_name}</b>
        <br />
        App 第一次连上后才开始计时
      </div>
      {preview.redeemed ? (
        <>
          <h2 className={css.h2}>这张卡已经兑换过了</h2>
          <p className={css.muted}>如果是你兑换的（刚才关了页面、换了手机），输入当时设的管理密码，就能拿回链接和管理编号。</p>
          <Field label="管理密码" type="password" autoComplete="current-password" value={p1} onChange={(e) => setP1(e.target.value)} />
        </>
      ) : (
        <>
          <h2 className={css.h2}>设一个管理密码</h2>
          <p className={css.muted}>
            换手机、链接找不到时，用它和兑换后给你的<b>管理编号</b>找回订阅。我们没有你的手机号和邮箱，忘了没法找回。
          </p>
          <Field label="管理密码" type="password" autoComplete="new-password" minLength={8} hint="至少 8 位" value={p1} onChange={(e) => setP1(e.target.value)} />
          <Field label="再输一次" type="password" autoComplete="new-password" value={p2} onChange={(e) => setP2(e.target.value)} />
        </>
      )}
      <Err text={err} />
      <Btn tone="hot" full busy={busy} type="submit">
        {preview.redeemed ? '取回' : '兑换'}
      </Btn>
      <button
        type="button"
        className={css.textBtn}
        onClick={() => {
          setPreview(null)
          setErr(null)
          setP1('')
          setP2('')
        }}
      >
        换一张卡
      </button>
    </form>
  )
}

function useCopy() {
  const [note, setNote] = useState<string | null>(null)
  return {
    note,
    copy: async (text: string, what: string) => setNote((await copyText(text)) ? `已复制${what}` : '复制失败，请长按选中复制'),
    say: setNote,
  }
}

function Done({ h, fresh }: { h: Holding; fresh: boolean }) {
  const c = useCopy()
  return (
    <section className={css.card}>
      <div className={css.ok} role="status">
        <b>{fresh ? '兑换成功' : '已取回'}</b>。原卡密已失效。
      </div>
      <h2 className={css.h2}>1 把订阅链接添加到 App</h2>
      <div className={css.linkbox}>{h.link}</div>
      <div className={css.row}>
        <Btn tone="hot" onClick={() => void c.copy(h.link, '订阅链接')}>
          复制链接
        </Btn>
        <a className={css.btnLike} href={h.link} target="_blank" rel="noreferrer">
          添加到 App
        </a>
      </div>
      <p className={css.muted}>没装 App 或一键添加没反应：复制链接，在 App 里添加订阅时粘贴进去。</p>
      <p className={css.muted}>
        {h.plan_name}。{stateText(h)}。
      </p>
      <h2 className={css.h2}>2 保存管理编号</h2>
      <p className={css.muted}>换手机或链接找不到时，用管理编号和刚才设的密码在本页「找回已兑换的」里找回。</p>
      <div className={css.holder}>{h.holder_id}</div>
      <div className={css.row}>
        <Btn tone="soft" onClick={() => void c.copy(h.holder_id, '管理编号')}>
          复制管理编号
        </Btn>
        <Btn tone="soft" onClick={() => saveFile(new Blob([holdingText(h, location.origin + location.pathname)], { type: 'text/plain;charset=utf-8' }), '订阅凭证.txt')}>
          下载保存（TXT）
        </Btn>
      </div>
      <p className={css.muted}>下载的文件里有链接和管理编号，没有密码。</p>
      {c.note && (
        <p className={css.note} role="status">
          {c.note}
        </p>
      )}
    </section>
  )
}

function Manage() {
  const [id, setId] = useState('')
  const [pw, setPw] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [h, setH] = useState<Holding | null>(null)
  const [confirm, setConfirm] = useState(false)
  const c = useCopy()

  async function call(path: string) {
    setBusy(true)
    setErr(null)
    try {
      const got = await post<Holding>(path, { holder_id: id, password: pw })
      if (h && got.link !== h.link) c.say('已换新链接，旧链接已失效。请重新添加到 App，并重新下载保存。')
      setH(got)
      setConfirm(false)
    } catch (x) {
      setErr((x as RedeemError).message)
    } finally {
      setBusy(false)
    }
  }

  if (!h)
    return (
      <form
        className={css.card}
        onSubmit={(e) => {
          e.preventDefault()
          void call('/v1/redeem/holder')
        }}
      >
        <p className={css.muted}>兑换时给你的管理编号和你设的管理密码。</p>
        <Field label="管理编号" className={css.mono} autoCapitalize="characters" placeholder="XXXX-XXXX-XXXX" value={id} onChange={(e) => setId(e.target.value)} />
        <Field label="管理密码" type="password" autoComplete="current-password" value={pw} onChange={(e) => setPw(e.target.value)} />
        <Err text={err} />
        <Btn tone="hot" full busy={busy} type="submit">
          找回订阅
        </Btn>
        <p className={css.muted}>还没兑换？在「兑换卡密」里输入卡密。管理密码忘了没法找回，请联系卖给你的店家。</p>
      </form>
    )
  return (
    <section className={css.card}>
      <p className={css.muted}>
        管理编号 <span className={css.mono}>{h.holder_id}</span>
      </p>
      <dl className={css.kv}>
        <dt>套餐</dt>
        <dd>{h.plan_name}</dd>
        <dt>状态</dt>
        <dd>{stateText(h)}</dd>
        <dt>流量</dt>
        <dd>{trafficText(h)}</dd>
      </dl>
      <h2 className={css.h2}>订阅链接</h2>
      <div className={css.linkbox}>{h.link}</div>
      <div className={css.row}>
        <Btn tone="hot" onClick={() => void c.copy(h.link, '订阅链接')}>
          复制链接
        </Btn>
        <a className={css.btnLike} href={h.link} target="_blank" rel="noreferrer">
          添加到 App
        </a>
        <Btn tone="soft" onClick={() => saveFile(new Blob([holdingText(h, location.origin + location.pathname)], { type: 'text/plain;charset=utf-8' }), '订阅凭证.txt')}>
          下载保存（TXT）
        </Btn>
      </div>
      <hr className={css.hr} />
      <h2 className={css.h2}>手机丢了，或链接被别人知道了？</h2>
      <p className={css.muted}>换一条新链接，旧链接马上失效：丢了的手机、别人的设备都不能再用。你自己的设备要重新添加新链接。</p>
      {confirm ? (
        <div className={css.row}>
          <Btn tone="danger" busy={busy} onClick={() => void call('/v1/redeem/holder/rotate')}>
            确认换新链接
          </Btn>
          <Btn tone="soft" onClick={() => setConfirm(false)}>
            不换了
          </Btn>
        </div>
      ) : (
        <Btn tone="danger" onClick={() => setConfirm(true)}>
          换新链接
        </Btn>
      )}
      <Err text={err} />
      {c.note && (
        <p className={css.note} role="status">
          {c.note}
        </p>
      )}
      <button
        type="button"
        className={css.textBtn}
        onClick={() => {
          setH(null)
          setPw('')
        }}
      >
        退出
      </button>
    </section>
  )
}
