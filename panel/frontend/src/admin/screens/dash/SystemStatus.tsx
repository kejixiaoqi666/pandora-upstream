import { ArrowRight01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { HugeiconsIcon } from '@hugeicons/react'
import { useState } from 'react'
import { agoText, relativeTime } from '../../../core/format'
import { Card, Tag } from '../../../ui'
import { StatusDot } from '../../kit'
import { offlineNodeNames, useDashboardTasks } from '../../tasks'
import { useSystemStatus } from './queries'
import { BackupDrawer } from './BackupDrawer'
import { DiagnosticsDrawer } from './DiagnosticsDrawer'
import css from './Ops.module.css'
import { CardError, PanelSkeleton, Section, targetHref } from './parts'
import { buildLabel, systemView, type SystemRow } from './system'

export function SystemStatus() {
  const q = useSystemStatus()
  const [backupOpen, setBackupOpen] = useState(false)
  const [diagnosticsOpen, setDiagnosticsOpen] = useState(false)
  // 12-06 做减法：缺省只列要关注的项（正常的十几行都写「正常」，说的是同一件事）；「显示全部」再列正常的
  const [showAll, setShowAll] = useState(false)
  const tasks = useDashboardTasks()
  const view = q.data ? systemView(q.data, offlineNodeNames(tasks.data?.items)) : null

  const build = buildLabel(q.data?.build)
  const updatedText = q.dataUpdatedAt ? agoText(relativeTime(new Date(q.dataUpdatedAt))) : ''

  const rows = view ? (showAll ? view.rows : view.shown) : []
  const healthy = view ? view.rows.length - view.attention : 0

  const footer = (
    <>
      <span className={css.footText}>{view ? `每分钟检查 · ${updatedText}` : '每分钟检查'}</span>
      {healthy > 0 && (
        <button type="button" className={css.footLink} aria-expanded={showAll} onClick={() => setShowAll((v) => !v)}>
          {showAll ? '只看要关注的' : `显示正常的 ${healthy} 项`}
        </button>
      )}
      <span className={css.footSpacer} />
      {build && <span className={css.footText} title={build.title}>{build.text}</span>}
      <button type="button" className={css.footLink} aria-haspopup="dialog" onClick={() => setDiagnosticsOpen(true)}>诊断摘要</button>
      <button
        type="button"
        className={css.footLink}
        aria-haspopup="dialog"
        disabled={!q.data}
        onClick={() => setBackupOpen(true)}
      >
        备份详情
        <HugeiconsIcon icon={ArrowRight01Icon} size={14} strokeWidth={1.8} aria-hidden="true" />
      </button>
    </>
  )

  return (
    <Section id="dash-system" title="系统状态" extra={view ? <Tag tone={view.tone}>{view.label}</Tag> : undefined}>
      <Card flush footer={footer}>
        {q.isError && !view ? (
          <CardError what="系统状态" error={q.error} onRetry={() => void q.refetch()} />
        ) : !view ? (
          <div className={css.skeletonWrap}>
            <PanelSkeleton rows={8} height={22} />
          </div>
        ) : rows.length === 0 ? (
          <p className={css.allOk}>{view.rows.length} 项检查全部正常。</p>
        ) : (
          <div className={css.list}>
            {rows.map((row) => (
              <SystemRowItem key={row.key} row={row} onOpenBackup={() => setBackupOpen(true)} />
            ))}
          </div>
        )}
      </Card>

      <DiagnosticsDrawer open={diagnosticsOpen} onClose={() => setDiagnosticsOpen(false)} />
      {q.data && <BackupDrawer open={backupOpen} onClose={() => setBackupOpen(false)} backup={q.data.backup} />}
    </Section>
  )
}

function SystemRowItem({ row, onOpenBackup }: { row: SystemRow; onOpenBackup: () => void }) {
  const rowClass = [css.row, row.attention ? css.rowAttention : css.rowOk, row.action ? css.rowClickable : '']
    .filter(Boolean)
    .join(' ')

  const inner = (
    <>
      <StatusDot tone={row.tone}>{row.name}</StatusDot>
      <span className={css.why} title={row.why}>{row.why}</span>
      <span className={css.metric}>{row.metric}</span>
    </>
  )

  if (row.action?.kind === 'backup') {
    return (
      <button type="button" className={rowClass} aria-haspopup="dialog" onClick={onOpenBackup}>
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
