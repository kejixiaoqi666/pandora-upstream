// 用户详情「操作记录」页签：这个人做过什么，以及别人（管理员、系统）对这个账号做过什么，按时间倒序。
// 数据是审计日志里与该账号有关的事件；订阅拉取与节点访问另有页签，不在这里。点一行展开详情。
import { useState } from 'react'
import { formatCount, formatDateTime } from '../../../core/format'
import { Empty, Pager, QueryView, Segmented, Table, Tag, type TableColumn } from '../../../ui'
import { IpLink, SectionTitle } from '../../kit'
import { AuditDetailView } from '../security/AuditTab'
import { OUTCOME_LABEL, OUTCOME_TONE } from '../security/logic'
import type { AuditEvent } from '../security/schemas'
import { useUserTimeline, type UserDetail } from './api'
import css from './Detail.module.css'
import { TIMELINE_CATEGORIES, TIMELINE_PAGE, timelineNote, timelineTitle, timelineWho, type TimelineCategory } from './timeline'

const columns: TableColumn<AuditEvent>[] = [
  { key: 'at', header: '时间', width: '150px', render: (e) => <span className={css.muted}>{formatDateTime(e.occurred_at)}</span> },
  {
    key: 'what',
    header: '做了什么',
    render: (e) => {
      const note = timelineNote(e)
      return (
        <span className={css.tlCell}>
          <span className={css.tlMain}>{timelineTitle(e)}</span>
          {note && <span className={css.tlSub}>{note}</span>}
        </span>
      )
    },
  },
  { key: 'who', header: '谁做的', width: '22%', hideOnMobile: true, render: (e) => timelineWho(e) },
  { key: 'ip', header: '来源 IP', width: '130px', mono: true, hideOnMobile: true, render: (e) => <span className={css.muted}><IpLink ip={e.source_ip} /></span> },
  { key: 'outcome', header: '结果', width: '80px', align: 'right', render: (e) => <Tag tone={OUTCOME_TONE[e.outcome]}>{OUTCOME_LABEL[e.outcome]}</Tag> },
]

export function TimelineTab({ d }: { d: UserDetail }) {
  const [category, setCategory] = useState<TimelineCategory>('')
  const [offset, setOffset] = useState(0)
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set())
  const q = useUserTimeline(d.id, category, offset)
  const toggle = (e: AuditEvent) =>
    setOpen((cur) => {
      const next = new Set(cur)
      if (next.has(e.id)) next.delete(e.id)
      else next.add(e.id)
      return next
    })

  return (
    <section>
      <SectionTitle hint="登录、订单、订阅、工单、提现，以及管理员对这个账号做的操作 · 点一行看详情 · 订阅拉取与节点访问在各自的页签">操作记录</SectionTitle>
      <div className={css.accessBar}>
        <Segmented
          size="sm"
          label="类别"
          options={TIMELINE_CATEGORIES}
          value={category}
          onChange={(v) => {
            setCategory(v)
            setOffset(0)
            setOpen(new Set())
          }}
        />
      </div>
      <QueryView
        query={q}
        rows={6}
        isEmpty={(p) => p.events.length === 0}
        empty={<Empty bare title="这一类没有记录" description="换一个类别，或看「全部」。审计日志有保留期，更早的记录已清理。" />}
      >
        {(page) => (
          <Table
            boxed
            label="操作记录"
            columns={columns}
            rows={page.events}
            rowKey={(e) => e.id}
            onRowClick={toggle}
            expanded={{ keys: open, render: (e) => <AuditDetailView e={e} /> }}
            footer={
              page.total > TIMELINE_PAGE ? (
                <Pager inline total={page.total} limit={TIMELINE_PAGE} offset={offset} onChange={setOffset} />
              ) : (
                <span>共 {formatCount(page.total)} 条</span>
              )
            }
          />
        )}
      </QueryView>
    </section>
  )
}
