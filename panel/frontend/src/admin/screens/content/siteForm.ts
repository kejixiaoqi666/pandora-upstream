import type { SiteSettings } from '../../site'

/** 站点设置里「改完即存」的五项（主域名要重新认证，不在其中，单独走保存按钮） */
export interface SiteForm {
  name: string
  timezone: string
  seo_keywords: string
  seo_description: string
  allow_indexing: boolean
  /** 主域名；留空 = 用安装时的地址 */
  url: string
}

export type SiteBody = Partial<SiteForm>

export function siteFormFrom(s: SiteSettings): SiteForm {
  return {
    name: s.name,
    timezone: s.timezone,
    seo_keywords: s.seo_keywords ?? '',
    seo_description: s.seo_description ?? '',
    allow_indexing: s.allow_indexing ?? false,
    url: s.url ?? '',
  }
}

/** 搜索收录三项有没有配过（关键词或描述非空、或收录开着）：配过的折叠组默认展开 */
export function seoConfigured(f: SiteForm): boolean {
  return f.seo_keywords !== '' || f.seo_description !== '' || f.allow_indexing
}

// 与 Go 的 unicode.IsControl 同口径（C0、DEL、C1）
// eslint-disable-next-line no-control-regex
const SEO_CONTROL = /[\u0000-\u001f\u007f-\u009f]/

/** 只比较、校验、提交与已保存值不同的键；校验口径与后端同字 */
export function siteBody(form: SiteForm, saved: SiteForm): { body: SiteBody } | { errors: Record<string, string> } | null {
  const body: SiteBody = {}
  const errors: Record<string, string> = {}
  const name = form.name.trim()
  if (name !== saved.name) {
    if (!name) errors.name = '站点名必填'
    else if ([...name].length > 40) errors.name = '站点名最多 40 个字'
    else body.name = name
  }
  if (form.timezone !== saved.timezone) body.timezone = form.timezone
  const keywords = form.seo_keywords.trim()
  if (keywords !== saved.seo_keywords) {
    if ([...keywords].length > 200) errors.seo_keywords = '关键词最多 200 个字'
    else if (SEO_CONTROL.test(keywords)) errors.seo_keywords = '关键词不能包含换行或控制字符'
    else body.seo_keywords = keywords
  }
  const description = form.seo_description.trim()
  if (description !== saved.seo_description) {
    if ([...description].length > 160) errors.seo_description = '站点描述最多 160 个字'
    else if (SEO_CONTROL.test(description)) errors.seo_description = '站点描述不能包含换行或控制字符'
    else body.seo_description = description
  }
  if (form.allow_indexing !== saved.allow_indexing) body.allow_indexing = form.allow_indexing
  // 主域名的格式与连通都由服务端核对（开发环境也收 http），不通的 422 fields.url 显示在这一栏下面
  const url = form.url.trim()
  if (url !== saved.url) body.url = url
  if (Object.keys(errors).length > 0) return { errors }
  return Object.keys(body).length > 0 ? { body } : null
}
