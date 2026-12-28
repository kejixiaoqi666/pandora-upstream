// 批量生成用户：表单、任务进度与生成记录（从 BulkTab.tsx 拆出）

import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { filenameFromDisposition, saveFile } from '../../../core/download'
import { formatCount, formatDateTime } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Card, EmptyValue, Input, Select, Table, Tag, Time, useToast, type TableColumn } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { Fold } from '../../kit'
import {
  generationJobSchema,
  UK,
  useGenerationJob,
  useGenerationJobs,
  useInvalidateUsers,
  useUserGroups,
  type GenerationJob,
} from './queries'
import { JOB_STATUS_VIEW, jobFilename, jobFinished, jobPercent, jobResultView } from './jobs'
import { assignableGroups, groupOptionLabel } from './groups'
import { generateForcedOpen, generateProblems, type GenerateForm } from './bulk'
import ops from './Ops.module.css'

// ===========================================================================
// 批量生成：POST v1/users/bulk/generate（幂等 user_bulk_generate）
// ===========================================================================
const EMPTY_FORM: GenerateForm = { count: '10', prefix: '', domain: '', group: '', reason: '' }

const FIELD_KEYS: Record<string, keyof GenerateForm> = { count: 'count', email_prefix: 'prefix', email_domain: 'domain', group_id: 'group', reason: 'reason' }

export function GenerateSection() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateUsers()
  const client = useQueryClient()
  const groups = useUserGroups()
  const [form, setForm] = useState<GenerateForm>(EMPTY_FORM)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const [jobId, setJobId] = useState<string | null>(null)
  const [open, setOpen] = useState(false)
  const job = useGenerationJob(jobId)
  const jobs = useGenerationJobs()
  const finished = job.data ? jobFinished(job.data) : false
  const recentJobs = (jobs.data ?? []).slice(0, 5)

  useEffect(() => {
    if (!finished) return
    void invalidate(true)
    void client.invalidateQueries({ queryKey: [...UK, 'generation-jobs'] })
  }, [finished, invalidate, client])

  const set = (key: keyof GenerateForm, value: string) => {
    setForm((f) => ({ ...f, [key]: value }))
    setErrors((e) => ({ ...e, [key]: '' }))
  }
  const submit = async () => {
    const local = generateProblems(form)
    if (Object.keys(local).length) return setErrors(local)
    const body = {
      count: Number(form.count.trim()),
      email_prefix: form.prefix.trim().toLowerCase(),
      email_domain: form.domain.trim().toLowerCase(),
      reason: form.reason.trim(),
      ...(form.group ? { group_id: form.group } : {}),
    }
    setBusy(true)
    try {
      const data = await api.post('v1/users/bulk/generate', generationJobSchema, { body, idempotencyKey: intent.keyFor(body) })
      intent.reset()
      setJobId(data.id)
      setForm((f) => ({ ...f, reason: '' }))
      toast(`已提交，正在后台生成 ${formatCount(data.total)} 个账号`)
      void client.invalidateQueries({ queryKey: [...UK, 'generation-jobs'] })
    } catch (e) {
      fail(e, { fields: (f) => setErrors(Object.fromEntries(Object.entries(f).map(([k, v]) => [FIELD_KEYS[k] ?? k, v]))), intent })
    } finally {
      setBusy(false)
    }
  }
  const download = async (j: GenerationJob) => {
    try {
      const res = await api.requestRaw(`v1/users/bulk/generate/jobs/${encodeURIComponent(j.id)}/result`)
      saveFile(await res.blob(), filenameFromDisposition(res.headers.get('Content-Disposition'), jobFilename(j)))
      toast('已下载。文件里有初始密码，交付后请删除本地副本')
    } catch (e) {
      fail(e)
    }
  }

  const forcedOpen = generateForcedOpen(jobId, errors)
  const emailHint = `${form.prefix.trim().toLowerCase() || '前缀'}-8 位随机@${form.domain.trim().toLowerCase() || '后缀'}`

  return (
    <Fold title="批量生成用户" hint="账号不带套餐" open={open || forcedOpen} onToggle={(next) => !forcedOpen && setOpen(next)}>
    <Card>
      <div className={ops.steps}>
        <div className={ops.stp}>
          <span className={ops.stepBadge} aria-hidden="true">1</span>
          <div className={ops.stepBody}>
            <b className={ops.stepTitle}>生成多少、什么邮箱</b>
            <div className={ops.fieldGrid}>
              <Input label="数量" inputMode="numeric" value={form.count} error={errors.count} onChange={(e) => set('count', e.target.value)} />
              <Input label="邮箱前缀" mono placeholder="dealer" value={form.prefix} error={errors.prefix} onChange={(e) => set('prefix', e.target.value)} />
              <Input label="邮箱后缀" mono placeholder="example.com" value={form.domain} error={errors.domain} onChange={(e) => set('domain', e.target.value)} />
            </div>
            <span className={ops.blockHint}>
              生成的邮箱形如 <span className={ops.num}>{emailHint}</span>
            </span>
          </div>
        </div>

        <div className={ops.stp}>
          <span className={ops.stepBadge} aria-hidden="true">2</span>
          <div className={ops.stepBody}>
            <b className={ops.stepTitle}>归到哪里</b>
            <div className={`${ops.fieldGrid} ${ops.fieldGridWide}`}>
              <Select
                label="用户组"
                emptyOption="未分组（默认）"
                options={assignableGroups(groups.data ?? [], form.group ? [form.group] : []).map((g) => ({ value: g.id, label: groupOptionLabel(g) }))}
                value={form.group}
                error={errors.group}
                onChange={(e) => set('group', e.target.value)}
              />
              <div className={ops.reasonSpan}>
                <Input label="生成原因（选填）" value={form.reason} error={errors.reason} onChange={(e) => set('reason', e.target.value)} />
              </div>
            </div>
          </div>
        </div>

        <div className={ops.stp}>
          <span className={ops.stepBadge} aria-hidden="true">3</span>
          <div className={ops.stepBody}>
            <form
              onSubmit={(e) => {
                e.preventDefault()
                void submit()
              }}
            >
              <div className={ops.submitRow}>
                <Button type="submit" variant="primary" busy={busy}>
                  开始生成
                </Button>
              </div>
            </form>
            {job.data && <JobProgress job={job.data} onDownload={(j) => void download(j)} onClose={() => setJobId(null)} />}
          </div>
        </div>
      </div>

      {recentJobs.length > 0 && (
        <>
          <div className={ops.recordsHead}>
            <h4 className={ops.recordsTitle}>生成记录</h4>
            <span className={ops.recordsSub}>最近 5 次</span>
          </div>
          <GenerationRecordsTable jobs={recentJobs} groups={groups.data ?? []} onDownload={(j) => void download(j)} />
        </>
      )}
    </Card>
    </Fold>
  )
}

function JobProgress({ job, onDownload, onClose }: { job: GenerationJob; onDownload: (j: GenerationJob) => void; onClose: () => void }) {
  const view = JOB_STATUS_VIEW[job.status]
  const pct = jobPercent(job)
  return (
    <div className={ops.prog}>
      <div className={ops.progHead}>
        <span>{view.label} · {job.reason}</span>
        <span className={ops.num}>{formatCount(job.completed)} / {formatCount(job.total)}</span>
      </div>
      <div className={ops.progressTrack} role="progressbar" aria-label="生成进度" aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct}>
        <div className={ops.progressBar} style={{ width: `${pct}%` }} />
      </div>
      {job.error && <p className={ops.genWarn}>{job.error}</p>}
      {job.result_available && (
        <p className={ops.genWarn}>
          结果里有初始密码，只有提交人能下载{job.result_expires_at ? `，${formatDateTime(job.result_expires_at)} 之后自动清除` : '，任务结束 24 小时后自动清除'}。
        </p>
      )}
      <div className={ops.genActions}>
        {job.result_available && (
          <Button size="xs" variant="text" onClick={() => onDownload(job)}>
            下载结果
          </Button>
        )}
        {jobFinished(job) && (
          <Button size="xs" variant="text" onClick={onClose}>
            关闭
          </Button>
        )}
      </div>
    </div>
  )
}

type UserGroupRow = { id: string; name: string }

function groupNameFor(groups: readonly UserGroupRow[], groupId: string | null): string | undefined {
  return groupId ? groups.find((g) => g.id === groupId)?.name : undefined
}

function GenerationRecordsTable({
  jobs,
  groups,
  onDownload,
}: {
  jobs: GenerationJob[]
  groups: readonly UserGroupRow[]
  onDownload: (j: GenerationJob) => void
}) {
  const columns: TableColumn<GenerationJob>[] = [
    {
      key: 'time',
      hideOnMobile: true,
      header: '时间',
      width: '140px',
      render: (j) => <Time at={j.created_at} variant="absolute" className={`${ops.dim} ${ops.num}`} />,
    },
    {
      key: 'reason',
      header: '原因',
      render: (j) => (
        <span className={ops.reasonCell}>
          {j.reason}
          <span className={ops.sub2}>{j.email_prefix}@{j.email_domain}</span>
          <Time at={j.created_at} variant="absolute" className={`${ops.sub2} m-only`} />
        </span>
      ),
    },
    { key: 'total', header: '数量', align: 'right', render: (j) => <span className="num">{formatCount(j.total)}</span> },
    { key: 'group', hideOnMobile: true, header: '用户组', render: (j) => <span className={ops.dim}>{groupNameFor(groups, j.group_id) ?? <EmptyValue />}</span> },
    {
      key: 'result',
      header: '结果',
      align: 'right',
      render: (j) => {
        const v = jobResultView(j)
        return <Tag tone={v.tone}>{v.label}</Tag>
      },
    },
    {
      key: 'dl',
      header: '下载',
      align: 'right',
      width: '72px',
      render: (j) =>
        j.result_available ? (
          <Button size="xs" variant="text" onClick={() => onDownload(j)}>
            下载
          </Button>
        ) : null,
    },
  ]
  return <Table label="生成记录" columns={columns} rows={jobs} rowKey={(j) => j.id} />
}
