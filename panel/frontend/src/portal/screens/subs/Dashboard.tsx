import { useState } from 'react'
import { formatBytes, formatMoney, relativeTime } from '../../../core/format'
import { href } from '../../../core/router'
import { Icon, Sheet, cx, type IconName } from '../../kit'
import { useBalance, useClientDownloads } from '../../queries'
import { useAnnouncements, type Announcement } from '../common/announcements'
import { isExpiredNow } from '../common/card-text'
import { DEVICES, DEVICE_SAY } from '../common/clients'
import { day, daysLeft, leftOf } from '../common/purchase'
import type { Subscription } from '../common/subscriptions'
import css from './Dashboard.module.css'

// ---------------------------------------------------------------------------
// 我的套餐页的仪表盘区块（2026-11-09，借 ez-theme 的仪表盘思路，两套界面共用）：
//   公告板：一条一张，上一条 / 查看详情 / 下一条；critical 的红条仍由 TopNotes 画，这里不重复
//   四格：剩余流量、剩余天数、账户余额、查看帮助，数据都来自已有查询，不加接口
//   官方 App：后台「客户端下载」填的列表按系统分组，没填就不画
// 外观差异靠 Dashboard.module.css 里 data-skin 的覆盖，不复制组件。
// ---------------------------------------------------------------------------

export function AnnouncementBoard() {
  const query = useAnnouncements()
  const list = (query.data ?? []).filter((a) => a.severity !== 'critical')
  const [at, setAt] = useState(0)
  const [reading, setReading] = useState<Announcement | null>(null)
  if (list.length === 0) return null
  const index = Math.min(at, list.length - 1)
  const current = list[index]!
  return (
    <section className={css.card} aria-label="网站公告">
      <header className={css.head}>
        <h3 className={css.h}>网站公告</h3>
        <span className={css.count}>
          第 {index + 1} 条，共 {list.length} 条
        </span>
      </header>
      <div className={css.ann}>
        <div className={css.annText}>
          <b>{current.title}</b>
          {current.published_at && <small>{day(current.published_at)}</small>}
        </div>
        <div className={css.annBtns}>
          <button type="button" className={css.ab} disabled={index === 0} onClick={() => setAt(index - 1)}>
            ‹ 上一条
          </button>
          <button type="button" className={cx(css.ab, css.abOn)} onClick={() => setReading(current)}>
            查看详情
          </button>
          <button type="button" className={css.ab} disabled={index === list.length - 1} onClick={() => setAt(index + 1)}>
            下一条 ›
          </button>
        </div>
      </div>
      <Sheet open={reading !== null} onClose={() => setReading(null)} title={reading?.title ?? ''}>
        <p className={css.eyebrowLine}>公告{reading?.published_at ? ` · ${relativeTime(reading.published_at)}` : ''}</p>
        <p className={css.annBody}>{reading?.body}</p>
      </Sheet>
    </section>
  )
}

function Tile({ icon, value, label, href: to, hot }: { icon: IconName; value: string; label: string; href?: string; hot?: boolean }) {
  const body = (
    <>
      <span className={css.tileIcon}>
        <Icon name={icon} size={24} />
      </span>
      <span className={css.tileText}>
        <b>{value}</b>
        <small>{label}</small>
      </span>
      {to && <Icon name="chev" size={18} className={css.chev} />}
    </>
  )
  const cls = cx(css.tile, hot && css.tileHot)
  return to ? (
    <a className={cls} href={to}>
      {body}
    </a>
  ) : (
    <div className={cls}>{body}</div>
  )
}

/** 四格统计：按当前看着的那一份算 */
export function StatTiles({ sub }: { sub: Subscription | null }) {
  const balance = useBalance()
  if (!sub) return null
  const now = new Date()
  const left = leftOf(sub)
  const expired = isExpiredNow(sub, now)
  const days = daysLeft(sub.current_period_end, now)
  const daysText = sub.permanent ? '永久' : expired ? '已到期' : days === null ? '—' : `${days} 天`
  return (
    <div className={css.tiles}>
      <Tile icon="chart" value={left.left === null ? '不限' : formatBytes(left.left)} label="剩余流量" hot />
      <Tile icon="renew" value={daysText} label={sub.permanent ? '有效期' : '剩余天数'} />
      <Tile icon="wallet" value={balance.data ? formatMoney(balance.data.balance) : '—'} label="账户余额" href={href('/wallet')} />
      <Tile icon="help" value="查看帮助" label="使用教程" href={href('/help')} />
    </div>
  )
}

export function OfficialApps() {
  const downloads = useClientDownloads()
  const apps = downloads.data ?? []
  if (apps.length === 0) return null
  const devices = DEVICES.filter((d) => apps.some((a) => a.platform === d))
  return (
    <section className={css.card} aria-label="官方 App">
      <h3 className={css.h}>官方 App</h3>
      <p className={css.cap}>按你的设备下载，添加链接后就能用。</p>
      <div className={css.apps}>
        {devices.map((d) => (
          <div key={d} className={css.appGroup}>
            <span className={css.appDev}>
              <Icon name={d === 'ios' || d === 'android' ? 'phone' : 'desk'} size={16} />
              {DEVICE_SAY[d]}
            </span>
            <div className={css.appList}>
              {apps
                .filter((a) => a.platform === d)
                .map((a) => (
                  <a key={a.url} className={css.appLink} href={a.url} target="_blank" rel="noopener noreferrer">
                    {a.name}
                    <Icon name="out" size={14} />
                  </a>
                ))}
            </div>
          </div>
        ))}
      </div>
    </section>
  )
}
