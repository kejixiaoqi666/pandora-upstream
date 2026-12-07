import { createHash } from 'node:crypto'

/**
 * 种子数据的 id：按一个固定的名字算出 UUID 形状的值，每次起服务都一样、可重放。界面会把 id 截成 8 位短号显示
 * （「订阅 5fd2bce8」、账号页的用户 ID），用 randomUUID 时短号每次起服务都不同，界面守卫两次起服务截出的图就不一样
 * （12-07：全是数字的短号漏过了守卫里的擦除，误报）。名字在同一个假后端里不能重；运行时新建的东西照旧用 randomUUID
 */
export function seedId(name: string): string {
  const h = createHash('sha256').update(name).digest('hex')
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-4${h.slice(13, 16)}-8${h.slice(17, 20)}-${h.slice(20, 32)}`
}
