import { CheckmarkCircle02Icon } from '@hugeicons-pro/core-stroke-rounded'
import { HugeiconsIcon } from '@hugeicons/react'
import { useState } from 'react'
import { SkeletonReveal } from '@/components/ui/skeleton-reveal'
import { cn } from '@/lib/utils'
import { formatRelativeTime } from '../../../core/format'
import { Reveal, Status, Tag } from '../../../ui'
import { offlineNodeNames, useDashboardTasks, type TaskItem } from '../../tasks'
import { useSystemStatus } from './queries'
import { BackupDrawer } from './BackupDrawer'
import { DiagnosticsDrawer } from './DiagnosticsDrawer'
import { IntegrityDrawer } from './IntegrityDrawer'
import { reportingChecks } from './logic'
import { CardError, Panel, ROW_LINK, RowsSkeleton, targetHref, TextAction } from './parts'
import { buildLabel, systemView, taskRows, type SystemRow } from './system'

export function SystemStatus() {
  const q = useSystemStatus()
  const [backupOpen, setBackupOpen] = useState(false)
  const [integrityOpen, setIntegrityOpen] = useState(false)
  const [diagnosticsOpen, setDiagnosticsOpen] = useState(false)
  // 缺省只列要关注的项（正常的十几行都写「正常」，说的是同一件事）；「显示正常的」再列全部
  const [showAll, setShowAll] = useState(false)
  const tasks = useDashboardTasks()
  const extra = taskRows(tasks.data, tasks.isError)
  const view = q.data ? systemView(q.data, offlineNodeNames(tasks.data?.items), extra) : null
  // 证书与巡检还没读到时，不先说「全部正常」
  const settled = view !== null && (view.attention > 0 || !tasks.isPending)
  const integrity = tasks.data?.items.find((i): i is Extract<TaskItem, { kind: 'integrity' }> => i.kind === 'integrity')
  // 在报的都确认过时巡检行算正常、收着不显示，从页脚进明细取消确认
  const acked = extra.some((r) => r.key === 'integrity' && r.attention) ? 0 : reportingChecks(integrity).length
  const open = { backup: () => setBackupOpen(true), integrity: () => setIntegrityOpen(true) }

  const build = buildLabel(q.data?.build)
  const updatedText = q.dataUpdatedAt ? formatRelativeTime(new Date(q.dataUpdatedAt)) : ''

  const healthy = view ? view.rows.length - view.attention : 0

  return (
    <Panel
      id="dash-system"
      title="系统状态"
      extra={
        view && settled ? (
          <>
            {healthy > 0 && (
              <TextAction aria-expanded={showAll} onClick={() => setShowAll((v) => !v)}>
                {showAll ? '收起' : '显示'}正常的 {healthy} 项
              </TextAction>
            )}
            <Tag tone={view.tone} title={`每分钟检查 · ${updatedText}`}>
              {view.label}
            </Tag>
          </>
        ) : undefined
      }
      footer={
        <>
          {acked > 0 && (
            <TextAction onClick={open.integrity} dialog>
              已确认的巡检 {acked}
            </TextAction>
          )}
          <TextAction onClick={() => setDiagnosticsOpen(true)} dialog>
            诊断摘要
          </TextAction>
          <TextAction onClick={() => setBackupOpen(true)} disabled={!q.data} dialog>
            备份详情
          </TextAction>
          {build && (
            <span className="ml-auto tabular-nums" title={build.title}>
              {build.text}
            </span>
          )}
        </>
      }
    >
      <SkeletonReveal pending={!settled && !(q.isError && !view)} fallback={<RowsSkeleton rows={4} />}>
        {q.isError && !view ? (
          <>
            <CardError what="系统状态" error={q.error} onRetry={() => void q.refetch()} />
            {/* 证书与巡检是另一个接口：系统状态读不到时照样列出来 */}
            {extra
              .filter((r) => r.attention)
              .map((row) => (
                <SystemRowItem key={row.key} row={row} open={open} />
              ))}
          </>
        ) : !view ? null : view.shown.length === 0 ? (
          <p className="flex items-center gap-2 px-(--dash-pad) py-4 text-body">
            <HugeiconsIcon className="flex-none text-success" icon={CheckmarkCircle02Icon} size={18} strokeWidth={1.8} aria-hidden="true" />
            {view.rows.length} 项检查全部正常
          </p>
        ) : (
          <div>
            {view.shown.map((row) => (
              <SystemRowItem key={row.key} row={row} open={open} />
            ))}
          </div>
        )}
      </SkeletonReveal>
      <Reveal open={showAll && view !== null} className="border-t border-border">
        {view?.rows
          .filter((row) => !row.attention)
          .map((row) => (
            <SystemRowItem key={row.key} row={row} open={open} />
          ))}
      </Reveal>

      <DiagnosticsDrawer open={diagnosticsOpen} onClose={() => setDiagnosticsOpen(false)} />
      <IntegrityDrawer open={integrityOpen} onClose={() => setIntegrityOpen(false)} item={integrity} />
      {q.data && <BackupDrawer open={backupOpen} onClose={() => setBackupOpen(false)} backup={q.data.backup} />}
    </Panel>
  )
}

function SystemRowItem({ row, open }: { row: SystemRow; open: Record<'backup' | 'integrity', () => void> }) {
  // 正常的行只占一行（说明都是「正常」），要关注的第二行写原因
  const rowClass = cn(
    'grid w-full grid-cols-[minmax(0,1fr)_auto] gap-x-3 border-b border-border px-(--dash-pad) py-2 text-left text-body last:border-b-0',
    row.action && ROW_LINK,
  )
  const inner = (
    <>
      <Status tone={row.tone}>{row.name}</Status>
      <span className="self-center text-right text-label text-muted-foreground tabular-nums">{row.metric}</span>
      {row.attention && <span className="col-span-2 pl-[15px] text-label text-muted-foreground">{row.why}</span>}
    </>
  )

  if (row.action?.kind === 'backup' || row.action?.kind === 'integrity') {
    return (
      <button type="button" className={cn(rowClass, 'cursor-pointer')} aria-haspopup="dialog" onClick={open[row.action.kind]}>
        {inner}
      </button>
    )
  }
  if (row.action?.kind === 'go') {
    return (
      <a href={targetHref(row.action.target)} className={rowClass}>
        {inner}
      </a>
    )
  }
  return <div className={rowClass}>{inner}</div>
}
