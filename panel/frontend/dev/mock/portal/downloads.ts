import { DEFAULT_DOWNLOADS, readSharedDownloads } from '../appearance-share.ts'
import type { MockModule } from '../types.ts'

// GET v1/client-downloads（settings/handler 的 clientDownloads，公开）：后台「客户端下载」设的列表；
// 后台假后端写进共享文件，门户读它，从没写过时用缺省列表。门户读取时 Go 会再丢掉不合规的行，后台假后端写入时已经按同一规则拦了。
export const downloads: MockModule = {
  anonymous: {
    'GET /v1/client-downloads': (ctx) => {
      const apps = readSharedDownloads() ?? DEFAULT_DOWNLOADS
      ctx.send(200, { apps: apps.map((a) => ({ platform: a.platform, name: a.name, url: a.url })) })
    },
  },
  routes: {},
}
