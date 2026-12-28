import { describe, expect, it } from 'vitest'
import { contentDetailSchema, contentPageSchema } from './queries'
import { articleBlocks, helpGroups, searchHit } from './logic'
import { appInfo, officialDownload } from '../common/apps'
import { parseTutorial, tutorialFor, tutorialText, TUTORIALS } from './tutorials'
import { UPDATE_GUIDE_TEXT } from './UpdateGuide'

const page = (slug: string, kind: string, category?: string) => ({ slug, kind, category })

describe('帮助中心', () => {
  it('文章 schema：omitempty 字段缺席可通过，kind 只认四种', () => {
    const p = contentPageSchema.parse({ slug: 'a', kind: 'kb_article', version: 1, title: 't' })
    expect(p.category).toBeUndefined()
    expect(() => contentPageSchema.parse({ slug: 'a', kind: 'kb_article', version: 1 })).toThrow()
    expect(() => contentPageSchema.parse({ slug: 'a', kind: 'faq', version: 1, title: 't' })).toThrow()
  })

  it('正文为空时后端省略 body，归一为空串', () => {
    const d = contentDetailSchema.parse({ page: { slug: 'a', kind: 'tutorial', version: 2, title: 't' } })
    expect(d.page.body).toBe('')
  })

  it('后端仍带 locale 等旧字段时 schema 可 parse，结果不含 locale', () => {
    const p = contentPageSchema.parse({
      slug: 'legacy',
      kind: 'kb_article',
      version: 1,
      title: 't',
      locale: 'zh-CN',
      target_platforms: ['ios'],
      min_client_version: '1.0',
      max_client_version: '2.0',
    })
    expect('locale' in p).toBe(false)
  })

  it('只留知识库与教程，按分类出现顺序分组，空分类归「其他」排最后', () => {
    const groups = helpGroups([
      page('a', 'kb_article', ''),
      page('b', 'tutorial', '客户端教程'),
      page('c', 'legal', '条款'),
      page('d', 'kb_article', '快速上手'),
      page('e', 'tutorial', '客户端教程'),
      page('f', 'page'),
      page('g', 'kb_article'),
    ])
    expect(groups.map((g) => [g.category, g.items.map((i) => i.slug)])).toEqual([
      ['客户端教程', ['b', 'e']],
      ['快速上手', ['d']],
      ['其他', ['a', 'g']],
    ])
  })

  it('正文：空行分段、段内换行保留、「## 」行作小标题', () => {
    expect(articleBlocks('第一段\n续行\n\n## 选择节点\r\n打开客户端\n\n\n##不是标题\n## ')).toEqual([
      { kind: 'paragraph', text: '第一段\n续行' },
      { kind: 'heading', text: '选择节点' },
      { kind: 'paragraph', text: '打开客户端' },
      { kind: 'paragraph', text: '##不是标题' },
    ])
    expect(articleBlocks('')).toEqual([])
  })

  it('App 教程：每台设备有首推的一篇，下载地址与图标都取自 apps.ts 那张表', () => {
    expect(tutorialFor('android').app).toBe('FlClash')
    expect(tutorialFor('windows').app).toBe('Clash Verge')
    expect(tutorialFor('mac').app).toBe('Clash Verge')
    expect(tutorialFor('ios').app).toBe('星拓 Nextin')
    // 表里删了地址，教程的下载按钮会悄悄消失
    for (const t of TUTORIALS) {
      expect(appInfo(t.app), t.app).not.toBeNull()
      for (const d of t.devices) expect(officialDownload(d, t.app), `${t.app} ${d}`).toMatch(/^https:\/\//)
    }
    expect(parseTutorial('nextin')?.app).toBe('星拓 Nextin')
    expect(parseTutorial('stash')).toBeNull()
  })

  it('搜索：内置的指南与教程按页面上的字整句、不分大小写地比', () => {
    const tutorialsHit = (q: string) => TUTORIALS.filter((t) => searchHit(tutorialText(t), q)).map((t) => t.id)
    expect(tutorialsHit('flclash')).toEqual(['flclash'])
    // 按钮名与前后文字连着比：「点」+「同意」
    expect(tutorialsHit('点同意')).toEqual(['flclash'])
    expect(tutorialsHit('外区')).toEqual(['nextin'])
    expect(tutorialsHit('选择节点')).toEqual(['nextin'])
    expect(tutorialsHit('FlClash 外区')).toEqual([])
    expect(searchHit(UPDATE_GUIDE_TEXT, '节点')).toBe(true)
    expect(searchHit(UPDATE_GUIDE_TEXT, '重新「添加到 app」')).toBe(true)
    // 各 App 的三步要先选 App 才看得到，不算进这一篇
    expect(searchHit(UPDATE_GUIDE_TEXT, 'v2rayNG')).toBe(false)
  })
})
