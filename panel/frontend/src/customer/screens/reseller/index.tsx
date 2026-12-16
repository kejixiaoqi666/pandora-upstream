import { useState } from 'react'
import { Empty, Input, Skeleton, Tabs, Tag, TextArea, useToast } from '../../../ui'
import { BigNumber, Btn, Meta, Num, Rows, Row } from '../../kit'
import { useResellerMe, type ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { formatDate } from '../common/traffic'
import { useApply, useResellerStats } from './queries'
import { ExportSheet, type ExportSource } from './Export'
import { StatsPanel } from './Insights'
import { discountText } from './logic'
import css from './Reseller.module.css'
import { LinksSheet, OpenSheet } from './OpenSheets'
import { BrandSheet, CustomLinesSheet, TelegramSheet } from './SettingsSheets'
import { SubsTab } from './SubsTab'
import { GiftTab } from './GiftTab'
import { GiftOpenSheet } from './GiftSheets'
import { IntroSheet } from './SettingsSheets'

// 分销中心（#/reseller）：还不是分销商时是申请；是分销商时是总览（余额、折扣、今天还能开几份、各状态份数）、
// 批量开、按链接续费、名下分销订阅列表（勾选续费、详情弹窗、重置链接、先预估再销毁）。
// 入口只在后台开了分销时显示（外框按 useResellerEntry 过滤）；直接打开地址时按总览接口的状态画。
export default function Reseller() {
  const me = useResellerMe()
  if (me.isError) return <LoadError error={me.error} what="分销中心" onRetry={() => void me.refetch()} />
  if (me.isPending) return <Skeleton height={180} radius="var(--radius-lg)" />
  const d = me.data
  if (d.status === '') return d.enabled ? <Apply me={d} /> : <Empty title="分销暂未开放" description="开放后会在这里提交申请。" />
  return <Center me={d} />
}

// ---------------------------------------------------------------------------
// 申请：最近一条待审时只显示「审核中」；驳回的给原因并可再申请
// ---------------------------------------------------------------------------
function Apply({ me }: { me: ResellerMe }) {
  const toast = useToast()
  const apply = useApply()
  const [contact, setContact] = useState('')
  const [channel, setChannel] = useState('')
  const [volume, setVolume] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const app = me.application

  if (app?.status === 'pending') {
    return (
      <section className={css.card} aria-label="申请进度">
        <Tag tone="neutral">审核中</Tag>
        <h2 className={css.h}>申请已提交</h2>
        <Meta>
          提交于 <b>{formatDate(app.created_at)}</b>
        </Meta>
      </section>
    )
  }

  function submit() {
    if (contact.trim() === '') {
      setErrors({ contact: '联系方式要填 1–100 个字' })
      return
    }
    setErrors({})
    apply.mutate(
      { contact: contact.trim(), channel: channel.trim(), expected_volume: volume.trim() },
      {
        onSuccess: () => toast('申请已提交，等待审核'),
        onError: (e) => {
          const fields = (e as { fields?: Record<string, string> }).fields
          setErrors(fields && Object.keys(fields).length > 0 ? fields : { form: e.message || '提交失败，请稍后重试' })
        },
      },
    )
  }

  return (
    <section className={css.card} aria-label="申请成为分销商">
      <h2 className={css.h}>成为分销商</h2>
      <Meta size="sm" className={css.terms}>
        <b>{discountText(me.discount_bp)}</b> · 每天最多开 {me.daily_limit} 份 · 人工审核
      </Meta>
      {app?.status === 'rejected' && (
        <p className={css.warn} role="status">
          上次没有通过{app.reject_reason ? `：${app.reject_reason}` : ''}
        </p>
      )}
      <div className={css.form}>
        <Input label="联系方式" placeholder="Telegram、微信或邮箱" value={contact} maxLength={100} onChange={(e) => setContact(e.target.value)} error={errors.contact} />
        <TextArea label="在哪里卖（选填）" placeholder="发卡网、群、店铺" rows={3} value={channel} maxLength={500} onChange={(e) => setChannel(e.target.value)} error={errors.channel} />
        <Input label="预计每月卖多少（选填）" value={volume} maxLength={100} onChange={(e) => setVolume(e.target.value)} error={errors.expected_volume} />
      </div>
      {errors.form && (
        <p className={css.error} role="alert">
          {errors.form}
        </p>
      )}
      <Btn tone="hot" full busy={apply.isPending} onClick={submit} className={css.submit}>
        提交申请
      </Btn>
    </section>
  )
}

// ---------------------------------------------------------------------------
// 分销商的中心：顶上一张总览卡（余额、开、续），下面三个标签：订阅（默认，天天用）、统计、设置（品牌名、TG 群）
// ---------------------------------------------------------------------------
type Tab = 'subs' | 'gift' | 'stats' | 'settings'

function Center({ me }: { me: ResellerMe }) {
  const active = me.status === 'active'
  const canSell = active && me.enabled
  const [tab, setTab] = useState<Tab>('subs')
  const [subscription, setSubscription] = useState('')
  const [sheet, setSheet] = useState<'open' | 'gift' | 'links' | 'brand' | 'tg' | 'lines' | 'intro' | null>(null)
  const [exporting, setExporting] = useState<ExportSource | null>(null)
  // 今天还能开：每日上限减去今天已开的（统计的 today.opened 与开通时数上限同口径：站点时区今天的新开份数）
  const stats = useResellerStats(true)
  const left = stats.data ? Math.max(me.daily_limit - stats.data.today.opened, 0) : null
  const total = me.counts.pending + me.counts.live + me.counts.expired + me.counts.ended

  return (
    <div className={css.page}>
      {!active && (
        <p className={css.warn} role="status">
          分销资格已暂停，只能查看；已卖出的订阅照常能用。
        </p>
      )}
      {active && !me.enabled && (
        <p className={css.warn} role="status">
          分销暂未开放，暂时不能开新订阅和续费。
        </p>
      )}

      <section className={css.over} aria-label="分销总览">
        <div className={css.overMain}>
          <div className={css.lbl}>余额</div>
          <div className={css.balance}>
            <BigNumber size="md" prefix="¥" value={(me.balance / 100).toFixed(2)} />
            <a href="#/wallet" className={css.topup}>
              充值
            </a>
          </div>
        </div>
        <div className={css.acts}>
          <Btn tone="hot" disabled={!canSell} onClick={() => setSheet('open')}>
            开订阅
          </Btn>
          <Btn tone="soft" disabled={!canSell} onClick={() => setSheet('links')}>
            按链接续费
          </Btn>
          {(me.gift_released || me.gift_any) && (
            <Btn tone="soft" disabled={!canSell || !me.gift_released} onClick={() => setSheet('gift')}>
              生成兑换码
            </Btn>
          )}
        </div>
        <dl className={css.facts}>
          <div>
            <dt>你的折扣</dt>
            <dd>{discountText(me.discount_bp)}</dd>
          </div>
          <div>
            <dt>今日剩余额度</dt>
            <dd>
              <Num>{left ?? '—'}</Num>
              <small>/ {me.daily_limit} 份</small>
            </dd>
          </div>
          <div>
            <dt>使用中 / 待激活</dt>
            <dd>
              <Num>{me.counts.live}</Num> / <Num>{me.counts.pending}</Num>
            </dd>
          </div>
          <div>
            <dt>已过期 / 已停用</dt>
            <dd>
              <Num>{me.counts.expired}</Num> / <Num>{me.counts.ended}</Num>
            </dd>
          </div>
        </dl>
      </section>

      <Tabs
        className={css.tabs}
        label="分销中心"
        idPrefix="reseller"
        value={tab}
        onChange={(next) => { setSubscription(''); setTab(next) }}
        items={[
          { value: 'subs', label: '我卖出的订阅' },
          ...(me.gift_released || me.gift_any ? [{ value: 'gift' as const, label: '兑换码' }] : []),
          { value: 'stats', label: '统计' },
          { value: 'settings', label: '设置' },
        ]}
      />

      <div role="tabpanel" id={`reseller-${tab}`} aria-labelledby={`reseller-tab-${tab}`}>
        {tab === 'subs' && <SubsTab me={me} total={total} onExport={setExporting} initialSearch={subscription} />}
        {tab === 'gift' && <GiftTab me={me} onOpen={() => setSheet('gift')} onManage={(id) => { setSubscription(id); setTab('subs') }} />}
        {tab === 'stats' && <StatsPanel />}
        {tab === 'settings' && (
          <Rows className={css.settings}>
            <Row icon="edit" title="品牌名" sub="客户 App 里的订阅名" value={me.brand_name || '用套餐名'} onClick={() => setSheet('brand')} />
            {active ? (
              <Row icon="send" title="TG 群" sub="客户在订阅页一键进群" value={me.telegram_url ? '已填' : '不显示'} onClick={() => setSheet('tg')} />
            ) : (
              <Row icon="send" title="TG 群" sub="暂停期间不显示，也不能改" value={me.telegram_url ? '已填' : '不显示'} />
            )}
            {active ? (
              <Row icon="link" title="自定义线路" sub="客户订阅里只显示名字的线路" value={me.custom_lines.length ? `${me.custom_lines.length} 条` : '不显示'} onClick={() => setSheet('lines')} />
            ) : (
              <Row icon="link" title="自定义线路" sub="暂停期间不显示，也不能改" value={me.custom_lines.length ? `${me.custom_lines.length} 条` : '不显示'} />
            )}
            {active ? (
              <Row icon="edit" title="简介与介绍" sub="客户兑换后的订阅页显示" value={me.tagline || me.intro ? '已填' : '不显示'} onClick={() => setSheet('intro')} />
            ) : (
              <Row icon="edit" title="简介与介绍" sub="暂停期间不显示，也不能改" value={me.tagline || me.intro ? '已填' : '不显示'} />
            )}
          </Rows>
        )}
      </div>

      <OpenSheet open={sheet === 'open'} onClose={() => setSheet(null)} me={me} onOpened={(ids, sum) => setExporting({ kind: 'batch', ids, total: sum })} />
      <ExportSheet source={exporting} onClose={() => setExporting(null)} />
      <GiftOpenSheet open={sheet === 'gift'} onClose={() => setSheet(null)} me={me} />
      <IntroSheet open={sheet === 'intro'} onClose={() => setSheet(null)} tagline={me.tagline} intro={me.intro} />
      <LinksSheet open={sheet === 'links'} onClose={() => setSheet(null)} />
      <BrandSheet open={sheet === 'brand'} onClose={() => setSheet(null)} current={me.brand_name} />
      <TelegramSheet open={sheet === 'tg'} onClose={() => setSheet(null)} current={me.telegram_url} />
      <CustomLinesSheet open={sheet === 'lines'} onClose={() => setSheet(null)} current={me.custom_lines} />
    </div>
  )
}
