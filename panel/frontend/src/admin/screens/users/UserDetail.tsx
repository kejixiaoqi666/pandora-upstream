import { CalendarAdd01Icon, ChartHistogramIcon, Wallet01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useState } from 'react'
import { formatDateTime } from '../../../core/format'
import { navigate } from '../../../core/router'
import { Button, QueryView, Tag } from '../../../ui'
import { Avatar, Callout, CopyButton, DetailPage, StatusBanner, StatusDot } from '../../kit'
import { useInvalidateUsers, useUser, useUserLegacyOrders, type UserDetail as UserDetailData } from './queries'
import css from './Detail.module.css'
import { dotTone, headerTarget, visibleDetailTabs, type DetailTab } from './detail'
import { GrantTrafficDialog } from './GrantTrafficDialog'
import { LegacyOrdersTab } from './LegacyOrdersTab'
import { ProfileTab } from './ProfileTab'
import { NodeAccessTab } from './NodeAccessTab'
import { SubFetchTab } from './SubFetchTab'
import { NodeGrantsTab } from './NodeGrantsTab'
import { ReferralTab } from './ReferralTab'
import { RiskTab } from './RiskTab'
import { TimelineTab } from './TimelineTab'
import { TrafficTab } from './TrafficTab'
import { OrdersTab, SubscriptionsTab } from './tabs'
import { initial, shortId, USER_STATUS_VIEW, userLabel } from './logic'
import { UserSide } from './UserSide'
import { userBanner } from './user-banner'
import { isDialogAction, isStatusAction, STATUS_ACTIONS, type DialogAction, type RowActionKey } from './row-actions'
import { useSetStatus } from './status-action'
import { ActionMenu, UserDialogs, userMenuActions } from './UserMore'

type DetailProps = {
  id: string
  tab: DetailTab
  onTab: (t: DetailTab) => void
  /** 整页的返回链接；放进抽屉（工单里看用户）时不给 */
  backHref?: string
  /** 放进抽屉：单栏，右栏排到下面 */
  stacked?: boolean
  now: Date
}

/** 用户详情（kit DetailPage）：整页 /users/list/<id> 与工单里的用户抽屉共用；加载 / 出错 / 404 由 QueryView 接住，拿到数据进 Body */
export function UserDetail({ id, tab, onTab, backHref, stacked, now }: DetailProps) {
  const q = useUser(id)
  const d = q.data as UserDetailData | undefined
  const back = backHref === undefined ? undefined : { href: backHref, label: '用户列表' }
  if (!d) {
    return (
      <DetailPage back={back} title="用户详情">
        <QueryView query={q} rows={6} isEmpty={() => false} empty={null}>{() => null}</QueryView>
      </DetailPage>
    )
  }
  return <Body key={d.id} d={d} tab={tab} onTab={onTab} back={back} stacked={stacked} now={now} />
}

function Body({ d, tab, onTab, back, stacked, now }: { d: UserDetailData; tab: DetailTab; onTab: (t: DetailTab) => void; back?: { href: string; label: string }; stacked?: boolean; now: Date }) {
  const [grantOpen, setGrantOpen] = useState(false)
  const [dialog, setDialog] = useState<DialogAction | null>(null)
  const invalidate = useInvalidateUsers()
  const { setStatus, confirm: statusConfirm } = useSetStatus()
  // 第一页同时用来判断这个人有没有迁入的旧站订单（页签里翻到第一页时不再多发请求）
  const legacy = useUserLegacyOrders(d.id, 0)
  const deleted = d.status === 'deleted'
  const st = USER_STATUS_VIEW[d.status]
  const { target, renewLabel, reason } = headerTarget(d.subscriptions)

  const banner = userBanner(d, now)
  const bannerAction = banner.action
  const runBanner = () => {
    if (!bannerAction) return
    // 启用点了就做，Toast 带「撤销」
    if (bannerAction.kind === 'enable') return void setStatus(d, 'active')
    // 续费：有生效的那份就给那一份开单，没有就普通开单（分配订单）
    if (bannerAction.kind === 'renew' && target) return navigate('/billing/orders', { query: { new: d.id, sub: target.id } })
    navigate('/billing/orders', { query: { new: d.id } })
  }

  // 页头、右栏、「订单与余额」与「更多操作」都打开同一个调整余额弹窗，不切页签
  const adjustBalance = () => setDialog('balance')

  // 「更多操作」选了哪一项：停用 / 封禁先长按确认、启用直接做，要弹对话框的挂对话框，其余是跳转（订单、流量与设备就是本页的页签）
  const runMenu = (key: RowActionKey) => {
    if (isStatusAction(key)) return void setStatus(d, STATUS_ACTIONS[key])
    if (isDialogAction(key)) return setDialog(key)
    if (key === 'order') return navigate('/billing/orders', { query: { new: d.id } })
    if (key === 'orders') return onTab('orders')
    if (key === 'traffic') return onTab('sub')
  }

  return (
    <>
      <DetailPage
        back={back}
        stacked={stacked}
        lead={<Avatar size="lg" text={deleted ? '#' : initial(d.email, d.display_name)} />}
        title={userLabel(d)}
        meta={
          <>
            <span className={css.mono}>{shortId(d.id)}</span>
            <CopyButton value={d.id} label="复制用户 ID" />
            <StatusDot tone={dotTone(st.tone)}>{st.label}</StatusDot>
            {d.is_admin && <Tag>管理员</Tag>}
            {d.status === 'banned' && <Tag tone="danger">封禁</Tag>}
          </>
        }
        actions={
          deleted
            ? undefined
            : (
              <>
                <Button size="sm" icon={CalendarAdd01Icon} disabled={!target} title={reason ?? undefined} onClick={() => target && navigate('/billing/orders', { query: { new: d.id, sub: target.id } })}>
                  {renewLabel}
                </Button>
                <Button size="sm" icon={ChartHistogramIcon} disabled={!target} title={reason ?? undefined} onClick={() => setGrantOpen(true)}>
                  加流量
                </Button>
                <Button size="sm" icon={Wallet01Icon} onClick={adjustBalance}>
                  调整余额
                </Button>
                <ActionMenu
                  label="更多操作"
                  trigger={<>更多操作 ▾</>}
                  triggerClassName={css.moreTrigger}
                  align="end"
                  actions={userMenuActions(d)}
                  run={runMenu}
                />
              </>
            )
        }
        tabs={{ label: '用户详情', items: visibleDetailTabs(legacy.data?.total, tab), value: tab, onChange: onTab }}
        side={<UserSide d={d} now={now} onAdjustBalance={adjustBalance} />}
      >
        <StatusBanner
          tone={banner.tone}
          title={banner.title}
          body={deleted && d.deleted_at ? `已于 ${formatDateTime(d.deleted_at).slice(0, 10)} 注销，资料已匿名化；订单与账本保留，没有任何写操作。` : banner.body}
          action={bannerAction ? { label: bannerAction.label, onClick: runBanner } : null}
        />
        {d.admin_note && <Callout>备注：{d.admin_note}</Callout>}
        {d.purged_before.map((p) => (
          <Callout key={p.purged_user_id}>
            该邮箱曾于 {formatDateTime(p.purged_at).slice(0, 10)} 被彻底删除（原因：{p.reason}），这是同一个邮箱再次注册的新账号。
          </Callout>
        ))}
        {tab === 'profile' && <ProfileTab d={d} now={now} onViewOrders={() => onTab('orders')} />}
        {tab === 'sub' && <SubscriptionsTab d={d} now={now} />}
        {tab === 'traffic' && <TrafficTab d={d} />}
        {tab === 'orders' && <OrdersTab d={d} now={now} onBalanceOpen={adjustBalance} />}
        {tab === 'legacy' && <LegacyOrdersTab d={d} />}
        {tab === 'referral' && <ReferralTab d={d} now={now} />}
        {tab === 'timeline' && <TimelineTab d={d} />}
        {tab === 'risk' && <RiskTab d={d} now={now} />}
        {tab === 'grants' && <NodeGrantsTab d={d} now={now} />}
        {tab === 'access' && <NodeAccessTab d={d} now={now} />}
        {tab === 'fetches' && <SubFetchTab d={d} now={now} />}
      </DetailPage>
      <UserDialogs d={d} dialog={dialog} onClose={() => setDialog(null)} />
      {statusConfirm}
      <GrantTrafficDialog user={d} subscription={grantOpen ? target ?? null : null} onClose={() => setGrantOpen(false)} onDone={() => void invalidate()} />
    </>
  )
}
