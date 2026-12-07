import { useState, type ReactNode } from 'react'
import { formatDateTime, relativeTime } from '../../../core/format'
import { HoldButton, Input, Skeleton, Tag, useToast } from '../../../ui'
import { Meta, Sheet } from '../../kit'
import { LoadError } from '../common/Blocks'
import { copyText } from '../../../core/clipboard'
import { formatDate } from '../common/traffic'
import { useDetail, useRevokeAccountSessions, useSetAccountPassword } from './queries'
import { remainText, STATE_TEXT, STATE_TONE, trafficText } from './logic'
import type { ResellerDetail, ResellerItem } from './schemas'
import css from './Reseller.module.css'

// 分销订阅详情弹窗（用户 12-04 要）：用量、客户账号（看 / 复制 / 改密码、登录设备、踢下线）、订阅链接、最近拉取（看有没有滥用）。

const ACCOUNT_STATUS: Record<string, string> = { active: '正常', suspended: '已停用', deleted: '已注销' }

async function copy(toast: ReturnType<typeof useToast>, text: string, what: string) {
  if (await copyText(text)) toast(`${what}已复制`)
  else toast('复制失败，请手动选中复制', 'danger')
}

export function DetailSheet({ item, active, onClose, actions }: { item: ResellerItem | null; active: boolean; onClose: () => void; actions?: ReactNode }) {
  const detail = useDetail(item?.id ?? null)
  const title = item ? item.label || item.plan_name : ''
  // actions：紧凑列表点开时，把卡片底下那排操作（复制、续费、重置链接、销毁）放在弹窗底部
  return (
    <Sheet open={item !== null} onClose={onClose} title={`「${title}」的详情`} size={560} actions={actions}>
      {item &&
        (detail.isError ? (
          <LoadError error={detail.error} what="详情" onRetry={() => void detail.refetch()} />
        ) : detail.isPending ? (
          <Skeleton height={260} />
        ) : (
          <Body item={item} d={detail.data} active={active} />
        ))}
    </Sheet>
  )
}

function Body({ item, d, active }: { item: ResellerItem; d: ResellerDetail; active: boolean }) {
  const toast = useToast()
  const u = d.usage
  const pulls = u.days.reduce((n, x) => n + x.count, 0)
  return (
    <div className={css.detail}>
      <section className={css.block} aria-label="订阅">
        <h3 className={css.blockTitle}>
          订阅 <Tag tone={STATE_TONE[item.state]}>{STATE_TEXT[item.state]}</Tag>
        </h3>
        <div className={css.kv}>
          <span>ID</span>
          <span className={`${css.kvVal} ${css.mono}`}>{item.id}</span>
        </div>
        <div className={css.kv}>
          <span>套餐</span>
          <span className={css.kvVal}>{item.plan_name}</span>
        </div>
        <div className={css.kv}>
          <span>到期</span>
          <span className={css.kvVal}>
            {item.period_end ? `${formatDate(item.period_end)}（${remainText(item)}）` : remainText(item)}
          </span>
        </div>
        <div className={css.kv}>
          <span>流量</span>
          <span className={css.kvVal}>{trafficText(item)}</span>
        </div>
        {item.link && (
          <div className={css.kv}>
            <span>链接</span>
            <span className={`${css.kvVal} ${css.mono}`}>{item.link}</span>
            <button type="button" className={css.textBtn} onClick={() => void copy(toast, item.link, '链接')}>
              复制
            </button>
          </div>
        )}
      </section>

      <section className={css.block} aria-label="用量">
        <h3 className={css.blockTitle}>用量</h3>
        <dl className={css.usage}>
          <div>
            <dt>在线设备</dt>
            <dd>
              {u.online ?? '—'} / {u.limit ?? '不限'}
            </dd>
          </div>
          <div>
            <dt>第一次用</dt>
            <dd>{u.first_use ? formatDate(u.first_use) : '还没用过'}</dd>
          </div>
          <div>
            <dt>近 30 天更新</dt>
            <dd>
              {u.days.length} 天，共 {pulls} 次
            </dd>
          </div>
          <div>
            <dt>近 7 天来源</dt>
            <dd className={d.sources_7d > 5 ? css.bad : undefined}>{d.sources_7d} 个</dd>
          </div>
        </dl>
        {d.sources_7d > 5 && <Meta size="sm">来源偏多，可能被分享了，可以「重置链接」</Meta>}
      </section>

      <Account item={item} account={d.account} active={active} />

      <section className={css.block} aria-label="最近拉取">
        <h3 className={css.blockTitle}>最近更新订阅（最多 30 次）</h3>
        {d.fetches.length === 0 ? (
          <Meta size="sm">暂无</Meta>
        ) : (
          <ul className={css.rows}>
            {d.fetches.map((f, i) => (
              <li key={`${f.at}-${i}`}>
                <span title={formatDateTime(f.at)}>{relativeTime(f.at)}</span>
                <span className={`${css.grow} ${css.mono}`}>{f.ip || '—'}</span>
                <span>{f.ua_family || '未知 App'}</span>
                {!f.ok && <span className={css.bad}>失败</span>}
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  )
}

function Account({ item, account, active }: { item: ResellerItem; account: ResellerDetail['account']; active: boolean }) {
  const toast = useToast()
  const setPw = useSetAccountPassword()
  const kick = useRevokeAccountSessions()
  const [shown, setShown] = useState(false)
  const [custom, setCustom] = useState('')
  const [error, setError] = useState<string | null>(null)

  if (!account) {
    return (
      <section className={css.block} aria-label="客户账号">
        <h3 className={css.blockTitle}>客户账号</h3>
        <Meta size="sm">还没有客户账号，可在列表上方「生成账号」</Meta>
      </section>
    )
  }

  // 改密码会让客户在所有设备上退出登录（踢人下线、影响他人）：长按确认（design-spec 第 9 节）
  async function save() {
    setError(null)
    const pw = custom.trim()
    try {
      const r = await setPw.mutateAsync({ id: item.id, password: pw })
      setCustom('')
      setShown(true)
      void copy(toast, r.password, pw ? '新密码' : '随机新密码')
    } catch (e) {
      setError((e as { fields?: Record<string, string> }).fields?.password ?? ((e as Error).message || '没改成，请稍后再试'))
      throw e
    }
  }

  return (
    <section className={css.block} aria-label="客户账号">
      <h3 className={css.blockTitle}>客户账号</h3>
      <div className={css.kv}>
        <span>账号</span>
        <span className={`${css.kvVal} ${css.mono}`}>{account.email}</span>
        <button type="button" className={css.textBtn} onClick={() => void copy(toast, account.email, '账号')}>
          复制
        </button>
      </div>
      <div className={css.kv}>
        <span>密码</span>
        {account.password ? (
          <>
            <span className={`${css.kvVal} ${css.mono}`}>{shown ? account.password : '••••••••••••'}</span>
            <button type="button" className={css.textBtn} onClick={() => setShown(!shown)}>
              {shown ? '隐藏' : '显示'}
            </button>
            <button type="button" className={css.textBtn} onClick={() => void copy(toast, account.password!, '密码')}>
              复制
            </button>
          </>
        ) : (
          <span className={css.kvVal}>客户已改密，看不到</span>
        )}
      </div>
      <div className={css.kv}>
        <span>状态</span>
        <span className={css.kvVal}>
          {ACCOUNT_STATUS[account.status] ?? account.status} · {account.last_login_at ? `最近登录 ${relativeTime(account.last_login_at)}` : '还没登录过'}
        </span>
      </div>
      {active && (
        <>
          <div className={css.pwForm}>
            <Input size="sm" aria-label="新密码" placeholder="新密码，留空随机生成" value={custom} maxLength={128} onChange={(e) => setCustom(e.target.value)} error={error ?? undefined} />
            <HoldButton size="sm" variant="danger" confirmAgainLabel="再点一次确认改密码" doneLabel="已改密码" onConfirm={save}>
              按住改密码
            </HoldButton>
          </div>
          <Meta size="sm">改密码后它在所有设备上退出登录，链接不受影响</Meta>
        </>
      )}
      <h3 className={css.blockTitle}>登录设备（{account.sessions.length}）</h3>
      {account.sessions.length === 0 ? (
        <Meta size="sm">暂无</Meta>
      ) : (
        <ul className={css.rows}>
          {account.sessions.map((s, i) => (
            <li key={`${s.created_at}-${i}`}>
              <span className={css.grow} title={s.user_agent}>
                {s.user_agent || '未知设备'}
              </span>
              <span title={formatDateTime(s.last_seen_at)}>{relativeTime(s.last_seen_at)}活跃</span>
            </li>
          ))}
        </ul>
      )}
      {active && account.sessions.length > 0 && (
        // 把客户踢下线、影响他人：长按确认（design-spec 第 9 节）。已在详情弹层里，不再叠一层确认框，后果写在按钮上方
        <>
          <Meta size="sm">客户在所有设备上都要重新登录，链接不受影响</Meta>
          <HoldButton
            size="sm"
            confirmAgainLabel="再点一次确认踢下线"
            doneLabel="已踢下线"
            onConfirm={async () => {
              try {
                await kick.mutateAsync(item.id)
                toast('已踢下线')
              } catch (e) {
                toast((e instanceof Error && e.message) || '没踢成，请稍后再试', 'danger')
                throw e
              }
            }}
          >
            按住全部踢下线
          </HoldButton>
        </>
      )}
    </section>
  )
}
