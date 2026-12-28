import { copyText } from '../../../core/clipboard'
import { useMutation } from '@tanstack/react-query'
import { Add01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useState } from 'react'
import { failureText } from '../../../core/error-ref'
import { saveFile, toCsv } from '../../../core/download'
import { formatMoney } from '../../../core/format'
import { navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, FilterTabs, Menu, Modal, Pager, QueryView, Switch, Table, Tag, Time, useToast } from '../../../ui'
import { BulkAction, BulkBar, PageActions } from '../../kit'
import { runBulk } from '../users/row-actions'
import { COUPON_BULK_LABEL, couponBulkPlan, couponCodesText, couponOutcomeText, couponRowEntries, type CouponBulkKind, type CouponRowKey } from './coupon-actions'
import { CouponFormModal, type BatchResult } from './CouponForm'
import local from './Coupons.module.css'
import css from './marketing.module.css'
import {
  couponBatchLabel,
  couponPeriodLabel,
  couponState,
  couponUnusable,
  discountLabel,
  planScopeLabel,
  usage,
} from './logic'
import { useCoupons, useFailure, useInvalidateMarketing, usePlanCatalog, useRedemptions } from './queries'
import { okResponse, type Coupon, type Plan } from './schemas'

const PAGE = 50
type Mode = 'all' | 'active' | 'paused'

export function Coupons({ rest }: { rest: string[] }) {
  const toast = useToast()
  const loc = useHashLocation()
  const selectedId = rest[0] ?? null

  const statusParam = loc.query.get('status')
  const mode: Mode = statusParam === 'active' || statusParam === 'paused' ? statusParam : 'all'

  const [offset, setOffset] = useState(0)
  const [formModal, setFormModal] = useState<null | 'one' | 'batch'>(null)
  const [batch, setBatch] = useState<BatchResult | null>(null)
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  const [busy, setBusy] = useState(false)
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()

  const list = useCoupons({ ...(mode === 'all' ? {} : { status: mode }), limit: PAGE, offset })
  const catalog = usePlanCatalog()
  const plans = catalog.isSuccess ? catalog.data : undefined

  const pickMode = (next: Mode) => {
    setOffset(0)
    setPicked(new Set())
    navigate('/marketing/coupons', {
      query: next === 'all' ? {} : { status: next },
      replace: true,
    })
  }

  const openDetail = (id: string) => {
    navigate(`/marketing/coupons/${id}`, {
      query: mode === 'all' ? {} : { status: mode },
    })
  }

  const closeDetail = () => {
    navigate('/marketing/coupons', {
      query: mode === 'all' ? {} : { status: mode },
    })
  }

  const selectedCoupon = list.data?.coupons.find((c) => c.id === selectedId) ?? null
  const pickedRows = (list.data?.coupons ?? []).filter((c) => picked.has(c.id))
  // 批量条只给一个主按钮：排在前面、对选中的券能做的那个
  const primaryKind = (['enable', 'disable'] as const).find((k) => couponBulkPlan(pickedRows, k).todo.length > 0)

  const bulk = async (kind: CouponBulkKind) => {
    const plan = couponBulkPlan(pickedRows, kind)
    if (plan.todo.length === 0) return
    setBusy(true)
    try {
      const outcome = await runBulk(
        plan.todo,
        async (c) => {
          await api.post(`v1/coupons/${c.id}/status`, okResponse, { body: { status: kind === 'enable' ? 'active' : 'paused' } })
        },
        (c) => c.code,
        (e) => failureText(e, '失败'),
      )
      const sum = couponOutcomeText(kind, outcome, plan.skipped.length)
      toast(sum.text, sum.tone)
      setPicked(new Set())
      void invalidate()
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  const copyCodes = async (rows: readonly Coupon[]) => {
    if (await copyText(couponCodesText(rows))) toast(`已复制 ${rows.length} 个优惠码`)
    else toast('复制失败，请手动选择复制', 'danger')
  }

  const runRow = (c: Coupon, key: CouponRowKey) => {
    if (key === 'detail') openDetail(c.id)
    else if (key === 'copy') void copyCodes([c])
    else {
      void api
        .post(`v1/coupons/${c.id}/status`, okResponse, { body: { status: key === 'enable' ? 'active' : 'paused' } })
        .then(() => {
          toast(key === 'enable' ? `${c.code} 已启用` : `${c.code} 已停用`)
          void invalidate()
        })
        .catch((e: unknown) => fail(e))
    }
  }

  return (
    <div className={local.container}>
      <FilterTabs<Mode>
        label="按状态筛选"
        value={mode}
        onChange={pickMode}
        items={[
          { value: 'all', label: '全部' },
          { value: 'active', label: '启用中' },
          { value: 'paused', label: '已停用' },
        ]}
      />

      {picked.size > 0 && (
        <BulkBar count={picked.size} onClear={() => setPicked(new Set())}>
          {(['enable', 'disable'] as const).map((k) => (
            <BulkAction key={k} primary={k === primaryKind} busy={busy} onClick={() => void bulk(k)} disabled={couponBulkPlan(pickedRows, k).todo.length === 0}>
              批量{COUPON_BULK_LABEL[k]}
            </BulkAction>
          ))}
          <BulkAction onClick={() => void copyCodes(pickedRows)}>复制优惠码</BulkAction>
        </BulkBar>
      )}

      <QueryView query={list} empty={null}>
        {(data) => {
          return (
            <Table<Coupon>
              label="优惠券"
              boxed
              rows={data.coupons}
              rowKey={(c) => c.id}
              onRowClick={(c) => openDetail(c.id)}
              selection={{ selected: picked, onChange: (next) => setPicked(next as Set<string>) }}
              rowClassName={(c) => (couponUnusable(c, new Date()) ? local.dimRow : undefined)}
              empty={
                <div className={local.empty}>
                  {mode === 'all' ? '还没有优惠券' : mode === 'active' ? '没有启用中的优惠券' : '没有已停用的优惠券'}
                </div>
              }
              columns={[
                {
                  key: 'code',
                  header: '优惠码',
                  render: (c) => {
                    const batchLabel = couponBatchLabel(c)
                    return (
                      <span className={local.codeCell}>
                        <span className={local.codeMain}>{c.code}</span>
                        {batchLabel && <span className={local.codeSub}>{batchLabel}</span>}
                        {/* 手机上隐藏了优惠、使用与有效期三列，挪到这里一行（改前优惠列在 375 宽只剩 18 px，被挤成 4 行） */}
                        <span className={`${local.codeSub} m-only`}>
                          {discountLabel(c)} · {usage(c).label} · {couponPeriodLabel(c, new Date()).short}
                        </span>
                      </span>
                    )
                  },
                },
                { key: 'discount', header: '优惠', hideOnMobile: true, render: (c) => <span className={local.w130}>{discountLabel(c)}</span> },
                {
                  key: 'plans',
                  header: '适用套餐',
                  hideOnMobile: true,
                  fill: true,
                  render: (c) => <span className={local.cellDim}>{planScopeLabel(c.applicable_plan_ids, plans)}</span>,
                },
                { key: 'usage', header: '使用', align: 'right', hideOnMobile: true, render: (c) => <span className={`${local.numCell} ${local.w96}`}>{usage(c).label}</span> },
                {
                  key: 'period',
                  header: '有效期',
                  hideOnMobile: true,
                  render: (c) => {
                    const period = couponPeriodLabel(c, new Date())
                    return (
                      <span title={period.full} className={`${local.cellDim} ${local.w130}`}>
                        {period.short}
                      </span>
                    )
                  },
                },
                { key: 'enabled', header: '启用', align: 'right', render: (c) => <CouponToggle coupon={c} /> },
                {
                  key: 'actions',
                  header: '',
                  // 最窄只放「⋯」；宽屏多一个「详情」时按内容撑开
                  width: '48px',
                  align: 'right',
                  render: (c) => <CouponMenu coupon={c} run={runRow} />,
                },
              ]}
              footer={data.total > PAGE ? <Pager inline total={data.total} limit={PAGE} offset={offset} onChange={setOffset} /> : undefined}
            />
          )
        }}
      </QueryView>

      <PageActions>
        <Button onClick={() => setFormModal('batch')}>批量生成</Button>
        <Button variant="primary" icon={Add01Icon} onClick={() => setFormModal('one')}>
          新建
        </Button>
      </PageActions>

      <CouponFormModal
        open={formModal}
        plans={plans}
        onClose={() => setFormModal(null)}
        onCreated={(result) => {
          setFormModal(null)
          if ('codes' in result) setBatch(result)
          else toast(`优惠券 ${result.code} 已创建`)
        }}
      />

      <CouponDetailModal id={selectedId} coupon={selectedCoupon} plans={plans} onClose={closeDetail} />

      <BatchResultModal result={batch} onClose={() => setBatch(null)} />
    </div>
  )
}

/** 行末「详情」+「⋯」：点它们不进详情行（点击与按键都拦在这一格里）；「详情」直接露出来（2026-11-10 第 3 批），菜单里不再重复 */
function CouponMenu({ coupon: c, run }: { coupon: Coupon; run: (c: Coupon, key: CouponRowKey) => void }) {
  return (
    <span className={local.rowActs} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
      <button type="button" className={local.rowLink} onClick={() => run(c, 'detail')}>
        详情
      </button>
      <Menu
        label={`${c.code} 的操作`}
        triggerLabel={`${c.code} 的操作`}
        triggerClassName={local.menuTrigger}
        trigger={<span aria-hidden="true">⋯</span>}
        align="end"
        entries={couponRowEntries(c)
          .filter((e) => e.key !== 'detail')
          .map((e) => ({ kind: 'item' as const, key: e.key, label: e.label, disabled: e.reason !== null, hint: e.reason ?? undefined, onSelect: () => run(c, e.key) }))}
      />
    </span>
  )
}

/** 「启用」列：可切换状态给开关（乐观显示，pending 时禁用），否则给灰标签 */
function CouponToggle({ coupon: c }: { coupon: Coupon }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()
  const state = couponState(c.status)

  const toggle = useMutation({
    mutationFn: (next: 'active' | 'paused') => api.post(`v1/coupons/${c.id}/status`, okResponse, { body: { status: next } }),
    onSuccess: (_, next) => {
      toast(next === 'active' ? `${c.code} 已启用` : `${c.code} 已停用`)
      void invalidate()
    },
    onError: (error) => fail(error),
  })

  // 点开关不要触发整行打开详情
  return (
    <span className={local.toggleCell} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
      {state.switchable ? (
        <Switch
          aria-label={`${state.on ? '停用' : '启用'} ${c.code}`}
          checked={toggle.isPending ? toggle.variables === 'active' : state.on}
          disabled={toggle.isPending}
          onChange={() => toggle.mutate(state.on ? 'paused' : 'active')}
        />
      ) : (
        state.tag && <Tag tone={state.tag.tone}>{state.tag.label}</Tag>
      )}
    </span>
  )
}

function CouponDetailModal({
  id,
  coupon,
  plans,
  onClose,
}: {
  id: string | null
  coupon: Coupon | null
  plans: readonly Plan[] | undefined
  onClose: () => void
}) {
  const redemptions = useRedemptions(id)

  if (!id) return null

  if (!coupon) {
    return (
      <Modal
        open={true}
        onClose={onClose}
        size={520}
        title="优惠券详情"
        actions={
          <Button size="dialog" onClick={onClose}>
            关闭
          </Button>
        }
      >
        <div className={local.empty}>这张券不在当前列表里</div>
      </Modal>
    )
  }

  const use = usage(coupon)
  const period = couponPeriodLabel(coupon, new Date())

  return (
    <Modal
      open={true}
      onClose={onClose}
      size={520}
      title={coupon.code}
      subtitle={coupon.name !== coupon.code ? coupon.name : undefined}
      actions={
        <Button size="dialog" onClick={onClose}>
          关闭
        </Button>
      }
    >
      <div className={css.stack}>
        <div className={local.section}>规则</div>
        <div className={local.summaryRow}>
          <span className={local.summaryLabel}>优惠</span>
          <span className={local.summaryValue}>{discountLabel(coupon)}</span>
        </div>
        <div className={local.summaryRow}>
          <span className={local.summaryLabel}>适用套餐</span>
          <span className={local.summaryValue}>{planScopeLabel(coupon.applicable_plan_ids, plans)}</span>
        </div>
        <div className={local.summaryRow}>
          <span className={local.summaryLabel}>使用</span>
          <span className={`${local.summaryValue} ${local.summaryValueMono}`}>{use.label}</span>
        </div>
        <div className={local.summaryRow}>
          <span className={local.summaryLabel}>有效期</span>
          <span className={`${local.summaryValue} ${local.summaryValueMono}`}>{period.full}</span>
        </div>

        <div className={local.section}>兑换记录（最近 200 条）</div>
        <QueryView
          query={redemptions}
          rows={3}
          empty={<div className={local.logNote}>还没有人用过这张券。</div>}
        >
          {(rows) =>
            rows.map((r, i) => (
              <div key={`${r.order_no}-${r.at}-${i}`} className={local.summaryRow}>
                <span className={local.summaryLabel}>{r.email}</span>
                <span className={local.summaryValueMuted}>
                  <span className={r.reverted ? local.reverted : undefined}>−{formatMoney(r.discount)}</span>
                  {r.reverted && ' 已回滚'}
                  {' · '}
                  <Time at={r.at} variant="absolute" />
                </span>
              </div>
            ))
          }
        </QueryView>
      </div>
    </Modal>
  )
}

function BatchResultModal({ result, onClose }: { result: BatchResult | null; onClose: () => void }) {
  const download = () => {
    if (!result) return
    const safe = result.name.replace(/[\\/:*?"<>|\s]+/g, '-')
    saveFile(toCsv([['优惠码'], ...result.codes.map((code) => [code])]), `coupons-${safe}.csv`)
  }
  return (
    <Modal
      open={result !== null}
      onClose={onClose}
      title={result ? `「${result.name}」已生成 ${result.count} 张` : ''}
      actions={
        <>
          <Button size="dialog" onClick={onClose}>
            关闭
          </Button>
          <Button size="dialog" variant="primary" onClick={download} data-autofocus="">
            下载 CSV
          </Button>
        </>
      }
    >
      {result && (
        <div className={css.stack}>
          <div className={css.muted}>列表里这批券的码旁会显示活动名称，按它辨认同一批。</div>
          <div className={local.sample}>
            {result.codes.slice(0, 12).map((code) => (
              <span key={code}>{code}</span>
            ))}
            {result.codes.length > 12 && <span className={local.faint}>… 共 {result.codes.length} 张，完整清单请下载</span>}
          </div>
        </div>
      )}
    </Modal>
  )
}
