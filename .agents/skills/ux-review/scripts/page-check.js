// 体验审查的逐页检查：整个文件交给页面求值，返回 JSON：
//   agent-browser --session <名> eval "$(cat .agents/skills/ux-review/scripts/page-check.js)"
// 只读，不点任何东西。查四件事：
//   overflow   页面是否横向滚动，以及右边超出视口的元素（最多 10 个）
//   words      禁用词命中：可见文字、打开着的 <dialog>、aria-label / title / placeholder / alt
//   unnamed    没有可读名字的按钮和链接（键盘与读屏用户看不出它是干什么的）
//   misaligned 上下相邻、左边或右边只差 1–3px 的元素对（同一列里的错位，最多 15 对），后台页面同样适用
// 禁用词以 panel/frontend/tests/mock-customer-wording.test.ts 的 BANNED 与 BANNED_1016 为准，改了那里就改这里。
// 只用于用户端；后台不扫禁用词（把 WORDS 置空）。
(() => {
  const WORDS = ['导入', '抵扣', '折算', '剩余价值', '降级', '客户端', '落点', '约付', '周期', '重置订阅', '重置链接', '门户', '流量包', '自动续费']
  // 「升级」只许出现在兑换不同款套餐卡的选项里：命中时列出来人工核
  const REVIEW = ['升级']

  const vw = document.documentElement.clientWidth
  const overflow = {
    scrollWidth: document.documentElement.scrollWidth,
    clientWidth: vw,
    horizontal: document.documentElement.scrollWidth > vw + 1,
    offenders: [],
  }
  for (const el of document.body.querySelectorAll('*')) {
    const r = el.getBoundingClientRect()
    if (r.width > 0 && r.right > vw + 1) {
      const cs = getComputedStyle(el)
      if (cs.position === 'fixed' && cs.visibility === 'hidden') continue
      overflow.offenders.push({
        tag: el.tagName.toLowerCase(),
        cls: String(el.className).slice(0, 60),
        right: Math.round(r.right),
        text: (el.textContent || '').trim().slice(0, 40),
      })
      if (overflow.offenders.length >= 10) break
    }
  }

  const sources = []
  sources.push({ where: 'body', text: document.body.innerText || '' })
  for (const d of document.querySelectorAll('dialog[open]')) sources.push({ where: 'dialog', text: d.innerText || '' })
  for (const el of document.querySelectorAll('[aria-label],[title],[placeholder],img[alt]')) {
    for (const a of ['aria-label', 'title', 'placeholder', 'alt']) {
      const v = el.getAttribute(a)
      if (v) sources.push({ where: `@${a}`, text: v })
    }
  }
  sources.push({ where: 'document.title', text: document.title })

  const hits = (list) => {
    const out = []
    for (const w of list) {
      for (const s of sources) {
        let i = s.text.indexOf(w)
        while (i !== -1) {
          out.push({ word: w, where: s.where, context: s.text.slice(Math.max(0, i - 15), i + w.length + 15).replace(/\s+/g, ' ') })
          i = s.text.indexOf(w, i + w.length)
        }
      }
    }
    // body 的 innerText 已包含打开的 dialog，去重
    const seen = new Set()
    return out.filter((h) => {
      const k = `${h.word}|${h.context}`
      if (seen.has(k)) return false
      seen.add(k)
      return true
    })
  }

  const unnamed = []
  for (const el of document.querySelectorAll('button, a[href], [role=button]')) {
    const r = el.getBoundingClientRect()
    if (r.width === 0 || r.height === 0) continue
    const name = (el.getAttribute('aria-label') || el.getAttribute('title') || el.innerText || '').trim()
    if (!name) unnamed.push({ tag: el.tagName.toLowerCase(), cls: String(el.className).slice(0, 60), html: el.outerHTML.slice(0, 100) })
  }

  // 边缘对齐：上下相邻（间距 ≤ 40px）、左边（或右边）只差 1–3px 的两个元素。设计上要么对齐（差 0），
  // 要么有意错开（差一个间距档，≥ 4px），差 1–3px 几乎都是错位（漏了 padding、边框把内容挤偏、图标占位不一）。
  // 文字取文字本身的范围（Range），不取盒子：标签文字与下面输入框的边框对不齐也能查出来；
  // 只看左对齐的文字（居中、右对齐的文字左边本来就参差）。框类（输入框、按钮、带边框或底色的块）两边都看。
  // 只是线索：每条列出两个元素的文字与位置，截图里核实再定。
  const MIN_OFF = 1
  const MAX_OFF = 3
  const MAX_GAP = 40
  const edges = []
  const visible = (el, cs) => cs.visibility !== 'hidden' && cs.display !== 'none' && Number(cs.opacity) > 0.05 && !el.closest('[aria-hidden="true"],[hidden],svg')
  for (const el of document.body.querySelectorAll('*')) {
    if (/^(SCRIPT|STYLE|TEMPLATE|BR|HTML|BODY)$/.test(el.tagName)) continue
    const cs = getComputedStyle(el)
    if (!visible(el, cs)) continue
    const hasText = [...el.childNodes].some((n) => n.nodeType === 3 && n.textContent.trim())
    const ctl = /^(INPUT|SELECT|TEXTAREA|BUTTON|IMG)$/.test(el.tagName) || el.getAttribute('role') === 'button'
    const framed = cs.borderLeftStyle !== 'none' && parseFloat(cs.borderLeftWidth) > 0 || (cs.backgroundColor !== 'rgba(0, 0, 0, 0)' && cs.backgroundColor !== 'transparent')
    const label = (el.getAttribute('aria-label') || el.innerText || el.getAttribute('placeholder') || el.tagName.toLowerCase()).trim().replace(/\s+/g, ' ').slice(0, 30)
    if (ctl || framed) {
      const r = el.getBoundingClientRect()
      if (r.width >= 8 && r.height >= 8 && r.width < vw * 0.98) edges.push({ kind: 'box', l: r.left, r: r.right, t: r.top, b: r.bottom, label, tag: el.tagName.toLowerCase() })
    }
    if (hasText && !ctl && /^(start|left|justify|-webkit-left)$/.test(cs.textAlign) && cs.direction === 'ltr') {
      const range = document.createRange()
      range.selectNodeContents(el)
      const r = range.getBoundingClientRect()
      if (r.width >= 4 && r.height >= 4) edges.push({ kind: 'text', l: r.left, r: null, t: r.top, b: r.bottom, label, tag: el.tagName.toLowerCase() })
    }
  }
  // 同一对 x 位置、同类元素的错位（表格里一行一行重复的）合成一条，times 是出现次数
  const misaligned = []
  const seen = new Map()
  for (let i = 0; i < edges.length; i++) {
    for (let j = i + 1; j < edges.length; j++) {
      const a = edges[i]
      const b = edges[j]
      // 上下相邻：竖直方向不重叠，且间距不大
      const [up, down] = a.t <= b.t ? [a, b] : [b, a]
      const gap = down.t - up.b
      if (gap < 0 || gap > MAX_GAP) continue
      for (const side of ['l', 'r']) {
        if (up[side] === null || down[side] === null) continue
        const d = Math.abs(up[side] - down[side])
        if (d < MIN_OFF - 0.01 || d > MAX_OFF + 0.01) continue
        const xs = [up, down].map((e) => `${e.kind}/${e.tag}@${Math.round(e[side])}`).sort()
        const k = `${side}|${xs.join('|')}`
        if (seen.has(k)) {
          seen.get(k).times++
          continue
        }
        const item = {
          side: side === 'l' ? 'left' : 'right',
          offset: Math.round(d * 10) / 10,
          times: 1,
          upper: { kind: up.kind, tag: up.tag, text: up.label, x: Math.round(up[side] * 10) / 10, y: Math.round(up.t) },
          lower: { kind: down.kind, tag: down.tag, text: down.label, x: Math.round(down[side] * 10) / 10, y: Math.round(down.t) },
        }
        seen.set(k, item)
        misaligned.push(item)
      }
    }
  }
  misaligned.sort((p, q) => p.upper.y - q.upper.y)

  return {
    url: location.href,
    viewport: `${vw}x${document.documentElement.clientHeight}`,
    theme: document.documentElement.getAttribute('data-theme') || 'light',
    overflow,
    words: hits(WORDS),
    review: hits(REVIEW),
    unnamed: unnamed.slice(0, 10),
    unnamedCount: unnamed.length,
    misaligned: misaligned.slice(0, 15),
    misalignedCount: misaligned.length,
  }
})()
