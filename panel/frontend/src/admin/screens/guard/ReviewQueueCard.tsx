import { useState, type Key } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Input, Pager, QueryView, Select, Table, Tag, useToast, type TableColumn } from '../../../ui'
import { evidenceBriefText, TRACK_LABEL, v2DispositionLabel, v2DispositionTone } from './behavior-logic'
import { reasonProblem } from './logic'
import { useApproveWatch, useReviewQueue } from './behavior-queries'
import type { ReviewQueueItem } from './behavior-schemas'
import { GK, useFailure, useIntentKey, useInvalidateGuard } from './queries'
import { TrackScores, V2EvidencePanel } from './V2EvidencePanel'
import { watchGroupsResponse } from './watch-schemas'
import css from './guard.module.css'

const PAGE = 10

export interface ReviewQueueCardProps {
  onOpenAccount: (userId: string) => void
}

/** 人工审核清单：集中展示低流量高频拉取 / 高疑外泄灰区账号；必须经管理员人工点击确认后才加入观察组并签发唯一诱饵 */
export function ReviewQueueCard({ onOpenAccount }: ReviewQueueCardProps) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const [offset, setOffset] = useState(0)
  const [expanded, setExpanded] = useState<Set<Key>>(() => new Set())
  const [approving, setApproving] = useState<ReviewQueueItem | null>(null)
  const [groupId, setGroupId] = useState('')
  const [note, setNote] = useState('')
  const [noteErr, setNoteErr] = useState<string | undefined>()

  const queue = useReviewQueue({ limit: PAGE, offset })
  const approve = useApproveWatch()

  const watchGroups = useQuery({
    queryKey: [...GK, 'watch-groups'],
    enabled: approving !== null,
    retry: false,
    queryFn: ({ signal }) => api.get('v1/guard/watch-groups', watchGroupsResponse, { signal }),
  })

  const toggle = (userId: string) => {
    setExpanded((prev) => {
      const next = new Set(prev)
      if (next.has(userId)) next.delete(userId)
      else next.add(userId)
      return next
    })
  }

  const openApprove = (item: ReviewQueueItem) => {
    setApproving(item)
    setGroupId('')
    setNote('')
    setNoteErr(undefined)
  }

  const columns: TableColumn<ReviewQueueItem>[] = [
    {
      key: 'email',
      header: '待审账号',
      render: (r) => (
        <>
          <button type="button" className={css.link} onClick={() => onOpenAccount(r.user_id)}>
            {r.email || r.user_id.slice(0, 8)}
          </button>
          <div className={css.mobileOnly}>
            外泄 {r.leak_score} · 探测 {r.abuse_score} · 合用 {r.resell_score}
          </div>
        </>
      ),
    },
    {
      key: 'disposition',
      header: '灰区结论',
      width: '132px',
      render: (r) => <Tag tone={v2DispositionTone(r)}>{v2DispositionLabel(r)}</Tag>,
    },
    {
      key: 'tracks',
      header: '三轨分（外泄 / 探测 / 合用）',
      width: '210px',
      hideOnMobile: true,
      render: (r) => <TrackScores leak={r.leak_score} abuse={r.abuse_score} resell={r.resell_score} primary={r.primary_track} />,
    },
    {
      key: 'summary',
      header: '清洗证据摘要',
      fill: true,
      hideOnMobile: true,
      render: (r) => <span className={css.muted}>{evidenceBriefText(r.v2_evidence, r.archive_only_note)}</span>,
    },
    {
      key: 'actions',
      header: '人工确认',
      align: 'right',
      render: (r) => (
        <span className={css.rowActions}>
          <Button size="sm" variant="text" onClick={() => toggle(r.user_id)}>
            {expanded.has(r.user_id) ? '收起' : '证据链'}
          </Button>
          <Button size="sm" onClick={() => openApprove(r)}>
            入观察组
          </Button>
        </span>
      ),
    },
  ]

  const groupOptions = (watchGroups.data?.groups ?? [])
    .filter((g) => !g.closed)
    .map((g) => ({ value: String(g.id), label: `${g.name}（${g.members} 份订阅）` }))

  const submitApprove = async () => {
    if (!approving) return
    const problem = reasonProblem(note)
    if (problem) {
      setNoteErr(problem)
      return
    }
    const parsedGroup = groupId ? Number(groupId) : undefined
    const key = intent.keyFor([approving.user_id, parsedGroup ?? 0, note.trim()])
    try {
      await approve.mutateAsync({
        userId: approving.user_id,
        watchGroupId: parsedGroup,
        reason: note.trim(),
        idempotencyKey: key,
      })
      intent.reset()
      toast('已加入观察组并下发唯一诱饵')
      setApproving(null)
      void invalidate()
    } catch (e) {
      fail(e, { intent })
    }
  }

  return (
    <Card title="人工审核清单" subtitle="低流量高频拉取与高疑外泄候选，人工确认后才入观察组下发唯一诱饵" flush>
      <QueryView
        query={queue}
        rows={3}
        isEmpty={(d) => d.items.length === 0}
        empty={
          <p className={css.reasonRow}>
            <span className={css.muted}>当前没有待人工确认的灰区账号。</span>
          </p>
        }
      >
        {(d) => (
          <Table<ReviewQueueItem>
            label="人工审核清单"
            columns={columns}
            rows={d.items}
            rowKey={(r) => r.user_id}
            expanded={{
              keys: expanded,
              render: (r) => (
                <V2EvidencePanel
                  evidence={r.v2_evidence}
                  archiveOnlyNote={r.archive_only_note}
                  scores={{ leak: r.leak_score, abuse: r.abuse_score, resell: r.resell_score, primary: r.primary_track }}
                />
              ),
            }}
            footer={
              d.total > PAGE ? (
                <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={setOffset} />
              ) : (
                <span className={css.footText}>待审核 {d.total} 个（系统不会自动将账号拉入观察组）</span>
              )
            }
          />
        )}
      </QueryView>

      <ConfirmModal
        open={approving !== null}
        title="确认入观察组并下发唯一诱饵"
        confirmLabel="确认入组并签发诱饵"
        onCancel={() => setApproving(null)}
        onConfirm={submitApprove}
        body={
          approving ? (
            <div className={css.modalFields}>
              <p className={css.modalLead}>
                将为 <strong>{approving.email || approving.user_id.slice(0, 8)}</strong>
                {approving.primary_track && TRACK_LABEL[approving.primary_track] ? `（主轨：${TRACK_LABEL[approving.primary_track]}）` : ''}
                签发专属复合诱饵（Host / SNI / IP:Port）并加入观察组；后续满足先验领走与非自测命中才会坐实。
              </p>
              <Select
                label="目标观察组"
                emptyOption="默认观察组（自动分配）"
                options={groupOptions}
                value={groupId}
                onChange={(e) => setGroupId(e.target.value)}
              />
              <Input
                label="审核备注（选填）"
                hint="最多 200 个字"
                value={note}
                error={noteErr}
                onChange={(e) => {
                  setNote(e.target.value)
                  setNoteErr(undefined)
                }}
              />
            </div>
          ) : null
        }
      />
    </Card>
  )
}
