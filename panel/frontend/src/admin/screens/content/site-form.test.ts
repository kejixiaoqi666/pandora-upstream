import { describe, expect, it } from 'vitest'
import { seoConfigured, siteBody, type SiteForm } from './site-form'

const saved: SiteForm = { name: '示例站', timezone: 'Asia/Shanghai', seo_keywords: '', seo_description: '', allow_indexing: false, url: '' }

describe('siteBody', () => {
  it('没改动返回 null', () => {
    expect(siteBody({ ...saved, name: ' 示例站 ' }, saved)).toBeNull()
  })
  it('只带改了的键并去掉首尾空白', () => {
    expect(siteBody({ ...saved, name: ' 新名 ' }, saved)).toEqual({ body: { name: '新名' } })
    expect(siteBody({ ...saved, allow_indexing: true }, saved)).toEqual({ body: { allow_indexing: true } })
  })
  it('主域名只 trim、不预校验，交服务端核对', () => {
    expect(siteBody({ ...saved, url: ' https://panel.example.test ' }, saved)).toEqual({ body: { url: 'https://panel.example.test' } })
    expect(siteBody({ ...saved, url: '  ' }, { ...saved, url: 'https://a.example.test' })).toEqual({ body: { url: '' } })
  })
  it('校验失败给错误、不给请求体', () => {
    expect(siteBody({ ...saved, name: ' ' }, saved)).toEqual({ errors: { name: '站点名必填' } })
    expect(siteBody({ ...saved, name: 'a'.repeat(41) }, saved)).toEqual({ errors: { name: '站点名最多 40 个字' } })
    expect(siteBody({ ...saved, seo_description: 'a\nb' }, saved)).toEqual({ errors: { seo_description: '站点描述不能包含换行或控制字符' } })
    expect(siteBody({ ...saved, seo_keywords: 'a'.repeat(201) }, saved)).toEqual({ errors: { seo_keywords: '关键词最多 200 个字' } })
  })
})

describe('seoConfigured', () => {
  it('关键词、描述任一非空或收录开着就算配过', () => {
    expect(seoConfigured(saved)).toBe(false)
    expect(seoConfigured({ ...saved, seo_keywords: 'vpn' })).toBe(true)
    expect(seoConfigured({ ...saved, seo_description: '简介' })).toBe(true)
    expect(seoConfigured({ ...saved, allow_indexing: true })).toBe(true)
  })
})
