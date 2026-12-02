// 「独立节点商品」页签：把一个节点上架成商品，用户在门户买了加进自己的订阅线路。
// 价格四档（月 / 季 / 半年 / 年）；可单独暂停新购或续费；下架后不能再买，已购的照常到期。
import { PlusSignIcon } from '@hugeicons/core-free-icons'
import { useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Checkbox, Empty, Input, QueryView, Select, Table, Tag, TextArea, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { SectionTitle } from '../../kit'
import { usePlans } from '../plans/api'
import { TIERS } from '../plans/model'
import { ActionModal } from '../users/dialogs'
import css from './nodes.module.css'
import {
  createProductBody,
  emptyProductForm,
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

/** 给 planId：套餐详情里只管挂在这个套餐下的商品；不给：节点页列出全部商品，新建的不挂套餐 */
export function ProductsTab({ planId }: { planId?: string }) {
  const q = useProducts(planId)
  const [editing, setEditing] = useState<Product | 'new' | null>(null)
  const [archiving, setArchiving] = useState<Product | null>(null)
  return (
    <div className={css.stack}>
      <SectionTitle action={<Button variant="primary" icon={PlusSignIcon} onClick={() => setEditing('new')}>上架节点商品</Button>}>独立节点商品</SectionTitle>
      <div className={css.faint}>
        {planId
          ? '把节点单独卖给本套餐的用户：买家需持有本套餐且正在生效，付款后节点加进他自己的订阅，到期自动消失；不能赠送，不自动退款。'
          : '全部独立节点商品。在这里上架的不挂套餐：持有任一生效套餐（一次性也算）的用户都能买；买了之后订阅套餐过期，商品到期前仍能用。只卖给某个套餐的用户，请到该套餐详情里上架。'}
      </div>
      <QueryView
        query={q}
        rows={4}
        isEmpty={(d) => d.products.length === 0}
        empty={<Empty title="还没有节点商品" description="点「上架节点商品」，选一个节点、定价后用户就能在门户「独立节点」里买到。" />}
      >
        {(data) => (
          <Table
            boxed
            label="独立节点商品"
            rowKey={(r) => r.id}
            rows={data.products}
            columns={[
              {
                key: 'name',
                header: '商品',
                render: (r) => (
                  <>
                    <strong>{r.name}</strong>
                    <div className={css.faint}>节点：{r.node_name}</div>
                  </>
                ),
              },
              ...(planId
                ? []
                : [
                    {
                      key: 'plan',
                      header: '卖给',
                      width: '160px',
                      hideOnMobile: true,
                      render: (r: Product) => <PlanScope planId={r.plan_id} />,
                    },
                  ]),
              {
                key: 'state',
                header: '状态',
                width: '120px',
                render: (r) => {
                  const s = productState(r)
                  return <Tag tone={s.tone}>{s.label}</Tag>
                },
              },
              {
                key: 'prices',
                header: '价格',
                render: (r) => (
                  <>
                    <span className={css.faint}>{productPriceChips(r).join(' · ')}</span>
                    <div className={css.faint}>{trafficText(r.traffic_bytes)}</div>
                  </>
                ),
              },
              {
                key: 'sales',
                header: '销售',
                width: '150px',
                hideOnMobile: true,
                render: (r) => <span className={css.faint}>{`新购${r.allow_new_purchase ? '开' : '关'} · 续费${r.allow_renewal ? '开' : '关'}`}</span>,
              },
              {
                key: 'op',
                header: '',
                width: '140px',
                align: 'right',
                render: (r) =>
                  r.status === 'active' ? (
                    <>
                      <Button size="sm" variant="link" onClick={() => setEditing(r)}>
                        编辑
                      </Button>
                      <Button size="sm" variant="link" onClick={() => setArchiving(r)}>
                        下架
                      </Button>
                    </>
                  ) : null,
              },
            ]}
            footer={<span>共 {data.products.length} 个</span>}
          />
        )}
      </QueryView>
      {editing !== null && <ProductModal planId={planId} product={editing === 'new' ? null : editing} products={q.data?.products ?? []} onClose={() => setEditing(null)} />}
      <ArchiveModal product={archiving} onClose={() => setArchiving(null)} />
    </div>
  )
}

/** 「卖给」列：不挂套餐写「任一订阅用户」，挂了写套餐名（套餐列表与套餐页共用缓存，取不到时写「指定套餐」） */
function PlanScope({ planId }: { planId: string | null }) {
  const plans = usePlans()
  if (planId === null) return <span className={css.faint}>任一订阅用户</span>
  const name = plans.data?.find((p) => p.id === planId)?.name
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
      <Input label="商品名称" value={form.name} maxLength={PRODUCT_NAME_MAX} onChange={(e) => set({ name: e.target.value }, 'name')} error={errors.name || undefined} hint="用户在门户看到的名字，不要写节点内部的名称或地址" />
      <TextArea label="说明" rows={3} value={form.description} maxLength={PRODUCT_DESC_MAX} onChange={(e) => set({ description: e.target.value }, 'description')} error={errors.description || undefined} hint="选填，例如适合什么用途" />
      <p className={css.faint}>价格（元，留空表示不开这一档）</p>
      {TIERS.map((t) => (
        <Input
          key={t.key}
          label={t.label}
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
        hint="这个节点单独计流量，不扣套餐；按购买日每月清零，用完只停这个节点。填 0 表示不限。改了以后新买和续费按新值"
      />
      <Input label="排序" inputMode="numeric" mono value={form.sortOrder} onChange={(e) => set({ sortOrder: e.target.value }, 'sort_order')} error={errors.sort_order || undefined} hint="数字小的排前面" />
    </ActionModal>
  )
}

function ArchiveModal({ product, onClose }: { product: Product | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateProducts()
  const [busy, setBusy] = useState(false)
  const submit = async () => {
    if (!product) return
    setBusy(true)
    try {
      const body = { row_version: product.row_version }
      await api.post(`v1/node-products/${encodeURIComponent(product.id)}/archive`, productSchema, { body, idempotencyKey: intent.keyFor([product.id, body]) })
      intent.reset()
      toast(`已下架「${product.name}」`)
      void invalidate()
      onClose()
    } catch (e) {
      fail(e, { intent })
      void invalidate()
    } finally {
      setBusy(false)
    }
  }
  return (
    <ActionModal open={product !== null} title="下架节点商品" busy={busy} confirm="确认下架" tone="danger" onCancel={onClose} onConfirm={() => void submit()}>
      <p>
        下架「{product?.name}」后用户不能再买或续费；已经买了的用户照常用到期。下架前已下单、下架后才付款的订单不会开通，钱会转进用户余额。
      </p>
    </ActionModal>
  )
}
