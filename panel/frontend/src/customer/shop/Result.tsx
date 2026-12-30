import { Btn } from '../kit/Btn'
import { Icon } from '../kit/Icon'
import { useCopy } from '../import/useCopy'
import css from './Shop.module.css'
import r from './Result.module.css'

// 拿到订阅之后的那张卡：付款开通、续费成功、兑换成功共用。
// 订阅链接就是这份订阅：复制到 App 里添加；在店铺自有域名上另有「添加到 App」（打开添加页面，10 分钟内有效）。

interface Props {
  title: string
  plan: string
  /** 套餐名下面那一行：到期、待激活、长期有效 */
  status: string
  /** 订阅链接；续费单为空串（客户手里已有链接，服务端不再回给续费单），这时只写结果 */
  link: string
  /** 「添加到 App」打开的地址；没有就不出这个按钮 */
  addHref: string | null
  note?: string
}

export function SubResult({ title, plan, status, link, addHref, note }: Props) {
  const c = useCopy(link)
  return (
    <section className={css.card} aria-label={title}>
      <div className={r.head}>
        <span className={r.ok} aria-hidden="true">
          <Icon name="check" size={22} />
        </span>
        <div>
          <h2 className={r.title}>{title}</h2>
          <p className={css.muted}>
            <b className={r.plan}>{plan}</b>
            <br />
            {status}
          </p>
        </div>
      </div>
      {link && (
        <>
          <div className={r.link}>
            <span className={r.linkLabel}>订阅链接</span>
            <code className={css.mono}>{link}</code>
          </div>
          <div className={css.actions}>
            {addHref && (
              <Btn tone="hot" full href={addHref}>
                添加到 App
              </Btn>
            )}
            <Btn tone={addHref ? 'soft' : 'hot'} full onClick={c.copy}>
              {c.state === 'done' ? '已复制' : '复制链接'}
            </Btn>
          </div>
          {c.state === 'failed' && <p className={css.err}>复制没成功，请长按上面的链接选中复制。</p>}
        </>
      )}
      <p className={css.muted}>{note ?? '在 App 里添加订阅时粘贴这条链接。链接等于这份订阅，别发给别人。'}</p>
    </section>
  )
}
