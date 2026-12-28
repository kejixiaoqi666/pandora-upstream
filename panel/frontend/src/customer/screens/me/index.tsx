import type { ReactNode } from 'react'
import { Segmented } from '@/components/ui/segmented'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { href } from '../../../core/router'
import { setTheme, useTheme } from '../../../core/theme'
import { signOut, useRuntime } from '../../../shell/runtime'
import { CountBadge, Money } from '../../../ui'
import { Avatar, Btn, Icon, Row, Rows, type IconName } from '../../kit'
import {
  displayName,
  useActivePlanName,
  useCommissionAvailable,
  useCustomerMe,
  usePendingOrderCount,
  useResellerEntry,
  useUnreadCount,
} from '../../queries'

// 手机「我的」页（#/me）：是谁 → 订单、消息、工单 → 邀请返利 → 其余入口 → 退出登录。版式参考 Cal AI 的个人页。
// 一屏只有可用佣金一个大数字；角标只在有事时出现。桌面没有这一页：外框把 #/me 落回我的套餐，这些入口都在左侧导航里。

const CARD = 'rounded-[20px] bg-card shadow-[var(--lift)] transition-colors active:bg-muted'

function Profile({ name, email, plan }: { name: string; email: string; plan?: string | null }) {
  return (
    <a href={href('/account')} className={`${CARD} flex items-center gap-3 p-4`}>
      <Avatar name={name || email} size="lg" solid />
      <span className="min-w-0 flex-1">
        <span className="block text-heading wrap-anywhere">{name || email}</span>
        {name && name !== email && <span className="block text-label wrap-anywhere text-muted-foreground">{email}</span>}
        {/* 套餐名单独一行、放不下就折行：挤在名字旁边时长名字被截掉（11-09） */}
        {plan && <span className="mt-1 block text-label font-semibold wrap-anywhere">{plan}</span>}
      </span>
      <Icon name="chev" size={18} className="flex-none text-muted-foreground" />
    </a>
  )
}

/** 一格入口：角标是待处理的数量，单位只读给读屏 */
function Tile({ to, icon, title, count = 0, unit }: { to: string; icon: IconName; title: ReactNode; count?: number; unit?: string }) {
  return (
    <a href={href(to)} className={`${CARD} relative flex flex-col items-center gap-2 px-2 py-4`}>
      <Icon name={icon} size={24} />
      <span className="text-body">{title}</span>
      {count > 0 && (
        <span className="absolute top-3 left-1/2 ml-2">
          <CountBadge count={count} />
          <span className="sr-only">{unit}</span>
        </span>
      )}
    </a>
  )
}

function Entries({ reseller }: { reseller: boolean }) {
  const theme = useTheme()
  return (
    <Rows>
      {reseller && <Row href={href('/reseller')} icon="store" title="分销中心" />}
      <Row href={href('/help')} icon="help" title="帮助中心" />
      <Row href={href('/account')} icon="shield" title="账号安全" sub="密码与设备" />
      <Row
        icon="moon"
        title="外观"
        end={
          <Segmented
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
  )
}

export default function Me() {
  const runtime = useRuntime()
  const me = useCustomerMe()
  const plan = useActivePlanName()
  const pending = usePendingOrderCount()
  const unread = useUnreadCount()
  const available = useCommissionAvailable().data?.available
  const resellerOn = useResellerEntry()

  return (
    <div data-slot="me" className="flex stagger-enter flex-col gap-4">
      {me.isPending ? (
        <SkeletonOf label="账号信息加载中">
          <Profile name="用户名" email="name@example.com" plan="套餐名" />
        </SkeletonOf>
      ) : (
        <Profile name={displayName(me.data)} email={me.data?.email ?? ''} plan={plan} />
      )}

      <nav aria-label="快捷入口" className="grid grid-cols-3 gap-2">
        <Tile to="/orders" icon="orders" title="订单" count={pending ?? 0} unit="笔待支付" />
        <Tile to="/messages" icon="bell" title="消息" count={unread} unit="条未读" />
        <Tile to="/tickets" icon="chat" title="工单" />
      </nav>

      <a href={href('/referral')} className={`${CARD} flex items-center gap-3 p-4`}>
        <span className="min-w-0 flex-1">
          <span className="block text-body font-semibold">邀请返利</span>
          <span className="block text-label text-muted-foreground">{available != null ? '可用佣金' : '邀请好友，拿返利'}</span>
        </span>
        {available != null && <Money minor={available} className="animate-enter text-figure" />}
        <Icon name="chev" size={18} className="flex-none text-muted-foreground" />
      </a>

      {/* 分销开没开要等站点配置：先画占位，不插进一行把下面的推走 */}
      {resellerOn === undefined ? (
        <SkeletonOf>
          <Entries reseller={false} />
        </SkeletonOf>
      ) : (
        <Entries reseller={resellerOn} />
      )}

      <Btn tone="soft" full onClick={() => void signOut(runtime)}>
        退出登录
      </Btn>
    </div>
  )
}
