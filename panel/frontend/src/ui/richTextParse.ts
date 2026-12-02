// 套餐介绍的简易排版（对照 Xboard 的套餐内容：每行一条特性）。
// 只认下面几种写法，不引 Markdown 库，也不产出任何 HTML 字符串：结果是纯数据，由 RichText 按文本渲染。
//   - 或 * 或 · 开头：一条特性（列表项）
//   ## 开头：小标题
//   **粗体**：行内加粗
//   其余非空行：一段文字

export type RichInline = { text: string; bold: boolean }

export type RichBlock =
  | { kind: 'item'; parts: RichInline[] }
  | { kind: 'heading'; parts: RichInline[] }
  | { kind: 'para'; parts: RichInline[] }

export function parseInline(line: string): RichInline[] {
  const out: RichInline[] = []
  const pieces = line.split('**')
  pieces.forEach((text, i) => {
    // 奇数段在一对 ** 之间；末尾没配对的 ** 当普通文字还原
    const unpaired = i % 2 === 1 && i === pieces.length - 1
    if (unpaired) {
      const last = out[out.length - 1]
      if (last) last.text += `**${text}`
      else out.push({ text: `**${text}`, bold: false })
      return
    }
    if (text !== '') out.push({ text, bold: i % 2 === 1 })
  })
  return out
}

export function parseRichText(source: string): RichBlock[] {
  const blocks: RichBlock[] = []
  for (const raw of source.replace(/\r\n?/g, '\n').split('\n')) {
    const line = raw.trim()
    if (line === '') continue
    const item = /^[-*·]\s+(.*)$/.exec(line)
    if (item) {
      blocks.push({ kind: 'item', parts: parseInline(item[1] ?? '') })
      continue
    }
    const heading = /^#{1,3}\s+(.*)$/.exec(line)
    if (heading) {
      blocks.push({ kind: 'heading', parts: parseInline(heading[1] ?? '') })
      continue
    }
    blocks.push({ kind: 'para', parts: parseInline(line) })
  }
  return blocks
}
