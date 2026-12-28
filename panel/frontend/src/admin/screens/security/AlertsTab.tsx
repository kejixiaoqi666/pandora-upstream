import { formatCount, formatDateTime } from '../../../core/format'
import { navigate, useHashLocation } from '../../../core/router'
import { Button, Empty, FilterTabs, Pager, QueryView, Tag, Time, useToast } from '../../../ui'
import { AccountLink, EmptyArt, IpLink, PageActions } from '../../kit'
import { ALERT_SEVERITY_LABEL, ALERT_SEVERITY_TONE, alertMeta, alertStateFromQuery, alertTraceQuery, groupAlerts, type AlertGroup, type AlertState } from './alerts'
import { useAckAlertGroup, useAckAllAlerts, useAlerts } from './alerts-queries'
import { useFailure } from './queries'
import css from './security.module.css'

// 一页取满 100 条再折叠：同类告警持续触发时一分钟一条，20 条一页会被同一件事占满
const PAGE = 100

/** 告警中心：节点防御、订阅防御、访问记录、数据巡检四类告警，没配 Telegram 群组也记在这里；确认后不再算待处理 */
export function AlertsTab() {
  const location = useHashLocation()
  const state = alertStateFromQuery(location.query)
  const offset = Math.max(0, Number(location.query.get('o')) || 0)
  const alerts = useAlerts(state, PAGE, offset)
  const ackAll = useAckAllAlerts()
  const toast = useToast()
  const fail = useFailure()
  const go = (s: AlertState, o: number) => navigate('/security/todo/alerts', { replace: true, query: { state: s === 'all' ? 'all' : null, o: o || null } })
  const open = alerts.data?.open ?? 0

  return (
    <div className={css.stack}>
      <PageActions>
        <Button
          disabled={open === 0}
          busy={ackAll.isPending}
          onClick={() =>
            ackAll.mutate(undefined, {
              onSuccess: (r) => toast(r.acked > 0 ? `已确认 ${r.acked} 条告警` : '没有待确认的告警'),
              onError: (e) => fail(e),
            })
          }
        >
          全部确认
        </Button>
      </PageActions>

      <FilterTabs
        label="告警范围"
        value={state}
        onChange={(v) => go(v, 0)}
        items={[{ value: 'open', label: '待确认', count: alerts.data ? open : null }, { value: 'all', label: '全部' }] satisfies { value: AlertState; label: string; count?: number | null }[]}
      />

      <QueryView
        query={alerts}
        rows={5}
        isEmpty={(p) => p.alerts.length === 0}
        empty={
          state === 'open' ? (
            <Empty bare icon={<EmptyArt module="security" />} title="没有待确认的告警" description="节点防御、订阅防御、访问记录和数据巡检出了状况会记在这里，没配 Telegram 管理员群组也一样。" />
          ) : (
            <Empty bare icon={<EmptyArt module="security" />} title="还没有告警" description="告警保留 180 天。" />
          )
        }
      >
        {(page) => (
          <div className={css.alertList}>
            {groupAlerts(page.alerts).map((g) => (
              <AlertCard key={g.latest.id} g={g} />
            ))}
            <div className={css.alertFoot}>
              {page.total > PAGE ? <Pager inline total={page.total} limit={PAGE} offset={offset} onChange={(o) => go(state, o)} /> : <span>共 {formatCount(page.total)} 条（同类已折叠）</span>}
            </div>
          </div>
        )}
      </QueryView>
    </div>
  )
}

function AlertCard({ g }: { g: AlertGroup }) {
  const ack = useAckAlertGroup()
  const fail = useFailure()
  const a = g.latest
  const acked = g.openIds.length === 0
  const many = g.items.length > 1
  const trace = alertTraceQuery(a.trace)
  return (
    <article className={acked ? `${css.alert} ${css.alertAcked}` : css.alert} aria-label={a.title}>
      <div className={css.alertHead}>
        <Tag tone={ALERT_SEVERITY_TONE[a.severity]}>{ALERT_SEVERITY_LABEL[a.severity]}</Tag>
        <strong className={css.alertTitle}>{a.title}</strong>
        <span className={css.alertTime} title={`第一次 ${formatDateTime(g.firstAt)}`}>
          {formatDateTime(a.last_at)}
        </span>
        {acked ? (
          <span className={css.alertDone}>已确认{a.acked_at && <> <Time at={a.acked_at} variant="absolute" /></>}</span>
        ) : (
          <Button size="sm" busy={ack.isPending} onClick={() => ack.mutate(g.openIds, { onError: (e) => fail(e) })}>
            {g.openIds.length > 1 ? `确认这 ${g.openIds.length} 条` : '确认'}
          </Button>
        )}
      </div>
      <div className={css.alertMeta}>
        {alertMeta(a)}
        {many ? ` · 本页同类 ${g.items.length} 条，最早 ${formatDateTime(g.firstAt)}` : ''}
      </div>
      {a.detail && <p className={css.alertBody}>{a.detail}</p>}
      {a.advice && <p className={css.alertAdvice}>建议：{a.advice}</p>}
      {trace && (
        <p className={css.alertAdvice}>
          {'account' in trace ? <AccountLink id={trace.account}>溯源这个账号 →</AccountLink> : <IpLink ip={trace.ip}>溯源这个 IP →</IpLink>}
        </p>
      )}
    </article>
  )
}
