import { EMPTY_VALUE, formatBytes, formatDateTime } from '../../../core/format'
import { Bytes, Drawer, Empty, Table, Tag, Time, type TableColumn } from '../../../ui'
import type { BackupFile, BackupStatus } from './queries'
import css from './Ops.module.css'
import { backupSummary } from './system'

const yesNo = (v: boolean | undefined, yes: string, no: string) => (v === undefined ? EMPTY_VALUE : v ? yes : no)

// 异地备份是可选的：没配写「未启用」，不当问题；配了写最近一次传成的时间，出了问题写原因
function offsiteText(b: BackupStatus): string {
  if (b.offsite_configured === undefined) return EMPTY_VALUE
  if (!b.offsite_configured) return '未启用（只在本机）'
  if (b.offsite_problem) return b.offsite_problem
  return b.offsite_last_ok_at ? `已配置 WebDAV，上次传成 ${formatDateTime(b.offsite_last_ok_at)}` : '已配置 WebDAV，还没传过'
}

// 手机上只留文件与时间两列；缺校验、缺封条的份数在上方摘要里已经写明
const COLUMNS: TableColumn<BackupFile>[] = [
  { key: 'name', header: '文件', mono: true, render: (f) => f.name },
  { key: 'size', header: '大小', align: 'right', hideOnMobile: true, render: (f) => <Bytes value={f.size} /> },
  { key: 'at', header: '时间', render: (f) => <Time at={f.created_at} /> },
  { key: 'sum', header: '校验', hideOnMobile: true, render: (f) => (f.has_checksum ? <Tag tone="neutral">有</Tag> : <Tag tone="danger">缺失</Tag>) },
  { key: 'seal', header: '封条', hideOnMobile: true, render: (f) => (f.has_seal ? <Tag tone="neutral">有</Tag> : <Tag tone="danger">缺失</Tag>) },
]

export function BackupDrawer({ open, onClose, backup }: { open: boolean; onClose: () => void; backup: BackupStatus }) {
  const summary = backupSummary(backup)
  const tone = summary.state === 'ok' || summary.state === 'unknown' ? 'neutral' : 'warn'
  return (
    <Drawer open={open} onClose={onClose} width={640} title="数据库备份" subtitle={<Tag tone={tone}>{summary.meta}</Tag>}>
      <div className={css.drawerStack}>
        {backup.message && <p className={css.notice}>{backup.message}</p>}
        {backup.identity_hint && <p className={css.notice}>{backup.identity_hint}</p>}
        <dl className={css.facts}>
          <dt>备份目录</dt>
          <dd className={css.mono}>{backup.dir}</dd>
          <dt>面板能否读取</dt>
          <dd>{backup.readable ? '可读' : '读不到'}</dd>
          {backup.readable && (
            <>
              <dt>份数</dt>
              <dd>{backup.count ?? 0} 份{backup.total_bytes !== undefined ? ` · 合计 ${formatBytes(backup.total_bytes)}` : ''}</dd>
              <dt>最近一份</dt>
              <dd>
                {backup.latest ? (
                  <>
                    <span className={css.mono}>{backup.latest.name}</span>
                    <br />
                    <Time at={backup.latest.created_at} variant="absolute" />
                    {backup.latest_age_hours !== undefined ? `（${backup.latest_age_hours} 小时前）` : ''} · {formatBytes(backup.latest.size)}
                  </>
                ) : (backup.count ?? 0) > 0 ? (
                  `没有能恢复的一份（${backup.count} 份都缺封条或校验）`
                ) : (
                  '还没有'
                )}
              </dd>
              <dt>是否过期</dt>
              <dd>{yesNo(backup.stale, '已过期（超过 3 小时没有新备份）', '正常')}</dd>
              <dt>缺校验文件</dt>
              <dd>{backup.missing_checksum === undefined ? EMPTY_VALUE : backup.missing_checksum > 0 ? `${backup.missing_checksum} 份` : '无'}</dd>
              <dt>缺封条</dt>
              <dd>{backup.missing_seal === undefined ? EMPTY_VALUE : backup.missing_seal > 0 ? `${backup.missing_seal} 份（恢复不了）` : '无'}</dd>
              <dt>解密私钥</dt>
              <dd>{yesNo(backup.identity_configured, '已配置', '未配置')}</dd>
              <dt>异地备份</dt>
              <dd>{offsiteText(backup)}</dd>
            </>
          )}
        </dl>
        {backup.readable && (
          <div>
            <h3 className={css.drawerTitle}>最近 5 份</h3>
            <Table
              label="最近 5 份备份"
              columns={COLUMNS}
              rows={backup.recent ?? []}
              rowKey={(f) => f.name}
              empty={<Empty bare title="还没有备份文件" description="备份定时器跑过一次后，这里会列出最近的几份。" />}
            />
          </div>
        )}
      </div>
    </Drawer>
  )
}
