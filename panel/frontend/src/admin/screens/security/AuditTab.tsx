import { useState } from 'react'
import { filenameFromDisposition, saveFile } from '../../../core/download'
import { EMPTY_VALUE, formatCount, formatDateTime, formatFullTime } from '../../../core/format'
import { navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Empty, FilterTabs, Input, Modal, Pager, QueryView, SearchField, Select, Table, Tag, Toolbar, useToast, type TableColumn } from '../../../ui'
import { ActiveFilters, EmptyArt, FilterPopover, IpLink, PageActions } from '../../kit'
import { auditDetail, detailKeyLabel } from './audit-detail'
import { DebouncedInput } from './DebouncedInput'
import {
  ACTOR_LABEL,
  actorLabel,
  actionLabel,
  AUDIT_PAGE,
  AUDIT_SEARCH_PLACEHOLDER,
  auditFromQuery,
  auditToQuery,
  authLabel,
  clockTime,
  EMPTY_AUDIT_FILTER,
  exportQuery,
  hasAuditFilter,
  objectLabel,
  OUTCOME_LABEL,
  OUTCOME_TONE,
  reasonLabel,
  validateExportRange,
  type AuditFilter,
} from './logic'
import { useAudit, useFailure, useInvalidateSecurity } from './queries'
import { requestCorrelation } from './request-correlation'
import { ACTOR_KINDS, OUTCOMES, type ActorKind, type AuditEvent, type Outcome } from './schemas'
import css from './security.module.css'
import auditCss from './AuditTab.module.css'

const columns: TableColumn<AuditEvent>[] = [
  {
    key: 'at',
    header: '时间',
    width: '128px',
    hideOnMobile: true,
    render: (e) => (
      <span className={auditCss.time} title={formatFullTime(e.occurred_at)}>
        {clockTime(e.occurred_at)}
      </span>
    ),
  },
  {
    key: 'who',
    header: '操作人',
    width: '20%',
    render: (e) => {
      const correlation = requestCorrelation(e.request_id)
      return (
        <span className={auditCss.auditWho} title={`${ACTOR_LABEL[e.actor_kind]}${e.actor_email ? ` · ${e.actor_email}` : ''}`}>
          <span className={`${css.ellipsis} ${auditCss.auditWhoMain}`}>{actorLabel(e)}</span>
          <span className={auditCss.auditWhoSub}>{ACTOR_LABEL[e.actor_kind]}</span>
          {/* 手机上隐藏了时间、动作与对象几列，挪到这里：动作 · 时间一行，对象一行 */}
          <span className={`${auditCss.auditWhoSub} m-only`}>
            <span>{actionLabel(e.action)}</span> · {clockTime(e.occurred_at)}
          </span>
          {objectLabel(e) !== EMPTY_VALUE && <span className={`${auditCss.auditWhoSub} m-only`}>{objectLabel(e)}</span>}
          <span className={`${auditCss.auditWhoSub} m-only`} title={correlation.title}>{correlation.short}</span>
        </span>
      )
    },
  },
  {
    key: 'action',
    header: '动作',
    hideOnMobile: true,
    render: (e) => {
      const label = actionLabel(e.action)
      return (
        <span className={auditCss.auditWho} title={`${label}（${e.action}）`}>
          <span className={`${css.ellipsis} ${auditCss.auditWhoMain} ${auditCss.cellAction}`}>{label}</span>
        </span>
      )
    },
  },
  {
    key: 'object',
    header: '对象',
    hideOnMobile: true,
    render: (e) => {
      const reason = reasonLabel(e.reason)
      return (
        <span className={auditCss.auditWho} title={e.resource_id ?? undefined}>
          <span className={`${css.ellipsis} ${auditCss.auditWhoMain} ${auditCss.cellObject}`}>{objectLabel(e)}</span>
          {reason && <span className={auditCss.auditWhoSub}>原因：{reason}</span>}
        </span>
      )
    },
  },
  {
    key: 'ip',
    header: '来源 IP',
    width: '120px',
    hideOnMobile: true,
    mono: true,
    render: (e) => <span className={auditCss.time}><IpLink ip={e.source_ip} /></span>,
  },
  {
    key: 'request',
    header: '请求关联',
    width: '132px',
    hideOnMobile: true,
    render: (e) => {
      const correlation = requestCorrelation(e.request_id)
      return <span className={auditCss.correlation} title={correlation.title}>{correlation.short}</span>
    },
  },
  {
    key: 'auth',
    header: '认证',
    width: '80px',
    hideOnMobile: true,
    render: (e) => {
      const a = authLabel(e.auth_context)
      return <span className={`${auditCss.nowrap} ${a.strong ? css.strong : auditCss.authMuted}`}>{a.label}</span>
    },
  },
  {
    key: 'outcome',
    header: '结果',
    width: '90px',
    align: 'right',
    render: (e) => (
      <span className={auditCss.auditOutcome}>
        <Tag tone={OUTCOME_TONE[e.outcome]}>{OUTCOME_LABEL[e.outcome]}</Tag>
        <span className={auditCss.chevron} aria-hidden="true" />
      </span>
    ),
  },
]

/** 展开一行后的细节：完整时间、代号、来源与认证（手机上这些列是收起的），再列改前 → 改后与其余字段 */
export function AuditDetailView({ e }: { e: AuditEvent }) {
  const { changes, facts } = auditDetail(e.data)
  const auth = authLabel(e.auth_context)
  const correlation = requestCorrelation(e.request_id)
  const meta = [formatDateTime(e.occurred_at), e.action, e.source_ip && `来源 IP ${e.source_ip}`, `认证：${auth.label}`, e.resource_id && `对象 ID ${e.resource_id}`, `请求关联：${correlation.detail}`].filter(Boolean)
  const label = (key: string) => {
    const l = detailKeyLabel(key)
    return <span className={l.raw ? 'mono' : undefined}>{l.text}</span>
  }
  return (
    <div className={auditCss.auditDetail}>
      <p className={auditCss.auditDetailMeta}>{meta.join(' · ')}</p>
      {changes.length > 0 && (
        <dl className={auditCss.auditDetailList} aria-label="改前 → 改后">
          {changes.map((c) => (
            <div key={c.key} className={c.changed ? undefined : auditCss.auditDetailSame}>
              <dt>{label(c.key)}</dt>
              <dd>
                {c.changed ? (
                  <>
                    <span className={auditCss.auditBefore}>{c.before}</span> → <span>{c.after}</span>
                  </>
                ) : (
                  <>{c.after}（没变）</>
                )}
              </dd>
            </div>
          ))}
        </dl>
      )}
      {facts.length > 0 && (
        <dl className={auditCss.auditDetailList}>
          {facts.map((f) => (
            <div key={f.key}>
              <dt>{label(f.key)}</dt>
              <dd>{f.value}</dd>
            </div>
          ))}
        </dl>
      )}
      {changes.length === 0 && facts.length === 0 && <p className={auditCss.auditDetailMeta}>这条记录没有更多细节。</p>}
    </div>
  )
}

export function AuditTab() {
  const location = useHashLocation()
  const { filter, offset } = auditFromQuery(location.query)
  const [exporting, setExporting] = useState(false)
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set())
  const audit = useAudit(filter, offset)
  const toggle = (e: AuditEvent) =>
    setOpen((cur) => {
      const next = new Set(cur)
      if (next.has(e.id)) next.delete(e.id)
      else next.add(e.id)
      return next
    })

  const go = (f: AuditFilter, o: number) => navigate('/security/logs/audit', { replace: true, query: auditToQuery(f, o) })
  const patch = (next: Partial<AuditFilter>) => go({ ...filter, ...next }, 0)
  const clear = () => go(EMPTY_AUDIT_FILTER, 0)
  const filtered = hasAuditFilter(filter)
  const active = [
    ...(filter.actor ? [{ key: 'actor', label: `操作者 ${ACTOR_LABEL[filter.actor]}`, onClear: () => patch({ actor: '' }) }] : []),
    ...(filter.action ? [{ key: 'action', label: `动作 ${filter.action}`, onClear: () => patch({ action: '' }) }] : []),
  ]
  const clearFilters = () => patch({ actor: '', action: '' })

  return (
    <div className={css.stack}>
      <PageActions>
        <Button onClick={() => setExporting(true)}>导出</Button>
      </PageActions>

      <Toolbar>
        <SearchField aria-label="搜索审计日志" placeholder={AUDIT_SEARCH_PLACEHOLDER} delay={300} value={filter.q} onChange={(q) => patch({ q })} />
        <FilterTabs<Outcome | ''> label="结果" value={filter.outcome} onChange={(outcome) => patch({ outcome })} items={[{ value: '', label: '全部' }, ...OUTCOMES.map((o) => ({ value: o, label: OUTCOME_LABEL[o] }))]} />
        <FilterPopover count={active.length} onClear={clearFilters}>
          <Select label="操作者类型" emptyOption="全部操作者" value={filter.actor} options={ACTOR_KINDS.map((k) => ({ value: k, label: ACTOR_LABEL[k] }))} onChange={(e) => patch({ actor: e.target.value as ActorKind | '' })} />
          <DebouncedInput mono label="动作代号开头" placeholder="如 plan、order." value={filter.action} onChange={(action) => patch({ action })} />
        </FilterPopover>
      </Toolbar>
      <ActiveFilters items={active} onClear={clearFilters} />

      <div className={auditCss.auditTableHost}>
        <QueryView
          query={audit}
          rows={8}
          isEmpty={(d) => d.events.length === 0}
          empty={
            filtered ? (
              <Empty
                bare
                title="没有符合条件的审计记录"
                description="搜索只认邮箱、动作代号和对象 ID，套餐名、节点名这类名称搜不到；可以换成动作前缀（如 plan）再看。"
                action={<Button size="sm" onClick={clear}>清空筛选</Button>}
              />
            ) : (
              <Empty bare icon={<EmptyArt module="security" />} title="还没有审计记录" description="后台与用户端的写操作、登录和系统任务都会记在这里。" />
            )
          }
        >
          {(page) => (
            <Table
              boxed
              label="审计日志"
              columns={columns}
              rows={page.events}
              rowKey={(e) => e.id}
              onRowClick={toggle}
              expanded={{ keys: open, render: (e) => <AuditDetailView e={e} /> }}
              footer={page.total > AUDIT_PAGE ? <Pager inline total={page.total} limit={AUDIT_PAGE} offset={offset} onChange={(o) => go(filter, o)} /> : <span>共 {formatCount(page.total)} 条</span>}
            />
          )}
        </QueryView>
      </div>

      <ExportModal open={exporting} filter={filter} total={audit.data?.total ?? null} onClose={() => setExporting(false)} />
    </div>
  )
}

function ExportModal({ open, filter, total, onClose }: { open: boolean; filter: AuditFilter; total: number | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSecurity()
  const [from, setFrom] = useState('')
  const [to, setTo] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const close = () => {
    if (busy) return
    setErrors({})
    onClose()
  }
  const run = async () => {
    const errs = validateExportRange(from, to)
    setErrors(errs)
    if (Object.keys(errs).length > 0) return
    setBusy(true)
    try {
      const res = await api.requestRaw('v1/audit/export', { query: exportQuery(filter, from, to) })
      saveFile(await res.blob(), filenameFromDisposition(res.headers.get('Content-Disposition'), 'audit.csv'))
      toast('审计日志已导出')
      // 导出本身记了一条 audit.export
      void invalidate('audit')
      setBusy(false)
      setErrors({})
      onClose()
    } catch (e) {
      setBusy(false)
      fail(e, setErrors)
    }
  }

  const conditions = [filter.q.trim() && `搜索「${filter.q.trim()}」`, filter.action.trim() && `动作以 ${filter.action.trim()} 开头`, filter.actor && `操作者为${ACTOR_LABEL[filter.actor]}`, filter.outcome && `结果为${OUTCOME_LABEL[filter.outcome]}`].filter(Boolean)
  return (
    <Modal
      open={open}
      onClose={close}
      dismissible={!busy}
      title="导出审计日志"
      actions={
        <>
          <Button size="dialog" disabled={busy} onClick={close}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void run()}>
            导出 CSV
          </Button>
        </>
      }
    >
      <div className={css.form}>
        <p className={css.lead}>
          {conditions.length ? `按当前筛选（${conditions.join('，')}）导出` : '导出全部审计记录'}
          {total !== null && `，列表里共 ${formatCount(total)} 条`}。
        </p>
        <div className={auditCss.pair}>
          <Input label="开始日期" type="date" value={from} error={errors.from} disabled={busy} onChange={(e) => setFrom(e.target.value)} />
          <Input label="结束日期" type="date" value={to} error={errors.to} disabled={busy} onChange={(e) => setTo(e.target.value)} />
        </div>
        <p className={css.note}>文件含明文来源 IP，注意保管</p>
      </div>
    </Modal>
  )
}
