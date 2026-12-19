import type { ReactNode } from 'react'
import { agoText, formatCount, formatDateTime, relativeTime } from '../../../core/format'
import { navigate } from '../../../core/router'
import { Button, Drawer, Tag } from '../../../ui'
import { NETWORK_KIND_LABEL } from '../../network-kind'
import { kindTone } from '../defense/sources'
import { scenarioLabel } from '../defense/overview'
import { isPermanentUntil } from '../defense/rules'
import { CAT_LABEL, formatSpan, ORIGIN_LABEL, OWNER_FROM_LABEL, sparkHeights, STATUS_LABEL, statusTone, traceQuery } from './logic'
import type { IPSource } from './schemas'
import css from './ipintel.module.css'

/** 档案行点开的右侧抽屉：这个来源为什么被封、封了多久、做了什么、近 30 天的走势；溯源画像从这里再进 */
export function SourceDrawer({ source, onClose }: { source: IPSource | null; onClose: () => void }) {
  const s = source
  return (
    <Drawer
      open={s !== null}
      onClose={onClose}
      width={520}
      title={s ? <span className={css.ip}>{s.prefix}</span> : ''}
      subtitle={s && <Tag tone={statusTone(s.status)}>{STATUS_LABEL[s.status]}</Tag>}
      actions={
        s && (
          <Button variant="primary" onClick={() => navigate('/security/todo/trace', { query: traceQuery(s.prefix) })}>
            打开溯源画像
          </Button>
        )
      }
    >
      {s && <Body s={s} />}
    </Drawer>
  )
}

function Body({ s }: { s: IPSource }) {
  const owner = s.owner || (s.net.asn ? `AS${s.net.asn}${s.net.as_name ? ` ${s.net.as_name}` : ''}` : '归属未知')
  return (
    <div className={css.drawerBody}>
      <Section title="来源">
        <Row k="网络类型">
          <Tag tone={kindTone(s.net.kind)}>{NETWORK_KIND_LABEL[s.net.kind]}</Tag>
        </Row>
        <Row k="归属单位">
          {owner}
          {s.owner_from && <span className={css.from}>{OWNER_FROM_LABEL[s.owner_from]}</span>}
        </Row>
        {s.net.asn > 0 && <Row k="AS">{`AS${s.net.asn}${s.net.as_name ? ` ${s.net.as_name}` : ''}`}</Row>}
      </Section>
      <Section title="为什么被封">
        <Row k="原因">{CAT_LABEL[s.category] ?? s.category}</Row>
        <Row k="谁封的">{ORIGIN_LABEL[s.origin] ?? '—'}</Row>
        <Row k="被封次数">{`${s.bans} 次${s.max_strikes >= 2 ? `，累犯 ${s.max_strikes}` : ''}`}</Row>
      </Section>
      <Section title="封了多久">
        <Row k="设定合计">{formatSpan(s.set_seconds)}</Row>
        <Row k="实际累计">{formatSpan(s.eff_seconds)}</Row>
        <Row k="首次被封">{formatDateTime(s.first_ban)}</Row>
        <Row k="最近被封">{`${formatDateTime(s.last_ban)}（${agoText(relativeTime(s.last_ban))}）`}</Row>
        {s.status === 'live' && s.live_until && <Row k="解封时间">{isPermanentUntil(s.live_until) ? '永久，要手动撤销' : formatDateTime(s.live_until)}</Row>}
      </Section>
      <Section title="做了什么">
        <Row k="最近出现">{s.last_seen ? `${formatDateTime(s.last_seen)}（${agoText(relativeTime(s.last_seen))}）` : '近 30 天没有记录'}</Row>
        <Row k="涉及服务器">{`${s.servers} 台`}</Row>
        <Row k="事件合计">{formatCount(s.events)}</Row>
        {s.actions.length > 0 && (
          <div className={css.acts}>
            {s.actions.map((a) => (
              <Tag key={a.scenario} tone="neutral">{`${scenarioLabel(a.scenario)} ${formatCount(a.events)}`}</Tag>
            ))}
          </div>
        )}
      </Section>
      <Section title="近 30 天每天事件数">
        <DailyBars daily={s.daily} />
      </Section>
    </div>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className={css.section}>
      <h3 className={css.sectionTitle}>{title}</h3>
      {children}
    </section>
  )
}

function Row({ k, children }: { k: string; children: ReactNode }) {
  return (
    <div className={css.kv}>
      <span className={css.k}>{k}</span>
      <span className={css.v}>{children}</span>
    </div>
  )
}

function DailyBars({ daily }: { daily: readonly number[] }) {
  if (daily.every((n) => n === 0)) return <span className={css.sparkNone}>近 30 天没有记录</span>
  const hs = sparkHeights(daily)
  const w = 100 / daily.length
  return (
    <>
      <svg className={css.dailyBars} viewBox="0 0 100 40" preserveAspectRatio="none" role="img" aria-label={`近 30 天共 ${daily.reduce((a, b) => a + b, 0)} 次`}>
        {hs.map((h, i) => (
          <rect key={i} className={css.sparkBar} x={i * w} y={40 - Math.max(h > 0 ? 1.5 : 0, h * 40)} width={Math.max(0.5, w - 0.6)} height={Math.max(h > 0 ? 1.5 : 0, h * 40)}>
            <title>{`第 ${i + 1} 天 ${daily[i]} 次`}</title>
          </rect>
        ))}
      </svg>
      <div className={css.axis}>
        <span>30 天前</span>
        <span>今天</span>
      </div>
    </>
  )
}
