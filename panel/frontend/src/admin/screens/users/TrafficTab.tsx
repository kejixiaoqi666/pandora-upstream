// 用户详情「流量」页签：一份订阅经节点的流量历史（近 31 天按日、近 72 小时按小时），只读。
// 数据是节点流量入账的每小时汇总；「已用」按配额口径（乘过节点倍率），明细里更早带入的用量没有记录。
import { useState } from 'react'
import { formatBytes } from '../../../core/format'
import { Empty, QueryView, Segmented, StatStrip, Table } from '../../../ui'
import { Callout, SectionTitle } from '../../kit'
import { useSubscriptionTraffic, type UserDetail } from './api'
import css from './Detail.module.css'
import { currentSubscription, subName, trafficQuota } from './model'
import { trafficRows, trafficTotals, TRAFFIC_VIEWS, type TrafficRow, type TrafficView } from './traffic'
import bar from './TrafficTab.module.css'

export function TrafficTab({ d }: { d: UserDetail }) {
  const subs = d.subscriptions
  const [subId, setSubId] = useState(() => currentSubscription(subs)?.id ?? '')
  if (subs.length === 0) {
    return (
      <section>
        <SectionTitle>流量</SectionTitle>
        <Empty bare title="还没有订阅" description="用户有了订阅，经节点的流量会按日和按小时记在这里。" />
      </section>
    )
  }
  const sub = subs.find((s) => s.id === subId) ?? subs[0]!
  return (
    <section>
      <SectionTitle hint="按日按北京时间切天 · 按小时显示本机时区 · 每小时汇总入账，最新一小时可能还没有数">流量</SectionTitle>
      {subs.length > 1 && (
        <div className={css.accessBar}>
          <Segmented size="sm" label="订阅" options={subs.map((s) => ({ value: s.id, label: subName(s) }))} value={sub.id} onChange={setSubId} />
        </div>
      )}
      <TrafficBody key={sub.id} subId={sub.id} used={trafficQuota(sub.quotas)?.consumed ?? null} />
    </section>
  )
}

function TrafficBody({ subId, used }: { subId: string; used: number | null }) {
  const [view, setView] = useState<TrafficView>('day')
  const q = useSubscriptionTraffic(subId)
  return (
    <>
      <div className={css.accessBar}>
        <Segmented size="sm" label="统计方式" options={TRAFFIC_VIEWS} value={view} onChange={setView} />
      </div>
      <QueryView
        query={q}
        rows={4}
        isEmpty={() => false}
        empty={null}
      >
        {(t) => {
          const rows = trafficRows(t, view)
          const total = trafficTotals(rows)
          const span = view === 'day' ? '近 31 天' : '近 72 小时'
          return (
            <>
              <StatStrip
                label="流量合计"
                items={[
                  { label: '本期已用（配额）', value: used === null ? '—' : formatBytes(used) },
                  { label: `${span}扣量`, value: formatBytes(total.billed) },
                  { label: `${span}下载`, value: formatBytes(total.download) },
                  { label: `${span}上传`, value: formatBytes(total.upload) },
                ]}
              />
              <Callout>「扣量」是乘过节点倍率、实际扣进配额的流量；上传、下载是节点上的实际字节。本期已用是配额口径，可能与下面的明细不一致：明细只含节点入账之后的记录，本期也不一定正好落在这个窗口里。</Callout>
              <Table<TrafficRow>
                boxed
                label="流量历史"
                rows={rows}
                rowKey={(r) => r.key}
                empty={<Empty bare title="这段时间没有经节点的流量" description="换另一种统计方式，或等用户用起来再看。" />}
                columns={[
                  { key: 'when', header: view === 'day' ? '日期' : '时间', width: '140px', render: (r) => <span className={css.mono}>{r.label}</span> },
                  { key: 'bar', header: '扣量占比', hideOnMobile: true, render: (r) => <div className={bar.bar}><span style={{ width: `${r.percent}%` }} /></div> },
                  { key: 'down', header: '下载', align: 'right', width: '110px', render: (r) => <span className={bar.num}>{formatBytes(r.download)}</span> },
                  { key: 'up', header: '上传', align: 'right', width: '110px', hideOnMobile: true, render: (r) => <span className={bar.num}>{formatBytes(r.upload)}</span> },
                  { key: 'billed', header: '扣量', align: 'right', width: '110px', render: (r) => <span className={bar.num}>{formatBytes(r.billed)}</span> },
                ]}
              />
            </>
          )
        }}
      </QueryView>
    </>
  )
}
