import { useState } from 'react'
import { navigate, useHashLocation } from '../../../core/router'
import { Empty, FilterTabs, QueryView, Segmented, Tag, useToast } from '../../../ui'
import { IconDisc, Rows } from '../../kit'
import { SEVERITY_LABEL, useAnnouncements } from '../common/announcements'
import { shortDate } from '../common/traffic'
import { useMarkAllRead, useMarkRead, useNotifications, type Notification } from './queries'
import css from './Messages.module.css'
import { groupByDay, matchesFilter, messageTab, noticeFilters, notificationIcon, notificationTarget, noticeTime, type MessageTab, type NoticeFilter } from './logic'
import { failureText } from '../../../core/error-ref'

export default function Messages() {
  const { query } = useHashLocation()
  const tab = messageTab(query)
  const notifications = useNotifications()
  const unread = notifications.data?.unread ?? 0

  return (
    <div className={css.page}>
      <div className={css.bar}>
        <Segmented<MessageTab>
          label="消息类型"
          value={tab}
          onChange={(v) => navigate('/messages', { query: v === 'announcements' ? { tab: v } : undefined, replace: true })}
          options={[
            // 未读数不在这里再标一遍：侧栏「消息」与「未读」筛选已经有
            { value: 'notifications', label: '通知' },
            { value: 'announcements', label: '公告' },
          ]}
        />
        {tab === 'notifications' && <ReadAll unread={unread} />}
      </div>
      {tab === 'notifications' ? <NotificationList /> : <AnnouncementList />}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 全部已读：文字按钮（样稿 .read-all）
// ---------------------------------------------------------------------------
function ReadAll({ unread }: { unread: number }) {
  const toast = useToast()
  const readAll = useMarkAllRead()
  return (
    <button
      type="button"
      className={css.readAll}
      disabled={unread === 0 || readAll.isPending}
      onClick={() =>
        readAll.mutate(undefined, {
          onSuccess: () => toast('已全部标为已读'),
          onError: (e) => toast(failureText(e, '操作失败，请稍后重试'), 'danger'),
        })
      }
    >
      全部已读
    </button>
  )
}

// ---------------------------------------------------------------------------
// 通知：筛选（全部 / 未读 / 类别）→ 按「今天 / 昨天 / 近 7 天 / 更早」分组 → 先列 PAGE 条，其余点「再看」
// 点开先标已读（不等它回来），有去处再跳；已读且没有去处的（如「套餐已到期」）是不可点的 div
// ---------------------------------------------------------------------------
const PAGE = 20

function NotificationList() {
  const notifications = useNotifications()
  const markRead = useMarkRead()
  const [filter, setFilter] = useState<NoticeFilter>('all')
  const [shown, setShown] = useState(PAGE)

  function open(n: Notification) {
    if (!n.read_at) markRead.mutate(n.id)
    const target = notificationTarget(n.code)
    if (target) navigate(target)
  }

  return (
    <QueryView
      query={notifications}
      rows={3}
      isEmpty={(d) => d.notifications.length === 0}
      empty={
        <Rows className={css.emptyBox}>
          <Empty bare title="还没有通知" />
        </Rows>
      }
    >
      {(d) => {
        const filters = noticeFilters(d.notifications)
        // 选中的类别没了（数据变了）就回到「全部」
        const active = filters.some((f) => f.value === filter) ? filter : 'all'
        const list = d.notifications.filter((n) => matchesFilter(n, active))
        const rest = list.length - shown
        return (
          <>
            <FilterTabs<NoticeFilter>
              label="筛选通知"
              className={css.filters}
              items={filters}
              value={active}
              onChange={(v) => {
                setFilter(v)
                setShown(PAGE)
              }}
            />
            {list.length === 0 ? (
              <Rows className={css.emptyBox}>
                <Empty bare title={active === 'unread' ? '没有未读通知' : '没有这类通知'} />
              </Rows>
            ) : (
              // 一张卡装下所有分组，组名是卡里的一行小字（不再一组一个框）
              <Rows className={css.cards}>
                {groupByDay(list.slice(0, shown)).map((g) => (
                  <section key={g.label} aria-label={g.label}>
                    <h3 className={css.day}>{g.label}</h3>
                    <ul className={css.list}>
                      {g.items.map((n) => (
                        <NoticeRow key={n.id} n={n} onOpen={open} />
                      ))}
                    </ul>
                  </section>
                ))}
              </Rows>
            )}
            {rest > 0 && (
              <button type="button" className={css.more} onClick={() => setShown(shown + PAGE)}>
                再看 {Math.min(rest, PAGE)} 条
              </button>
            )}
          </>
        )
      }}
    </QueryView>
  )
}

/** 一条通知：正文只留一行（完整内容在悬停提示里，点开去对应页面看详情） */
function NoticeRow({ n, onOpen }: { n: Notification; onOpen: (n: Notification) => void }) {
  const clickable = notificationTarget(n.code) !== null || !n.read_at
  const inner = (
    <>
      <IconDisc name={notificationIcon(n.code)} className={css.ntIco} />
      <span className={css.text}>
        {!n.read_at && <span className={css.sr}>未读：</span>}
        <b>{n.subject}</b>
        {n.body && <p>{n.body}</p>}
      </span>
      <span className={css.side}>
        {n.sent_at ? noticeTime(n.sent_at) : ''}
        <i aria-hidden="true" />
      </span>
    </>
  )
  return (
    <li>
      {clickable ? (
        <button type="button" className={css.nt} title={n.body || undefined} data-unread={!n.read_at || undefined} onClick={() => onOpen(n)}>
          {inner}
        </button>
      ) : (
        <div className={css.nt} title={n.body || undefined}>
          {inner}
        </div>
      )}
    </li>
  )
}

// ---------------------------------------------------------------------------
// 公告：最多 20 条，置顶优先；published_at 可为 null（修订 R71）时不显示日期。
// 置顶与等级只用文字标签说一次（不再叠色条、底色）；正文完整显示（pre-line，不截断）
// ---------------------------------------------------------------------------
function AnnouncementList() {
  const announcements = useAnnouncements()
  return (
    <QueryView
      query={announcements}
      rows={3}
      empty={
        <Rows className={css.emptyBox}>
          <Empty bare title="暂时没有公告" />
        </Rows>
      }
    >
      {(list) => (
        <Rows as="ul" className={css.anList}>
          {list.map((a) => {
            const label = SEVERITY_LABEL[a.severity]
            return (
              <li key={a.id} className={css.an}>
                <div className={css.anText}>
                  {(a.pinned || label) && (
                    <div className={css.tags}>
                      {a.pinned && <Tag tone="neutral">置顶</Tag>}
                      {a.severity === 'critical' && <Tag tone="danger">{label}</Tag>}
                      {a.severity === 'warning' && <Tag tone="warn">{label}</Tag>}
                      {a.severity === 'notice' && <Tag tone="neutral">{label}</Tag>}
                    </div>
                  )}
                  <b>{a.title}</b>
                  {a.body && <p>{a.body}</p>}
                </div>
                <span className={css.date}>{a.published_at ? shortDate(a.published_at) : ''}</span>
              </li>
            )
          })}
        </Rows>
      )}
    </QueryView>
  )
}
