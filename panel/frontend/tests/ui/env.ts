// 界面守卫的环境变量（说明见同目录 playwright.config.ts 文件头）。配置与用例都从这里取，不各写一份缺省值

export type App = 'customer' | 'admin'
export const APPS: readonly App[] = ['customer', 'admin']

/** 两个假后端的端口，缺省避开 orb 里常驻的 5181 / 5182 与 Storybook 的 6006 */
export const PORTS: Readonly<Record<App, number>> = {
  customer: Number(process.env.UI_CUSTOMER_PORT || 5291),
  admin: Number(process.env.UI_ADMIN_PORT || 5292),
}

export const baseURL = (app: App) => `http://127.0.0.1:${PORTS[app]}/`

export const OUT = process.env.UI_OUT || '/tmp/pandora-ui'

/** 改动已声明的端（提交尾注 UI-Changed: customer, admin）：截图不同只记下、不判红 */
export const acked = (app: App) =>
  (process.env.UI_ACK ?? '')
    .toLowerCase()
    .split(/[\s,]+/)
    .includes(app)
