import { useApi } from '../../../shell/runtime'
import { Card, Input, QueryView } from '../../../ui'
import { SettingRow, useAutoSave } from '../../kit'
import {
  extrasAutoBuild,
  extrasFormFrom,
  subscriptionExtrasSchema,
  type ExtrasForm,
  type SubscriptionExtras,
} from './subscription'
import { useFailure, useInvalidateSubscription, useSubscriptionExtras } from './subscriptionQueries'
import { CoverHosts } from './CoverHosts'
import { DohKeys } from './DohKeys'
import { HostRewrites } from './HostRewrites'
import { ImportStats } from './ImportStats'
import { RuleGroups } from './RuleGroups'
import { SubscriptionDomains } from './SubscriptionDomains'
import { SubscriptionTemplates } from './SubscriptionTemplates'
import css from './subscription.module.css'

// 四个页签（modules.ts）：下发设置 = 订阅内容长什么样；模板与域名 = 给谁什么格式、链接用哪个域名；
// 节点地址 = 伪装域名、替换映射、DoH 密钥（都管订阅里节点地址写什么）；导入页 = 浏览器打开订阅链接时的统计
export function SubscriptionTab({ tab }: { tab: string | null }) {
  switch (tab) {
    case 'templates':
      return (
        <div className={css.stack}>
          <SubscriptionTemplates />
          <SubscriptionDomains />
        </div>
      )
    case 'cover':
      return (
        <div className={css.stack}>
          <CoverHosts />
          <RewritesSection />
          <DohKeys />
        </div>
      )
    case 'import':
      return <ImportStats />
    default:
      return (
        <div className={css.stack}>
          <ExtrasSection />
          <RuleGroups />
        </div>
      )
  }
}

function ExtrasSection() {
  const settings = useSubscriptionExtras()
  return (
    <QueryView query={settings} rows={4} empty={null}>
      {(saved) => <ExtrasFormView saved={saved} />}
    </QueryView>
  )
}

function RewritesSection() {
  const settings = useSubscriptionExtras()
  return (
    <QueryView query={settings} rows={3} empty={null}>
      {(saved) => <HostRewrites list={saved.host_rewrites} />}
    </QueryView>
  )
}

function ExtrasFormView({ saved }: { saved: SubscriptionExtras }) {
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateSubscription()
  const base = extrasFormFrom(saved)
  const auto = useAutoSave({
    saved: () => base,
    build: (f: ExtrasForm) => extrasAutoBuild(f, saved),
    send: async (body: Partial<SubscriptionExtras>) => {
      await api.post('v1/settings/subscription', subscriptionExtrasSchema, { body })
      await invalidate()
    },
    fail,
  })

  return (
    <Card title="订阅附加设置" flush aria-label="订阅附加设置">
      <SettingRow
        title="订阅里显示剩余流量、距下次重置、到期（信息节点）"
        description="开启后订阅最前面多出几条名字是流量与到期信息的节点，地址是本机占位、连不上；只为在客户端里看到这些信息。"
        {...auto.row('infoNodes')}
      />
      <SettingRow
        title="节点名前加协议前缀"
        description="如 [vless] 香港 01、[Hy2] 东京 02，方便在客户端里分辨协议。"
        {...auto.row('protocolPrefix')}
      />
      <SettingRow
        title="Clash Meta 订阅使用 fake-ip 模板"
        description="全站一个开关，只影响 Clash Meta（Mihomo、Verge、FlClash 等）。开启后要走代理的域名不在本机解析，国内运营商 DNS 看不到；代价是少数手机 App 在 fake-ip 下可能联网异常。关闭是缺省的 redir-host 模板。"
        {...auto.row('clashFakeIP')}
      />
      <div className={css.extrasField}>
        <Input
          label="每条订阅链接每小时最多拉取几次"
          hint="客户端自动更新与手动刷新都算；超过的这一小时内回 429，下一个小时恢复。1 到 10000，缺省 60"
          inputMode="numeric"
          {...auto.text('fetchLimit', 'fetch_limit_per_hour')}
        />
      </div>
      <div className={css.extrasField}>
        <Input
          label="导入失败时建议的短链转换网站"
          hint="填了以后，用户在浏览器打开订阅链接看到的导入页上会多一句：一键导入失败可以先复制链接、到这个网站转成短链再导入。只收 https:// 开头的网址；留空不显示。分销订阅的导入页不显示"
          inputMode="url"
          placeholder="https://"
          {...auto.text('shortlink', 'import_shortlink_url')}
        />
      </div>
      <div className={css.extrasField}>
        <Input
          label="导入页的 Telegram 群"
          hint="填了以后，用户在浏览器打开订阅链接看到的导入页上会多一张「一键加入 TG 群」卡片。只收 https://t.me/ 开头的群链接；留空不显示。分销订阅的导入页用分销商自己填的群"
          inputMode="url"
          placeholder="https://t.me/"
          {...auto.text('telegram', 'import_telegram_url')}
        />
      </div>
    </Card>
  )
}
