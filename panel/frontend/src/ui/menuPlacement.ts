/** 菜单与触发按钮之间的缝（同 Menu.module.css 的 6px）加离可视边缘留的 8px */
const GAP = 6 + 8

export interface MenuPlacement {
  side: 'bottom' | 'top'
  /** 两边都放不下时给的高度上限，菜单在这个高度里自己滚动；放得下时为 undefined */
  maxHeight?: number
}

/**
 * 决定菜单向下还是向上弹：优先 prefer 那一边；放不下而另一边放得下就翻过去；
 * 两边都放不下时放在空间大的一边，并把高度限制在那一边的空间里（菜单内滚动，页面不用滚）。
 * trigger 是触发按钮的矩形，area 是能看见的区域（视口与会裁切的祖先的交集），height 是菜单自然高度。
 */
export function menuPlacement(
  trigger: { top: number; bottom: number },
  area: { top: number; bottom: number },
  height: number,
  prefer: 'bottom' | 'top',
): MenuPlacement {
  const below = area.bottom - trigger.bottom - GAP
  const above = trigger.top - area.top - GAP
  const room = { bottom: below, top: above }
  const other = prefer === 'bottom' ? 'top' : 'bottom'
  if (height <= room[prefer]) return { side: prefer }
  if (height <= room[other]) return { side: other }
  const side = room[other] > room[prefer] ? other : prefer
  // 极端矮的窗口也至少留三四项的高度，宁可超出一点也不缩成一条缝
  return { side, maxHeight: Math.max(room[side], 120) }
}

/** 能看见菜单的区域：视口，再与每个会裁切内容的祖先（overflow 不是 visible）取交集 */
export function visibleArea(el: Element): { top: number; bottom: number } {
  let top = 0
  let bottom = window.innerHeight
  for (let node = el.parentElement; node && node !== document.body; node = node.parentElement) {
    const style = getComputedStyle(node)
    if (style.overflowY === 'visible' && style.overflowX === 'visible') continue
    const rect = node.getBoundingClientRect()
    top = Math.max(top, rect.top)
    bottom = Math.min(bottom, rect.bottom)
  }
  return { top, bottom }
}
