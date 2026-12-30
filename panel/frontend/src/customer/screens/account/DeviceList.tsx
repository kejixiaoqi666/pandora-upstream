import { useId, useRef, useState, type ReactNode } from 'react'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { cn } from '@/lib/utils'
import { isApiError } from '../../../core/api-error'
import { AnimatePresence, HoldButton, QueryView, Reveal, useExitAnimation, useToast } from '../../../ui'
import { Btn, Icon, Row, Rows, SectionTitle, Sheet } from '../../kit'
import acct from './Account.module.css'
import css from './DeviceList.module.css'
import { useRevokeOtherSessions, useRevokeSession, useSessions, type Session } from './queries'
import { deviceKind, deviceName, groupDevices, lastSeenLabel, loginAtLabel } from './logic'
import { failureText } from '../../../core/error-ref'

/** 一组同名设备展开后先列几条，其余再点：11-09 真站一个账号 60 多条会话，多数是「未知设备」 */
const KIDS_SHOWN = 5

/**
 * 登录的设备：这台置顶；其他设备按设备名合并成一行（同名多条时折叠，点开看每次登录），
 * 「下线其他设备」放在分区标题右侧，「在新设备上登录」是最后一行。下线一台、下线其他都是把人踢下线，确认键长按（design-spec-customer 第 9 节）
 */
export function DeviceList({ onQuickLogin }: { onQuickLogin: () => void }) {
  const sessions = useSessions()
  const [target, setTarget] = useState<Session | null>(null)
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [othersOpen, setOthersOpen] = useState(false)
  const hasOthers = (sessions.data ?? []).some((s) => !s.current)

  function askRevoke(s: Session) {
    setTarget(s)
    setConfirmOpen(true)
  }

  return (
    <>
      <SectionTitle
        aside={
          // 没有其他设备时藏着但占位：设备列表回来时标题行不变高
          <button type="button" className={cn(css.kickAll, !hasOthers && 'invisible')} onClick={() => setOthersOpen(true)}>
            下线其他设备
          </button>
        }
      >
        登录的设备
      </SectionTitle>

      {sessions.isPending ? (
        // 有几台设备事先不知道，占位行数怎么取都会和真行数对不上：最后一行「在新设备上登录」也画进占位，
        // 列表回来时整块换成真的，不是把一行已经画好的往下推。下面的「通知」等分区由 index.tsx 等设备列表到了再画，
        // 两样合起来，内容到了下面不挪（12-30 实测：占位 3 行、演示账号 4 台，下面整体下移 63px）
        <Rows>
          <SkeletonOf label="设备加载中">
            {['这台设备的名字', '另一台设备', '第三台设备'].map((name) => (
              <div key={name} className={css.devItem}>
                <Row icon="desk" title={name} sub="刚刚活跃" />
              </div>
            ))}
            <div className="border-t border-border">
              <Row icon="link" title="在新设备上登录" sub="扫码，不用输密码" />
            </div>
          </SkeletonOf>
        </Rows>
      ) : (
        <Rows>
          <QueryView query={sessions} isEmpty={() => false} empty={null}>
            {(list) => {
              const current = list.find((s) => s.current)
              const groups = groupDevices(list.filter((s) => !s.current))
              return (
                <>
                  {current && (
                    <div className={css.devItem}>
                      {/* 当前设备只写「这台设备」（不用标签框，它的登录时间也用不上） */}
                      <Row icon={deviceKind(current.user_agent) === 'phone' ? 'phone' : 'desk'} title={deviceName(current.user_agent)} sub="这台设备" />
                    </div>
                  )}
                  {/* 下线的那台不是凭空消失：先淡出、收起高度，下面的行跟着补上来（看得出少了哪一台） */}
                  <AnimatePresence initial={false}>
                    {groups.map((g) => (
                      <DevItem key={g.name}>
                        {g.sessions.length === 1 ? (
                          <Row
                            icon={g.kind}
                            title={g.name}
                            sub={lastSeenLabel(g.sessions[0]!.last_seen_at)}
                            value={<span className={css.kick}>下线</span>}
                            chevron={false}
                            className={css.devRow}
                            onClick={() => askRevoke(g.sessions[0]!)}
                          />
                        ) : (
                          <DeviceGroup name={g.name} kind={g.kind} sessions={g.sessions} onRevoke={askRevoke} />
                        )}
                      </DevItem>
                    ))}
                  </AnimatePresence>
                </>
              )
            }}
          </QueryView>
          {/* 分隔线自己画：上面是读取失败的提示时不挨着 .devItem，靠相邻选择器会少这 1px */}
          <div className="border-t border-border">
            <Row icon="link" title="在新设备上登录" sub="扫码，不用输密码" onClick={onQuickLogin} />
          </div>
        </Rows>
      )}

      <RevokeConfirmSheet open={confirmOpen} session={target} onClose={() => setConfirmOpen(false)} />
      <RevokeOthersSheet open={othersOpen} onClose={() => setOthersOpen(false)} />
    </>
  )
}

/** 设备列表的一行：被移除时先播退出（--motion-dur-exit），再卸载 */
function DevItem({ children }: { children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  useExitAnimation(ref)
  return (
    <div ref={ref} className={css.devItem}>
      {children}
    </div>
  )
}

/** 同名的多条登录：折叠成一行（名字、次数、最近活跃），展开后每条一行可单独下线 */
function DeviceGroup({ name, kind, sessions, onRevoke }: { name: string; kind: 'phone' | 'desk'; sessions: Session[]; onRevoke: (s: Session) => void }) {
  const [open, setOpen] = useState(false)
  const [all, setAll] = useState(false)
  const kidsId = useId()
  const rest = sessions.slice(KIDS_SHOWN)
  const row = (s: Session) => (
    <Row
      key={s.id}
      title={lastSeenLabel(s.last_seen_at)}
      sub={`登录于 ${loginAtLabel(s.created_at)}`}
      value={<span className={css.kick}>下线</span>}
      chevron={false}
      className={css.devRow}
      onClick={() => onRevoke(s)}
    />
  )
  return (
    <>
      <button type="button" className={css.devGroup} aria-expanded={open} aria-controls={kidsId} onClick={() => setOpen((v) => !v)}>
        <span className={css.devBox}>
          <Icon name={kind} />
        </span>
        <span className={css.devText}>
          {name}
          <small>
            {sessions.length} 次登录 · {lastSeenLabel(sessions[0]!.last_seen_at)}
          </small>
        </span>
        <Icon name="chev" size={18} className={css.devChev} />
      </button>
      <div id={kidsId}>
        <Reveal open={open} className={css.devKids}>
          {sessions.slice(0, KIDS_SHOWN).map(row)}
          {/* 展开后不给「收起」：点它会把整页往上拽；要收起点设备名那一行 */}
          <Reveal open={all} className="border-t border-border">
            {rest.map(row)}
          </Reveal>
          <Reveal open={!all && rest.length > 0}>
            <button type="button" className={css.moreDevices} onClick={() => setAll(true)}>
              再看 {rest.length} 条
            </button>
          </Reveal>
        </Reveal>
      </div>
    </>
  )
}

function RevokeConfirmSheet({ open, session, onClose }: { open: boolean; session: Session | null; onClose: () => void }) {
  const toast = useToast()
  const revoke = useRevokeSession()

  const name = session ? deviceName(session.user_agent) : ''
  const icon = session && deviceKind(session.user_agent) === 'phone' ? 'phone' : 'desk'
  const sub = session ? `${lastSeenLabel(session.last_seen_at)} · 登录于 ${loginAtLabel(session.created_at)}` : ''

  // 长按按满才执行：成功或失败都关掉弹层、用提示条说结果
  async function go() {
    if (!session) return
    try {
      await revoke.mutateAsync(session.id)
      toast(`已将 ${name} 下线`)
    } catch (e) {
      if (isApiError(e, 'not_found')) {
        toast('这个会话已经下线')
      } else {
        toast(failureText(e, '操作失败，请稍后重试'), 'danger')
      }
    }
    onClose()
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="让这台设备下线？"
      dismissible={!revoke.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose} disabled={revoke.isPending}>
            取消
          </Btn>
          <HoldButton onConfirm={go} confirmAgainLabel="再点一次确认下线" doneLabel="已下线">
            按住下线
          </HoldButton>
        </>
      }
    >
      <div className={css.devId}>
        <span className={css.devIcon}>
          <Icon name={icon} />
        </span>
        <span className={css.devMeta}>
          <b>{name}</b>
          <small>{sub}</small>
        </span>
      </div>

      {/* 下线就是要重新登录，标题已经说了；这里只说不受影响的那件事 */}
      <p className={css.devKeep}>已添加到 App 里的套餐照常能用</p>
    </Sheet>
  )
}

/** 下线其他所有设备：这台以外的登录全部失效，确认键长按 */
function RevokeOthersSheet({ open, onClose }: { open: boolean; onClose: () => void }) {
  const toast = useToast()
  const revokeOthers = useRevokeOtherSessions()

  async function go() {
    try {
      const r = await revokeOthers.mutateAsync()
      toast(r.revoked > 0 ? `其他 ${r.revoked} 台设备已下线` : '没有别的设备登录着')
    } catch (e) {
      toast(failureText(e, '操作失败，请稍后重试'), 'danger')
    }
    onClose()
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="让其他设备都下线？"
      dismissible={!revokeOthers.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose} disabled={revokeOthers.isPending}>
            取消
          </Btn>
          <HoldButton onConfirm={go} confirmAgainLabel="再点一次确认下线其他设备" doneLabel="已下线">
            按住下线其他设备
          </HoldButton>
        </>
      }
    >
      <p className={acct.sheetLead}>其他设备都要重新登录，这台不受影响。</p>
      <p className={css.devKeep}>已添加到 App 里的套餐照常能用</p>
    </Sheet>
  )
}
