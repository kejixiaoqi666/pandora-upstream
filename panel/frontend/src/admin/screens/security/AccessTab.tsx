import { useState } from 'react'
import { href, navigate, useHashLocation } from '../../../core/router'
import { Button, Checkbox, Empty, FilterTabs, QueryView, Tag } from '../../../ui'
import { BulkAction, BulkBar, IpLink, StatusDot } from '../../kit'
import { reasonLabel as guardReasonLabel } from '../guard/logic'
import type { RuleAction } from '../guard/schemas'
import { AccessExportButton, AccessPresetBar, AddIpsDialog } from './AccessTools'
import { DebouncedInput } from './DebouncedInput'
import {
  ACCESS_PAGE,
  ACCESS_VIEWS,
  accessAccount,
  accessFromQuery,
  accessIpText,
  accessKey,
  accessOutcomeLabel,
  accessToQuery,
  accessTone,
  accessTooltip,
  accessUserFilterLabel,
  CATEGORY_LABEL,
  pickedIpList,
  type AccessFilter,
  type AccessTone,
  type AccessView,
} from './access'
import { actionLabel, clockTime } from './logic'
import { RequestNumber } from './RequestNumber'
import { useAccessLog } from './queries'
import type { AccessItem } from './schemas'
import css from './security.module.css'
import accessCss from './AccessTab.module.css'

const TONE_CLASS: Record<AccessTone, string | undefined> = { ok: accessCss.toneOk, warn: accessCss.toneWarn, bad: accessCss.toneBad, none: accessCss.toneNone }

const VIEW_ITEMS = ACCESS_VIEWS.map(([value, label]) => ({ value, label }))

export function AccessTab() {
  const { filter, offset } = accessFromQuery(useHashLocation().query)
  const [paused, setPaused] = useState(false)
  const tailing = !paused && offset === 0
  const log = useAccessLog(filter, offset, tailing)

  // 勾选按 IP 记：同一个 IP 的几行一起勾上，轮询来了新行也不丢；换筛选清空
  const [picked, setPicked] = useState<Set<string>>(() => new Set())
  const [adding, setAdding] = useState<RuleAction | null>(null)
  const filterKey = `${filter.view}|${filter.ip}|${filter.user}`
  const [seenKey, setSeenKey] = useState(filterKey)
  if (seenKey !== filterKey) {
    setSeenKey(filterKey)
    setPicked(new Set())
  }
  const togglePick = (ip: string) =>
    setPicked((prev) => {
      const next = new Set(prev)
      if (next.has(ip)) next.delete(ip)
      else next.add(ip)
      return next
    })

  const go = (f: AccessFilter, o: number) => navigate('/security/logs/access', { replace: true, query: accessToQuery(f, o) })
  const pick = (view: AccessView) => go({ ...filter, view }, 0)
  const clearBoxes = () => go({ ...filter, ip: '', user: '' }, 0)
  const hasBoxes = Boolean(filter.ip.trim() || filter.user.trim())
  const full = (log.data?.length ?? 0) >= ACCESS_PAGE
  const userFilterEmail = accessUserFilterLabel(filter.user, log.data ?? [])
  const ips = pickedIpList(picked)

  return (
    <div className={css.stack}>
      {ips.length > 0 && (
        <BulkBar count={ips.length} onClear={() => setPicked(new Set())}>
          <BulkAction onClick={() => setAdding('deny')}>加入拦截名单</BulkAction>
          <BulkAction onClick={() => setAdding('allow')}>加入放行名单</BulkAction>
        </BulkBar>
      )}
      {adding && (
        <AddIpsDialog
          ips={ips}
          action={adding}
          onClose={() => setAdding(null)}
          onDone={() => {
            setAdding(null)
            setPicked(new Set())
          }}
        />
      )}
      <div className={css.toolbar}>
        <DebouncedInput
          value={filter.ip}
          onChange={(ip) => go({ ...filter, ip }, 0)}
          mono
          aria-label="按 IP 筛选"
          fieldClassName={css.prefix}
          placeholder="IP（精确匹配）"
        />
        <DebouncedInput
          value={filter.user}
          onChange={(user) => go({ ...filter, user }, 0)}
          aria-label="按账号筛选"
          fieldClassName={css.search}
          placeholder="账号邮箱片段或用户 ID（含冲着他的登录失败）"
        />
        <span className={css.spacer} />
        <span className={css.faint}>{log.data?.length ?? 0} 条</span>
        {hasBoxes && (
          <button type="button" className={css.inlineClear} onClick={clearBoxes}>
            清空筛选
          </button>
        )}
        <AccessExportButton filter={filter} />
      </div>

      <AccessPresetBar filter={filter} onApply={(f) => go(f, 0)} />

      {userFilterEmail && (
        <p className={css.faint}>
          只看 <span className={css.strong}>{userFilterEmail}</span> 的记录（含冲着这个账号的登录失败）
        </p>
      )}

      <section className={accessCss.box} aria-label="安全事件实时监控">
        <header className={accessCss.boxHead}>
          {tailing ? <StatusDot tone="ok">实时监控</StatusDot> : <StatusDot tone="off">{offset > 0 ? '查看更早的记录' : '已暂停'}</StatusDot>}
          <span className={accessCss.boxHeadSub}>登录 / 注册 / 订阅拉取 / 管理动作 · 每 5 秒刷新</span>
          <span className={css.spacer} />
          {offset === 0 && (
            <Button size="sm" onClick={() => setPaused((v) => !v)}>
              {paused ? '继续' : '暂停'}
            </Button>
          )}
        </header>
        <div className={accessCss.boxFilter}>
          <FilterTabs label="事件分段" items={VIEW_ITEMS} value={filter.view} onChange={pick} />
        </div>
        <QueryView
          query={log}
          rows={10}
          isEmpty={(items) => items.length === 0}
          empty={
            <Empty
              bare
              className={accessCss.empty}
              title={offset > 0 ? '没有更早的记录了' : '没有符合条件的安全事件'}
              description={offset > 0 ? '回到最新继续监控。' : '换个分段或清空筛选再看。'}
            />
          }
        >
          {(items) => (
            <div role="table" aria-label="安全事件" className={accessCss.logs}>
              {items.map((item, i) => (
                <AccessRow key={accessKey(item, i)} item={item} picked={item.ip ? picked.has(item.ip) : false} onPick={togglePick} />
              ))}
            </div>
          )}
        </QueryView>
        <footer className={accessCss.boxFoot}>
          <span>第 {offset / ACCESS_PAGE + 1} 页</span>
          <span className={css.spacer} />
          <Button size="sm" disabled={offset === 0} onClick={() => go(filter, 0)}>
            回到最新
          </Button>
          <Button size="sm" disabled={!full || log.isFetching} onClick={() => go(filter, offset + ACCESS_PAGE)}>
            更早
          </Button>
        </footer>
      </section>
    </div>
  )
}

/** 一行事件（样稿 .lg）：时间、分类、结果、IP、账号 · 动作 · 请求关联 */
function AccessRow({ item, picked, onPick }: { item: AccessItem; picked: boolean; onPick: (ip: string) => void }) {
  const acc = accessAccount(item)
  const actionText = item.action ? actionLabel(item.action) : null
  const ipCell = accessIpText(item)

  return (
    <div role="row" className={accessCss.logRow} title={accessTooltip(item)}>
      <span role="cell" className={accessCss.logTime}>
        {clockTime(item.occurred_at)}
      </span>
      <span role="cell" className={accessCss.logCat}>
        <Tag tone="neutral">{CATEGORY_LABEL[item.category]}</Tag>
        {item.ops && (
          <Tag tone="neutral" title="我们自己的运维请求：防御不计、溯源与风控统计不算它">
            运维
          </Tag>
        )}
      </span>
      <span role="cell" className={TONE_CLASS[accessTone(item)]}>
        {accessOutcomeLabel(item)}
      </span>
      <span role="cell" className={accessCss.logIp} title={ipCell.title}>
        {item.ip && <Checkbox small className={accessCss.logPick} aria-label={`勾选 ${item.ip}`} checked={picked} onChange={() => onPick(item.ip!)} />}
        <IpLink ip={item.ip}>{ipCell.ip}</IpLink>
        {ipCell.geo && <span className={accessCss.logGeo}> · {ipCell.geo}</span>}
      </span>
      <div role="cell" className={accessCss.logAccount}>
        <span className={accessCss.logAccountText}>
          {acc.prefix && <span className={accessCss.logAction}>{acc.prefix}</span>}
          {acc.userId ? <a className={css.logLink} href={href(`/users/list/${encodeURIComponent(acc.userId)}`)}>{acc.label}</a> : acc.label}
          {actionText && <span className={accessCss.logAction}> · {actionText}{actionText !== item.action && <span className={accessCss.logCode}>{item.action}</span>}</span>}
          {item.reason && <span className={accessCss.logAction}>{` · ${guardReasonLabel(item.reason)}`}</span>}
        </span>
        <div className={accessCss.logCorrelation}><RequestNumber id={item.request_id} /></div>
      </div>
    </div>
  )
}
