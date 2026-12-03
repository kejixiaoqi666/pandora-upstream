import { useState, type ReactNode } from 'react'
import { useMutation } from '@tanstack/react-query'
import { formatDateTime } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Input, QueryView, useToast } from '../../../ui'
import { Callout, Fold, RadioCards, SettingRow } from '../../kit'
import { SimulateCard } from './SimulateCard'
import { advancedConfigured, advancedHasError, MODE_LABEL, reasonProblem, settingsBody, settingsDirty, settingsProblems, settingsToForm, type SettingsForm } from './logic'
import { useFailure, useGuardSettings, useIntentKey, useInvalidateGuard } from './queries'
import { settingsSchema, type GuardMode, type GuardSettings } from './schemas'
import css from './guard.module.css'

export function GuardSettingsTab() {
  const settings = useGuardSettings()
  return (
    <div className={css.stack}>
      <Callout>防御先记录、后拦截：新规则都建议在「只记录」下观察几天，看事件里没有付费用户被命中，再切到拦截。处置方式对订阅和网站入口同时生效，各自的开关与上限在下面分开设。</Callout>
      <QueryView query={settings} rows={4} isEmpty={() => false} empty={null}>
        {(s) => <Form key={s.updated_at} saved={s} />}
      </QueryView>
    </div>
  )
}

function NumberField({ label, hint, value, error, onChange }: { label: string; hint: ReactNode; value: string; error: string | undefined; onChange: (v: string) => void }) {
  return <Input label={label} inputMode="numeric" value={value} onChange={(e) => onChange(e.target.value)} error={error} hint={hint} />
}

function Form({ saved }: { saved: GuardSettings }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const [form, setForm] = useState<SettingsForm>(() => settingsToForm(saved))
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [confirming, setConfirming] = useState(false)
  const [reason, setReason] = useState('')
  const dirty = settingsDirty(form, saved)
  // 折叠的高级组：已配置过就默认展开；点开点合由用户定，校验没过时强制展开免得错误藏在里面
  const [advancedOpen, setAdvancedOpen] = useState(() => advancedConfigured(form))
  const set = (patch: Partial<SettingsForm>) => {
    setForm((f) => ({ ...f, ...patch }))
    setErrors({})
  }

  const intent = useIntentKey()
  const save = useMutation({
    mutationFn: () => {
      const body = settingsBody(form, reason)
      return api.put('v1/guard/settings', settingsSchema, { body, idempotencyKey: intent.keyFor(body) })
    },
    onSuccess: () => {
      intent.reset()
      toast('防御设置已保存')
      void invalidate()
    },
    onError: (error) => fail(error, { fields: (f) => setErrors(f), intent }),
  })

  const submit = () => {
    const problems = settingsProblems(form)
    const rp = reasonProblem(reason)
    if (rp) problems.reason = rp
    setErrors(problems)
    if (Object.keys(problems).length > 0) return
    if (form.mode === 'enforce' && saved.mode !== 'enforce') setConfirming(true)
    else save.mutate()
  }

  return (
    <div className={css.stack}>
      <Card
        title="处置方式"
        subtitle={`上次保存 ${formatDateTime(saved.updated_at)}`}
        footer={
          <>
            <Input
              label="修改原因（选填，写进审计）"
              value={reason}
              onChange={(e) => {
                setReason(e.target.value)
                setErrors((x) => ({ ...x, reason: '' }))
              }}
              error={errors.reason || undefined}
            />
            <Button variant="primary" disabled={!dirty} busy={save.isPending} onClick={submit}>
              保存全部设置
            </Button>
          </>
        }
      >
        <div className={css.settingBlock}>
          <RadioCards<GuardMode>
            label="命中规则的请求怎么办"
            columns={2}
            value={form.mode}
            onChange={(mode) => set({ mode })}
            options={[
              { value: 'monitor', title: MODE_LABEL.monitor, description: '命中的请求照常放行，只在统计和事件里记一笔「本应处置」。新规则先用这个。' },
              { value: 'enforce', title: MODE_LABEL.enforce, description: '订阅请求收到「不存在」页面或假订阅，网站入口收到「操作太频繁」；不进认证、不占限流。' },
            ]}
          />
        </div>
      </Card>

      <Card title="订阅防御" subtitle="只管客户端拉取订阅链接和私有 DoH 的请求，不影响用户登录面板">
        <div className={css.settingBlock}>
          <NumberField
            label="同一来源 IP 每分钟最多拉取（次）"
            value={form.subPerMinute}
            onChange={(v) => set({ subPerMinute: v })}
            error={errors.sub_ip_per_minute}
            hint="0 表示不额外限制。这是在面板原有的按 IP、网段限流之外再加的一道。"
          />
          <div>
            <SettingRow
              title="按来源网络：机房与云厂商"
              description="来源地址属于机房或云厂商（把握高的才算）时判为命中。真人的客户端一般在家宽或手机网络，机器脚本多在机房；但自己挂在云主机上的客户端也会被命中，请把它的 IP 加进名单放行。"
              checked={form.blockDatacenter}
              onChange={(v) => set({ blockDatacenter: v })}
            />
            <SettingRow title="按来源网络：公开的扫描器" description="来源是公开的研究型扫描器时判为命中。" checked={form.blockScanner} onChange={(v) => set({ blockScanner: v })} />
          </div>
          <NumberField
            label="猜链接：10 分钟内试了多少个不存在的订阅令牌就判命中（个）"
            value={form.subEnumLimit}
            onChange={(v) => set({ subEnumLimit: v })}
            error={errors.sub_enum_limit}
            hint="同一来源 IP 反复试不存在的订阅链接，多半是在猜。0 表示不启用；建议 10 起步，真人输错链接一般不会超过 3 个。"
          />
          <SettingRow
            title="订阅水印"
            description="每份订阅链接在配置里嵌入一个固定的标记（Clash、Surge、sing-box 类客户端看不出）。订阅被贴到网上或转给别人时，到「溯源」页粘贴内容，就能查到是哪个账号的链接。换链接后标记跟着变；URI 列表、Loon、Quantumult X 不加。不校验证书的 Hysteria2、TUIC 线路还会给每份订阅一个专属 SNI（短码拼进 SNI 的第一段，如 a.example.com 变成 a-xxxxxxxx.example.com，握手里明文可见；只适合 SNI 用自有、配了泛解析的域名，借用公共网站域名伪装时慎开），Reality 线路给一个专属 short_id（所有格式都有；Reality 要求节点端已升级到支持的版本，原 short_id 不超过 8 位），节点日志里的 SNI 与 short_id 同样能在「溯源」页查回账号。"
            checked={form.subWatermark}
            onChange={(v) => set({ subWatermark: v })}
          />
          <SettingRow
            title="内鬼组改用真线路 + 专用 SNI"
            description="关着时内鬼组账号拿到的是假线路。打开后内鬼组拿真线路，每台 Reality 节点「SNI 列表」里的最后一个只发给内鬼组、其他账号不再拿到；哪个 SNI 被封，就说明内鬼组里有人泄露。打开前先给要观察的 Reality 节点在 SNI 列表末尾加一个专用 SNI：至少配 2 个 SNI 才分得开，只有一个 SNI 的节点不分、所有人照常拿到它。要先打开内鬼组功能才生效。"
            checked={form.insiderGroupSNI}
            onChange={(v) => set({ insiderGroupSNI: v })}
          />
          <SettingRow
            title="命中后先要求人机验证，不直接拦"
            description="同一来源 IP 超过每分钟上限、或来源是机房与扫描器时，登录与注册弹出人机验证，通过后这个来源 15 分钟内不再被这三类规则挡；名单里的拦截不受影响。要先在「用户 › 注册与邀请」里配好人机验证，没配好时仍直接拦。"
            checked={form.siteChallenge}
            onChange={(v) => set({ siteChallenge: v })}
          />
        </div>
      </Card>

      <Card title="拉取额度与自动封禁" subtitle="只管订阅拉取；两项默认都不开，打开前先在「只记录」下看几天会影响谁">
        <div className={css.settingBlock}>
          <NumberField
            label="同一订阅链接每天最多拉取（次）"
            value={form.dailyPullLimit}
            onChange={(v) => set({ dailyPullLimit: v })}
            error={errors.sub_daily_pull_limit}
            hint="按北京时间一天计，超了按上面的处置方式处理。0 表示不限；正常客户端一天拉几次到几十次，建议从 50 起步。放行名单里的令牌不计。"
          />
          <SettingRow
            title="自动临时封禁坏来源"
            description="同一来源 10 分钟内反复猜链接、超每分钟上限、命中客户端黑名单或扫描器、风险分到拦截线，次数到了下面的数，而且 7 天内没成功拉过订阅，就自动加一条带到期时间的拦截名单。放行名单里的来源不封；封错了到「名单」里删掉那一条。"
            checked={form.autoBan}
            onChange={(v) => set({ autoBan: v })}
          >
            <div className={css.settingBlock}>
              <NumberField label="10 分钟内坏请求达到（次）" value={form.autoBanHits} onChange={(v) => set({ autoBanHits: v })} error={errors.auto_ban_hits} hint="5 到 10000，默认 30" />
              <NumberField label="封多久（分钟）" value={form.autoBanMinutes} onChange={(v) => set({ autoBanMinutes: v })} error={errors.auto_ban_minutes} hint="5 到 43200（30 天），默认 60；同一来源再犯会从再犯时起重新计" />
            </div>
          </SettingRow>
          <SettingRow
            title="名单拦下真实订阅时出拦截报告"
            description="令牌、IP、客户端黑名单或自动封禁在「拦截」模式下拦下一个真实可用的订阅链接时，给告警中心和管理员群组发一份报告：结论与建议、账号（邮箱打码）、套餐、剩余流量与到期、来源归属地与网络类型、客户端、风险分、近 7 天拉取情况，点「溯源」直接看这个账号。同一链接同一来源 6 小时只报一次；只报告，不改拦截。"
            checked={form.blockReport}
            onChange={(v) => set({ blockReport: v })}
          />
        </div>
      </Card>

      <Card title="面板入口防御" subtitle="只管用户端与后台的登录、注册、找回密码、邮件登录这些公开入口，不影响订阅拉取">
        <div className={css.settingBlock}>
          <NumberField
            label="同一来源 IP 每分钟最多请求（次）"
            value={form.sitePerMinute}
            onChange={(v) => set({ sitePerMinute: v })}
            error={errors.site_ip_per_minute}
            hint="0 表示不额外限制。这是在各接口原有限流之外再加的一道，按来源 IP 合计。"
          />
          <div>
            <SettingRow
              title="按来源网络：机房与云厂商"
              description="用户可能开着 VPN 登录，VPN 出口多在机房，打开前先在「只记录」下看会误伤多少。"
              checked={form.siteBlockDatacenter}
              onChange={(v) => set({ siteBlockDatacenter: v })}
            />
            <SettingRow title="按来源网络：公开的扫描器" description="来源是公开的研究型扫描器时判为命中。" checked={form.siteBlockScanner} onChange={(v) => set({ siteBlockScanner: v })} />
          </div>
          <p className={css.faint}>你自己登录后台的 IP 如果被命中会被挡在外面：拦截模式下先把自己的出口 IP 加进放行名单（范围选「网站」或「订阅与网站」）。</p>
        </div>
      </Card>

      <Fold title="高级设置" hint="风险评分、用户端网络要求、配置模拟、告警；里面已配置时自动展开" open={advancedOpen || advancedHasError(errors)} onToggle={(next) => !advancedHasError(errors) && setAdvancedOpen(next)}>
      <Card title="风险评分" subtitle="把几条线索的分数加起来，到了线就处置；三个都填 0 表示不评分">
        <div className={css.settingBlock}>
          <p className={css.faint}>
            线索与分值：客户端标识为空 40、脚本库 50、浏览器 25、认不出 15（已知订阅客户端 0）；来源是机房 40、公开扫描器 80、Tor 出口 25；同一份订阅 24 小时内来自 6 个以上不同 IP 40。
          </p>
          <div className={css.formRow}>
            <NumberField label="观察线（只记录）" value={form.scoreObserve} onChange={(v) => set({ scoreObserve: v })} error={errors.score_observe} hint="到了只记一笔，不处置" />
            <NumberField label="蜜罐线（给假订阅）" value={form.scoreHoneypot} onChange={(v) => set({ scoreHoneypot: v })} error={errors.score_honeypot} hint="到了返回一份假订阅，真实节点不露" />
            <NumberField label="拦截线" value={form.scoreBlock} onChange={(v) => set({ scoreBlock: v })} error={errors.score_block} hint="到了返回「不存在」页面" />
          </div>
          <p className={css.faint}>建议起步：观察 30、蜜罐 60、拦截 90，先在「只记录」下看分布。</p>
        </div>
      </Card>

      <Card title="用户端网络要求" subtitle="只管用户在面板（用户端）里的登录和使用；订阅拉取、支付回调、后台都不受这个开关影响。不受上面的处置方式影响，开了就直接生效">
        <div className={css.settingBlock}>
          <SettingRow
            title="用户登录与使用面板只接受 IPv4"
            description="打开后，用 IPv6 网络访问的用户：不能登录、注册、找回密码，已登录的也不能继续操作，页面提示他切换到 IPv4 网络再试。不影响：订阅链接拉取（客户端走 IPv6 照常更新）、支付回调、节点通信、后台登录。打开前先看用户里 IPv6 的比例能不能接受；随时可以关，关了立即恢复。"
            checked={form.siteRequireIpv4}
            onChange={(v) => set({ siteRequireIpv4: v })}
          />
        </div>
      </Card>

      <SimulateCard form={form} />

      <Card title="告警" subtitle="经 Telegram 管理员群组发出；没配群组时不发">
        <div className={css.settingBlock}>
          <NumberField label="每小时命中数告警线" value={form.alertHits} onChange={(v) => set({ alertHits: v })} error={errors.alert_hits_per_hour} hint="订阅防御一小时内命中规则的请求数到了这个数就告警一次，0 表示不告警" />
          <NumberField
            label="疑似泄露：同一份订阅 24 小时内的不同来源 IP 数"
            value={form.alertLeakIPs}
            onChange={(v) => set({ alertLeakIPs: v })}
            error={errors.alert_leak_ips}
            hint="到了这个数就告警（每份订阅每天一次），告警里只有令牌指纹；0 表示不告警。建议 8 起步，家庭宽带加手机一般不超过 4 个。"
          />
        </div>
      </Card>
      </Fold>

      <ConfirmModal
        open={confirming}
        title="开始拦截？"
        body="保存后，命中名单、限流、来源网络或风险评分规则的请求会立即被处置：订阅请求收到「不存在」页面或假订阅，网站入口收到「操作太频繁」。请先确认事件里本应处置的请求里没有付费用户。"
        confirmLabel="开始拦截"
        tone="danger"
        onConfirm={async () => {
          setConfirming(false)
          await save.mutateAsync().catch(() => undefined)
        }}
        onCancel={() => setConfirming(false)}
      />
    </div>
  )
}
