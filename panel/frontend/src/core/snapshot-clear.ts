// 首屏快照里登录前就要用的那一点（主包里只有这个文件）：存储键与「删除」。
// 读、写、订阅都在 snapshot.ts，随后台外框分包走；它加载后经 onSnapshotClear 登记自己的内存副本，删除时一并丢掉。
export const SNAPSHOT_KEY = 'pandora-admin-snap'

const hooks = new Set<() => void>()

export function onSnapshotClear(fn: () => void): void {
  hooks.add(fn)
}

/** 删除快照（退出登录、会话失效）：同时取消还没落盘的保存，免得删完又被写回去 */
export function clearSnapshot(): void {
  hooks.forEach((fn) => fn())
  try {
    window.localStorage.removeItem(SNAPSHOT_KEY)
  } catch {
    // 存储读不了就算了
  }
}
