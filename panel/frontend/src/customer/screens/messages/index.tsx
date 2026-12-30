import { useState } from 'react'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { Segmented } from '@/components/ui/segmented'
import { cn } from '@/lib/utils'
import { navigate, useHashLocation } from '../../../core/router'
import { failureText } from '../../../core/error-ref'
import { Empty, Menu, QueryView, Tag, useToast } from '../../../ui'
import { Icon, IconDisc, Rows } from '../../kit'
import { useSiteTimeZone } from '../../queries'
import { SEVERITY_LABEL, useAnnouncements } from '../common/announcements'
import { shortDate } from '../common/traffic'
import { useMarkAllRead, useMarkRead, useNotifications, type Notification } from './queries'
import { groupByDay, KIND_LABEL, messageKind, messageTab, noticeKind, noticeKinds, notificationIcon, notificationTarget, noticeTime, type MessageTab, type NoticeKind } from './logic'

// 消息：一行切换（通知 / 未读 / 公告）加「类别」菜单，都写在地址里；下面一张卡按天分组。
// 全部与未读并成一组切换、正文留两行参考 Deel 的通知页；类别收进一个按钮参考 Attio。

// 文字按钮：字不变，点击区至少 40 高（「类别」是筛选唯一的入口；Menu 的 .trigger 把内边距清成 0，所以靠 min-height 撑）
const TEXT_BUTTON =
  'shrink-0 cursor-pointer rounded-lg py-2 min-h-10 text-label font-semibold text-brand-ink outline-none focus-visible:ring-3 focus-visible:ring-ring/50 disabled:cursor-default disabled:font-normal disabled:text-muted-foreground'

const go = (tab: MessageTab, kind: NoticeKind | null) =>
  navigate('/messages', { query: { ...(tab === 'notifications' ? {} : { tab }), ...(kind && tab !== 'announcements' ? { kind } : {}) }, replace: true })

export default function Messages() {
  const { query } = useHashLocation()
  const tab = messageTab(query)
  const kind = messageKind(query)
  const notifications = useNotifications()
  const list = notifications.data?.notifications ?? []
  const unread = list.filter((n) => !n.read_at).length
  const kinds = noticeKinds(list)
  // 在「未读」里刚读掉的那几条：换页签之前照样留在原处（只是变成已读的样子），不然下一条会顶到手指下面
  const [kept, setKept] = useState<ReadonlySet<string>>(new Set())
  const keep = (ids: string[]) => setKept((old) => new Set([...old, ...ids]))

  return (
    <div data-slot="messages">
      <div className="flex items-center gap-3">
        <Segmented<MessageTab>
          label="消息类型"
          value={tab}
          onChange={(v) => {
            setKept(new Set())
            go(v, kind)
          }}
          options={[
            { value: 'notifications', label: '通知' },
            // 数字一直占着位置（没有也写 0），变化时「公告」不左右挪；没读到（加载中、读取失败）时不写数字，免得把失败说成「没有未读」
            { value: 'unread', label: notifications.data ? `未读 ${unread}` : <>未读 <span className="invisible">0</span></> },
            { value: 'announcements', label: '公告' },
          ]}
        />
        {tab !== 'announcements' && (
          <div className="ml-auto flex items-center gap-3">
            {/* 只有一类时不给：选了等于没选 */}
            {kinds.length > 1 && (
              <Menu
                label="通知类别"
                triggerLabel={kind ? `类别：${KIND_LABEL[kind]}` : '按类别筛选'}
                triggerClassName={cn(TEXT_BUTTON, 'inline-flex items-center gap-1', !kind && 'font-normal text-muted-foreground')}
                trigger={
                  <>
                    {kind ? KIND_LABEL[kind] : '类别'}
                    <Icon name="chev" size={14} className="rotate-90" />
                  </>
                }
                entries={[
                  { key: 'all', label: '全部类别', current: !kind, onSelect: () => go(tab, null) },
                  ...kinds.map((k) => ({ key: k, label: KIND_LABEL[k], current: k === kind, onSelect: () => go(tab, k) })),
                ]}
              />
            )}
            <ReadAll unread={unread} onRead={() => keep(list.filter((n) => !n.read_at).map((n) => n.id))} />
          </div>
        )}
      </div>
      {tab === 'announcements' ? <AnnouncementList /> : <NotificationList key={`${tab}:${kind ?? ''}`} unreadOnly={tab === 'unread'} kind={kind} kept={kept} onRead={(id) => keep([id])} />}
    </div>
  )
}

function ReadAll({ unread, onRead }: { unread: number; onRead: () => void }) {
  const toast = useToast()
  const readAll = useMarkAllRead()
  return (
    <button
      type="button"
      className={TEXT_BUTTON}
      disabled={unread === 0 || readAll.isPending}
      onClick={() => {
        onRead()
        readAll.mutate(undefined, {
          onSuccess: () => toast('已全部标为已读'),
          onError: (e) => toast(failureText(e, '操作失败，请稍后重试'), 'danger'),
        })
      }}
    >
      全部已读
    </button>
  )
}

const EmptyCard = ({ title }: { title: string }) => (
  <Rows className="mt-4">
    <Empty bare title={title} />
  </Rows>
)

// ---------------------------------------------------------------------------
// 通知：按「今天 / 昨天 / 近 7 天 / 更早」分组 → 先列 PAGE 条，其余点「再看」
// 点开先标已读（不等它回来），有去处再跳；已读且没有去处的（如「套餐已到期」）是不可点的 div
// ---------------------------------------------------------------------------
const PAGE = 20
// 骨架样例：已读、没有去处，画成普通行；能点的行是按钮，会被骨架整个盖成一块
const SAMPLE: Notification[] = ['1', '2', '3', '4'].map((id) => ({
  id,
  code: 'sample',
  subject: '订单支付成功',
  body: '专业版月付已经开通，可以在我的套餐里添加到 App 使用',
  target: null,
  sent_at: null,
  read_at: '2026-01-01T00:00:00Z',
}))

function NotificationList({ unreadOnly, kind, kept, onRead }: { unreadOnly: boolean; kind: NoticeKind | null; kept: ReadonlySet<string>; onRead: (id: string) => void }) {
  const notifications = useNotifications()
  const markRead = useMarkRead()
  const [shown, setShown] = useState(PAGE)

  function open(n: Notification) {
    if (!n.read_at) {
      onRead(n.id)
      markRead.mutate(n.id)
    }
    const target = notificationTarget(n.code, n.target)
    if (target) navigate(target)
  }

  if (notifications.isPending) {
    return (
      <SkeletonOf label="通知加载中">
        <NoticeCard list={SAMPLE} onOpen={() => {}} />
      </SkeletonOf>
    )
  }
  return (
    <QueryView query={notifications} isEmpty={(d) => d.notifications.length === 0} empty={<EmptyCard title="还没有通知" />}>
      {(d) => {
        const list = d.notifications.filter((n) => (!unreadOnly || !n.read_at || kept.has(n.id)) && (!kind || noticeKind(n.code) === kind))
        const rest = list.length - shown
        if (list.length === 0) return <EmptyCard title={`没有${unreadOnly ? '未读的' : ''}${kind ? KIND_LABEL[kind] : ''}通知`} />
        return (
          <>
            <NoticeCard list={list.slice(0, shown)} onOpen={open} />
            {rest > 0 && (
              <button type="button" className={cn(TEXT_BUTTON, 'mx-auto mt-4 block px-3')} onClick={() => setShown(shown + PAGE)}>
                再看 {Math.min(rest, PAGE)} 条
              </button>
            )}
          </>
        )
      }}
    </QueryView>
  )
}

/** 一张卡装下所有分组，组名是卡里的一行小字 */
function NoticeCard({ list, onOpen }: { list: Notification[]; onOpen: (n: Notification) => void }) {
  const timeZone = useSiteTimeZone()
  return (
    <div data-slot="notice-card" className="mt-4 animate-enter overflow-hidden rounded-[20px] bg-card shadow-[var(--lift)]">
      {groupByDay(list, new Date(), timeZone).map((g) => (
        <section key={g.label} aria-label={g.label} className="border-border not-first:border-t">
          <h3 className="px-4 pt-3 text-label font-normal text-muted-foreground min-[960px]:px-6 min-[960px]:pt-4">{g.label}</h3>
          <ul className="divide-y divide-border">
            {g.items.map((n) => (
              <NoticeRow key={n.id} n={n} onOpen={onOpen} timeZone={timeZone} />
            ))}
          </ul>
        </section>
      ))}
    </div>
  )
}

/** 一条通知：点了有详情页可去的正文最多两行，没有的全部写出来（手机没有悬停）；未读是粗标题加圆点 */
function NoticeRow({ n, onOpen, timeZone }: { n: Notification; onOpen: (n: Notification) => void; timeZone: string | undefined }) {
  const unread = !n.read_at
  const linked = notificationTarget(n.code, n.target) !== null
  const row = 'flex w-full items-start gap-3 px-4 py-4 text-left min-[960px]:px-6'
  const inner = (
    <>
      <IconDisc name={notificationIcon(n.code)} />
      <span className="min-w-0 flex-1">
        <span className="flex items-baseline gap-3">
          {unread && <span className="sr-only">未读：</span>}
          <b className={cn('min-w-0 flex-1 text-body wrap-anywhere', unread ? 'font-semibold text-foreground' : 'font-normal text-muted-foreground')}>{n.subject}</b>
          <span className="flex shrink-0 items-center gap-2 text-label text-muted-foreground">
            {n.sent_at ? noticeTime(n.sent_at, new Date(), timeZone) : ''}
            {unread && <i aria-hidden="true" className="size-2 rounded-full bg-foreground" />}
          </span>
        </span>
        {n.body && <span className={cn('mt-1 text-label text-muted-foreground wrap-anywhere', linked ? 'line-clamp-2' : 'block')}>{n.body}</span>}
      </span>
    </>
  )
  return (
    <li>
      {unread || linked ? (
        <button
          type="button"
          className={cn(row, 'cursor-pointer outline-none transition-colors hover:bg-foreground/[0.03] focus-visible:inset-ring-2 focus-visible:inset-ring-ring')}
          title={(linked && n.body) || undefined}
          onClick={() => onOpen(n)}
        >
          {inner}
        </button>
      ) : (
        <div className={row}>{inner}</div>
      )}
    </li>
  )
}

// ---------------------------------------------------------------------------
// 公告：最多 20 条，置顶优先；published_at 可为 null（修订 R71）时不显示日期。
// 置顶与等级只用文字标签说一次；正文完整显示（pre-line，不截断）
// ---------------------------------------------------------------------------
function AnnouncementList() {
  const announcements = useAnnouncements()
  const timeZone = useSiteTimeZone()
  return (
    <QueryView query={announcements} rows={3} empty={<EmptyCard title="暂时没有公告" />}>
      {(list) => (
        <ul data-slot="announcements" className="mt-4 animate-enter divide-y divide-border overflow-hidden rounded-[20px] bg-card shadow-[var(--lift)]">
          {list.map((a) => {
            const label = SEVERITY_LABEL[a.severity]
            return (
              <li key={a.id} className="p-4 min-[960px]:px-6">
                <div className="flex items-baseline gap-3">
                  <b className="min-w-0 flex-1 text-body font-semibold wrap-anywhere">{a.title}</b>
                  <span className="shrink-0 text-label text-muted-foreground tabular-nums">{a.published_at ? shortDate(a.published_at, timeZone) : ''}</span>
                </div>
                {(a.pinned || label) && (
                  <div className="mt-2 flex gap-2">
                    {a.pinned && <Tag tone="neutral">置顶</Tag>}
                    {a.severity === 'critical' && <Tag tone="danger">{label}</Tag>}
                    {a.severity === 'warning' && <Tag tone="warn">{label}</Tag>}
                    {a.severity === 'notice' && <Tag tone="neutral">{label}</Tag>}
                  </div>
                )}
                {a.body && <p className="mt-2 max-w-[70ch] text-label whitespace-pre-line text-muted-foreground wrap-anywhere">{a.body}</p>}
              </li>
            )
          })}
        </ul>
      )}
    </QueryView>
  )
}
