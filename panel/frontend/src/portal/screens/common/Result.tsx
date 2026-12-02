import { useEffect, useState, type ReactNode } from 'react'
import { href, navigate } from '../../../core/router'
import { Btn, IconDisc } from '../../kit'
import css from './Result.module.css'

// ---------------------------------------------------------------------------
// 完成页（原型 scrResult）：「发生了什么 / 你要做的 / 没变的」三块；新开一份、换新链接、兑换开新份时
// 把「下一步：新链接 + 添加到 App」放在最上面。确认页付完、兑换卡、换新链接都用它。
// ---------------------------------------------------------------------------
export interface ResultInfo {
  title: string
  /** 「下一步」卡：有它就不写「你要做的：什么都不用做」 */
  next?: ReactNode
  happened: ReactNode[]
  kept: ReactNode[]
  /** 退路一句（「想换回来随时可以…」） */
  changeable?: string
}

/** 付完款的自动去向：几秒后带用户去「我的套餐」复制链接，免得不懂的用户停在这里不知道下一步 */
const AUTO_GO_SECONDS = 8

function useAutoGo(enabled: boolean): number | null {
  const [left, setLeft] = useState(AUTO_GO_SECONDS)
  useEffect(() => {
    if (!enabled) return
    const id = setInterval(() => setLeft((n) => n - 1), 1000)
    return () => clearInterval(id)
  }, [enabled])
  useEffect(() => {
    if (enabled && left <= 0) navigate('/subs')
  }, [enabled, left])
  return enabled ? Math.max(left, 0) : null
}

export function ResultView({ info, autoGo = false }: { info: ResultInfo; autoGo?: boolean }) {
  const left = useAutoGo(autoGo)
  return (
    <div className={css.page} data-screen="result">
      <div className={css.head}>
        <IconDisc name="check" tone="solid" />
        <h2 className={css.title}>{info.title}</h2>
      </div>
      {info.next && (
        <div className={css.next}>
          <h3 className={css.label}>下一步</h3>
          {info.next}
        </div>
      )}
      <div className={css.card}>
        <h3 className={css.label}>发生了什么</h3>
        <ul className={css.list}>
          {info.happened.map((x, i) => (
            <li key={i}>{x}</li>
          ))}
        </ul>
        {!info.next && (
          <>
            <h3 className={css.label}>你要做的</h3>
            <p className={css.text}>什么都不用做。</p>
          </>
        )}
        {info.kept.length > 0 && (
          <>
            <h3 className={css.label}>没变的</h3>
            <ul className={css.list}>
              {info.kept.map((x, i) => (
                <li key={i}>{x}</li>
              ))}
            </ul>
          </>
        )}
        {info.changeable && <p className={css.again}>↺ {info.changeable}</p>}
      </div>
      {autoGo && (
        <Btn href={href('/subs')} tone="hot" full id="btn-use-now">
          立即使用
        </Btn>
      )}
      {left !== null && <p className={css.text}>{left} 秒后自动带你去「我的套餐」，在那里复制链接、添加到 App。</p>}
      <Btn href={href('/subs')} tone={autoGo ? 'soft' : 'primary'} full id="btn-done">
        回到我的套餐
      </Btn>
    </div>
  )
}
