// 分销中心列表的显示方式（卡片 / 紧凑）记在本机：只存这两个词，不含任何秘密（tests/xss-sinks 登记过）。

export type ListView = 'card' | 'compact'
const VIEW_KEY = 'pandora.reseller.view'

/** 读记住的显示方式；没选过、读不了（隐私模式等）时手机（窄于 640）默认紧凑，电脑默认卡片 */
export function loadView(): ListView {
  try {
    const saved = localStorage.getItem(VIEW_KEY)
    if (saved === 'card' || saved === 'compact') return saved
  } catch {
    // 读不了本机存储：按屏幕宽度
  }
  return typeof matchMedia === 'function' && matchMedia('(max-width: 639px)').matches ? 'compact' : 'card'
}

export function saveView(v: ListView) {
  try {
    localStorage.setItem(VIEW_KEY, v)
  } catch {
    // 存不了就只在这次有效
  }
}
