import { formatCount, formatDateTime } from '../../../core/format'
import { Button, Drawer, Tag } from '../../../ui'
import { Row, RowList } from '../../kit'
import type { TaskItem } from '../../tasks'
import { useIntegrityAck } from './queries'
import { integrityLabel, integrityTarget, reportingChecks } from './logic'
import css from './Ops.module.css'
import { targetHref } from './parts'

type IntegrityItem = Extract<TaskItem, { kind: 'integrity' }>

/**
 * 巡检明细：列出正在报的每一项（含已确认的），逐项「确认」或「取消确认」。
 * 已确认的项结果没超出确认时的范围（违例不变多、不冒出新的样例）就不进「要处理」、不发告警；超出或回到 0 后端自动取消。
 */
export function IntegrityDrawer({ open, onClose, item }: { open: boolean; onClose: () => void; item: IntegrityItem | undefined }) {
  const ack = useIntegrityAck()
  const rows = reportingChecks(item)
  return (
    <Drawer open={open} onClose={onClose} width={560} title="数据巡检" subtitle={`${rows.length} 项在报`}>
      <div className={css.drawerStack}>
        <p className={css.notice}>
          已知不用处理的项可以「确认」：之后结果没超出确认时的范围就不再进「要处理」、不发告警；违例变多、出现新的一条或回到 0，确认自动取消。
        </p>
        <RowList label="正在报的巡检项">
          {rows.map((c) => {
            const target = integrityTarget(c.code)
            const busy = ack.isPending && ack.variables?.code === c.code
            return (
              <Row
                key={c.code}
                title={target ? <a href={targetHref(target)}>{integrityLabel(c.code)}</a> : integrityLabel(c.code)}
                meta={[
                  `违例 ${formatCount(c.count)}`,
                  c.failing_since ? `${formatDateTime(c.failing_since)} 起` : '',
                  c.acked_at ? `${formatDateTime(c.acked_at)} 确认` : '',
                ]
                  .filter(Boolean)
                  .join(' · ')}
                value={c.acked_at ? <Tag tone="neutral">已确认</Tag> : <Tag tone="danger">要处理</Tag>}
                actions={
                  <Button variant="secondary" size="xs" disabled={ack.isPending} onClick={() => ack.mutate({ code: c.code, ack: c.acked_at === null })}>
                    {busy ? '处理中…' : c.acked_at ? '取消确认' : '确认'}
                  </Button>
                }
              />
            )
          })}
        </RowList>
      </div>
    </Drawer>
  )
}
