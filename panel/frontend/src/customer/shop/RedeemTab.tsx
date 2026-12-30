import { useState, type FormEvent } from 'react'
import { Input } from '../../ui/Input'
import { Btn } from '../kit/Btn'
import { holdingStatus, normalize, post, shopRequest, type Holding, type Preview } from '../redeem/logic'
import { Err } from './parts'
import { addHrefOf } from './logic'
import { SubResult } from './Result'
import css from './Shop.module.css'

// 「兑换码」：与公共兑换页同一套接口（POST v1/redeem/preview、v1/redeem，redeem/logic.ts）。
// 已兑换过的码再输一次就取回那份订阅现在的链接，不再扣款。

type Done = { holding: Holding; again: boolean }

export function RedeemTab() {
  const [code, setCode] = useState('')
  const [preview, setPreview] = useState<{ code: string; preview: Preview; request: ReturnType<typeof shopRequest> } | null>(null)
  const [done, setDone] = useState<Done | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)

  const reset = () => {
    setPreview(null)
    setDone(null)
    setErr(null)
  }

  async function next(e: FormEvent) {
    e.preventDefault()
    if (normalize(code).length < 16) return setErr('兑换码是 16 位字母和数字，请核对')
    setBusy(true)
    setErr(null)
    try {
      const p = await post<Preview>('/v1/redeem/preview', { code })
      const request = shopRequest(code)
      if (p.redeemed) setDone({ holding: await post<Holding>('/v1/redeem', request), again: true })
      else setPreview({ code, preview: p, request })
    } catch (x) {
      setErr((x as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function confirm() {
    if (!preview) return
    setBusy(true)
    setErr(null)
    try {
      // 同一次确认的重试令牌不变：响应丢了再点一次也不会重复兑换
      setDone({ holding: await post<Holding>('/v1/redeem', preview.request), again: false })
    } catch (x) {
      setErr((x as Error).message)
    } finally {
      setBusy(false)
    }
  }

  if (done)
    return (
      <>
        <SubResult
          title={done.again ? '这个兑换码已经兑换过' : '兑换成功'}
          plan={done.holding.plan_name}
          status={holdingStatus(done.holding)}
          link={done.holding.link}
          addHref={done.holding.import_url ? addHrefOf(done.holding.import_url) : null}
          note={done.again ? '下面是你的订阅，没有重新扣费。链接丢了，回来再输一次兑换码就能找回。' : undefined}
        />
        <Btn tone="text" onClick={reset}>
          换个兑换码
        </Btn>
      </>
    )

  if (preview)
    return (
      <section className={`${css.card} ${css.enter}`} aria-label="确认兑换">
        <div>
          <h2 className={css.h2}>{preview.preview.plan_name}</h2>
          <p className={css.muted}>{preview.preview.permanent ? '长期有效' : 'App 第一次连上后才开始计时'}</p>
        </div>
        <p className={css.note}>店主可以查看和重置你的订阅链接。链接丢了，回来再输一次兑换码就能找回。</p>
        <Err text={err} />
        <Btn tone="hot" full busy={busy} onClick={() => void confirm()}>
          {err ? '重试' : '确认兑换'}
        </Btn>
        <Btn tone="text" disabled={busy} onClick={reset}>
          换个兑换码
        </Btn>
      </section>
    )

  return (
    <form className={css.card} onSubmit={(e) => void next(e)} aria-label="兑换码">
      <Input
        label="兑换码"
        mono
        disabled={busy}
        autoComplete="off"
        autoCapitalize="characters"
        spellCheck={false}
        placeholder="XXXX-XXXX-XXXX-XXXX"
        value={code}
        onChange={(e) => setCode(e.target.value)}
        hint="空格、横线、大小写都没关系"
        error={err}
      />
      <Btn tone="hot" full busy={busy} type="submit">
        下一步
      </Btn>
    </form>
  )
}
