import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
// 直接引组件文件：ui/index.ts 连带工单图片压缩的 worker，单页构建不能多出文件
import { Segmented } from '../../ui/Segmented'
import { Btn } from '../kit/Btn'
import css from './RedeemPage.module.css'
import { callCard, expiryLine, minute, normalizeInput, planLine, stateLabel, trafficLine, type CardAction, type CardResult, type CardView } from './logic'

// ---------------------------------------------------------------------------
// 礼品卡兑换页：兑换、查询两个页签。所有分销商共用，不带站点与分销商的品牌。
// 兑换成功只回打码的卡密、套餐与到期，不给订阅入口，引到「查询这张卡」；
// 订阅入口（打开订阅 · 一键添加到 App）与重置只在查询成功后出现，重置先确认。
// 错卡、已销毁、别家的卡一律同一句「这张卡不能用，请核对卡密」（服务端给的话，这里不区分）。
// ---------------------------------------------------------------------------

type Mode = 'redeem' | 'query'
type Screen = { kind: 'form' } | { kind: 'redeemed'; view: CardView } | { kind: 'card'; view: CardView; notice?: string }

export function RedeemPage({ call = callCard }: { call?: (action: CardAction, code: string) => Promise<CardResult> }) {
  const [mode, setMode] = useState<Mode>('redeem')
  const [code, setCode] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [screen, setScreen] = useState<Screen>({ kind: 'form' })
  const [confirming, setConfirming] = useState(false)

  async function run(action: CardAction, then: (view: CardView) => Screen) {
    if (normalizeInput(code) === '') {
      setError('请输入卡密')
      return
    }
    setBusy(true)
    setError('')
    const got = await call(action, code)
    setBusy(false)
    if (got.ok) {
      setScreen(then(got.view))
      return
    }
    // 结果页上出错（多半是限频）：回到表单，卡密还在，把话说清楚
    if (action !== 'redeem') setMode('query')
    setScreen({ kind: 'form' })
    setError(got.message)
  }

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (mode === 'redeem') void run('redeem', (view) => ({ kind: 'redeemed', view }))
    else void run('query', (view) => ({ kind: 'card', view }))
  }

  const back = () => {
    setScreen({ kind: 'form' })
    setError('')
  }

  return (
    <main className={css.page}>
      {screen.kind === 'form' && (
        <>
          <header className={css.head}>
            <span className={css.mark} aria-hidden="true">
              礼
            </span>
            <h1 className={css.title}>礼品卡兑换</h1>
            <p className={css.sub}>输入卡密兑换，或查询已兑换的卡</p>
          </header>
          <Segmented
            className={css.modes}
            label="要做什么"
            value={mode}
            onChange={(m) => {
              setMode(m)
              setError('')
            }}
            options={[
              { value: 'redeem', label: '兑换' },
              { value: 'query', label: '查询' },
            ]}
          />
          <form className={css.card} onSubmit={submit} noValidate>
            <label className={css.label} htmlFor="card-code">
              卡密
            </label>
            <input
              id="card-code"
              className={css.input}
              value={code}
              onChange={(e) => setCode(e.target.value)}
              placeholder="XXXX-XXXX-XXXX-XXXX"
              autoComplete="off"
              autoCapitalize="characters"
              spellCheck={false}
              maxLength={40}
              aria-invalid={error ? true : undefined}
              aria-describedby="card-code-tip"
            />
            <p id="card-code-tip" className={error ? css.error : css.tip} role={error ? 'alert' : undefined}>
              {error || '大小写、横线可省略'}
            </p>
            <Btn type="submit" full busy={busy}>
              {mode === 'redeem' ? '立即兑换' : '查询'}
            </Btn>
          </form>
          {mode === 'redeem' ? (
            <ul className={css.notes}>
              <li>一张卡开通一份独立订阅，不能续费或叠加</li>
              <li>兑换后自动开通，不需要注册</li>
              <li>卡密请妥善保存，之后凭卡密查询和重置链接</li>
            </ul>
          ) : (
            <ul className={css.notes}>
              <li>只能查到这张卡自己的信息</li>
              <li>多次输错会暂时限制查询</li>
            </ul>
          )}
        </>
      )}

      {screen.kind === 'redeemed' && (
        <>
          <header className={css.head}>
            <span className={css.ok} aria-hidden="true">
              ✓
            </span>
            <h1 className={css.title}>兑换成功</h1>
            <p className={css.sub}>订阅已开通</p>
          </header>
          <dl className={css.card}>
            <Line k="卡密" v={<span className={css.mono}>{screen.view.code}</span>} />
            <Line k="套餐" v={planLine(screen.view)} />
            <Line k="到期" v={expiryLine(screen.view)} />
          </dl>
          <Btn full className={css.action} busy={busy} onClick={() => void run('query', (view) => ({ kind: 'card', view }))}>
            查询这张卡
          </Btn>
          <p className={css.center}>订阅链接在查询结果里打开</p>
        </>
      )}

      {screen.kind === 'card' && (
        <>
          <header className={css.head}>
            <span className={css.mark} aria-hidden="true">
              礼
            </span>
            <h1 className={css.title}>查询结果</h1>
            <p className={css.sub}>这张卡的信息</p>
          </header>
          {screen.notice && (
            <p className={css.notice} role="status">
              {screen.notice}
            </p>
          )}
          <dl className={css.card}>
            <Line k="卡密" v={<span className={css.mono}>{screen.view.code}</span>} />
            <Line k="套餐" v={planLine(screen.view)} />
            <Line k="状态" v={<span className={screen.view.state === 'live' || screen.view.state === 'pending' ? undefined : css.warn}>{stateLabel(screen.view.state)}</span>} />
            <Line k="到期" v={expiryLine(screen.view)} />
            <Line k="流量" v={trafficLine(screen.view)} />
            {screen.view.redeemed_at && <Line k="兑换于" v={minute(screen.view.redeemed_at)} />}
          </dl>
          {screen.view.link && (
            <Btn full className={css.action} href={screen.view.link} rel="noreferrer">
              打开订阅 · 一键添加到 App
            </Btn>
          )}
          <Btn full tone="soft" className={css.action} disabled={busy} onClick={() => setConfirming(true)}>
            重置链接
          </Btn>
        </>
      )}

      {screen.kind !== 'form' && (
        <button type="button" className={css.back} onClick={back}>
          ← 换一张卡
        </button>
      )}

      <ResetConfirm
        open={confirming}
        busy={busy}
        onCancel={() => setConfirming(false)}
        onConfirm={() => {
          setConfirming(false)
          void run('reset', (view) => ({ kind: 'card', view, notice: '已重置，旧链接已失效，请在 App 里重新添加' }))
        }}
      />
    </main>
  )
}

function Line({ k, v }: { k: string; v: ReactNode }) {
  return (
    <div className={css.line}>
      <dt>{k}</dt>
      <dd>{v}</dd>
    </div>
  )
}

/** 重置确认框：原生 dialog（模态、Esc 关闭、焦点留在框里） */
function ResetConfirm({ open, busy, onCancel, onConfirm }: { open: boolean; busy: boolean; onCancel: () => void; onConfirm: () => void }) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const d = ref.current
    if (!d) return
    if (open && !d.open) d.showModal()
    if (!open && d.open) d.close()
  }, [open])
  return (
    <dialog ref={ref} className={css.dialog} aria-labelledby="reset-title" onCancel={onCancel}>
      <h2 id="reset-title" className={css.dialogTitle}>
        重置链接？
      </h2>
      <p className={css.dialogText}>旧链接会立即失效，所有已添加的设备都要重新添加新链接。流量和到期时间不变。</p>
      <div className={css.dialogActs}>
        <Btn tone="soft" onClick={onCancel}>
          取消
        </Btn>
        <Btn tone="danger" busy={busy} onClick={onConfirm}>
          确认重置
        </Btn>
      </div>
    </dialog>
  )
}
