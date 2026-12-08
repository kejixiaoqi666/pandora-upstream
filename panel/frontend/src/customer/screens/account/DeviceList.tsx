import { useRef, useState, type ReactNode } from 'react'
import { isApiError } from '../../../core/api-error'
import { AnimatePresence, HoldButton, QueryView, useExitAnimation, useToast } from '../../../ui'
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
 * 「下线其他设备」放在分区标题右侧。下线一台、下线其他都是把人踢下线，确认键长按（design-spec-customer 第 9 节）
 */
export function DeviceList() {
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
          hasOthers && (
            <button type="button" className={css.kickAll} onClick={() => setOthersOpen(true)}>
              下线其他设备
            </button>
          )
        }
      >
        登录的设备
      </SectionTitle>

      <QueryView query={sessions} rows={3} isEmpty={() => false} empty={null}>
        {(list) => {
          const current = list.find((s) => s.current)
          const groups = groupDevices(list.filter((s) => !s.current))
          return (
            <Rows>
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
            </Rows>
          )
        }}
      </QueryView>

      <RevokeConfirmSheet
        open={confirmOpen}
        session={target}
        onClose={() => setConfirmOpen(false)}
      />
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
function DeviceGroup({
  name,
  kind,
  sessions,
  onRevoke,
}: {
  name: string
  kind: 'phone' | 'desk'
  sessions: Session[]
  onRevoke: (s: Session) => void
}) {
  const [all, setAll] = useState(false)
  const hidden = sessions.length - KIDS_SHOWN
  const shown = all || hidden <= 0 ? sessions : sessions.slice(0, KIDS_SHOWN)
  return (
    <details className={css.devGroup}>
      <summary>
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
      </summary>
      <div className={css.devKids}>
        {shown.map((s) => (
          <Row
            key={s.id}
            title={lastSeenLabel(s.last_seen_at)}
            sub={`登录于 ${loginAtLabel(s.created_at)}`}
            value={<span className={css.kick}>下线</span>}
            chevron={false}
            className={css.devRow}
            onClick={() => onRevoke(s)}
          />
        ))}
        {hidden > 0 && (
          <button type="button" className={css.moreDevices} aria-expanded={all} onClick={() => setAll(!all)}>
            {all ? '收起' : `再看 ${hidden} 条`}
          </button>
        )}
      </div>
    </details>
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
