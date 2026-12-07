/** 与后端 settings 的缺省站点名一致 */
export const DEFAULT_SITE_NAME = 'Pandora'

/**
 * 面板下发入口页时把站点名写进 <meta name="application-name">（panel/internal/pkg/webapp 的 IndexMeta），两端都有。
 * 接口（用户端 v1/appearance、后台 v1/settings/site）回来之前一律用它：首帧就是站点自己的名字，不先画缺省名再换。
 * 开发期 Vite 直接给源码入口，没有这个标签，回落 Pandora
 */
export function documentSiteName(doc: Pick<Document, 'querySelector'> = document): string {
  return doc.querySelector('meta[name="application-name"]')?.getAttribute('content')?.trim() || DEFAULT_SITE_NAME
}
