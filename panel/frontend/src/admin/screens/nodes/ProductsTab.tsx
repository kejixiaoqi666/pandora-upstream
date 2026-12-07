// 独立节点商品：把一个节点上架成商品，用户在用户端买了加进自己的订阅线路。
// 价格四档（月 / 季 / 半年 / 年）；可单独暂停新购或续费；下架后不能再买，已购的照常到期。
// 两处用：套餐列表的「独立节点」页签（不给 planId，筛选条与「新建」和套餐共用，12-06 起切页签不再换一套布局）；套餐详情的「独立节点商品」页签（给 planId）。
import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Checkbox, ConfirmModal, Empty, Input, Menu, QueryView, Select, Table, Tag, TextArea, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { EmptyArt, PageActions } from '../../kit'
import { usePlans } from '../plans/api'
import { TIERS } from '../plans/model'
import p from '../plans/Plans.module.css'
import { ActionModal } from '../users/dialogs'
import css from './nodes.module.css'
import {
  createProductBody,
  emptyProductForm,
  filterProducts,
  patchProductBody,
  PRODUCT_DESC_MAX,
  PRODUCT_KEY,
  PRODUCT_NAME_MAX,
  productFormErrors,
  productFormFrom,
  productPriceChips,
  productSchema,
  productState,
  sellableNodes,
  trafficText,
  useProducts,
  type Product,
  type ProductForm,
} from './products'
import { useNodes } from './queries'

/**
 * 给 planId：套餐详情里只管挂在这个套餐下的商品，「上架节点商品」在表的右上方。
 * 不给：套餐列表的「独立节点」页签，列出全部商品，按 filter 搜索与筛选（筛选条由套餐列表画），「新建」进外框页头；新建的不挂套餐。
 */
export function ProductsTab({ planId, filter, onShowAll }: { planId?: string; filter?: { q: string; status: string }; onShowAll?: () => void }) {
  const q = useProducts(planId)
  const [editing, setEditing] = useState<Product | 'new' | null>(null)
  const [archiving, setArchiving] = useState<Product | null>(null)
  const createLabel = planId ? '上架节点商品' : '新建'
  const create = (
    <Button variant="primary" icon={PlusSignIcon} onClick={() => setEditing('new')}>
      {createLabel}
    </Button>
  )
  return (
    <>
      {planId ? <div className={p.createRow}>{create}</div> : <PageActions>{create}</PageActions>}
      <QueryView
        query={q}
        rows={4}
        isEmpty={(d) => d.products.length === 0}
        empty={<Empty bare icon={<EmptyArt module="plans" />} title="还没有节点商品" description={`点「${createLabel}」，选一个节点、定价后用户就能在用户端「独立节点」里买到`} />}
      >
        {(data) => {
          const rows = filter ? filterProducts(data.products, filter) : data.products
          const hidden = filter ? filterProducts(data.products, { q: filter.q, status: 'all' }).length - rows.length : 0
          return (
            <>
              {rows.length === 0 ? <Empty bare title="没有匹配的商品" description="换个筛选条件，或点「新建」" /> : <ProductTable rows={rows} showScope={!planId} onEdit={setEditing} onArchive={setArchiving} />}
              {hidden > 0 && onShowAll && (
                <button type="button" className={p.hiddenHint} onClick={onShowAll}>
                  另有 {hidden} 个已下架的商品，点这里看全部
                </button>
              )}
            </>
          )
        }}
      </QueryView>
      {editing !== null && <ProductModal planId={planId} product={editing === 'new' ? null : editing} products={q.data?.products ?? []} onClose={() => setEditing(null)} />}
      <ArchiveModal product={archiving} onClose={() => setArchiving(null)} />
    </>
  )
}

/** 列与套餐表对齐（名称｜价格 200｜额度 200｜…｜编辑 ⋯ 96），切页签时前三列不跳；正常在售不写状态，只在名称旁标例外 */
function ProductTable({ rows, showScope, onEdit, onArchive }: { rows: readonly Product[]; showScope: boolean; onEdit: (r: Product) => void; onArchive: (r: Product) => void }) {
  return (
    <Table
      boxed
      overflowVisible
      fixedLayout
      label="独立节点商品"
      rowKey={(r) => r.id}
      rows={rows}
      onRowClick={(r) => (r.status === 'active' ? onEdit(r) : undefined)}
      columns={[
        {
          key: 'name',
          header: '名称',
          render: (r) => {
            const s = productState(r)
            return (
              <span className={p.cellName}>
                <span className="tag-end">
                  <span className={p.nameText} title={r.name}>
                    {r.name}
                  </span>
                  <span>{s && <Tag tone={s.tone}>{s.label}</Tag>}</span>
                </span>
                {/* 手机上价格列收起，主价挪到这里（同套餐表） */}
                <span className={`${p.subText} m-only`}>{productPriceChips(r)[0]}</span>
              </span>
            )
          },
        },
        {
          key: 'prices',
          header: '价格',
          width: '200px',
          hideOnMobile: true,
          render: (r) => {
            const chips = productPriceChips(r)
            return (
              <span className={p.nowrap} title={chips.join('　')}>
                {chips[0]}
                {chips.length > 1 && <span className={p.moreText}> · 共 {chips.length} 档</span>}
              </span>
            )
          },
        },
        { key: 'traffic', header: '额度', width: '200px', hideOnMobile: true, render: (r) => <span className={p.nowrap}>{trafficText(r.traffic_bytes)}</span> },
        {
          key: 'node',
          header: '节点',
          hideOnMobile: true,
          render: (r) => (
            <span className={p.ellipsisBlock} title={r.node_name}>
              {r.node_name}
            </span>
          ),
        },
        ...(showScope ? [{ key: 'plan', header: '卖给', width: '160px', hideOnMobile: true, render: (r: Product) => <PlanScope planId={r.plan_id} /> }] : []),
        {
          key: 'op',
          header: '',
          width: '96px',
          align: 'right',
          render: (r) =>
            r.status === 'active' ? (
              <span className={p.rowActs} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
                <button type="button" className={p.rowLink} onClick={() => onEdit(r)}>
                  编辑
                </button>
                <Menu
                  label={`${r.name}的操作`}
                  triggerLabel={`${r.name}的操作`}
                  triggerClassName={p.menuTrigger}
                  trigger={<span aria-hidden="true">⋯</span>}
                  align="end"
                  entries={[{ kind: 'item', key: 'archive', label: '下架…', onSelect: () => onArchive(r) }]}
                />
              </span>
            ) : null,
        },
      ]}
    />
  )
}

/** 「卖给」列：不挂套餐写「有套餐的用户」，挂了写套餐名（套餐列表与套餐页共用缓存，取不到时写「指定套餐」） */
function PlanScope({ planId }: { planId: string | null }) {
  const plans = usePlans()
  if (planId === null) return <span className={css.faint}>有套餐的用户</span>
  const name = plans.data?.find((x) => x.id === planId)?.name
  return <span className={css.faint}>{name ? `「${name}」用户` : '指定套餐用户'}</span>
}

function useInvalidateProducts() {
  const client = useQueryClient()
  return () => client.invalidateQueries({ queryKey: PRODUCT_KEY })
}

function ProductModal({ planId, product, products, onClose }: { planId?: string; product: Product | null; products: readonly Product[]; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateProducts()
  const nodes = useNodes()
  const creating = product === null
  const [form, setForm] = useState<ProductForm>(() => (product ? productFormFrom(product) : emptyProductForm()))
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const set = (patch: Partial<ProductForm>, ...clear: string[]) => {
    setForm((f) => ({ ...f, ...patch }))
    if (clear.length) setErrors((e) => Object.fromEntries(Object.entries(e).map(([k, v]) => [k, clear.includes(k) ? '' : v])))
  }
  const choices = sellableNodes(nodes.data?.nodes ?? [], products, planId)

  const close = () => {
    intent.reset()
    onClose()
  }
  const submit = async () => {
    const local = productFormErrors(form, creating)
    if (Object.keys(local).length) return setErrors(local)
    setBusy(true)
    try {
      const body = creating ? createProductBody(form, planId) : patchProductBody(form, product.row_version)
      const r = creating
        ? await api.post('v1/node-products', productSchema, { body, idempotencyKey: intent.keyFor(body) })
        : await api.request(`v1/node-products/${encodeURIComponent(product.id)}`, productSchema, { method: 'PATCH', body, idempotencyKey: intent.keyFor([product.id, body]) })
      intent.reset()
      toast(creating ? `已上架「${r.name}」` : `已保存「${r.name}」`)
      void invalidate()
      onClose()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open title={creating ? '上架节点商品' : '编辑节点商品'} busy={busy} confirm={creating ? '确认上架' : '保存'} onCancel={close} onConfirm={() => void submit()}>
      {creating ? (
        <Select
          label="节点"
          value={form.nodeId}
          onChange={(e) => set({ nodeId: e.target.value }, 'node_id')}
          options={[{ value: '', label: choices.length ? '请选择…' : '先在节点列表打开独立售卖' }, ...choices.map((n) => ({ value: n.id, label: n.display_name || n.name }))]}
          error={errors.node_id || undefined}
        />
      ) : (
        <p className={css.faint}>节点：{product.node_name}（上架后不能换节点；要换请下架后重新上架）</p>
      )}
      {/* 谁能买：列表页原来常驻两行说明，12-06 挪到这里——上架时才会问「卖给谁」 */}
      {creating && (
        <p className={css.faint}>
          {planId
            ? '只卖给本套餐的用户：买家要持有本套餐且正在生效。节点单独计流量、不扣套餐；不能赠送，不自动退款。'
            : '不挂套餐：持有任一生效套餐（一次性也算）的用户都能买，套餐过期或流量用完，商品到期前仍能用。只卖给某个套餐的用户，到该套餐详情里上架。'}
        </p>
      )}
      <Input label="商品名称" value={form.name} maxLength={PRODUCT_NAME_MAX} onChange={(e) => set({ name: e.target.value }, 'name')} error={errors.name || undefined} hint="用户看到的名字，别写内部地址" />
      <TextArea label="说明" rows={3} value={form.description} maxLength={PRODUCT_DESC_MAX} onChange={(e) => set({ description: e.target.value }, 'description')} error={errors.description || undefined} hint="选填，例如适合什么用途" />
      {TIERS.map((t) => (
        <Input
          key={t.key}
          label={`${t.label}（元）`}
          placeholder="不卖"
          inputMode="decimal"
          mono
          value={form.tiers[t.key]}
          onChange={(e) => set({ tiers: { ...form.tiers, [t.key]: e.target.value } }, `price_${t.key}`, 'prices')}
          error={errors[`price_${t.key}`] || undefined}
        />
      ))}
      {errors.prices && <p role="alert">{errors.prices}</p>}
      <Checkbox label="允许新购" checked={form.allowNew} onChange={(e) => set({ allowNew: e.target.checked })} />
      <Checkbox label="允许续费" checked={form.allowRenewal} onChange={(e) => set({ allowRenewal: e.target.checked })} />
      <Input
        label="每月流量（GB）"
        inputMode="numeric"
        mono
        value={form.trafficGb}
        onChange={(e) => set({ trafficGb: e.target.value }, 'traffic_bytes')}
        error={errors.traffic_bytes || undefined}
        hint={creating ? '按购买日每月清零；0 为不限' : '0 为不限；已买的本月不变'}
      />
      <Input label="排序" inputMode="numeric" mono value={form.sortOrder} onChange={(e) => set({ sortOrder: e.target.value }, 'sort_order')} error={errors.sort_order || undefined} hint="数字小的排前面" />
    </ActionModal>
  )
}

/** 下架不可撤销：长按确认（xiaobai 12-06 定）。错误留在确认框里，成功才关框 */
function ArchiveModal({ product, onClose }: { product: Product | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateProducts()
  const submit = async (p: Product) => {
    const body = { row_version: p.row_version }
    try {
      await api.post(`v1/node-products/${encodeURIComponent(p.id)}/archive`, productSchema, { body, idempotencyKey: intent.keyFor([p.id, body]) })
      intent.reset()
      toast(`已下架「${p.name}」`)
    } catch (e) {
      fail(e, { intent })
    } finally {
      void invalidate()
      onClose()
    }
  }
  // 高风险（停卖、影响后付款的订单）：后台外框把 tone="danger" 的确认键换成长按「按住下架」（ui/Modal 的 HoldDangerConfirms）
  return (
    <ConfirmModal
      open={product !== null}
      title={`下架「${product?.name ?? ''}」？`}
      body="用户不能再买或续费；已经买了的用户照常用到期。下架前已下单、下架后才付款的订单不会开通，钱会转进用户余额。"
      confirmLabel="确认下架"
      tone="danger"
      onConfirm={() => (product ? submit(product) : undefined)}
      onCancel={onClose}
    />
  )
}
