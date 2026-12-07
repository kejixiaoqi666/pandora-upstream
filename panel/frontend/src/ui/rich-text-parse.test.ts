import { describe, expect, it } from 'vitest'
import { parseInline, parseRichText } from './rich-text-parse'

describe('parseRichText', () => {
  it('splits list items, headings and paragraphs', () => {
    expect(parseRichText('## 包含\n- 100 GB 流量\n* 3 台设备\n\n适合日常使用').map((b) => b.kind)).toEqual(['heading', 'item', 'item', 'para'])
  })

  it('handles CRLF and blank input', () => {
    expect(parseRichText('')).toEqual([])
    expect(parseRichText('- a\r\n- b')).toHaveLength(2)
  })

  it('keeps html as plain text', () => {
    expect(parseRichText('<img src=x onerror=alert(1)>')).toEqual([{ kind: 'para', parts: [{ text: '<img src=x onerror=alert(1)>', bold: false }] }])
  })
})

describe('parseInline', () => {
  it('bolds paired markers only', () => {
    expect(parseInline('a **b** c')).toEqual([
      { text: 'a ', bold: false },
      { text: 'b', bold: true },
      { text: ' c', bold: false },
    ])
    expect(parseInline('a **b')).toEqual([{ text: 'a **b', bold: false }])
  })
})
