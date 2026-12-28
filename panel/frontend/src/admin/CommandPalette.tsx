import { useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react'
import { HugeiconsIcon } from '@hugeicons/react'
import { Search01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { navigate } from '../core/router'
import { useBackdropDismiss } from '../ui/useModalDialog'
import css from './CommandPalette.module.css'
import { useEntitySearch, isEntityItem } from './entity-search'
import { paletteGroups, type PaletteGroup, type PaletteItem } from './modules'
import { PALETTE_SHORTCUT } from './shortcut'

export function CommandPalette({
  open,
  onClose,
  onPick,
  sources,
}: {
  open: boolean
  onClose: () => void
  onPick: (item: PaletteItem) => void
  /** 额外的候选来源（如实体搜索）：有查询时，结果分组接在「页面」组之后 */
  sources?: ReadonlyArray<(query: string) => PaletteGroup[]>
}) {
  const baseId = useId()
  const listId = `${baseId}-list`
  const dialog = useRef<HTMLDialogElement>(null)
  const input = useRef<HTMLInputElement>(null)
  const panel = useRef<HTMLDivElement>(null)
  const list = useRef<HTMLDivElement>(null)
  const listBody = useRef<HTMLDivElement>(null)
  // text 是框里显示的字，query 是拿去搜的词：输入法组字（拼音还没上屏）时只改 text，
  // 免得拿「vj'dm」这种拼音去搜，结果一闪一闪
  const [text, setText] = useState('')
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const entity = useEntitySearch(query, open)

  // 实体组（用户 / 订单 / 节点）接在「页面」之后、外部 sources 之前
  const groups = [
    ...paletteGroups(query),
    ...(query.trim() ? [...entity.groups, ...(sources ?? []).flatMap((s) => s(query))] : []),
  ].filter((g) => g.items.length > 0)
  const flat = groups.flatMap((g) => g.items)
  const index = Math.min(active, Math.max(0, flat.length - 1))

  let currentOffset = 0
  const groupsWithOffset = groups.map((group) => {
    const start = currentOffset
    currentOffset += group.items.length
    return { group, start }
  })

  // 布局阶段打开：下面量结果区高度时弹窗已经显示出来
  useLayoutEffect(() => {
    const el = dialog.current
    if (!el) return
    if (open && !el.open) {
      setText('')
      setQuery('')
      setActive(0)
      el.showModal()
      input.current?.focus()
    } else if (!open && el.open) {
      el.close()
    }
  }, [open])

  // 结果区高度 = 内容高度，封顶在弹窗剩下的空间：底边跟着结果平滑收放（CSS 过渡），顶边与输入框不动。
  // 实体搜索还在跑时保持原高度，免得先缩成「正在搜索…」再涨回去。高度经 CSSOM 直接写（不进 state，
  // 免得每次量完多渲染一轮）；关掉时结果区随弹窗内容卸载，下次打开从内容高度重新量
  useLayoutEffect(() => {
    const p = panel.current
    const l = list.current
    const body = listBody.current
    if (!p || !l || !body || entity.pending) return
    const room = parseFloat(getComputedStyle(p).maxHeight) - (p.offsetHeight - l.offsetHeight)
    l.style.height = `${Math.min(body.offsetHeight, room)}px`
  })

  useEffect(() => {
    if (flat.length === 0) return
    const el = document.getElementById(`${baseId}-opt-${index}`)
    el?.scrollIntoView({ block: 'nearest' })
  }, [baseId, index, flat.length])

  // 关闭时就清空：重开后立刻输入不会和打开时的清空抢先后
  const close = () => {
    setText('')
    setQuery('')
    setActive(0)
    onClose()
  }
  const backdrop = useBackdropDismiss(close)

  const pick = (item: PaletteItem | undefined) => {
    if (!item) return
    // 实体候选自带完整地址，直接打开那一条；其余走调用方的 onPick
    if (isEntityItem(item)) navigate(item.path)
    else onPick(item)
    close()
  }

  const onKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    // 组字时的回车、方向键归输入法（选字、上屏），不选候选项
    if (flat.length === 0 || event.nativeEvent.isComposing) return
    if (event.key === 'ArrowDown') {
      event.preventDefault()
      setActive((index + 1) % flat.length)
    } else if (event.key === 'ArrowUp') {
      event.preventDefault()
      setActive((index - 1 + flat.length) % flat.length)
    } else if (event.key === 'Enter') {
      event.preventDefault()
      pick(flat[index])
    }
  }

  return (
    <dialog
      ref={dialog}
      className={css.overlay}
      aria-label="搜索与跳转"
      onCancel={(event) => {
        event.preventDefault()
        close()
      }}
      {...backdrop}
    >
      {open && (
        <div ref={panel} className={css.panel}>
          <div className={css.inputRow}>
            <HugeiconsIcon icon={Search01Icon} size={16} strokeWidth={1.75} aria-hidden="true" className={css.searchIcon} />
            <input
              ref={input}
              className={css.input}
              value={text}
              placeholder="搜索用户邮箱、订单号、节点名，或输入模块名跳转"
              role="combobox"
              aria-expanded="true"
              aria-controls={listId}
              aria-activedescendant={flat[index] ? `${baseId}-opt-${index}` : undefined}
              onChange={(e) => {
                setText(e.target.value)
                if ((e.nativeEvent as InputEvent).isComposing) return
                setQuery(e.target.value)
                setActive(0)
              }}
              // Chrome 上屏时先发最后一次 input（仍算组字中）再发 compositionend，这里补上那次搜索
              onCompositionEnd={(e) => {
                setQuery(e.currentTarget.value)
                setActive(0)
              }}
              onKeyDown={onKeyDown}
            />
            <kbd className={css.escKbd}>esc</kbd>
          </div>
          <div
            id={listId}
            role="listbox"
            aria-label="搜索结果"
            aria-busy={entity.pending}
            ref={list}
            className={css.list}
          >
            <div ref={listBody} className={css.listBody}>
              {groupsWithOffset.map(({ group, start }, gIdx) => {
                const gId = `${baseId}-g-${gIdx}`
                return (
                  <div key={`${group.label}-${gIdx}`} role="group" aria-labelledby={gId}>
                    <div id={gId} className={css.groupLabel}>
                      {group.label}
                    </div>
                    {group.items.map((item, i) => {
                      const flatIdx = start + i
                      const isSelected = flatIdx === index
                      const optId = `${baseId}-opt-${flatIdx}`
                      return (
                        <button
                          key={item.key}
                          id={optId}
                          type="button"
                          role="option"
                          aria-selected={isSelected}
                          tabIndex={-1}
                          className={isSelected ? `${css.item} ${css.active}` : css.item}
                          onMouseMove={() => setActive(flatIdx)}
                          onClick={() => pick(item)}
                        >
                          <span className={css.kind}>{item.kind}</span>
                          <span className={item.mono ? `${css.title} ${css.mono}` : css.title}>{item.title}</span>
                          <span className={css.sub}>{item.sub}</span>
                          {isSelected && (
                            <span className={css.enter} aria-hidden="true">
                              ↵
                            </span>
                          )}
                        </button>
                      )
                    })}
                  </div>
                )
              })}
              {/* 有结果但实体搜索还在跑时，列表末尾给一行小字 */}
              {flat.length > 0 && entity.pending && (
                <div className={css.searching} aria-live="polite">
                  正在搜索用户、订单、节点…
                </div>
              )}
              {flat.length === 0 && (
                <div className={css.empty}>
                  {entity.pending ? '正在搜索…' : `没有找到「${query}」相关的结果`}
                </div>
              )}
            </div>
          </div>
          <div className={css.footer} aria-hidden="true">
            <span>↑↓ 选择</span>
            <span>↵ 打开</span>
            <span>esc 关闭</span>
            <span className={css.footerSpacer} />
            <span className={css.shortcutHint}>{PALETTE_SHORTCUT} 随时唤起 · / 聚焦本页搜索</span>
          </div>
        </div>
      )}
    </dialog>
  )
}
