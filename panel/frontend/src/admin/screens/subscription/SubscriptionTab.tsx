import { useApi } from '../../../shell/runtime'
import { Card, Input, QueryView, Select } from '../../../ui'
import { SettingRow, useAutoSave } from '../../kit'
import {
  extrasAutoBuild,
  extrasFormFrom,
  IMPORT_GUARD_OPTIONS,
  subscriptionExtrasSchema,
  type ExtrasForm,
  type SubscriptionExtras,
} from './subscription'
import { useFailure, useInvalidateSubscription, useSubscriptionExtras } from './subscription-queries'
import { ClashMetaDNS } from './ClashMetaDNS'
import { CoverHosts } from './CoverHosts'
import { DohKeys } from './DohKeys'
import { HostRewrites } from './HostRewrites'
import { ImportStats } from './ImportStats'
import { InactivityPause } from './InactivityPause'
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
          <ClashMetaDNS />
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
          <InactivityPause />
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
        title="订阅里显示流量与到期"
        description="在节点列表最前面加几条只看不连的信息节点"
        {...auto.row('infoNodes')}
      />
      <SettingRow
        title="节点名前加协议前缀"
        description="如 [vless] 香港 01"
        {...auto.row('protocolPrefix')}
      />
      <SettingRow
        title="Clash Meta 用 fake-ip"
        description={
          saved.clash_meta_dns !== ''
            ? '已在「模板与域名」页填了自定义 DNS 段，这个开关对 Clash Meta 不起作用'
            : '防 DNS 泄漏，少数手机 App 可能联网异常'
        }
        {...auto.row('clashFakeIP')}
      />
      <div className={css.extrasField}>
        <Input
          label="每条链接拉取上限"
          suffix="次/小时"
          inputMode="numeric"
          {...auto.text('fetchLimit', 'fetch_limit_per_hour')}
        />
      </div>
      <div className={css.extrasField}>
        <Input
          label="短链转换网站"
          hint="导入失败时在导入页推荐"
          inputMode="url"
          placeholder="https://"
          {...auto.text('shortlink', 'import_shortlink_url')}
        />
      </div>
      <div className={css.extrasField}>
        <Input
          label="导入页 Telegram 群"
          inputMode="url"
          placeholder="https://t.me/"
          {...auto.text('telegram', 'import_telegram_url')}
        />
      </div>
      <div className={css.extrasField}>
        <Select
          label="订阅防泄露（导入限时）"
          hint="第三方客户端只在用户点添加后可导入"
          options={IMPORT_GUARD_OPTIONS}
          {...auto.pick('importGuard', 'import_guard')}
        />
      </div>
      {auto.form.importGuard !== 'off' && (
        <div className={css.extrasField}>
          <Input
            label={auto.form.importGuard === 'first' ? '导入窗口（没人导入时也到点关）' : '导入窗口'}
            suffix="分钟"
            inputMode="numeric"
            {...auto.text('importMinutes', 'import_guard_minutes')}
          />
        </div>
      )}
    </Card>
  )
}
