import { useState } from 'react'
import { formatDateTime } from '../../../core/format'
import { href } from '../../../core/router'
import { Button, Drawer, QueryView, Tag, useToast } from '../../../ui'
import { PageActions } from '../../kit'
import { guardBadges } from '../guard/behavior-logic'
import { useGuardAttention } from '../guard/behavior-queries'
import { ALERT_SEVERITY_LABEL, ALERT_SEVERITY_TONE, alertMeta } from './alerts'
import { useAckAlert, useAckAllAlerts, useAlertCount, useAlerts } from './alerts-queries'
import { useFailure } from './queries'
import css from './security.module.css'

const PREVIEW = 5

/**
 * 安全页的「工作台」：页头一个按钮（带待办总数），点开右侧抽屉一屏看完要人处理的事——
 * 待确认告警（最近 5 条，可就地确认）与待复核账号、案件、24 小时内的挑战数，每项点进去处理。
 * 抽屉打开才取告警列表；数字和侧栏徽标是同一条查询。
 */
export function Workbench() {
  const [open, setOpen] = useState(false)
  // 与侧栏「安全」徽标同一个数（guardBadges：建议封禁 + 处理中案件 + 待确认告警）；关注中的账号不计入，抽屉里单独列着
  const todo = guardBadges(useGuardAttention().data, useAlertCount()).nav?.count ?? 0
  return (
    <>
      <PageActions>
        <Button onClick={() => setOpen(true)}>{todo > 0 ? `工作台 ${todo}` : '工作台'}</Button>
      </PageActions>
      <Drawer open={open} onClose={() => setOpen(false)} title="工作台" subtitle="要人处理的事都在这里" width={520}>
        {open && <WorkbenchBody onLeave={() => setOpen(false)} />}
      </Drawer>
    </>
  )
}

function WorkbenchBody({ onLeave }: { onLeave: () => void }) {
  const alerts = useAlerts('open', PREVIEW, 0)
  const att = useGuardAttention().data
  const ack = useAckAlert()
  const ackAll = useAckAllAlerts()
  const toast = useToast()
  const fail = useFailure()
  const rows: Array<{ label: string; n: number; to: string }> = att
    ? [
        { label: '建议封禁的账号', n: att.would_ban, to: '/security/todo/behavior' },
        { label: '关注中的账号（不计入待办数）', n: att.watch, to: '/security/todo/behavior' },
        { label: '处理中的案件', n: att.open_cases, to: '/security/todo/cases' },
        { label: '24 小时内要求验证', n: att.challenged_24h, to: '/security/protect/sub' },
        { label: '24 小时内本应拦截（只记录模式）', n: att.would_block_24h, to: '/security/protect/sub' },
      ]
    : []

  return (
    <div className={css.stack}>
      <section className={css.wbSection} aria-label="待确认告警">
        <div className={css.wbHead}>
          <strong>待确认告警</strong>
          {(alerts.data?.open ?? 0) > 0 && (
            <Button
              size="sm"
              busy={ackAll.isPending}
              onClick={() => ackAll.mutate(undefined, { onSuccess: (r) => toast(`已确认 ${r.acked} 条告警`), onError: (e) => fail(e) })}
            >
              全部确认
            </Button>
          )}
        </div>
        <QueryView query={alerts} rows={2} isEmpty={(p) => p.alerts.length === 0} empty={<p className={css.note}>没有待确认的告警。</p>}>
          {(page) => (
            <>
              <ul className={css.wbList}>
                {page.alerts.map((a) => (
                  <li key={a.id} className={css.wbAlert}>
                    <div className={css.alertHead}>
                      <Tag tone={ALERT_SEVERITY_TONE[a.severity]}>{ALERT_SEVERITY_LABEL[a.severity]}</Tag>
                      <span className={css.alertTitle}>{a.title}</span>
                      <Button size="sm" busy={ack.isPending && ack.variables === a.id} onClick={() => ack.mutate(a.id, { onError: (e) => fail(e) })}>
                        确认
                      </Button>
                    </div>
                    <div className={css.alertMeta}>
                      {alertMeta(a)} · {formatDateTime(a.last_at)}
                    </div>
                  </li>
                ))}
              </ul>
              {page.open > page.alerts.length && (
                <a className={css.wbMore} href={href('/security/logs/alerts')} onClick={onLeave}>
                  还有 {page.open - page.alerts.length} 条，看全部告警 →
                </a>
              )}
            </>
          )}
        </QueryView>
      </section>

      <section className={css.wbSection} aria-label="待处理">
        <div className={css.wbHead}>
          <strong>待处理</strong>
        </div>
        <ul className={css.wbList}>
          {rows.map((r) => (
            <li key={r.label}>
              <a className={css.wbRow} href={href(r.to)} onClick={onLeave}>
                <span>{r.label}</span>
                <span className={r.n > 0 ? css.wbNum : css.wbZero}>{r.n}</span>
              </a>
            </li>
          ))}
        </ul>
      </section>
    </div>
  )
}
