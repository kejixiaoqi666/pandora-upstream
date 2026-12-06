import { navigate, useHashLocation } from '../../../core/router'
import { Fold } from '../../kit'
import { PageHelpTip } from '../../PageHelp'
import { pageHelp } from '../../page-help'
import { useAdminMe } from '../../me'
import { useNodeTraffic, useOverview } from './api'
import { MySubButton } from './MySubButton'
import css from './Dash.module.css'
import { Kpis } from './Kpis'
import { greeting } from './model'
import { Section } from './parts'
import { Sales } from './Sales'
import { SetupHint } from './SetupHint'
import { SystemStatus } from './SystemStatus'
import { Tasks } from './Tasks'
import { TrafficRank } from './TrafficRank'
import { Trend } from './Trend'

// 仪表盘是无标签的落地页，不读登记表传入的 tab 与 rest（AdminScreenProps），所以不声明参数。
// 12-06 做减法：首屏只留「要处理 → 今天 → 趋势 → 系统状态」；「常用操作」与侧栏导航一一重复，删掉；
// 销售与续费、流量排行是分析用的，收进底部「更多数据」，点开才请求，开合记在地址上（?more=1）。
export default function Dash() {
  const overview = useOverview()
  const me = useAdminMe()
  const loc = useHashLocation()
  const more = loc.query.get('more') === '1'
  const g = greeting(new Date(), me.data)
  const help = pageHelp('dash', null)

  return (
    <div className={css.page}>
      <div className={css.hello}>
        <div>
          <div className={css.date}>{g.date}</div>
          <h1 className={css.helloTitle}>{g.hello}</h1>
        </div>
        <span className={css.spacer} />
        <MySubButton />
        {help && <PageHelpTip help={help} />}
      </div>
      <SetupHint />
      <Tasks />
      <Kpis overview={overview} />
      <Trend />
      <SystemStatus />
      <div className={css.more}>
        <Fold
          title="更多数据"
          hint="销售构成、到期前瞻、近 24 小时流量排行"
          open={more}
          onToggle={(open) => navigate(loc.path, { query: { more: open ? '1' : null }, replace: true })}
        >
          {more && <MoreData nodesOnline={overview.data?.nodes} />}
        </Fold>
      </div>
    </div>
  )
}

/** 「更多数据」里的分析卡：只在展开时挂载，折着不发请求 */
function MoreData({ nodesOnline }: { nodesOnline: { online: number; total: number } | undefined }) {
  const nodeTraffic = useNodeTraffic()
  return (
    <>
      <Sales />
      <Section id="dash-rank" title="流量排行">
        <TrafficRank nodes={nodeTraffic} nodesOnline={nodesOnline} />
      </Section>
    </>
  )
}
