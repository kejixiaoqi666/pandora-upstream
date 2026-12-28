import { useState } from 'react'
import { filenameFromDisposition, saveFile } from '../../../core/download'
import { EMPTY_VALUE, formatCount } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import {
  Button,
  Card,
  ConfirmModal,
  Empty,
  EmptyValue,
  Input,
  QueryView,
  Reveal,
  SearchField,
  Select,
  Table,
  TextArea,
  Toolbar,
  useToast,
  type TableColumn,
} from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { ActiveFilters, FilterButton } from '../../kit'
import { bulkMailSchema, useBulkPreview, usePlanOptions, useUserGroups } from './queries'
import { AdvancedFilterDrawer } from './AdvancedFilter'
import { BulkBanForm } from './BulkBanForm'
import { groupOptionLabel } from './groups'
import {
  BULK_EXPIRY,
  BULK_STATUS,
  bulkFilter,
  bulkFormFromQuery,
  EXPORT_MAX,
  expiryOf,
  expiryPreset,
  MAIL_MAX,
  type BulkExpiry,
  type BulkForm,
  type BulkStatus,
} from './bulk'
import { subExpiryView } from './logic'
import listCss from './List.module.css'
import ops from './Ops.module.css'
import { advChips, filterParam, patchAdv, type AdvKey, type UserFilterBody } from './user-filter'
import { GenerateSection } from './BulkGenerate'

type BulkOp = 'csv' | 'mail' | 'ban' | null

/** 名单先露几位：认得出筛对了人就够，三个操作不用往下滚 */
const PREVIEW_ROWS = 3

export function BulkTab({ now, query }: { now: Date; query: URLSearchParams }) {
  return (
    <div className={ops.bulkRoot}>
      <FilterSection now={now} query={query} />
      <GenerateSection />
    </div>
  )
}

// ===========================================================================
// 批量操作用户：筛选 → 确认名单 → 选择操作
// ===========================================================================
function FilterSection({ now, query }: { now: Date; query: URLSearchParams }) {
  // 从列表带条件过来时用地址里的筛选做初始值；之后只在本页改，不写回地址
  const [form, setForm] = useState<BulkForm>(() => bulkFormFromQuery(query))
  const [filterOpen, setFilterOpen] = useState(false)
  const filter = bulkFilter(form)
  const preview = useBulkPreview(filter)
  const plans = usePlanOptions()
  const groups = useUserGroups()
  const [op, setOp] = useState<BulkOp>(null)
  const [showAll, setShowAll] = useState(false)
  const total = preview.data?.total ?? null
  const set = (next: Partial<BulkForm>) => setForm((f) => ({ ...f, ...next }))
  const patchAdvanced = (p: Partial<Record<AdvKey, string | undefined>>) => setForm((f) => ({ ...f, adv: patchAdv(f.adv, p) }))
  const clearAdvanced = () => set({ adv: {} })
  const active = advChips(form.adv, (id) => plans.data?.find((p) => p.id === id)?.name).map((c) => ({
    key: c.id,
    label: c.label,
    onClear: () => patchAdvanced(Object.fromEntries(c.keys.map((k) => [k, undefined]))),
  }))
  const groupOptions = [
    { value: 'none', label: '未分组（默认）' },
    ...(groups.data ?? []).map((g) => ({ value: g.id, label: groupOptionLabel(g) })),
  ]
  const opsDisabled = total === null || total === 0

  const toggleOp = (next: Exclude<BulkOp, null>) => {
    setOp((cur) => (cur === next ? null : next))
  }

  const sample = preview.data?.sample_rows ?? []
  const rows = showAll ? sample : sample.slice(0, PREVIEW_ROWS)

  return (
    <Card title="批量操作用户">
      <div className={ops.steps}>
        <div className={ops.stp}>
          <span className={ops.stepBadge} aria-hidden="true">1</span>
          <div className={ops.stepBody}>
            <b className={ops.stepTitle}>筛选用户</b>
            <Toolbar>
              <div className={listCss.search}>
                <SearchField aria-label="搜索用户" placeholder="邮箱、用户 ID 或订阅令牌" delay={300} value={form.q} onChange={(q) => set({ q })} />
              </div>
              <Select
                aria-label="账号状态"
                emptyOption="全部状态"
                options={BULK_STATUS.map(([value, label]) => ({ value, label }))}
                value={form.status}
                fieldClassName={listCss.filterSelect}
                onChange={(e) => set({ status: e.target.value as BulkStatus })}
              />
              <Select
                aria-label="用户组"
                emptyOption="全部用户组"
                options={groupOptions}
                value={form.group}
                fieldClassName={listCss.filterSelect}
                onChange={(e) => set({ group: e.target.value })}
              />
              <Select
                aria-label="到期时间"
                emptyOption="到期不限"
                options={BULK_EXPIRY.map(([value, label]) => ({ value, label }))}
                value={expiryOf(form.adv, now)}
                fieldClassName={listCss.filterSelect}
                onChange={(e) => patchAdvanced(expiryPreset(e.target.value as BulkExpiry, now))}
              />
              <FilterButton label="更多筛选" count={active.length} onClick={() => setFilterOpen(true)} />
            </Toolbar>
            <ActiveFilters items={active} onClear={clearAdvanced} />
            <AdvancedFilterDrawer
              open={filterOpen}
              onClose={() => setFilterOpen(false)}
              adv={form.adv}
              total={preview.isFetching ? null : total}
              onPatch={patchAdvanced}
              onClear={clearAdvanced}
            />
          </div>
        </div>

        <div className={ops.stp}>
          <span className={ops.stepBadge} aria-hidden="true">2</span>
          <div className={ops.stepBody}>
            <b className={ops.stepTitle}>
              命中 <span className={ops.hits}>{total === null ? EMPTY_VALUE : formatCount(total)}</span> 位用户
            </b>
            <div className={ops.previewTableWrap}>
              <QueryView
                query={preview}
                rows={PREVIEW_ROWS}
                isEmpty={(d) => d.total === 0}
                empty={<Empty bare title="没有命中任何用户" description="换个条件再看看。" />}
              >
                {() => (
                  <>
                    <Table
                      label="命中用户预览"
                      columns={previewColumns(now)}
                      rows={rows}
                      rowKey={(u) => u.email}
                    />
                    {sample.length > PREVIEW_ROWS && (
                      <Button size="xs" variant="text" className={ops.previewMore} aria-expanded={showAll} onClick={() => setShowAll((v) => !v)}>
                        {showAll ? '收起' : `多看几位（前 ${formatCount(sample.length)} 位）`}
                      </Button>
                    )}
                  </>
                )}
              </QueryView>
            </div>
          </div>
        </div>

        <div className={ops.stp}>
          <span className={ops.stepBadge} aria-hidden="true">3</span>
          <div className={ops.stepBody}>
            <b className={ops.stepTitle}>要做什么</b>
            <div className={ops.opGrid}>
              <button
                type="button"
                className={`${ops.opCard} ${op === 'csv' ? ops.opCardActive : ''}`}
                disabled={opsDisabled}
                aria-pressed={op === 'csv'}
                onClick={() => toggleOp('csv')}
              >
                <span className={ops.opCardTitle}>导出 CSV</span>
                <span className={ops.opCardDesc}>邮箱、状态、分组、订单数与累计实付</span>
              </button>
              <button
                type="button"
                className={`${ops.opCard} ${op === 'mail' ? ops.opCardActive : ''}`}
                disabled={opsDisabled}
                aria-pressed={op === 'mail'}
                onClick={() => toggleOp('mail')}
              >
                <span className={ops.opCardTitle}>群发邮件</span>
                <span className={ops.opCardDesc}>给他们发一封通知</span>
              </button>
              <button
                type="button"
                className={`${ops.opCard} ${ops.opCardDanger} ${op === 'ban' ? ops.opCardDangerActive : ''}`}
                disabled={opsDisabled}
                aria-pressed={op === 'ban'}
                onClick={() => toggleOp('ban')}
              >
                <span className={ops.opCardTitle}>批量封禁</span>
                <span className={ops.opCardDesc}>登出并停止下发订阅</span>
              </button>
            </div>
            {/* 三种操作的表单占同一处：第一次选平滑展开，再点一次收起 */}
            <Reveal open={op !== null}>
              {op === 'csv' && <ExportOpPanel filter={filter} total={total} />}
              {op === 'mail' && <MailForm filter={filter} total={total} onSent={() => setOp(null)} />}
              {op === 'ban' && (
                <div className={ops.opForm}>
                  <BulkBanForm filter={filter} total={total} onDone={() => setOp(null)} />
                </div>
              )}
            </Reveal>
          </div>
        </div>
      </div>
    </Card>
  )
}

/** 命中名单预览的列；永久的写「永久有效」（期末是远期哨兵，按天数算会写成「36504 天后到期」） */
export function previewColumns(now: Date): TableColumn<{ email: string; plan_name: string | null; current_period_end: string | null; permanent: boolean }>[] {
  return [
    { key: 'email', header: '邮箱', render: (u) => u.email },
    // 套餐、到期给定宽：换条件、多看几位时换的是行，列不左右跳
    { key: 'plan', header: '套餐', width: '180px', hideOnMobile: true, render: (u) => <span className={ops.dim}>{u.plan_name ?? '无订阅'}</span> },
    {
      key: 'exp',
      header: '到期',
      width: '160px',
      align: 'right',
      render: (u) => (
        <span className={`${ops.dim} ${ops.num}`}>{u.current_period_end ? subExpiryView(u, now).text : <EmptyValue />}</span>
      ),
    },
  ]
}

/** 导出：GET v1/users/bulk/export（R9）。没有 cookie，只能 fetch 带 Bearer 取回再存文件 */
function ExportOpPanel({ filter, total, disabled }: { filter: UserFilterBody; total: number | null; disabled?: boolean }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const [busy, setBusy] = useState(false)
  const n = total ?? 0
  // 导出不再确认（第 3 批轻量化）：点了就下载；文件里有什么写在按钮悬停提示里，导出照样记审计
  const run = async () => {
    setBusy(true)
    try {
      const res = await api.requestRaw('v1/users/bulk/export', { query: { filter: filterParam(filter) } })
      saveFile(await res.blob(), filenameFromDisposition(res.headers.get('Content-Disposition'), 'users.csv'))
      toast(n > EXPORT_MAX ? `已导出最近注册的 ${formatCount(EXPORT_MAX)} 位用户（命中 ${formatCount(n)} 人，超过上限）` : `已导出 ${formatCount(n)} 位用户`)
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className={ops.opForm}>
      <Button
        size="sm"
        disabled={disabled || !n}
        busy={busy}
        title={`文件含邮箱、状态、分组、订单数与累计实付，不含 IP、设备与订阅地址；上限 ${formatCount(EXPORT_MAX)} 行，导出会记入审计`}
        onClick={() => void run()}
      >
        导出 {formatCount(Math.min(n, EXPORT_MAX))} 行
      </Button>
    </div>
  )
}

/** 群发：POST v1/users/bulk/mail（幂等 user_bulk_mail），筛选条件放在请求体的 filter 字段 */
function MailForm({ filter, total, onSent }: { filter: UserFilterBody; total: number | null; onSent: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const [subject, setSubject] = useState('')
  const [body, setBody] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [confirming, setConfirming] = useState(false)
  const n = total ?? 0
  const tooMany = n > MAIL_MAX

  const check = () => {
    const local: Record<string, string> = {}
    const s = [...subject.trim()].length
    const b = [...body.trim()].length
    if (s < 1 || s > 200) local.subject = '主题必填，不超过 200 字'
    if (b < 1 || b > 20000) local.body = '正文必填，不超过 20000 字'
    if (Object.keys(local).length) return setErrors(local)
    setConfirming(true)
  }
  const send = async () => {
    const payload = { filter, subject: subject.trim(), body: body.trim() }
    try {
      const r = await api.post('v1/users/bulk/mail', bulkMailSchema, { body: payload, idempotencyKey: intent.keyFor(payload) })
      intent.reset()
      toast(`已排队 ${formatCount(r.queued)} 封，跳过 ${formatCount(r.skipped)} 封（用户退订）`)
      setSubject('')
      setBody('')
      onSent()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    }
    setConfirming(false)
  }

  return (
    <div className={`${ops.opForm} ${ops.mailForm}`}>
      <Input
        label="主题"
        value={subject}
        error={errors.subject}
        onChange={(e) => {
          setSubject(e.target.value)
          setErrors({})
        }}
        data-autofocus=""
      />
      <TextArea
        label="正文"
        rows={5}
        placeholder="正文，可插入变量 $email、$plan、$expire"
        value={body}
        error={errors.body}
        onChange={(e) => {
          setBody(e.target.value)
          setErrors({})
        }}
      />
      <div className={ops.mailVars}>
        <span>可用变量</span>
        <code className={ops.mailVar} title="邮箱">$email</code>
        <code className={ops.mailVar} title="当前套餐名，没有订阅时为空">$plan</code>
        <code className={ops.mailVar} title="到期日 YYYY-MM-DD，没有订阅时为空">$expire</code>
      </div>
      <div className={ops.mailActions}>
        {tooMany && <span className={ops.toneWarn}>一次最多群发 {formatCount(MAIL_MAX)} 人，请缩小范围分批发送</span>}
        <Button size="sm" variant="primary" disabled={!n || tooMany} onClick={check}>
          发送给 {formatCount(n)} 位用户
        </Button>
      </div>
      <ConfirmModal
        open={confirming}
        title={`群发给 ${formatCount(n)} 位用户？`}
        body="邮件进入投递队列，发出后无法撤回；关闭了营销邮件的用户会被跳过。投递积压可在仪表盘查看。"
        confirmLabel="发送"
        tone="danger"
        onConfirm={send}
        onCancel={() => setConfirming(false)}
      />
    </div>
  )
}
