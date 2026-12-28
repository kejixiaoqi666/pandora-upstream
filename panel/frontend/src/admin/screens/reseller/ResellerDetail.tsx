import { useState } from 'react'
import { DayBars } from '@/components/ui/day-bars'
import { formatMoney } from '../../../core/format'
import { Button, Modal, Money, QueryView, Segmented, Skeleton, Tag, Time } from '../../../ui'
import { Fold, KvList, KvRow } from '../../kit'
import { dayDetail, netIncome, soldCount } from './logic'
import { useResellerStats, type Reseller, type SalesTotals } from './queries'
import css from './reseller.module.css'

type Period = 'week' | 'month' | 'all'
const PERIODS = [
  { value: 'week', label: '近 7 天' },
  { value: 'month', label: '本月' },
  { value: 'all', label: '累计' },
] as const

/** 点整行看的：先看卖得怎么样（收益、每天走势、开通与续费各占多少），店铺资料折在最后 */
export function ResellerDetail({ reseller: m, onClose }: { reseller: Reseller | null; onClose: () => void }) {
  return (
    <Modal
      open={m !== null}
      onClose={onClose}
      size="md"
      title={m?.email || '已注销的用户'}
      subtitle={m?.brand_name || undefined}
      headExtra={m?.status === 'suspended' && <Tag tone="warn">已暂停</Tag>}
      actions={
        <Button size="dialog" onClick={onClose}>
          关闭
        </Button>
      }
    >
      {m && (
        <>
          <Sales id={m.user_id} />
          <Shop reseller={m} />
        </>
      )}
    </Modal>
  )
}

function Sales({ id }: { id: string }) {
  const stats = useResellerStats(id)
  const [period, setPeriod] = useState<Period>('month')
  if (stats.isPending) return <Skeleton height={360} />
  return (
    <QueryView query={stats} empty={null}>
      {(data) => (
        <section data-slot="reseller-sales" aria-label="销售情况" className="text-foreground">
          <div className="flex flex-wrap items-start justify-between gap-(--space-12)">
            <div>
              <p className="text-label text-muted-foreground">收益</p>
              <p className="my-(--space-4) text-figure-lg text-foreground tabular-nums">
                <Money minor={netIncome(data[period])} />
              </p>
              {/* 没有退回也占着这一行：换时间段时下面的图不上下跳 */}
              <p className="text-label text-muted-foreground tabular-nums">
                {data[period].refunded > 0 ? `已减去退回的 ${formatMoney(data[period].refunded)}` : '没有退回'}
              </p>
            </div>
            <Segmented size="sm" label="统计时间段" options={PERIODS} value={period} onChange={setPeriod} />
          </div>
          <Split t={data[period]} />
          <DayBars
            what="付款"
            days={data.days.map((d) => ({ date: d.date, amount: d.spent, detail: dayDetail(d) }))}
            className="mt-(--space-24)"
            plotClassName="h-32"
          />
        </section>
      )}
    </QueryView>
  )
}

/** 卖出多少份，开通与续费各占多长 */
function Split({ t }: { t: SalesTotals }) {
  const sold = soldCount(t)
  return (
    <div className="mt-(--space-24)">
      <p className="flex flex-wrap items-baseline gap-x-(--space-16) text-label text-muted-foreground tabular-nums">
        <b className="mr-auto text-heading text-foreground">卖出 {sold} 份</b>
        <Legend className="bg-brand" label="开通" n={t.opened} />
        <Legend className="bg-chart-2" label="续费" n={t.renewed} />
      </p>
      <div className="mt-(--space-8) flex h-2 gap-(--space-2) overflow-hidden rounded-full bg-sunken-2" aria-hidden="true">
        {t.opened > 0 && <span className="bg-brand" style={{ width: `${(t.opened / sold) * 100}%` }} />}
        {t.renewed > 0 && <span className="flex-1 bg-chart-2" />}
      </div>
    </div>
  )
}

function Legend({ className, label, n }: { className: string; label: string; n: number }) {
  return (
    <span className="inline-flex items-center gap-(--space-4)">
      <i className={`size-2 rounded-full ${className}`} aria-hidden="true" />
      {label} {n}
    </span>
  )
}

/** 店铺资料：分销商自己填、客户会看到的内容，加后台备注与通过时间。没填的不列 */
function Shop({ reseller: m }: { reseller: Reseller }) {
  const [open, setOpen] = useState(false)
  const filled = m.telegram_url !== '' || m.renew_url !== '' || m.custom_lines.length > 0 || m.tagline !== '' || m.intro !== ''
  return (
    <div className="mt-(--space-24)">
      <Fold title="店铺资料" open={open} onToggle={() => setOpen(!open)}>
        <div className={css.stack}>
          <KvList labelWidth={88}>
            {m.telegram_url && (
              <KvRow label="TG 群">
                <a href={m.telegram_url} target="_blank" rel="noopener noreferrer">
                  {m.telegram_url.replace(/^https:\/\//, '')}
                </a>
              </KvRow>
            )}
            {m.telegram_url && m.telegram_label && <KvRow label="加群按钮">{m.telegram_label}</KvRow>}
            {m.renew_url && (
              <KvRow label="续费链接">
                <a href={m.renew_url} target="_blank" rel="noopener noreferrer">
                  {m.renew_url.replace(/^https:\/\//, '')}
                </a>
              </KvRow>
            )}
            {m.custom_lines.length > 0 && (
              <KvRow label="自定义线路">
                <span className={css.lines}>{m.custom_lines.join('\n')}</span>
              </KvRow>
            )}
            {m.tagline && <KvRow label="简介">{m.tagline}</KvRow>}
            {m.intro && (
              <KvRow label="介绍">
                <span className={css.lines}>{m.intro}</span>
              </KvRow>
            )}
            {m.note && (
              <KvRow label="后台备注">
                <span className={css.lines}>{m.note}</span>
              </KvRow>
            )}
            <KvRow label="通过时间">
              <Time at={m.approved_at} variant="absolute" />
            </KvRow>
          </KvList>
          {!filled && <p className={css.sub}>还没填 TG 群、续费链接、自定义线路和介绍。</p>}
          {filled && m.status === 'suspended' && <p className={css.sub}>暂停期间，客户看不到 TG 群、续费链接和自定义线路。</p>}
        </div>
      </Fold>
    </div>
  )
}
