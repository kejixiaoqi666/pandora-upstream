import { useMutation, useQuery } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { z } from 'zod'
import { href, navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, FilterTabs, Input, Menu, Modal, Pager, QueryView, SearchField, Table, Tag, TextArea, Toolbar, useToast } from '../../../ui'
import { formatShortDateTime } from '../marketing/logic'
import { PAGE, useFailure, useInvalidateReseller, useResellerSettings, useResellers, type Reseller, type ResellerSettings } from './queries'
import { aboveUnified, aboveUnifiedText, bpToPercent, discountText, memberDailyLimitText, memberDiscountText, noteProblem, ownDailyLimitBody, resellerRowEntries, ownDiscountBody, parseFilter, unifiedFromConflict } from './logic'
import { LinesDialog } from './LinesDialog'
import css from './reseller.module.css'

const matches = z.array(z.object({id:z.string(),owner:z.string(),plan:z.string(),label:z.string()}))
function NumberLookup(){
  const api=useApi(), [raw,setRaw]=useState(''); const q=raw.trim().toLowerCase();
  const valid=/^(?:[a-f0-9]{8}|[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12})$/.test(q)
  const query=useQuery({queryKey:['admin','reseller','lookup',q],enabled:valid,queryFn:({signal})=>api.get('v1/reseller/subscription-lookup',matches,{signal,query:{q}})})
  // 排查工具，偶尔才用：放在筛选条右侧，不再整宽占住首屏
  return <section className={css.lookup}><SearchField width={240} aria-label="查分销订阅编号" placeholder="查订阅编号（末 8 位）" value={raw} onChange={setRaw}/>{q && !valid && <p>请输入 8 位十六进制尾号或完整编号。</p>}{valid && <QueryView query={query} isEmpty={rows=>rows.length===0} empty={<p>没有匹配的分销订阅</p>}>{rows=><ul>{rows.map(r=><li key={r.id}>{r.plan} · {r.label||'无备注'} · <code>{r.id}</code> · <a href={href('/users/list/'+r.owner)}>查看所属分销商</a></li>)}</ul>}</QueryView>}</section>
}

const STATUSES = ['active', 'suspended'] as const
type Filter = (typeof STATUSES)[number] | ''

export function Resellers() {
  const loc = useHashLocation()
  const filter: Filter = parseFilter(loc.query.get('status'), STATUSES)
  const [offset, setOffset] = useState(0)
  const list = useResellers(filter, offset)
  const toggle = useToggleReseller()
  const clearTg = useClearTelegram()
  const clearIntro = useClearIntro()
  const [noting, setNoting] = useState<Reseller | null>(null)
  const [lining, setLining] = useState<Reseller | null>(null)
  const [pricing, setPricing] = useState<Reseller | null>(null)
  // 没设专属折扣的分销商跟统一折扣：列表与弹窗都要显示统一值
  const unifiedSettings = useResellerSettings().data
  const unified = unifiedSettings?.discount_bp

  const pick = (next: Filter) => {
    setOffset(0)
    navigate('/reseller/resellers', { query: next ? { status: next } : undefined, replace: true })
  }

  return (
    <div className={css.stack}>
      <Toolbar end={<NumberLookup />}>
        <FilterTabs<Filter>
        label="按状态筛选"
        value={filter}
        onChange={pick}
        items={[
          { value: '', label: '全部' },
          { value: 'active', label: '正常' },
          { value: 'suspended', label: '已暂停' },
        ]}
      />
      </Toolbar>
      <QueryView query={list} empty={null}>
        {(data) => (
          <Table<Reseller>
            label="分销商"
            fixedLayout
            rows={data.items}
            rowKey={(m) => m.user_id}
            empty={<div className={css.empty}>{filter ? '没有符合的分销商' : '还没有分销商：通过一条申请就会出现在这里'}</div>}
            columns={[
              {
                key: 'user',
                header: '分销商',
                render: (m) => (
                  <span className={css.cell}>
                    {/* 常态不标，只标例外；标签固定在这一格右端，各行对齐 */}
                    <span className="tag-end">
                      <a className={css.main} href={href(`/users/list/${m.user_id}`)} title={`${formatShortDateTime(m.approved_at)} 通过 · 点开看余额、订单、调整余额`}>
                        {m.email || '已注销的用户'}
                      </a>
                      <span>{m.status === 'suspended' && <Tag tone="warn">已暂停</Tag>}</span>
                    </span>
                    <span className={`${css.sub} m-only`}>品牌名：{m.brand_name || '没设（用套餐名）'}</span>
                    {m.telegram_url && <span className={`${css.sub} ${css.main} m-only`}>TG 群：{m.telegram_url.replace(/^https:\/\//, '')}</span>}
                    {m.custom_lines.length > 0 && <span className={`${css.sub} m-only`}>自定义线路：{m.custom_lines.join(' · ')}</span>}
                    <span className={`${css.sub} m-only`}>
                      折扣：{memberDiscountText(m.discount_bp, unified)}
                      {aboveUnified(m.discount_bp, unified) && '，比统一更优惠'}
                    </span>
                  </span>
                ),
              },
              {
                key: 'brand',
                header: '品牌名 · TG 群 · 线路',
                hideOnMobile: true,
                render: (m) => (
                  <span className={css.cell}>
                    <span className={css.clip} title={m.brand_name ? undefined : '没设，客户看到的是套餐名'}>{m.brand_name || <span className={css.muted}>—</span>}</span>
                    {m.telegram_url ? (
                      <a className={`${css.sub} ${css.main}`} href={m.telegram_url} target="_blank" rel="noopener noreferrer" title={`${m.telegram_url}\n分销商填的群链接，客户的导入页上会出「一键加入」${m.status === 'suspended' ? '（暂停中不显示）' : ''}`}>
                        {m.telegram_url.replace(/^https:\/\//, '')}
                      </a>
                    ) : (
                      <span className={css.sub}>—</span>
                    )}
                    {m.custom_lines.length > 0 && (
                      <span className={`${css.sub} ${css.clip}`} title={`${m.custom_lines.join('\n')}\n分销商填的自定义线路，客户订阅里只显示名字${m.status === 'suspended' ? '（暂停中不显示）' : ''}`}>
                        线路：{m.custom_lines.join(' · ')}
                      </span>
                    )}
                  </span>
                ),
              },
              {
                key: 'discount',
                header: '折扣 · 每天上限',
                width: '150px',
                hideOnMobile: true,
                render: (m) => (
                  <span className={css.cell}>
                    {/* 比统一更优惠的不另起一行标签，折扣字标黄、悬停说明（每格两行，与左右列对齐） */}
                    {aboveUnified(m.discount_bp, unified) ? (
                      <span className={css.warnText} title="比统一折扣更优惠，开通与续费照专属折扣算">
                        {memberDiscountText(m.discount_bp, unified)}
                      </span>
                    ) : (
                      <span className={m.discount_bp === null ? css.muted : css.main}>{memberDiscountText(m.discount_bp, unified)}</span>
                    )}
                    <span className={css.sub}>{memberDailyLimitText(m.daily_limit, unifiedSettings?.daily_limit)}</span>
                  </span>
                ),
              },
              {
                key: 'note',
                header: '后台备注',
                hideOnMobile: true,
                render: (m) => (
                  <span className={css.clip} title={m.note}>
                    {m.note || <span className={css.sub}>—</span>}
                  </span>
                ),
              },
              {
                key: 'actions',
                header: '',
                width: '96px',
                align: 'right',
                render: (m) => (
                  <span className={css.acts}>
                    <Button size="sm" variant="text" onClick={() => setPricing(m)}>
                      折扣
                    </Button>
                    <Menu
                      label={`${m.email} 的操作`}
                      triggerLabel={`${m.email} 的操作`}
                      triggerClassName={css.menuTrigger}
                      trigger={<span aria-hidden="true">⋯</span>}
                      align="end"
                      entries={resellerRowEntries(m).map((e) => ({
                        kind: 'item' as const,
                        key: e.key,
                        label: e.label,
                        danger: e.danger,
                        disabled: e.reason !== null || toggle.busy === m.user_id || clearTg.busy === m.user_id || clearIntro.busy === m.user_id,
                        hint: e.reason ?? undefined,
                        onSelect: () => {
                          if (e.key === 'note') setNoting(m)
                          else if (e.key === 'lines') setLining(m)
                          else if (e.key === 'clearTg') void clearTg.run(m)
                          else if (e.key === 'clearIntro') void clearIntro.run(m)
                          else void toggle.run(m, m.status === 'active' ? 'suspended' : 'active')
                        },
                      }))}
                    />
                  </span>
                ),
              },
            ]}
            footer={data.total > PAGE ? <Pager inline total={data.total} limit={PAGE} offset={offset} onChange={setOffset} /> : undefined}
          />
        )}
      </QueryView>
      <NoteDialog key={`note-${noting?.user_id ?? ''}`} reseller={noting} onClose={() => setNoting(null)} />
      <LinesDialog key={`lines-${lining?.user_id ?? ''}`} reseller={lining} onClose={() => setLining(null)} />
      <DiscountDialog key={`discount-${pricing?.user_id ?? ''}`} reseller={pricing} unified={unifiedSettings} onClose={() => setPricing(null)} />
    </div>
  )
}

/** 暂停 / 恢复：直接生效不再确认（第 3 批轻量化）；暂停的 toast 带「撤销」= 恢复。已卖出的订阅本来就不受影响 */
function useToggleReseller() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const [busy, setBusy] = useState<string | null>(null)
  const run = async (r: Reseller, status: 'active' | 'suspended', undoing = false) => {
    setBusy(r.user_id)
    try {
      await api.request(`v1/resellers/${r.user_id}`, z.undefined(), { method: 'PATCH', body: { status } })
      if (undoing) toast(`已撤销，${r.email} 恢复正常`)
      else if (status === 'suspended')
        toast(`已暂停 ${r.email}：只能查看分销中心，已卖出的订阅照常能用`, 'ok', { action: { label: '撤销', onClick: () => void run(r, 'active', true) } })
      else toast(`已恢复 ${r.email}`)
    } catch (e) {
      fail(e)
    } finally {
      setBusy(null)
      void invalidate()
    }
  }
  return { busy, run }
}

/** 清掉分销商填的 TG 群链接（后台只能清，不能代填）；分销商之后可以重新填，所以不撤销、不二次确认 */
function useClearTelegram() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const [busy, setBusy] = useState<string | null>(null)
  const run = async (r: Reseller) => {
    setBusy(r.user_id)
    try {
      await api.request(`v1/resellers/${r.user_id}`, z.undefined(), { method: 'PATCH', body: { clear_telegram_url: true } })
      toast(`已清掉 ${r.email} 的 TG 群链接，导入页不再显示加群`)
    } catch (e) {
      fail(e)
    } finally {
      setBusy(null)
      void invalidate()
    }
  }
  return { busy, run }
}

/** 清掉分销商填的简介与介绍（礼品卡导入页上不合适的内容）；同 TG 群，只能清不能代填 */
function useClearIntro() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const [busy, setBusy] = useState<string | null>(null)
  const run = async (r: Reseller) => {
    setBusy(r.user_id)
    try {
      await api.request(`v1/resellers/${r.user_id}`, z.undefined(), { method: 'PATCH', body: { clear_intro: true } })
      toast(`已清掉 ${r.email} 的简介与介绍，导入页不再显示`)
    } catch (e) {
      fail(e)
    } finally {
      setBusy(null)
      void invalidate()
    }
  }
  return { busy, run }
}

function NoteDialog({ reseller, onClose }: { reseller: Reseller | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const [note, setNote] = useState(reseller?.note ?? '')
  const [error, setError] = useState<string | undefined>()
  const save = useMutation({
    mutationFn: () => api.request(`v1/resellers/${reseller!.user_id}`, z.undefined(), { method: 'PATCH', body: { note: note.trim() } }),
    onSuccess: () => {
      toast('备注已保存')
      void invalidate()
      onClose()
    },
    onError: (e) => {
      if (!fail(e, (f) => setError(f.note))) onClose()
    },
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const problem = noteProblem(note)
    if (problem) return setError(problem)
    save.mutate()
  }
  return (
    <Modal
      open={reseller !== null}
      onClose={onClose}
      dismissible={!save.isPending}
      title="后台备注"
      subtitle={reseller?.email}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={save.isPending}>
            取消
          </Button>
          <Button size="dialog" variant="primary" type="submit" form="reseller-note" busy={save.isPending}>
            保存
          </Button>
        </>
      }
    >
      <form id="reseller-note" className={css.stack} onSubmit={submit} noValidate>
        <TextArea
          label="备注（只在后台看得到）"
          rows={3}
          value={note}
          onChange={(e) => setNote(e.target.value)}
          error={error}
          data-autofocus=""
          hint="如渠道、结算方式"
        />
      </form>
    </Modal>
  )
}

// 专属折扣与每天上限：留空 = 跟统一值；只影响之后的开通与续费，已卖出的不动。动钱，填完点保存。
// 专属折扣比统一折扣更优惠时要再确认一次（用户 12-01 定）；后端没收到确认回 409，带当时的统一折扣，同样进确认。
function DiscountDialog({ reseller, unified, onClose }: { reseller: Reseller | null; unified: ResellerSettings | undefined; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const [text, setText] = useState(reseller?.discount_bp === null || reseller === null ? '' : bpToPercent(reseller.discount_bp))
  const [limitText, setLimitText] = useState(reseller?.daily_limit == null ? '' : String(reseller.daily_limit))
  const [error, setError] = useState<string | undefined>()
  const [limitError, setLimitError] = useState<string | undefined>()
  // 要确认时是当时的统一折扣（万分比），否则 null
  const [confirming, setConfirming] = useState<number | null>(null)
  const built = ownDiscountBody(text)
  const save = useMutation({
    mutationFn: (body: { discount_bp: number | null; daily_limit: number | null; confirm_above_unified?: true }) =>
      api.request(`v1/resellers/${reseller!.user_id}`, z.undefined(), { method: 'PATCH', body }),
    onSuccess: () => {
      toast('已保存，只影响之后的开通与续费')
      void invalidate()
      onClose()
    },
    onError: (e) => {
      const u = unifiedFromConflict(e)
      if (u !== undefined) return setConfirming(u)
      if (
        !fail(e, (f) => {
          setError(f.discount_bp)
          setLimitError(f.daily_limit)
        })
      )
        onClose()
    },
  })
  const body = () => {
    const limit = ownDailyLimitBody(limitText)
    if ('error' in built) setError(built.error)
    if ('error' in limit) setLimitError(limit.error)
    if ('error' in built || 'error' in limit) return undefined
    return { ...built.body, ...limit.body }
  }
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const b = body()
    if (b === undefined) return
    // 只问改动：原样带回的存量折扣不用确认（同 Go）
    const own = b.discount_bp
    if (own !== null && own !== reseller?.discount_bp && aboveUnified(own, unified?.discount_bp)) return setConfirming(unified!.discount_bp)
    save.mutate(b)
  }
  const confirm = () => {
    const b = body()
    return b === undefined ? undefined : save.mutateAsync({ ...b, confirm_above_unified: true }).then(() => undefined)
  }
  const unifiedText = unified === undefined ? '统一折扣' : `统一折扣（${discountText(unified.discount_bp)}）`
  const unifiedLimit = unified === undefined ? '统一上限' : `统一上限（每天 ${unified.daily_limit} 份）`
  const hint =
    'body' in built
      ? built.body.discount_bp === null
        ? `留空：跟${unifiedText}，后台改统一折扣时跟着变`
        : `优惠 ${bpToPercent(built.body.discount_bp)}%，即零售价${discountText(built.body.discount_bp)}${aboveUnified(built.body.discount_bp, unified?.discount_bp) ? `，比${unifiedText}更优惠` : ''}`
      : '填优惠的百分数，如 30 = 打 7 折；留空跟统一折扣'
  const ownBp = 'body' in built ? built.body.discount_bp : null
  return (
    <Modal
      open={reseller !== null}
      onClose={onClose}
      dismissible={!save.isPending}
      title="专属折扣与每天上限"
      subtitle={reseller?.email}
      actions={
        confirming !== null ? (
          <>
            <Button size="dialog" onClick={() => setConfirming(null)} disabled={save.isPending}>
              返回修改
            </Button>
            {/* 改专属折扣不算高风险（随时改回），普通确认（xiaobai 12-06 定的长按清单） */}
            <Button size="dialog" variant="primary" busy={save.isPending} onClick={() => void confirm()}>
              确认保存
            </Button>
          </>
        ) : (
          <>
            {(text.trim() !== '' || limitText.trim() !== '') && (
              <Button
                size="dialog"
                variant="text"
                onClick={() => {
                  setText('')
                  setLimitText('')
                }}
                disabled={save.isPending}
              >
                改回统一
              </Button>
            )}
            <Button size="dialog" onClick={onClose} disabled={save.isPending}>
              取消
            </Button>
            <Button size="dialog" variant="primary" type="submit" form="reseller-discount" busy={save.isPending}>
              保存
            </Button>
          </>
        )
      }
    >
      <form id="reseller-discount" className={css.stack} onSubmit={submit} noValidate>
        <Input
          label="专属折扣"
          suffix="%"
          inputMode="decimal"
          value={text}
          onChange={(e) => {
            setText(e.target.value)
            setError(undefined)
            setConfirming(null)
          }}
          placeholder={`留空跟${unifiedText}`}
          error={error}
          data-autofocus=""
          hint={hint}
        />
        <Input
          label="每天最多新开"
          suffix="份"
          inputMode="numeric"
          value={limitText}
          onChange={(e) => {
            setLimitText(e.target.value)
            setLimitError(undefined)
          }}
          placeholder={`留空跟${unifiedLimit}`}
          error={limitError}
        />
        {confirming !== null && ownBp !== null && (
          <p className={css.confirm} role="alert">
            {aboveUnifiedText(ownBp, confirming)}。开通与续费照专属折扣算，点下面的按钮确认保存。
          </p>
        )}
      </form>
    </Modal>
  )
}
