import { describe, expect, it } from 'vitest'
import {
  DOWNLOAD_NAME_MAX,
  DOWNLOAD_PLATFORMS,
  DOWNLOAD_URL_MAX,
  DOWNLOADS_MAX,
  PLATFORM_MSG,
  downloadUrlProblem,
  downloadsChange,
  normalizeDownloads,
  validateDownloads,
} from './downloads-form'

const ok = { platform: 'ios', name: 'Shadowrocket', url: 'https://apps.example.test/id1' }

describe('downloadsForm', () => {
  it('keeps the platform values the customer and the backend use', () => {
    expect(DOWNLOAD_PLATFORMS.map((p) => p.value)).toEqual(['ios', 'android', 'mac', 'windows'])
  })

  it('trims every field when normalizing', () => {
    expect(normalizeDownloads([{ platform: ' ios ', name: '  Stash ', url: ' https://example.test/s ' }])).toEqual([
      { platform: 'ios', name: 'Stash', url: 'https://example.test/s' },
    ])
  })

  it('sends nothing when untouched or unchanged after trimming', () => {
    const current = { apps: [ok] }
    expect(downloadsChange(current, null)).toBeNull()
    expect(downloadsChange(current, [{ ...ok, name: ` ${ok.name} ` }])).toBeNull()
  })

  it('sends the whole normalized list when anything changed, including clearing it', () => {
    const current = { apps: [ok] }
    expect(downloadsChange(current, [{ ...ok, url: 'https://apps.example.test/id2' }])).toEqual({ apps: [{ ...ok, url: 'https://apps.example.test/id2' }] })
    expect(downloadsChange(current, [])).toEqual({ apps: [] })
    expect(downloadsChange({ apps: [] }, [ok, { platform: 'mac', name: 'Clash Verge', url: 'https://example.test/m' }])?.apps).toHaveLength(2)
  })

  it('accepts a plain https address and rejects everything else with the backend wording', () => {
    expect(downloadUrlProblem('https://example.test/dl/app.exe?x=1#y')).toBe('')
    const cases: Array<[string, string]> = [
      ['', '下载地址必填'],
      ['http://example.test/x', '下载地址要以 https:// 开头'],
      ['ftp://example.test/x', '下载地址要以 https:// 开头'],
      ['javascript:alert(1)', '下载地址格式不对，要写成 https://… 的完整网址'],
      ['data:text/html,hi', '下载地址格式不对，要写成 https://… 的完整网址'],
      ['example.test/x', '下载地址格式不对，要写成 https://… 的完整网址'],
      ['https://user:pass@example.test/x', '下载地址不能带用户名或密码'],
      ['https://example.test/a b', '下载地址不能含空格、换行或控制字符'],
      ['https://example.test/a\nb', '下载地址不能含空格、换行或控制字符'],
      [`https://example.test/${'a'.repeat(DOWNLOAD_URL_MAX)}`, '下载地址最多 500 个字符'],
    ]
    for (const [raw, msg] of cases) expect(downloadUrlProblem(raw), raw).toBe(msg)
  })

  it('validates with the backend keys and wording', () => {
    expect(validateDownloads([ok])).toEqual({})
    expect(validateDownloads([{ platform: 'linux', name: '', url: 'http://x.test' }])).toEqual({
      'apps.0.platform': PLATFORM_MSG,
      'apps.0.name': 'App 名称必填',
      'apps.0.url': '下载地址要以 https:// 开头',
    })
    expect(validateDownloads([{ ...ok, name: '名'.repeat(DOWNLOAD_NAME_MAX + 1) }])['apps.0.name']).toBe('App 名称最多 40 个字')
    expect(validateDownloads([{ ...ok, name: 'a\nb' }])['apps.0.name']).toBe('App 名称不能包含换行或控制字符')
  })

  it('rejects the same app twice on one platform ignoring case, but not on two platforms', () => {
    expect(validateDownloads([ok, { ...ok, name: 'SHADOWROCKET', url: 'https://example.test/other' }])).toEqual({
      'apps.1.name': '同一个系统下这个 App 已经有一条了',
    })
    expect(validateDownloads([ok, { ...ok, platform: 'mac' }])).toEqual({})
  })

  it('caps the list at 24 entries', () => {
    const many = Array.from({ length: DOWNLOADS_MAX + 1 }, (_, i) => ({ platform: 'windows', name: `App${i}`, url: 'https://example.test/x' }))
    expect(validateDownloads(many).apps).toBe('下载地址最多 24 条')
    expect(validateDownloads(many.slice(0, DOWNLOADS_MAX))).toEqual({})
  })
})
