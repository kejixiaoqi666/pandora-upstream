import { regionLabel } from '../core/format'
import { cx } from './cx'
import spriteUrl from './flags/sprite.svg?url'
import { Hint } from './Hint'
import css from './Region.module.css'
import { EmptyValue } from './Values'

// ---------------------------------------------------------------------------
// 地区：显示固定为「旗 + MY 马来西亚」（用户 11-30 定）。
// - 旗帜来自 country-flag-icons（MIT）合成的 SVG 雪碧图 flags/sprite.svg，作为独立的带哈希静态资源
//   随包发出，不进 JS 与 CSS；页面第一次画出旗帜时浏览器才去取，之后走缓存。
// - 香港、澳门用区旗；台湾不放旗：雪碧图里不收这一面（tests/flag-sprite.test.ts 钉住），
//   这里对 TW 留同宽的空位，各行文字仍对齐。
// - 旗帜是装饰，读屏跳过，意思由文字承担。
// ---------------------------------------------------------------------------

/** 雪碧图里不收旗帜的代码：只渲染同宽空位 */
const NO_FLAG = new Set(['TW'])

export interface FlagProps {
  /** 两位国家或地区代码，大小写不限 */
  code: string | null | undefined
  className?: string
}

export function Flag({ code, className }: FlagProps) {
  const c = (code ?? '').trim().toUpperCase()
  if (!/^[A-Z]{2}$/.test(c) || NO_FLAG.has(c)) return <span className={cx(css.flag, className)} aria-hidden="true" data-flag="none" />
  return (
    <svg className={cx(css.flag, className)} viewBox="0 0 513 342" aria-hidden="true" focusable="false" data-flag={c}>
      <use href={`${spriteUrl}#${c}`} />
    </svg>
  )
}

export interface RegionProps {
  /** 两位国家或地区代码（ISO 3166-1） */
  code: string | null | undefined
  /** 城市，放在悬停提示里 */
  city?: string | null
  className?: string
}

/** 「旗 + MY 马来西亚」；城市和英文全称在悬停提示里；认不出显示「—」，不放旗。 */
export function Region({ code, city, className }: RegionProps) {
  const label = regionLabel(code)
  if (!label) return <EmptyValue className={className} />
  const tip = [city?.trim(), label.english].filter(Boolean).join(' · ')
  return (
    <Hint text={tip} className={className}>
      <span className={css.region}>
        <Flag code={label.code} />
        <span className={css.code}>{label.code}</span>
        <span>{label.name}</span>
      </span>
    </Hint>
  )
}
