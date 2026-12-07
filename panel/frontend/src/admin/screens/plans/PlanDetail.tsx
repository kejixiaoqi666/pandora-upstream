import { ProductsTab } from '../nodes/ProductsTab'
import { QueryView, Tag } from '../../../ui'
import { DetailPage, SectionTitle, SideFact, SideFacts, StatusBanner } from '../../kit'
import { usePlan } from './queries'
import css from './Detail.module.css'
import { PlanEditForm } from './PlanEditForm'
import { PlanPreview } from './PlanPreview'
import { previewFromPlan } from './preview-model'
import { basicFacts, DETAIL_TABS, planBanner, PLAN_STATUS_VIEW, planSubtitle, type DetailTab } from './logic'

/** 套餐详情整页（样稿 .dpage）：地址 /plans/<id>[/nodes]，返回链接与页签由外层的 index.tsx 给 */
export function PlanDetailPage({
  id,
  tab,
  back,
  onTab,
}: {
  id: string
  tab: DetailTab
  back: { href: string; label: string }
  onTab: (t: DetailTab) => void
}) {
  const detail = usePlan(id)
  const plan = detail.data

  // 数据没回来（加载中 / 出错 / 404）：只画骨架，「不存在或已删除」与重试交给 QueryView
  if (!plan) {
    return (
      <DetailPage back={back} title="套餐">
        <QueryView query={detail} rows={6} empty={null}>
          {() => null}
        </QueryView>
      </DetailPage>
    )
  }

  const banner = planBanner(plan)

  return (
    <DetailPage
      back={back}
      title={plan.name}
      meta={
        <>
          {/* 已发布是常态不写（12-06 减法），只标草稿 */}
          {plan.status === 'draft' && <Tag tone={PLAN_STATUS_VIEW.draft.tone}>{PLAN_STATUS_VIEW.draft.label}</Tag>}
          {plan.recommended && <Tag tone="neutral">推荐</Tag>}
          <span>{planSubtitle(plan)}</span>
        </>
      }
      tabs={{ label: '套餐详情', items: DETAIL_TABS.map((t) => ({ value: t.value, label: t.label })), value: tab, onChange: onTab }}
      side={
        <div className={css.stack}>
          <SectionTitle>用户端预览</SectionTitle>
          <PlanPreview data={previewFromPlan(plan)} />
          <SideFacts label="基本资料">
            {basicFacts(plan).map((f) => (
              <SideFact key={f.k} label={f.k}>
                <span className={f.mono ? css.mono : undefined}>{f.v}</span>
                {f.hint && <span className={css.muted}> · {f.hint}</span>}
              </SideFact>
            ))}
          </SideFacts>
        </div>
      }
    >
      {banner && <StatusBanner tone={banner.tone} title={banner.title} body={banner.body} />}
      {tab === 'overview' && <PlanEditForm key={plan.id} plan={plan} />}
      {tab === 'nodes' && <ProductsTab planId={plan.id} />}
    </DetailPage>
  )
}
