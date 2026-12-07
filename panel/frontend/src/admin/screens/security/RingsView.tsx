import { useState } from 'react'
import { formatDateTime } from '../../../core/format'
import { href } from '../../../core/router'
import { Empty, QueryView, StatStrip, Tag } from '../../../ui'
import { IpLink } from '../../kit'
import { USER_STATUS_LABEL } from './clusters'
import { useRings } from './queries'
import { linkSummary, linkText, type Ring } from './rings'
import sec from './security.module.css'
import css from './risk.module.css'

const RINGS_PAGE = 20
const MEMBERS_SHOWN = 3

/** 风控页「关联团伙」视图：同注册 IP、同设备同 IP 传递连起来的账号，只看不拦 */
export function RingsView() {
  const q = useRings()
  const [limit, setLimit] = useState(RINGS_PAGE)
  const d = q.data
  const stats = d
    ? [
        { label: '团伙', value: d.total.toLocaleString('zh-CN') },
        { label: '涉及账号', value: d.accounts.toLocaleString('zh-CN') },
        { label: '共用出口未连线', value: `${d.shared_skipped.toLocaleString('zh-CN')} 个 IP` },
      ]
    : undefined
  return (
    <div className={sec.stack}>
      <p className={sec.faint}>
        近 90 天：在同一个 IP 上注册，或用户端上报的设备特征相同且来自同一个 IP，就连成一伙（可以传递）。同一 IP 上 20 个以上账号的是共用出口，不连线。只作线索，处置走同源 IP 的禁用或防御中心的案件。
      </p>
      <StatStrip label="关联团伙概览" items={stats} count={3} />
      <QueryView query={q} rows={4} isEmpty={(r) => r.rings.length === 0} empty={<Empty bare title="近 90 天没有关联起来的账号" description="设备特征从用户端登录后开始采，上线前的登录没有。" />}>
        {(r) => (
          <div className={css.clus}>
            {r.rings.slice(0, limit).map((ring) => (
              <RingCard key={ring.members[0]?.user_id ?? ring.last_seen} ring={ring} />
            ))}
            {r.rings.length > limit && (
              <button type="button" className={css.moreBtn} onClick={() => setLimit(limit + RINGS_PAGE)}>
                再显示 {Math.min(RINGS_PAGE, r.rings.length - limit)} 伙（还有 {r.rings.length - limit} 伙）
              </button>
            )}
            {r.total > r.rings.length && <p className={sec.faint}>只列出人数最多的 {r.rings.length} 伙，共 {r.total} 伙。</p>}
            {r.capped && <p className={sec.faint}>注册记录或设备特征太多，只看了最新的那些。</p>}
          </div>
        )}
      </QueryView>
    </div>
  )
}

function RingCard({ ring }: { ring: Ring }) {
  const [open, setOpen] = useState(false)
  const members = open ? ring.members : ring.members.slice(0, MEMBERS_SHOWN)
  const hidden = ring.size - members.length
  return (
    <article className={css.cl}>
      <div className={css.clh}>
        {/* 标签放在卡头最前：位置固定，不跟着账号数的位数走 */}
        <Tag tone={ring.size >= 5 ? 'danger' : ring.size >= 3 ? 'warn' : 'neutral'}>{linkSummary(ring.links)}</Tag>
        <span className={css.accCount}>{ring.size} 个账号</span>
        <span className={css.sp} />
        <span className={css.geo}>最近 {formatDateTime(ring.last_seen)}</span>
      </div>
      {ring.links.map((l) => (
        <div key={`${l.kind}|${l.ip}|${l.device}`} className={css.mem}>
          <span className={css.geo}>{linkText(l)}</span>
          {l.ip && <IpLink ip={l.ip}>溯源 IP</IpLink>}
        </div>
      ))}
      {members.map((m) => (
        <div key={m.user_id} className={css.mem}>
          <a className={css.link} href={href(`/users/list/${encodeURIComponent(m.user_id)}`)}>
            {m.email}
          </a>
          <span className={css.stDim}>{USER_STATUS_LABEL[m.status] ?? m.status}</span>
          <span className={css.plan}>注册于 {formatDateTime(m.registered_at)}</span>
          <a className={css.link} href={href('/security/logs/access', { view: 'login', user: m.user_id })}>
            登录记录
          </a>
        </div>
      ))}
      {(hidden > 0 || open) && ring.members.length > MEMBERS_SHOWN && (
        <div className={css.more}>
          <button type="button" className={css.moreLink} aria-expanded={open} onClick={() => setOpen(!open)}>
            {open ? '收起' : `展开其余 ${ring.members.length - MEMBERS_SHOWN} 个账号`}
          </button>
        </div>
      )}
      {ring.size > ring.members.length && <div className={css.more}>只列出 {ring.members.length} 个，这伙共 {ring.size} 个账号</div>}
    </article>
  )
}
