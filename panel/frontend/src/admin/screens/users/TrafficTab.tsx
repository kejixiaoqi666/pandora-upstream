// 用户详情「流量」页签：一份订阅经节点的流量历史（近 31 天按日、近 72 小时按小时），只读。
// 数据是节点流量入账的每小时汇总；「已用」按配额口径（乘过节点倍率），明细里更早带入的用量没有记录。
import { useState, type ReactNode } from 'react'
import { Bytes, Empty, QueryView, Segmented, StatStrip, Table } from '../../../ui'
import { HelpTip } from '../../../components/ui/help-tip'
import { useSubscriptionTraffic, type UserDetail } from './queries'
import css from './Detail.module.css'
import { currentSubscription, subName, trafficQuota } from './logic'
import { trafficRows, trafficTotals, TRAFFIC_VIEWS, type TrafficRow, type TrafficView } from './traffic'
import bar from './TrafficTab.module.css'

export function TrafficTab({ d }: { d: UserDetail }) {
  const subs = d.subscriptions
  const [subId, setSubId] = useState(() => currentSubscription(subs)?.id ?? '')
  if (subs.length === 0) {
    return (
      <section>
        <Empty bare title="还没有订阅" description="用户有了订阅，经节点的流量会按日和按小时记在这里。" />
      </section>
    )
  }
  const sub = subs.find((s) => s.id === subId) ?? subs[0]!
  return (
    <section>
      <TrafficBody
        key={sub.id}
        subId={sub.id}
        used={trafficQuota(sub.quotas)?.consumed ?? null}
        picker={subs.length > 1 && <Segmented size="sm" label="订阅" options={subs.map((s) => ({ value: s.id, label: subName(s) }))} value={sub.id} onChange={setSubId} />}
      />
    </section>
  )
}

function TrafficBody({ subId, used, picker }: { subId: string; used: number | null; picker: ReactNode }) {
  const [view, setView] = useState<TrafficView>('day')
  const q = useSubscriptionTraffic(subId)
  return (
    <>
      <div className={css.accessBar}>
        {picker}
        <Segmented size="sm" label="统计方式" options={TRAFFIC_VIEWS} value={view} onChange={setView} />
        <HelpTip title="流量怎么算">
          <p>扣量是乘过节点倍率、实际扣进配额的流量；上传、下载是节点上的实际字节。</p>
          <p>本期已用按配额算，明细只含节点入账之后的记录，两边可能对不上。</p>
          <p>按日按北京时间切天，按小时用你本机的时区；每小时入账一次，最新一小时可能还没有数。</p>
        </HelpTip>
      </div>
      <QueryView
        query={q}
        rows={6}
        shape="table"
        isEmpty={() => false}
        empty={null}
      >
        {(t) => {
          const rows = trafficRows(t, view)
          const total = trafficTotals(rows)
          const span = view === 'day' ? '近 31 天' : '近 72 小时'
          return (
            <div className={css.blocks}>
              <StatStrip
                label="流量合计"
                items={[
                  { label: '本期已用（配额）', value: <Bytes value={used} /> },
                  { label: `${span}扣量`, value: <Bytes value={total.billed} /> },
                  { label: `${span}下载`, value: <Bytes value={total.download} /> },
                  { label: `${span}上传`, value: <Bytes value={total.upload} /> },
                ]}
              />
              <Table<TrafficRow>
                boxed
                label="流量历史"
                rows={rows}
                rowKey={(r) => r.key}
                empty={<Empty bare title="这段时间没有经节点的流量" description="换另一种统计方式，或等用户用起来再看。" />}
                columns={[
                  { key: 'when', header: view === 'day' ? '日期' : '时间', width: '140px', render: (r) => <span className="num">{r.label}</span> },
                  { key: 'bar', header: '扣量占比', hideOnMobile: true, render: (r) => <div className={bar.bar}><span style={{ width: `${r.percent}%` }} /></div> },
                  { key: 'down', header: '下载', align: 'right', width: '110px', render: (r) => <Bytes value={r.download} /> },
                  { key: 'up', header: '上传', align: 'right', width: '110px', hideOnMobile: true, render: (r) => <Bytes value={r.upload} /> },
                  { key: 'billed', header: '扣量', align: 'right', width: '110px', render: (r) => <Bytes value={r.billed} /> },
                ]}
              />
            </div>
          )
        }}
      </QueryView>
    </>
  )
}
