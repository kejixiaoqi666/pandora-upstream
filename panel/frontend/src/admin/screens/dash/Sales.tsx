import { useMemo, useState } from 'react'
import { Card, Segmented } from '../../../ui'
import { useSales, type RevenueDays } from './queries'
import { CardEmpty, CardError, PanelSkeleton, Section } from './parts'
import rank from './Rank.module.css'
import { salesView } from './sales-model'
import css from './Sales.module.css'

const DAY_OPTIONS = [
  { value: '7', label: '7 天' },
  { value: '30', label: '30 天' },
  { value: '90', label: '90 天' },
] as const

/** 「销售与续费」：收入构成（新购、续费、换套餐与按套餐）与到期前瞻；两张卡共用一次请求 */
export function Sales() {
  const [days, setDays] = useState<RevenueDays>(30)
  const q = useSales(days)
  const view = useMemo(() => (q.data ? salesView(q.data) : null), [q.data])

  return (
    <Section id="dash-sales" title="销售与续费" sub="只算套餐的新购、续费与换套餐，不含充值">
      <div className={css.two}>
        <Card
          flush
          title="收入构成"
          subtitle={view ? `近 ${days} 天 · ${view.total}` : undefined}
          extra={
            <Segmented
              size="sm"
              label="区间"
              options={DAY_OPTIONS}
              value={String(days) as '7' | '30' | '90'}
              onChange={(v) => setDays(Number(v) as RevenueDays)}
            />
          }
        >
          {q.isError && !q.data ? (
            <CardError what="收入构成" error={q.error} onRetry={() => void q.refetch()} />
          ) : !view ? (
            <div className={css.pad}>
              <PanelSkeleton rows={5} height={22} />
            </div>
          ) : view.empty ? (
            <CardEmpty title="这段时间没有套餐销售" text="有用户购买或续费后，这里按类型和套餐拆开显示" />
          ) : (
            <div className={css.body}>
              <div className={css.stack} role="img" aria-label="新购、续费、换套餐的金额占比">
                {view.kinds.map((k) => (
                  <i key={k.key} className={`${css.seg} ${css[k.key]}`} style={{ width: `${k.widthPct}%` }} />
                ))}
              </div>
              <ul className={css.legend}>
                {view.kinds.map((k) => (
                  <li key={k.key}>
                    <i className={`${css.dot} ${css[k.key]}`} />
                    <span>{k.label}</span>
                    <b>{k.amount}</b>
                    <span className={css.faint}>{k.share}</span>
                  </li>
                ))}
              </ul>
              <div className={rank.headerRow}>
                <span>套餐</span>
                <span className={rank.alignRight}>金额</span>
                <span className={rank.alignRight}>占比</span>
              </div>
              <ol className={rank.rankList}>
                {view.plans.map((p) => (
                  <li key={p.key} className={rank.rankItem}>
                    <div className={rank.rowLink}>
                      <span className={rank.barNameCell}>
                        <i className={rank.bar} style={{ width: `${p.barPct}%` }} />
                        <span className={rank.nameText}>{p.name}</span>
                      </span>
                      <span className={rank.metricVal}>{p.amount}</span>
                      <span className={rank.percentVal}>{p.share}</span>
                    </div>
                  </li>
                ))}
              </ol>
            </div>
          )}
        </Card>

        <Card flush title="到期前瞻" subtitle="按每份订阅上一笔付费估续费额">
          {q.isError && !q.data ? (
            <CardError what="到期前瞻" error={q.error} onRetry={() => void q.refetch()} />
          ) : !view ? (
            <div className={css.pad}>
              <PanelSkeleton rows={3} height={48} />
            </div>
          ) : (
            <div className={css.expiring}>
              {view.expiring.map((b) => (
                <div key={b.key} className={css.exp}>
                  <div className={css.expLabel}>{b.label}</div>
                  <div className={css.expCount}>
                    {b.count}
                    <small>份</small>
                  </div>
                  <div className={css.expEst}>
                    预计续费 <b>{b.estimate}</b>
                  </div>
                  {b.note !== '' && <div className={css.faint}>{b.note}</div>}
                </div>
              ))}
              <p className={css.hint}>
                累计口径，7 天内包含 3 天内。估的是“如果都按上次的价格续”，实际续费率没算进去，只看大概量级。
                {view.renewalShare !== '' && <> 近 {days} 天续费占销售额 {view.renewalShare}。</>}
              </p>
            </div>
          )}
        </Card>
      </div>
    </Section>
  )
}
