import { href } from '../../../core/router'
import { Drawer } from '../../../ui'
import { OrderPage } from '../billing/OrderPage'
import type { DetailTab } from '../users/detail'
import { UserDetail } from '../users/UserDetail'
import type { TicketDrawer } from './drawer'
import css from './Detail.module.css'

/**
 * 工单里的用户 / 订单抽屉：直接复用用户详情与订单详情（同一套页签、操作与对话框），只是不给返回链接、单栏。
 * 打开与换页签都在地址上（drawer.ts）；关上由调用方回写地址并刷新工单（抽屉里改了套餐、余额，右栏要跟上）。
 */
export function TicketDrawers({
  drawer,
  userId,
  now,
  onTab,
  onClose,
}: {
  drawer: TicketDrawer | null
  userId: string
  now: Date
  onTab: (tab: DetailTab) => void
  onClose: () => void
}) {
  const full =
    drawer?.kind === 'user'
      ? href(`/users/list/${encodeURIComponent(userId)}${drawer.tab === 'profile' ? '' : `/${drawer.tab}`}`)
      : drawer?.kind === 'order'
        ? href(`/billing/orders/${encodeURIComponent(drawer.id)}`)
        : '#'
  return (
    <Drawer
      open={drawer !== null}
      onClose={onClose}
      title={drawer?.kind === 'order' ? '订单' : '用户'}
      width={760}
      extra={
        <a className={css.fullLink} href={full}>
          打开完整页面 ›
        </a>
      }
    >
      {drawer?.kind === 'user' && <UserDetail id={userId} tab={drawer.tab} onTab={onTab} stacked now={now} />}
      {drawer?.kind === 'order' && <OrderPage id={drawer.id} now={now} />}
    </Drawer>
  )
}
