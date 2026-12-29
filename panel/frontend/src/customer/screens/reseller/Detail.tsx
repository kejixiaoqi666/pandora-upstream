import { useState, type ReactNode } from 'react'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { cn } from '@/lib/utils'
import { formatDate } from '../../../core/format'
import { EmptyValue, HoldButton, Input, Tag, Time, Truncate, useToast } from '../../../ui'
import { Btn, Sheet } from '../../kit'
import { useSiteTimeZone } from '../../queries'
import { LoadError } from '../common/Blocks'
import { copyText } from '../../../core/clipboard'
import { Fold } from './Fold'
import { useDetail, useRevokeAccountSessions, useSetAccountPassword } from './queries'
import { pausedTag, remainText, remainTone, STATE_TEXT, STATE_TONE, trafficText } from './logic'
import type { ResellerDetail, ResellerItem } from './schemas'
import { Meter, TONE_CLASS, type ItemOps } from './SubsList'

// 分销订阅详情弹窗（用户 12-04 要）。最上面是要发给客户的三样（链接、账号、密码），再是用得怎么样（看有没有滥用），
// 改密码、登录设备、更新记录平时收着；会改东西的动作在最下面，销毁单独靠右。

const ACCOUNT_STATUS: Record<string, string> = { active: '正常', suspended: '已停用', deleted: '已注销' }
/** 近 7 天来源多于这个数就提醒可能被分享（列表的「疑似分享」同口径） */
const SOURCES_WARN = 5

async function copy(toast: ReturnType<typeof useToast>, text: string, what: string) {
  if (await copyText(text)) toast(`${what}已复制`)
  else toast('复制失败，请手动选中复制', 'danger')
}

export function DetailSheet({ item, active, onClose, ops }: { item: ResellerItem | null; active: boolean; onClose: () => void; ops: ItemOps | null }) {
  const detail = useDetail(item?.id ?? null)
  return (
    <Sheet
      open={item !== null}
      onClose={onClose}
      title={item ? item.label || item.plan_name : ''}
      size={560}
      actions={
        ops && (ops.copy || ops.renew) ? (
          <>
            {ops.renew && (
              <Btn tone="soft" onClick={ops.renew}>
                续费
              </Btn>
            )}
            {ops.copy && (
              <Btn tone="hot" onClick={ops.copy}>
                复制全部
              </Btn>
            )}
          </>
        ) : undefined
      }
    >
      {item && (
        <div data-slot="reseller-detail" className="flex min-w-0 flex-col gap-5 text-foreground">
          <Head item={item} />
          {detail.isError ? (
            <LoadError error={detail.error} what="详情" onRetry={() => void detail.refetch()} />
          ) : detail.isPending ? (
            <BodySkeleton />
          ) : (
            <Body item={item} d={detail.data} active={active} />
          )}
          {ops && ops.rare.length > 0 && (
            <div className="flex flex-wrap items-center gap-x-5 text-label">
              {ops.rare.map((e) => (
                <button
                  key={e.key}
                  type="button"
                  className={cn('min-h-11 cursor-pointer font-semibold hover:underline', e.danger ? 'ml-auto text-destructive' : 'text-brand')}
                  onClick={e.onSelect}
                >
                  {e.label}
                </button>
              ))}
            </div>
          )}
        </div>
      )}
    </Sheet>
  )
}

/** 列表里已经有的：状态、还剩多久、流量。不等详情接口 */
function Head({ item }: { item: ResellerItem }) {
  const paused = pausedTag(item)
  const tz = useSiteTimeZone()
  return (
    <div className="flex flex-col gap-2 text-label">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="flex gap-1">
          <Tag tone={STATE_TONE[item.state]}>{STATE_TEXT[item.state]}</Tag>
          {paused && <Tag tone="warn">{paused}</Tag>}
        </span>
        {item.state !== 'ended' && <b className={cn('font-semibold', TONE_CLASS[remainTone(item)])}>{remainText(item)}</b>}
        {item.period_end && <span className="text-muted-foreground tabular-nums">{formatDate(item.period_end, tz)} 到期</span>}
      </div>
      <div className="flex justify-between gap-3 text-muted-foreground">
        <span className="min-w-0 wrap-anywhere">{item.plan_name}</span>
        <span className="flex-none tabular-nums">{trafficText(item)}</span>
      </div>
      <Meter item={item} />
    </div>
  )
}

/** 「名称 值 动作」一行；长链接截断，不把弹层撑宽 */
function Line({ name, value, mono = false, children }: { name: string; value: string; mono?: boolean; children?: ReactNode }) {
  return (
    <div className="flex min-h-12 items-center gap-3 px-4 text-label">
      <dt className="w-8 flex-none text-muted-foreground">{name}</dt>
      <dd className="min-w-0 flex-1">
        <Truncate text={value} mono={mono} />
      </dd>
      {children && <dd className="flex flex-none gap-3">{children}</dd>}
    </div>
  )
}

const BOX = 'divide-y divide-border rounded-2xl border border-border'

function Body({ item, d, active }: { item: ResellerItem; d: ResellerDetail; active: boolean }) {
  const toast = useToast()
  const tz = useSiteTimeZone()
  const [shown, setShown] = useState(false)
  const { usage: u, account } = d
  const pulls = u.days.reduce((n, x) => n + x.count, 0)
  return (
    <>
      <dl aria-label="发给客户的" className={BOX}>
        {item.link && (
          <Line name="链接" value={item.link} mono>
            {/* 浏览器打开的是客户看到的导入页，不算开始使用（只有 App 拉取才开始计时） */}
            <Btn tone="text" size="sm" href={item.link} target="_blank" rel="noopener noreferrer" aria-label="在浏览器打开，看客户看到的页面">
              打开
            </Btn>
            <Btn tone="text" size="sm" aria-label="复制链接" onClick={() => void copy(toast, item.link, '链接')}>
              复制
            </Btn>
          </Line>
        )}
        {account ? (
          <>
            <Line name="账号" value={account.email} mono>
              <Btn tone="text" size="sm" aria-label="复制账号" onClick={() => void copy(toast, account.email, '账号')}>
                复制
              </Btn>
            </Line>
            {account.password ? (
              <Line name="密码" value={shown ? account.password : '••••••••'} mono>
                <Btn tone="text" size="sm" aria-label={shown ? '隐藏密码' : '显示密码'} onClick={() => setShown(!shown)}>
                  {shown ? '隐藏' : '显示'}
                </Btn>
                <Btn tone="text" size="sm" aria-label="复制密码" onClick={() => void copy(toast, account.password!, '密码')}>
                  复制
                </Btn>
              </Line>
            ) : (
              <Line name="密码" value="客户已改密，看不到" />
            )}
          </>
        ) : (
          <Line name="账号" value="还没有，可在列表上方「生成账号」" />
        )}
      </dl>

      <dl className="grid grid-cols-2 gap-4 text-label sm:grid-cols-4">
        <Fact name="在线设备">
          {u.online ?? <EmptyValue />} / {u.limit ?? '不限'}
        </Fact>
        <Fact name="近 7 天来源" warn={d.sources_7d > SOURCES_WARN}>
          {d.sources_7d} 个
        </Fact>
        <Fact name="第一次用">{u.first_use ? formatDate(u.first_use, tz) : '还没用过'}</Fact>
        {/* 一周以前写到年份和分钟，四列时一格放不下，让它在日期和时刻之间折行 */}
        <Fact name="最近登录">{account?.last_login_at ? <Time at={account.last_login_at} className="[&_time]:whitespace-normal!" /> : '还没登录过'}</Fact>
      </dl>
      {d.sources_7d > SOURCES_WARN && <p className="rounded-xl bg-warn-soft px-4 py-2.5 text-label text-warn">来源偏多，可能被分享了，可以「重置链接」</p>}
      {account && account.status !== 'active' && <p className="rounded-xl bg-warn-soft px-4 py-2.5 text-label text-warn">客户账号{ACCOUNT_STATUS[account.status] ?? account.status}</p>}

      <div className={cn(BOX, '*:px-4')}>
        {account && active && <Password id={item.id} onChanged={() => setShown(true)} />}
        {account && <Sessions id={item.id} sessions={account.sessions} active={active} />}
        <Fold title="更新记录" hint={`近 30 天 ${u.days.length} 天，共 ${pulls} 次`}>
          {d.fetches.length === 0 ? (
            <p>暂无</p>
          ) : (
            <ul className="divide-y divide-border">
              {d.fetches.map((f, i) => (
                <li key={`${f.at}-${i}`} className="flex gap-3 py-2">
                  {/* 手机上时间折成日期、时刻两行，宽度让给 IP */}
                  <Time at={f.at} className="flex-none max-sm:w-22 max-sm:[&_time]:whitespace-normal!" />
                  <span className="min-w-0 flex-1">{f.ip ? <Truncate text={f.ip} mono /> : <EmptyValue />}</span>
                  <span className="min-w-0 truncate">{f.ua_family || '未知 App'}</span>
                  {!f.ok && <span className="flex-none text-destructive">失败</span>}
                </li>
              ))}
            </ul>
          )}
        </Fold>
        <Fold title="订阅 ID" hint={`#${item.id.slice(-8)}`}>
          <p className="flex items-start gap-3">
            <span className="min-w-0 flex-1 font-mono break-all">{item.id}</span>
            <Btn tone="text" size="sm" aria-label="复制订阅 ID" onClick={() => void copy(toast, item.id, '订阅 ID')}>
              复制
            </Btn>
          </p>
        </Fold>
      </div>
    </>
  )
}

function Fact({ name, warn = false, children }: { name: string; warn?: boolean; children: ReactNode }) {
  return (
    <div className="min-w-0">
      <dt className="text-muted-foreground">{name}</dt>
      <dd className={cn('mt-0.5 font-semibold tabular-nums', warn && 'text-warn')}>{children}</dd>
    </div>
  )
}

/** 改密码会让客户在所有设备上退出登录（踢人下线、影响他人）：长按确认（design-spec-customer 第 9 节） */
function Password({ id, onChanged }: { id: string; onChanged: () => void }) {
  const toast = useToast()
  const setPw = useSetAccountPassword()
  const [custom, setCustom] = useState('')
  const [error, setError] = useState<string | null>(null)

  async function save() {
    setError(null)
    const pw = custom.trim()
    try {
      const r = await setPw.mutateAsync({ id, password: pw })
      setCustom('')
      onChanged()
      void copy(toast, r.password, pw ? '新密码' : '随机新密码')
    } catch (e) {
      setError((e as { fields?: Record<string, string> }).fields?.password ?? ((e as Error).message || '没改成，请稍后再试'))
      throw e
    }
  }

  return (
    <Fold title="改密码">
      <p>客户会在所有设备上退出登录，链接不受影响。</p>
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start">
        <div className="min-w-0 flex-1">
          <Input size="sm" aria-label="新密码" placeholder="新密码，留空随机生成" value={custom} maxLength={128} onChange={(e) => setCustom(e.target.value)} error={error ?? undefined} />
        </div>
        <HoldButton size="sm" variant="danger" confirmAgainLabel="再点一次确认改密码" doneLabel="已改密码" onConfirm={save}>
          按住改密码
        </HoldButton>
      </div>
    </Fold>
  )
}

function Sessions({ id, sessions, active }: { id: string; sessions: NonNullable<ResellerDetail['account']>['sessions']; active: boolean }) {
  const toast = useToast()
  const kick = useRevokeAccountSessions()
  return (
    <Fold title="登录设备" hint={`${sessions.length} 台`}>
      {sessions.length === 0 ? (
        <p>暂无</p>
      ) : (
        <ul className="divide-y divide-border">
          {sessions.map((s, i) => (
            <li key={`${s.created_at}-${i}`} className="flex gap-3 py-2">
              <span className="min-w-0 flex-1">
                <Truncate text={s.user_agent || '未知设备'} />
              </span>
              <span className="flex-none">
                最近活跃 <Time at={s.last_seen_at} />
              </span>
            </li>
          ))}
        </ul>
      )}
      {active && sessions.length > 0 && (
        // 把客户踢下线、影响他人：长按确认（design-spec-customer 第 9 节）。已在详情弹层里，不再叠一层确认框，后果写在按钮上方
        <>
          <p>踢下线后客户要重新登录，链接不受影响。</p>
          <HoldButton
            size="sm"
            confirmAgainLabel="再点一次确认踢下线"
            doneLabel="已踢下线"
            onConfirm={async () => {
              try {
                await kick.mutateAsync(id)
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
    </Fold>
  )
}

function BodySkeleton() {
  return (
    <SkeletonOf label="详情加载中">
      <div className="flex flex-col gap-5">
        <dl className={BOX}>
          <Line name="链接" value="https://example.com/s/0000000000" />
          <Line name="账号" value="name-000001@example.com" />
          <Line name="密码" value="0000000000" />
        </dl>
        <dl className="grid grid-cols-2 gap-4 text-label sm:grid-cols-4">
          <Fact name="在线设备">1 / 3</Fact>
          <Fact name="近 7 天来源">2 个</Fact>
          <Fact name="第一次用">2026-01-01</Fact>
          <Fact name="最近登录">3 天前</Fact>
        </dl>
        <div className={cn(BOX, 'text-label *:flex *:min-h-11 *:items-center *:justify-between *:px-4')}>
          <p>改密码</p>
          <p>
            <span>登录设备</span>
            <span>2 台</span>
          </p>
          <p>
            <span>更新记录</span>
            <span>近 30 天 10 天</span>
          </p>
          <p>
            <span>订阅 ID</span>
            <span>#00000000</span>
          </p>
        </div>
      </div>
    </SkeletonOf>
  )
}
