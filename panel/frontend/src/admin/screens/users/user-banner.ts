import type { UserDetail } from './queries'
import { currentSubscription, expiryView, isPermanent, subName, trafficQuota, trafficView, userLabel } from './logic'

/**
 * 用户详情顶部的状态横幅：一句话说「这个账号现在怎么样、下一步做什么」。
 * 一次只说最要紧的一件：已注销 > 已停用 > 待验证 > 没套餐 > 套餐过期 > 快到期 > 流量快满 > 一切正常。
 */
export interface UserBannerData {
  tone: 'ok' | 'warn' | 'danger' | 'info' | 'neutral'
  title: string
  body: string
  /** 下一步：页面按种类接（enable 直接启用并给「撤销」，order 跳人工开单，renew 跳续费开单） */
  action: { kind: 'enable' | 'order' | 'renew'; label: string } | null
}

/** 到期前多少天开始提醒 */
export const EXPIRY_WARN_DAYS = 7
/** 流量用到多少开始提醒 */
export const TRAFFIC_WARN_PERCENT = 90

export function userBanner(d: UserDetail, now: Date): UserBannerData {
  if (d.status === 'deleted') {
    return { tone: 'neutral', title: '已注销', body: '资料已匿名化；订单与账本保留，没有任何写操作。', action: null }
  }
  if (d.status === 'suspended' || d.status === 'banned') {
    return {
      tone: 'danger',
      title: d.status === 'banned' ? '账号已封禁' : '账号已停用',
      body: '登录与订阅连接已暂停，数据保留；启用后没到期的套餐恢复可用。',
      action: { kind: 'enable', label: '启用账号' },
    }
  }
  if (d.status === 'pending') {
    return { tone: 'info', title: '待验证', body: '用户还没完成邮箱验证，验证前不能登录。', action: null }
  }
  const sub = currentSubscription(d.subscriptions)
  if (!sub) {
    return { tone: 'info', title: '还没有套餐', body: `${userLabel(d)} 没有任何订阅，用户端看不到可用线路。`, action: { kind: 'order', label: '分配订单' } }
  }
  // 与「订阅与设备」页签同一个称呼：备注名优先，同款没备注的带编号「标准版 (2)」
  const name = sub.label ? subName(sub) : `「${subName(sub)}」`
  const exp = expiryView(sub.current_period_end, now)
  if (sub.status === 'expired') {
    return { tone: 'warn', title: '套餐已过期', body: `${name}${exp.text}，订阅连接已停止。`, action: { kind: 'order', label: '开一单' } }
  }
  const permanent = isPermanent(sub)
  const days = sub.current_period_end ? Math.ceil((new Date(sub.current_period_end).getTime() - now.getTime()) / 86_400_000) : null
  if (!permanent && days !== null && days <= EXPIRY_WARN_DAYS) {
    return { tone: 'warn', title: days <= 0 ? '套餐今天到期' : `套餐 ${days} 天后到期`, body: `${name}到期后订阅连接会停止。`, action: { kind: 'renew', label: '续费这一份' } }
  }
  const quota = trafficQuota(sub.quotas)
  const traffic = quota ? trafficView(quota.limit, quota.consumed) : null
  if (traffic && quota?.limit !== null && traffic.percent >= TRAFFIC_WARN_PERCENT) {
    return { tone: 'warn', title: `本期流量已用 ${traffic.percent}%`, body: `${traffic.text}；用完后停止下发，可以加流量或等下个周期。`, action: null }
  }
  const parts = [name, permanent ? '永久有效' : exp.text]
  if (traffic) parts.push(`流量 ${traffic.text}`)
  return { tone: 'ok', title: '账号正常', body: parts.join(' · '), action: null }
}
