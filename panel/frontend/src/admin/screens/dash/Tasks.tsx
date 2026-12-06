import { ArrowRight01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { HugeiconsIcon } from '@hugeicons/react'
import { useState } from 'react'
import { formatCount } from '../../../core/format'
import { Card } from '../../../ui'
import { useDashboardTasks, type TaskItem } from '../../tasks'
import css from './Dash.module.css'
import { IntegrityDrawer } from './IntegrityDrawer'
import { reportingChecks, todoBoard } from './model'
import { CardError, PanelSkeleton, Section, targetHref } from './parts'

export function Tasks() {
  const { data, isPending, isError, error, refetch } = useDashboardTasks()
  const [integrityOpen, setIntegrityOpen] = useState(false)
  const board = todoBoard(data?.items, data?.as_of)
  const integrity = data?.items.find((i): i is Extract<TaskItem, { kind: 'integrity' }> => i.kind === 'integrity')
  // 巡检有在报的项（含已确认的）才给明细入口，在那里逐项确认
  const reporting = reportingChecks(integrity).length
  // 12-06 做减法：只画数字不为 0 的格（0 的格「0 / 没有待审核的提现 / 去审核」三处说的是同一件事）；全是 0 时一句话
  const cards = board.shown
  const gridClass = [css.todo1, css.todo2, css.todo3, css.todo4, css.todo5][Math.min(cards.length, 5) - 1]

  const extra =
    reporting > 0 ? (
      <button type="button" className={css.extraBtn} aria-haspopup="dialog" onClick={() => setIntegrityOpen(true)}>
        巡检明细 {formatCount(reporting)}
        <HugeiconsIcon icon={ArrowRight01Icon} size={14} strokeWidth={1.8} aria-hidden="true" />
      </button>
    ) : undefined

  return (
    <Section id="dash-todo" title="要处理" sub={data ? board.summary : undefined} extra={extra}>
      <Card flush>
        {isPending ? (
          <PanelSkeleton rows={3} height={36} />
        ) : isError && !data ? (
          <CardError what="待办计数" error={error} onRetry={() => void refetch()} />
        ) : cards.length === 0 ? (
          <p className={css.todoNone}>工单、提现、超时未支付订单都处理完了。</p>
        ) : (
          <div className={`${gridClass} ${css.todo}`}>
            {cards.map((card) => (
              <a
                key={card.key}
                className={card.hot ? `${css.tc} ${css.tcHot}` : css.tc}
                href={targetHref(card.target)}
              >
                <span className={css.k}>{card.title}</span>
                <span className={css.n}>{formatCount(card.count)}</span>
                <span className={css.m}>{card.meta}</span>
                <span className={css.go}>
                  {card.action}
                  <HugeiconsIcon icon={ArrowRight01Icon} size={14} strokeWidth={1.8} aria-hidden="true" />
                </span>
              </a>
            ))}
          </div>
        )}
      </Card>
      <IntegrityDrawer open={integrityOpen} onClose={() => setIntegrityOpen(false)} item={integrity} />
    </Section>
  )
}
