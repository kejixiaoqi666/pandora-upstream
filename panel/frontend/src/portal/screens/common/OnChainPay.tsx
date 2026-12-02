import { useEffect, useState } from 'react'
import { useToast } from '../../../ui'
import { Btn, Num } from '../../kit'
import { copyText } from './clients'
import css from './OnChainPay.module.css'
import { countdownText, networkLabel, secondsLeft, usable, type OnChainDisplay } from './onchain'

/**
 * 链上 USDT 的页内付款信息：收款地址、要转的数量、链、倒计时，都在我们自己的页面里显示，不跳收银台。
 * 付完由外面的订单轮询发现（回调入账），这里不判断到账。数量必须与显示的完全一致，渠道靠它认是哪一单。
 */
export function OnChainPay({
  display,
  cashierUrl,
  onRefresh,
  refreshing,
}: {
  display: OnChainDisplay
  /** 备用入口：渠道自己的收银台页面 */
  cashierUrl: string | null
  /** 过期后重新要一份收款信息 */
  onRefresh: () => void
  refreshing: boolean
}) {
  const toast = useToast()
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [])
  const left = secondsLeft(display.expires_at, now)
  const ok = usable(display, now)
  const net = networkLabel(display.network)

  const copy = async (text: string, what: string) => {
    const ok = await copyText(text)
    toast(ok ? `${what}已复制` : '复制失败，请手动选中复制', ok ? 'ok' : 'danger')
  }

  if (!ok) {
    return (
      <div className={css.box} data-screen="onchain-expired">
        <p className={css.warn}>这份收款信息已经过期，不要再往这个地址转账（转了系统认不出这一单）。点下面重新获取一份。</p>
        <Btn tone="primary" full busy={refreshing} onClick={onRefresh}>
          重新获取收款信息
        </Btn>
      </div>
    )
  }

  return (
    <div className={css.box} data-screen="onchain">
      <span className={css.net}>在 {net} 网络转账</span>
      <div className={css.row}>
        <div className={css.rowMain}>
          <span className={css.label}>转账数量</span>
          <span className={css.big}>
            <Num>{display.amount}</Num> {display.token}
          </span>
        </div>
        <button type="button" className={css.copy} onClick={() => void copy(display.amount, '数量')}>
          复制数量
        </button>
      </div>
      <div className={css.row}>
        <div className={css.rowMain}>
          <span className={css.label}>收款地址</span>
          <span className={css.addr}>{display.address}</span>
        </div>
        <button type="button" className={css.copy} onClick={() => void copy(display.address, '地址')}>
          复制地址
        </button>
      </div>
      {left !== null && <div className={css.timer}>请在 {countdownText(left)} 内完成转账，超时地址作废</div>}
      <p className={css.warn}>
        数量要和上面一模一样（系统靠它认是哪一单），网络别选错，选错了钱到不了。
        <br />
        从币安等交易所转账时，交易所会另外收提现手续费，金额以币安提现页显示的为准：请在提现页把「到账数量」填成上面的数量，别让手续费从里面扣；到账少一点点，系统就认不出这笔付款。
      </p>
      {cashierUrl && (
        <div className={css.alt}>
          也可以<a href={cashierUrl} target="_blank" rel="noopener noreferrer">在收银台页面打开</a>
        </div>
      )}
    </div>
  )
}
