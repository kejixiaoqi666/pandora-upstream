import { useState, type ReactNode } from 'react'
import { formatDateTime, relativeTime } from '../../../core/format'
import { Input, Skeleton, Tag, useToast } from '../../../ui'
import { Btn, Meta, Sheet } from '../../kit'
import { LoadError } from '../common/Blocks'
import { copyText } from '../common/clients'
import { formatDate } from '../common/traffic'
import { useDetail, useRevokeAccountSessions, useSetAccountPassword } from './api'
import { remainText, STATE_TEXT, STATE_TONE, trafficText } from './model'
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
        {d.sources_7d > 5 && <Meta size="sm">近 7 天从 {d.sources_7d} 个不同的网络更新过订阅，可能被分享了；可以「重置链接」让旧链接失效。</Meta>}
      </section>

      <Account item={item} account={d.account} active={active} />

      <section className={css.block} aria-label="最近拉取">
        <h3 className={css.blockTitle}>最近更新订阅（最多 30 次）</h3>
        {d.fetches.length === 0 ? (
          <Meta size="sm">还没有更新记录。</Meta>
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
        <Meta size="sm">这份还没有客户账号，回列表上方点「生成账号」。</Meta>
      </section>
    )
  }

  function save(pw: string) {
    setError(null)
    setPw.mutate(
      { id: item.id, password: pw },
      {
        onSuccess: (r) => {
          setCustom('')
          setShown(true)
          void copy(toast, r.password, pw ? '新密码' : '随机新密码')
        },
        onError: (e) => setError((e as { fields?: Record<string, string> }).fields?.password ?? (e.message || '没改成，请稍后再试')),
      },
    )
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
          <span className={css.kvVal}>客户已自己改过密码，你这里看不到；需要的话在下面重设</span>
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
            <Input size="sm" aria-label="新密码" placeholder="新密码（至少 8 位）" value={custom} maxLength={128} onChange={(e) => setCustom(e.target.value)} error={error ?? undefined} />
            <Btn size="sm" tone="soft" busy={setPw.isPending && custom !== ''} disabled={custom.trim() === ''} onClick={() => save(custom.trim())}>
              设为新密码
            </Btn>
            <Btn size="sm" tone="soft" busy={setPw.isPending && custom === ''} onClick={() => save('')}>
              随机生成
            </Btn>
          </div>
          <Meta size="sm">改密码会让这个账号在所有设备上退出登录；订阅链接不受影响。</Meta>
        </>
      )}
      <h3 className={css.blockTitle}>登录设备（{account.sessions.length}）</h3>
      {account.sessions.length === 0 ? (
        <Meta size="sm">现在没有登录中的设备。</Meta>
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
        <Btn
          size="sm"
          tone="soft"
          busy={kick.isPending}
          onClick={() =>
            kick.mutate(item.id, {
              onSuccess: () => toast('已踢下线'),
              onError: (e) => toast(e.message || '没踢成，请稍后再试', 'danger'),
            })
          }
        >
          全部踢下线
        </Btn>
      )}
    </section>
  )
}
