import { Fragment } from 'react'
import { parseRichText, type RichInline } from './rich-text-parse'
import css from './RichText.module.css'

function Inline({ parts }: { parts: RichInline[] }) {
  return (
    <>
      {parts.map((p, i) => (
        <Fragment key={i}>{p.bold ? <strong>{p.text}</strong> : p.text}</Fragment>
      ))}
    </>
  )
}

/** 套餐介绍：每行 “- ” 一条特性（带对勾），“## ” 小标题，**加粗**，其余成段；全部按文本渲染 */
export function RichText({ source, className }: { source: string; className?: string }) {
  const blocks = parseRichText(source)
  if (blocks.length === 0) return null
  const rows: ({ kind: 'list'; items: RichInline[][] } | { kind: 'heading' | 'para'; parts: RichInline[] })[] = []
  for (const b of blocks) {
    const last = rows[rows.length - 1]
    if (b.kind === 'item') {
      if (last?.kind === 'list') last.items.push(b.parts)
      else rows.push({ kind: 'list', items: [b.parts] })
    } else {
      rows.push(b)
    }
  }
  return (
    <div className={className ? `${css.root} ${className}` : css.root}>
      {rows.map((r, i) =>
        r.kind === 'list' ? (
          <ul key={i} className={css.list}>
            {r.items.map((parts, j) => (
              <li key={j}>
                <Inline parts={parts} />
              </li>
            ))}
          </ul>
        ) : r.kind === 'heading' ? (
          <div key={i} className={css.heading}>
            <Inline parts={r.parts} />
          </div>
        ) : (
          <p key={i} className={css.para}>
            <Inline parts={r.parts} />
          </p>
        ),
      )}
    </div>
  )
}
