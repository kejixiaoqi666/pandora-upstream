import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { domainsSchema } from '../src/admin/screens/content/domainsModel'
import { announcementsResponse, annSaved, downloadsSettingsSchema, homeSettingsSchema, pageArchived, pageResponse, pageSaved, pagesResponse, siteSettingsSchema, slotSaved, slotsResponse, themesResponse } from '../src/admin/screens/content/schemas'
import { darkBrandTokens } from '../src/styles/brand-palette'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin content', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const call = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, auth, method, path, body, key)
  const anns = async () => announcementsResponse.parse(await (await call('GET', '/v1/announcements')).json())
  const draft = { title: '测试公告', body: '测试正文', severity: 'notice', pinned: false, target_plan_ids: [], target_user_group_ids: [], publish_at: '', expires_at: '', publish: false, expected_version: 0 }

  it('walks an announcement from draft to scheduled, published and withdrawn', async () => {
    const data = await anns()
    expect(data.announcements.map((a) => a.status)).toEqual(expect.arrayContaining(['draft', 'scheduled', 'published', 'withdrawn']))
    expect(data.user_groups.length).toBeGreaterThan(0)
    expect((await call('POST', '/v1/announcements', { ...draft, audience: 'all' }, 'a-0')).status).toBe(400)
    expect(await (await call('POST', '/v1/announcements', { ...draft, title: '短' }, 'a-1')).json()).toMatchObject({ error: { fields: { title: expect.any(String) } } })
    expect(await (await call('POST', '/v1/announcements', { ...draft, publish_at: '2026-10-01 10:00' }, 'a-2')).json()).toMatchObject({ error: { message: '时间必须是带时区的 RFC3339 格式' } })
    expect(await (await call('POST', '/v1/announcements', { ...draft, target_user_group_ids: ['00000000-0000-4000-8000-000000000000'] }, 'a-3')).json()).toMatchObject({ error: { fields: { target_user_group_ids: expect.any(String) } } })

    // 编辑是全量覆盖：之后每次都要带上用户组
    const mine = { ...draft, target_user_group_ids: [data.user_groups[0]!.id] }
    const created = annSaved.parse(await (await call('POST', '/v1/announcements', mine, 'a-4')).json())
    expect(created).toMatchObject({ status: 'draft', version: 1 })
    const future = new Date(Date.now() + 86_400_000).toISOString()
    const scheduled = annSaved.parse(await (await call('POST', `/v1/announcements/${created.id}`, { ...mine, publish: true, publish_at: future, expected_version: 1 }, 'a-5')).json())
    expect(scheduled).toMatchObject({ status: 'scheduled', version: 2 })
    expect((await call('POST', `/v1/announcements/${created.id}`, { ...mine, publish: true, expected_version: 1 }, 'a-6')).status).toBe(409)
    const published = annSaved.parse(await (await call('POST', `/v1/announcements/${created.id}`, { ...mine, publish: true, expected_version: 2 }, 'a-7')).json())
    expect(published.status).toBe('published')
    const row = (await anns()).announcements.find((a) => a.id === created.id)!
    expect(row).toMatchObject({ user_group_targets: [{ id: data.user_groups[0]!.id }], version: 3 })
    expect(row.publish_at).not.toBeNull()
    expect(await (await call('POST', `/v1/announcements/${created.id}`, { ...mine, expected_version: 3 }, 'a-8')).json()).toMatchObject({ error: { code: 'conflict', message: '已发布公告只能保持发布状态；如需下线请使用撤回' } })
    expect((await call('POST', `/v1/announcements/${created.id}/withdraw`, { expected_version: 3 }, 'a-9')).status).toBe(200)
    expect(await (await call('POST', `/v1/announcements/${created.id}/withdraw`, { expected_version: 4 }, 'a-10')).json()).toMatchObject({ error: { message: '这条公告已经撤回过了' } })
    expect(await (await call('POST', `/v1/announcements/${created.id}`, { ...mine, publish: true, expected_version: 4 }, 'a-11')).json()).toMatchObject({ error: { message: '已撤回公告不可重新编辑，请新建公告' } })
    expect((await call('POST', '/v1/announcements/not-a-uuid', { ...draft, expected_version: 1 }, 'a-12')).status).toBe(404)
  })

  it('saves knowledge-base versions, archiving the same-audience published one', async () => {
    const list = async () => pagesResponse.parse(await (await call('GET', '/v1/content-pages?kind=kb_article&limit=500')).json()).pages
    const rows = (await list()).filter((p) => p.slug === 'gift-card')
    expect(rows.every((p) => p.created_by_name && p.latest_version === 2 && p.body === undefined)).toBe(true)
    const published = rows.find((p) => p.status === 'published')!
    const detail = pageResponse.parse(await (await call('GET', `/v1/content-pages/${published.id}`)).json()).page
    expect(detail.body).toContain('礼品卡')
    expect(detail.created_by_name).toBeUndefined()
    const body = { slug: 'gift-card', kind: 'kb_article', category: '账单与支付', title: '如何使用礼品卡', summary: '', body: `${detail.body}\n\n补充一句。`, target_plan_ids: [], visibility: 'authenticated', status: 'published', expected_latest_version: 1 }
    expect(await (await call('POST', '/v1/content-pages', body, 'k-1')).json()).toMatchObject({ error: { message: '内容已产生新版本，请刷新后重试' } })
    expect(await (await call('POST', '/v1/content-pages', { ...body, slug: 'Bad Slug', body: '短', expected_latest_version: 0 }, 'k-2')).json()).toMatchObject({ error: { fields: { slug: expect.any(String), body: expect.any(String) } } })
    expect((await call('POST', '/v1/content-pages', { ...body, review_due_at: '' }, 'k-3')).status).toBe(400)
    expect((await call('POST', '/v1/content-pages', { ...body, locale: 'zh-CN' }, 'k-3b')).status).toBe(400)
    const saved = await call('POST', '/v1/content-pages', { ...body, expected_latest_version: 2 }, 'k-4')
    expect(saved.status).toBe(201)
    expect(pageSaved.parse(await saved.json()).page).toMatchObject({ version: 3, status: 'published' })
    const after = (await list()).filter((p) => p.slug === 'gift-card')
    expect(after.filter((p) => p.status === 'published').map((p) => p.version)).toEqual([3])
    const archived = pageArchived.parse(await (await call('POST', `/v1/content-pages/${after[0]!.id}/archive`, { expected_version: 3 }, 'k-5')).json())
    expect(archived.page.already_archived).toBe(false)
    const again = pageArchived.parse(await (await call('POST', `/v1/content-pages/${after[0]!.id}/archive`, { expected_version: 3 }, 'k-6')).json())
    expect(again.page.already_archived).toBe(true)
    expect((await call('POST', `/v1/content-pages/${after[0]!.id}/archive`, { expected_version: 2 }, 'k-7')).status).toBe(409)
  })

  it('serves the paper theme, sanitizes slots and validates the site timezone', async () => {
    const themes = themesResponse.parse(await (await call('GET', '/v1/themes')).json()).themes!
    expect(themes.map((t) => [t.code, t.is_builtin, t.is_active])).toEqual([
      ['paper', true, true],
      ['topnav', true, false],
      ['vitayr', true, false],
      ['aurora', true, false],
      ['night-sea', false, false],
    ])
    expect(themes[0]).toMatchObject({ code: 'paper', is_active: true })
    expect(themes[0]).not.toHaveProperty('custom_css')
    expect(Object.keys(themes[0]!.tokens.light)).toHaveLength(48)
    expect(themes.find((t) => t.code === 'topnav')!.tokens.light).toMatchObject({ '--brand': '#2c5a3f', '--bg': '#f5f7fa', '--text': '#333333', '--text-2': '#666666', '--border': '#e8e8e8' })
    const nightSea = themes.find((t) => t.code === 'night-sea')!
    expect(nightSea.tokens.dark['--brand']).toBe(darkBrandTokens('#2b6cb9')!['--brand'])
    expect(slotsResponse.parse(await (await call('GET', '/v1/slots')).json()).slots).toHaveLength(5)
    const dirty = slotSaved.parse(await (await call('POST', '/v1/slots/customer.home.banner', { content: '<b onclick="x()">欢迎</b><script>alert(1)</script>', enabled: true }, 's-1')).json())
    expect(dirty.dropped).toHaveLength(2)
    expect(slotsResponse.parse(await (await call('GET', '/v1/slots')).json()).slots.find((s) => s.key === 'customer.home.banner')).toMatchObject({ content: '<b>欢迎</b>', enabled: true })
    expect(slotSaved.parse(await (await call('POST', '/v1/slots/customer.home.banner', { content: '', enabled: false }, 's-2')).json()).dropped).toBeNull()
    expect(await (await call('POST', '/v1/slots/customer.nope', { content: '', enabled: false }, 's-3')).json()).toMatchObject({ error: { fields: { key: '未知的插槽位' } } })
    expect(await (await call('POST', '/v1/slots/customer.footer', { content: '', enabled: false }, 's-3b')).json()).toMatchObject({ error: { fields: { key: '未知的插槽位' } } })
    expect(siteSettingsSchema.parse(await (await call('GET', '/v1/settings/site')).json())).toEqual({ name: 'Pandora', timezone: 'Asia/Shanghai', seo_keywords: '', seo_description: '', allow_indexing: false, url: '', url_fallback: 'https://panel.example.test' })
    for (const timezone of ['', 'Local', 'Mars/Base']) expect(await (await call('POST', '/v1/settings/site', { timezone })).json()).toMatchObject({ error: { fields: { timezone: '不是有效的时区' } } })
    expect(await (await call('POST', '/v1/settings/site', { timezone: 'Asia/Tokyo' })).json()).toEqual({ name: 'Pandora', timezone: 'Asia/Tokyo', seo_keywords: '', seo_description: '', allow_indexing: false, url: '', url_fallback: 'https://panel.example.test' })
    expect(await (await call('POST', '/v1/settings/site', { name: '  ' })).json()).toMatchObject({ error: { fields: { name: '站点名必填' } } })
    expect(await (await call('POST', '/v1/settings/site', { name: '字'.repeat(41) })).json()).toMatchObject({ error: { fields: { name: '站点名最多 40 个字' } } })
    expect(await (await call('POST', '/v1/settings/site', { name: ' 夜海加速 ' })).json()).toEqual({ name: '夜海加速', timezone: 'Asia/Tokyo', seo_keywords: '', seo_description: '', allow_indexing: false, url: '', url_fallback: 'https://panel.example.test' })
    expect((await call('POST', '/v1/settings/site', { name: 'x', extra: 1 })).status).toBe(400)
    expect(await (await call('POST', '/v1/settings/site', { seo_keywords: '词'.repeat(201) })).json()).toMatchObject({ error: { fields: { seo_keywords: '关键词最多 200 个字' } } })
    expect(await (await call('POST', '/v1/settings/site', { seo_keywords: 'a\nb' })).json()).toMatchObject({ error: { fields: { seo_keywords: '关键词不能包含换行或控制字符' } } })
    expect(await (await call('POST', '/v1/settings/site', { seo_description: '述'.repeat(161) })).json()).toMatchObject({ error: { fields: { seo_description: '站点描述最多 160 个字' } } })
    expect(await (await call('POST', '/v1/settings/site', { seo_keywords: ' 加速, 节点 ', allow_indexing: true })).json()).toMatchObject({ name: '夜海加速', seo_keywords: '加速, 节点', allow_indexing: true })
    // 主域名：规整（小写、去默认端口与末尾 /）、只收 https、不带路径与查询串；连通核对不过（假后端：.invalid 结尾）整次不写
    expect(await (await call('POST', '/v1/settings/site', { url: ' HTTPS://New.Example.TEST:443/ ' })).json()).toMatchObject({ url: 'https://new.example.test', url_fallback: 'https://panel.example.test' })
    const urlFormat = '请填写完整的地址，如 https://panel.example.com，不带路径和查询串'
    for (const url of ['new.example.test', 'https://new.example.test/sub', 'https://new.example.test/?a=1', 'ftp://new.example.test', 'https://u:p@new.example.test'])
      expect(await (await call('POST', '/v1/settings/site', { url })).json()).toMatchObject({ error: { fields: { url: urlFormat } } })
    expect(await (await call('POST', '/v1/settings/site', { url: 'http://new.example.test' })).json()).toMatchObject({ error: { fields: { url: '主域名必须使用 https' } } })
    expect(await (await call('POST', '/v1/settings/site', { url: 'https://typo.invalid', name: '不该写进去' })).json()).toMatchObject({ error: { fields: { url: '这个地址打不开本面板' } } })
    expect(siteSettingsSchema.parse(await (await call('GET', '/v1/settings/site')).json())).toMatchObject({ name: '夜海加速', url: 'https://new.example.test' })
    expect(await (await call('POST', '/v1/settings/site', { url: '' })).json()).toMatchObject({ url: '' })
    await call('POST', '/v1/settings/site', { seo_keywords: '', allow_indexing: false })
    await call('POST', '/v1/settings/site', { name: 'Pandora', timezone: 'Asia/Shanghai' })
  })

  it('saves home settings with the same rules as the backend', async () => {
    expect(homeSettingsSchema.parse(await (await call('GET', '/v1/settings/home')).json())).toEqual({ enabled: true, intro: '', faq: [] })

    expect((await (await call('POST', '/v1/settings/home', { intro: '字'.repeat(501) })).json()).error.fields.intro).toBe('介绍最多 500 个字')
    expect((await (await call('POST', '/v1/settings/home', { intro: '你\u0007好' })).json()).error.fields.intro).toBe('介绍不能包含控制字符')
    expect((await (await call('POST', '/v1/settings/home', { faq: Array.from({ length: 21 }, (_, i) => ({ q: `问题${i}`, a: '回答' })) })).json()).error.fields.faq).toBe('常见问题最多 20 条')

    const twoBad = await (await call('POST', '/v1/settings/home', { faq: [{ q: '  ', a: '可以' }, { q: '能试用吗？', a: '' }] })).json()
    expect(twoBad.error.fields['faq.0.q']).toBe('问题必填')
    expect(twoBad.error.fields['faq.1.a']).toBe('回答必填')

    expect((await (await call('POST', '/v1/settings/home', { faq: [{ q: '第一行\n第二行', a: '可以' }] })).json()).error.fields['faq.0.q']).toBe('问题不能包含换行或控制字符')

    expect((await call('POST', '/v1/settings/home', { faq: [{ q: '能试用吗？', a: '可以', x: 1 }] })).status).toBe(400)
    expect((await call('POST', '/v1/settings/home', { extra: 1 })).status).toBe(400)

    expect(homeSettingsSchema.parse(await (await call('GET', '/v1/settings/home')).json())).toEqual({ enabled: true, intro: '', faq: [] })

    expect(
      homeSettingsSchema.parse(
        await (
          await call('POST', '/v1/settings/home', {
            enabled: false,
            intro: ' 欢迎光临\r\n虚构加速 ',
            faq: [{ q: ' 能试用吗？ ', a: ' 可以\r\n先注册 ' }],
          })
        ).json(),
      ),
    ).toEqual({
      enabled: false,
      intro: '欢迎光临\n虚构加速',
      faq: [{ q: '能试用吗？', a: '可以\n先注册' }],
    })

    expect(homeSettingsSchema.parse(await (await call('POST', '/v1/settings/home', { enabled: true })).json())).toEqual({
      enabled: true,
      intro: '欢迎光临\n虚构加速',
      faq: [{ q: '能试用吗？', a: '可以\n先注册' }],
    })

    await call('POST', '/v1/settings/home', { intro: '', faq: [] })
  })

  it('saves client download links with the same rules as the backend', async () => {
    const get = async () => downloadsSettingsSchema.parse(await (await call('GET', '/v1/settings/downloads')).json())
    const before = await get()
    expect(before.apps.length).toBeGreaterThan(0)

    const post = (apps: unknown) => call('POST', '/v1/settings/downloads', { apps })
    const fieldsOf = async (apps: unknown) => (await (await post(apps)).json()).error.fields as Record<string, string>
    const one = { platform: 'ios', name: 'Stash', url: 'https://example.test/stash' }

    expect((await call('POST', '/v1/settings/downloads', {})).status).toBe(422)
    expect((await call('POST', '/v1/settings/downloads', { apps: [], extra: 1 })).status).toBe(400)
    expect((await post([{ ...one, x: 1 }])).status).toBe(400)
    expect((await post([{ ...one, url: 3 }])).status).toBe(400)

    expect(await fieldsOf([{ ...one, platform: 'linux', name: ' ', url: 'http://example.test/x' }])).toEqual({
      'apps.0.platform': '系统要选 iPhone / iPad、安卓、Mac、Windows 之一',
      'apps.0.name': 'App 名称必填',
      'apps.0.url': '下载地址要以 https:// 开头',
    })
    expect((await fieldsOf([{ ...one, url: 'javascript:alert(1)' }]))['apps.0.url']).toBe('下载地址格式不对，要写成 https://… 的完整网址')
    expect((await fieldsOf([{ ...one, url: 'https://u:p@example.test/x' }]))['apps.0.url']).toBe('下载地址不能带用户名或密码')
    expect(await fieldsOf([one, { ...one, name: 'STASH' }])).toEqual({ 'apps.1.name': '同一个系统下这个 App 已经有一条了' })
    expect((await fieldsOf(Array.from({ length: 25 }, (_, i) => ({ ...one, name: `App${i}` })))).apps).toBe('下载地址最多 24 条')
    expect(await get()).toEqual(before)

    expect(downloadsSettingsSchema.parse(await (await post([{ platform: ' mac ', name: ' Clash Verge ', url: ' https://example.test/cv ' }])).json())).toEqual({
      apps: [{ platform: 'mac', name: 'Clash Verge', url: 'https://example.test/cv' }],
    })
    expect(await (await post([])).json()).toEqual({ apps: [] })

    await post(before.apps)
    expect(await get()).toEqual(before)
  })

  it('creates, edits, switches and deletes themes with the Go rules', async () => {
    const list = async () => themesResponse.parse(await (await call('GET', '/v1/themes')).json()).themes!
    const paper = (await list())[0]!
    const body = { code: 'autumn', name: '秋', create: true, tokens: paper.tokens, branding: { tagline: '稳' } }
    // 字段级 422：令牌逐键、品牌逐键，一次回齐
    const bad = await (await call('POST', '/v1/themes', { ...body, name: '', tokens: { light: { '--bg': 'a{b' } }, branding: { site_name: '秋叶加速', logo: 'data:image/png;base64,AAAA' } }, 't-1')).json()
    expect(bad).toMatchObject({ error: { code: 'validation_failed', fields: { name: expect.any(String), 'tokens.light.--bg': expect.any(String), 'branding.site_name': expect.any(String), branding: expect.stringContaining('logo') } } })
    expect((await call('POST', '/v1/themes', { ...body, custom_css: 'body{}' }, 't-2')).status).toBe(400)
    expect((await call('POST', '/v1/themes', { ...body, extra: 1 }, 't-3')).status).toBe(400)
    expect((await call('POST', '/v1/themes', body)).status).toBe(400) // 没带幂等键
    expect(await (await call('POST', '/v1/themes', body, 't-4')).json()).toEqual({ saved: true })
    // 另存为撞已有 code：409 标在 code 上，不覆盖
    expect(await (await call('POST', '/v1/themes', { ...body, name: '冒名' }, 't-5')).json()).toMatchObject({ error: { code: 'conflict', fields: { code: expect.stringContaining('已被占用') } } })
    // 内置主题不可原地改
    expect(await (await call('POST', '/v1/themes', { ...body, code: 'paper', create: false }, 't-6')).json()).toMatchObject({ error: { message: '内置主题不能直接改，请用另一个标识另存为自定义主题' } })
    expect((await call('POST', '/v1/themes', { ...body, create: false, name: '秋 · 改' }, 't-7')).status).toBe(200)
    expect((await list()).find((t) => t.code === 'autumn')).toMatchObject({ name: '秋 · 改', is_active: false, branding: { tagline: '稳' } })

    expect((await call('POST', '/v1/themes/nope/activate')).status).toBe(404)
    expect(await (await call('POST', '/v1/themes/autumn/activate')).json()).toEqual({ activated: true })
    expect((await list()).filter((t) => t.is_active).map((t) => t.code)).toEqual(['autumn'])
    expect(await (await call('DELETE', '/v1/themes/autumn')).json()).toMatchObject({ error: { message: '删不掉：内置主题和正在生效的主题都不能删' } })
    expect((await call('DELETE', '/v1/themes/paper')).status).toBe(422)
    expect((await call('POST', '/v1/themes/paper/activate')).status).toBe(200)
    expect(await (await call('DELETE', '/v1/themes/autumn')).json()).toEqual({ deleted: true })
    // 保存后按「内置优先、再按 code」排
    expect((await list()).map((t) => t.code)).toEqual(['aurora', 'paper', 'topnav', 'vitayr', 'night-sea'])
  })

  it('carries the customer skin through save and rejects unknown skins', async () => {
    const list = async () => themesResponse.parse(await (await call('GET', '/v1/themes')).json()).themes!
    const body = { code: 'my-top', name: '我的顶栏', create: true, skin: 'topnav', tokens: { light: {}, dark: {} }, branding: {} }
    expect(await (await call('POST', '/v1/themes', body, 'k-1')).json()).toEqual({ saved: true })
    expect((await list()).find((t) => t.code === 'my-top')).toMatchObject({ skin: 'topnav' })
    // 编辑时不带 skin 保持原界面
    const noSkin: Record<string, unknown> = { ...body }
    delete noSkin.skin
    expect((await call('POST', '/v1/themes', { ...noSkin, create: false, name: '改名' }, 'k-2')).status).toBe(200)
    expect((await list()).find((t) => t.code === 'my-top')).toMatchObject({ name: '改名', skin: 'topnav' })
    expect(await (await call('POST', '/v1/themes', { ...body, code: 'bad-skin', skin: 'nope' }, 'k-3')).json()).toMatchObject({ error: { fields: { skin: expect.any(String) } } })
  })

  it('saves the node transport order with the same rules as the backend', async () => {
    const get = async () => domainsSchema.parse(await (await call('GET', '/v1/settings/domains')).json())
    expect((await get()).transport_order).toEqual(['grpc', 'websocket', 'https'])
    const res = await call('POST', '/v1/settings/domains', { transport_order: [' WebSocket ', 'grpc', 'HTTPS'] })
    expect(res.status).toBe(200)
    expect(domainsSchema.parse(await res.json()).transport_order).toEqual(['websocket', 'grpc', 'https'])
    for (const bad of [['grpc'], ['grpc', 'grpc', 'https'], ['grpc', 'websocket', 'quic']]) {
      expect(await (await call('POST', '/v1/settings/domains', { transport_order: bad })).json()).toMatchObject({ error: { fields: { transport_order: expect.any(String) } } })
    }
    expect((await get()).transport_order).toEqual(['websocket', 'grpc', 'https'])
  })
})
