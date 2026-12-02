import { Icon, Avatar, Num, Btn, Rows, Row } from '../../kit'
import {
  usePortalMe,
  displayName,
  useActivePlanName,
  useUnreadCount,
  useCommissionAvailable,
  usePendingOrderCount,
} from '../../queries'
import { href } from '../../../core/router'
import { useTheme, setTheme } from '../../../core/theme'
import { formatMoney } from '../../../core/format'
import { signOut, useRuntime } from '../../../shell/runtime'
import { Segmented } from '../../../ui'
import { useResellerEntry } from '../../reseller-entry'
import css from './Me.module.css'

// 手机「我的」页（#/me）：资料卡、三格快捷入口、邀请横幅、帮助与账号安全、外观、退出登录。
// 桌面没有这一页：外框把 #/me 落回我的套餐，桌面端这些入口都在左侧导航里。
export default function Me() {
  const runtime = useRuntime()
  const me = usePortalMe()
  const name = displayName(me.data)
  const email = me.data?.email ?? ''
  const plan = useActivePlanName()
  const pending = usePendingOrderCount()
  const unread = useUnreadCount()
  const available = useCommissionAvailable().data?.available
  const theme = useTheme()
  const showReseller = useResellerEntry()

  return (
    <>
      {/* 资料卡：进账号安全。套餐名单独一行（11-09：挤在名字旁边的胶囊里，长名字被截成「IEPL-Pro-企业专…」） */}
      <a className={css.card} href={href('/account')}>
        <Avatar name={name || email} size="lg" solid />
        <span className={css.who}>
          <b>{name}</b>
          <small>{email}</small>
          {plan && (
            <small className={css.plan} title={plan}>
              {plan}
            </small>
          )}
        </span>
        <Icon name="chev" size={18} className={css.chev} />
      </a>

      {/* 三格快捷入口：订单 / 消息 / 工单；第二行恒有，三格一样高 */}
      <nav aria-label="快捷入口" className={css.tiles}>
        <a className={css.tile} href={href('/orders')}>
          <Icon name="orders" />
          <b>订单</b>
          {pending != null && pending > 0 ? <small className={css.warn}>{pending} 笔待支付</small> : <small>看全部</small>}
        </a>
        <a className={css.tile} href={href('/messages')}>
          <Icon name="bell" />
          <b>消息</b>
          {unread > 0 ? <small className={css.hot}>{unread} 条未读</small> : <small>没有未读</small>}
        </a>
        <a className={css.tile} href={href('/tickets')}>
          <Icon name="chat" />
          <b>工单</b>
          <small>找客服</small>
        </a>
      </nav>

      {/* 邀请横幅：进邀请返利 */}
      <a className={css.ref} href={href('/referral')}>
        <span className={css.refText}>
          <b>邀请好友，拿返利</b>
          {available != null && (
            <small>
              可用佣金 <Num className={css.refNum}>{formatMoney(available)}</Num>
            </small>
          )}
        </span>
        <span className={css.refGo}>
          去看看 <Icon name="chev" size={16} />
        </span>
      </a>

      {/* 分组行 */}
      <Rows className={css.rows}>
        {showReseller && <Row href={href('/reseller')} icon="shop" title="分销中心" sub="批量开套餐，卖给你的客户" />}
        <Row href={href('/help')} icon="help" title="帮助中心" />
        <Row href={href('/account')} icon="shield" title="账号安全" sub="密码、登录的设备、Telegram" />
        <Row
          icon="moon"
          title="外观"
          end={
            <Segmented
              size="sm"
              label="外观"
              value={theme}
              onChange={setTheme}
              options={[
                { value: 'light', label: '浅色' },
                { value: 'dark', label: '深色' },
              ]}
            />
          }
        />
      </Rows>

      <Btn tone="soft" full className={css.out} onClick={() => void signOut(runtime)}>
        退出登录
      </Btn>
    </>
  )
}
