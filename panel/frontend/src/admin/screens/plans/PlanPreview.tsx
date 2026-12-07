import { RichText } from '../../../ui'
import type { PlanPreviewData } from './preview-model'
import css from './PlanPreview.module.css'

/** 用户端卡片的文字版预览：名称、说明、一句话价格、各周期价格、额度与权限组 */
export function PlanPreview({ data }: { data: PlanPreviewData }) {
  return (
    <div className={css.card} role="group" aria-label="用户端卡片预览">
      <div className={css.head}>
        <span className={data.titleEmpty ? css.titleEmpty : css.title}>{data.title}</span>
        {data.recommended && <span className={css.tag}>推荐</span>}
      </div>
      {data.description && <RichText source={data.description} className={css.desc} />}
      <div className={css.headline}>{data.headline}</div>
      {data.cycles.length > 1 && (
        <div className={css.cycles}>
          {data.cycles.map((c) => (
            <span key={c} className={css.cycle}>
              {c}
            </span>
          ))}
        </div>
      )}
      <ul className={css.facts}>
        {data.facts.map((f) => (
          <li key={f}>{f}</li>
        ))}
      </ul>
    </div>
  )
}
