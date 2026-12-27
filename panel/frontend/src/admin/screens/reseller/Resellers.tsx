import { useMutation, useQuery } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { z } from 'zod'
import { href, navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, FilterTabs, Menu, Modal, Pager, QueryView, SearchField, Table, Tag, TextArea, Toolbar, useToast } from '../../../ui'
import { KvList, KvRow } from '../../kit'
import { formatShortDateTime } from '../marketing/logic'
import { PAGE, useFailure, useInvalidateReseller, useResellerSettings, useResellers, type Reseller } from './queries'
import { memberDailyLimit, memberDiscount, memberIncome, memberSold, noteProblem, resellerRowEntries, parseFilter, incomeDetail, soldDetail } from './logic'
import { DiscountDialog } from './DiscountDialog'
import { LinesDialog } from './LinesDialog'
import css from './reseller.module.css'

const matches = z.array(z.object({id:z.string(),owner:z.string(),plan:z.string(),label:z.string()}))
function NumberLookup(){
  const api=useApi(), [raw,setRaw]=useState(''); const q=raw.trim().toLowerCase();
  const valid=/^(?:[a-f0-9]{8}|[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12})$/.test(q)
  const query=useQuery({queryKey:['admin','reseller','lookup',q],enabled:valid,queryFn:({signal})=>api.get('v1/reseller/subscription-lookup',matches,{signal,query:{q}})})
  // 排查工具，偶尔才用：放在筛选条右侧，不再整宽占住首屏
  return <section className={css.lookup}><SearchField aria-label="查分销订阅编号" placeholder="查订阅编号（末 8 位）" value={raw} onChange={setRaw}/>{q && <div className={css.found}>{!valid ? <p>请输入 8 位十六进制尾号或完整编号。</p> : <QueryView query={query} isEmpty={rows=>rows.length===0} empty={<p>没有匹配的分销订阅</p>}>{rows=><ul>{rows.map(r=><li key={r.id}>{r.plan} · {r.label||'无备注'} · <code>{r.id}</code> · <a href={href('/users/list/'+r.owner)}>查看所属分销商</a></li>)}</ul>}</QueryView>}</div>}</section>
}

const STATUSES = ['active', 'suspended'] as const
type Filter = (typeof STATUSES)[number] | ''

export function Resellers() {
  const loc = useHashLocation()
  const filter: Filter = parseFilter(loc.query.get('status'), STATUSES)
  const [offset, setOffset] = useState(0)
  const list = useResellers(filter, offset)
  const toggle = useToggleReseller()
  const clear = useClearFilled()
  const [noting, setNoting] = useState<Reseller | null>(null)
  const [lining, setLining] = useState<Reseller | null>(null)
  const [pricing, setPricing] = useState<Reseller | null>(null)
  const [viewing, setViewing] = useState<Reseller | null>(null)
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
      <QueryView query={list} empty={null} shape="table">
        {(data) => (
          <Table<Reseller>
            label="分销商"
            boxed
            fixedLayout
            onRowClick={setViewing}
            rows={data.items}
            rowKey={(m) => m.user_id}
            empty={<div className={css.empty}>{filter ? '没有符合的分销商' : '还没有分销商：通过一条申请就会出现在这里'}</div>}
            columns={[
              {
                key: 'user',
                header: '分销商',
                render: (m) => {
                  const discount = memberDiscount(m.discount_bp, unified)
                  const limit = memberDailyLimit(m.daily_limit, unifiedSettings?.daily_limit)
                  return (
                    <span className={css.cell}>
                      {/* 常态不标，只标例外；标签固定在这一格右端，各行对齐 */}
                      <span className="tag-end">
                        <a className={css.main} href={href(`/users/list/${m.user_id}`)} title={m.email} onClick={(e) => e.stopPropagation()}>
                          {m.email || '已注销的用户'}
                        </a>
                        <span>{m.status === 'suspended' && <Tag tone="warn">已暂停</Tag>}</span>
                      </span>
                      {/* 品牌名接在邮箱下面（不单占一列，给卖出与收益腾地方）；没设就不写 */}
                      {m.brand_name && (
                        <span className={`${css.sub} ${css.clip}`} title={m.brand_name}>
                          {m.brand_name}
                        </span>
                      )}
                      <span className={`${css.sub} m-only`}>
                        {discount.value}（{discount.from}）· 每天 {limit.value}
                      </span>
                      <span className={`${css.sub} m-only`}>
                        卖出 {memberSold(m.sales).value} · 收益 {memberIncome(m.sales).value}
                      </span>
                    </span>
                  )
                },
              },
              {
                key: 'sold',
                header: '卖出',
                width: '96px',
                hideOnMobile: true,
                render: (m) => <Term {...memberSold(m.sales)} />,
              },
              {
                key: 'income',
                header: '收益',
                width: '128px',
                hideOnMobile: true,
                render: (m) => <Term {...memberIncome(m.sales)} />,
              },
              {
                key: 'discount',
                header: '折扣',
                width: '150px',
                hideOnMobile: true,
                render: (m) => <Term {...memberDiscount(m.discount_bp, unified)} />,
              },
              {
                key: 'limit',
                header: '每天上限',
                width: '96px',
                hideOnMobile: true,
                render: (m) => <Term {...memberDailyLimit(m.daily_limit, unifiedSettings?.daily_limit)} />,
              },
              {
                key: 'note',
                header: '后台备注',
                hideOnMobile: true,
                render: (m) => (
                  <span className={css.clip} title={m.note}>
                    {m.note || <span className={css.muted}>—</span>}
                  </span>
                ),
              },
              {
                key: 'actions',
                header: '',
                width: '96px',
                align: 'right',
                render: (m) => (
                  // 菜单浮层的点击照组件树冒泡，一起拦住，不触发整行的详情
                  <span className={css.acts} onClick={(e) => e.stopPropagation()}>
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
                        disabled: e.reason !== null || toggle.busy === m.user_id || clear.busy === m.user_id,
                        hint: e.reason ?? undefined,
                        onSelect: () => {
                          if (e.key === 'note') setNoting(m)
                          else if (e.key === 'lines') setLining(m)
                          else if (e.key !== 'toggle') void clear.run(m, e.key)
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
      <ResellerDetail reseller={viewing} onClose={() => setViewing(null)} />
      <NoteDialog key={`note-${noting?.user_id ?? ''}`} reseller={noting} onClose={() => setNoting(null)} />
      <LinesDialog key={`lines-${lining?.user_id ?? ''}`} reseller={lining} onClose={() => setLining(null)} />
      <DiscountDialog key={`discount-${pricing?.user_id ?? ''}`} reseller={pricing} unified={unifiedSettings} onClose={() => setPricing(null)} />
    </div>
  )
}

/** 生效值在上、来源在下：专属还是跟统一 */
function Term({ value, from }: { value: string; from: string }) {
  return (
    <span className={css.cell}>
      <span>{value}</span>
      {from && <span className={css.sub}>{from}</span>}
    </span>
  )
}

/** 点整行看的：分销商自己填、客户会看到的内容。没填的不列 */
function ResellerDetail({ reseller: m, onClose }: { reseller: Reseller | null; onClose: () => void }) {
  const filled = m !== null && (m.telegram_url !== '' || m.renew_url !== '' || m.custom_lines.length > 0 || m.tagline !== '' || m.intro !== '')
  return (
    <Modal
      open={m !== null}
      onClose={onClose}
      title={m?.email || '已注销的用户'}
      actions={
        <Button size="dialog" onClick={onClose}>
          关闭
        </Button>
      }
    >
      {m && (
        <div className={css.stack}>
          <KvList labelWidth={88}>
            <KvRow label="品牌名">{m.brand_name || '没设，客户看到的是套餐名'}</KvRow>
            <KvRow label="累计卖出">{soldDetail(m.sales.all)}</KvRow>
            <KvRow label="累计收益">{incomeDetail(m.sales.all)}</KvRow>
            <KvRow label="本月卖出">{soldDetail(m.sales.month)}</KvRow>
            <KvRow label="本月收益">{incomeDetail(m.sales.month)}</KvRow>
            {m.telegram_url && (
              <KvRow label="TG 群">
                <a href={m.telegram_url} target="_blank" rel="noopener noreferrer">
                  {m.telegram_url.replace(/^https:\/\//, '')}
                </a>
              </KvRow>
            )}
            {m.telegram_url && m.telegram_label && <KvRow label="加群按钮">{m.telegram_label}</KvRow>}
            {m.renew_url && (
              <KvRow label="续费链接">
                <a href={m.renew_url} target="_blank" rel="noopener noreferrer">
                  {m.renew_url.replace(/^https:\/\//, '')}
                </a>
              </KvRow>
            )}
            {m.custom_lines.length > 0 && (
              <KvRow label="自定义线路">
                <span className={css.lines}>{m.custom_lines.join('\n')}</span>
              </KvRow>
            )}
            {m.tagline && <KvRow label="简介">{m.tagline}</KvRow>}
            {m.intro && (
              <KvRow label="介绍">
                <span className={css.lines}>{m.intro}</span>
              </KvRow>
            )}
            {m.note && (
              <KvRow label="后台备注">
                <span className={css.lines}>{m.note}</span>
              </KvRow>
            )}
            <KvRow label="通过时间">{formatShortDateTime(m.approved_at)}</KvRow>
          </KvList>
          {!filled && <p className={css.sub}>还没填 TG 群、续费链接、自定义线路和介绍。</p>}
          {filled && m.status === 'suspended' && <p className={css.sub}>暂停期间，客户看不到 TG 群、续费链接和自定义线路。</p>}
        </div>
      )}
    </Modal>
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

/** 分销商自己填、客户看得到的内容里不合适的：后台只能清，不能代填 */
const CLEARS = {
  clearTg: { field: 'clear_telegram_url', what: 'TG 群链接，导入页不再显示加群' },
  clearRenew: { field: 'clear_renew_url', what: '续费链接，导入页不再显示「去续费」' },
  clearIntro: { field: 'clear_intro', what: '简介与介绍，导入页不再显示' },
} as const

/** 清掉上面的一项；分销商之后可以重新填，所以不撤销、不二次确认 */
function useClearFilled() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const [busy, setBusy] = useState<string | null>(null)
  const run = async (r: Reseller, key: keyof typeof CLEARS) => {
    setBusy(r.user_id)
    try {
      await api.request(`v1/resellers/${r.user_id}`, z.undefined(), { method: 'PATCH', body: { [CLEARS[key].field]: true } })
      toast(`已清掉 ${r.email} 的${CLEARS[key].what}`)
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
