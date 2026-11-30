import type { MockModule } from '../types.ts'

// 上线清单（后台 setup 模块）：接口挂在 /v1/dashboard/setup 下，假后端文件按 ModuleKey 命名
export const setup: MockModule = {
  routes: {
    // 上线清单：形状同 Go 的 setupResponse；演示数据里一半配好、一半没配
    'GET /v1/dashboard/setup': (ctx) => {
      const items = [
        { key: 'payment', level: 'required', title: '支付渠道', state: 'todo', hint: '还没有在线支付渠道（易支付、BTCPay、CoinPayments），用户没法自己付款；线下收款只能管理员手工标记已支付', module: 'payment', tab: 'providers' },
        { key: 'plan', level: 'required', title: '在售套餐', state: 'done', hint: '', module: 'plans', tab: '' },
        { key: 'node', level: 'required', title: '节点', state: 'warn', hint: '有节点但全部离线，用户连不上', module: 'servers', tab: '' },
        { key: 'mail', level: 'recommended', title: '邮件发信', state: 'todo', hint: '没配 SMTP：注册验证、找回密码、到期提醒的邮件都发不出去', module: 'system', tab: 'notify' },
        { key: 'sub_domain', level: 'recommended', title: '订阅域名', state: 'todo', hint: '没配：订阅链接直接用主域名，被封了就整站订阅一起失效', module: 'subscription', tab: '' },
        { key: 'backup', level: 'recommended', title: '数据库备份', state: 'warn', hint: '只有本机备份，没配异地：机器坏了备份跟着丢', module: 'dash', tab: '' },
        { key: 'site_name', level: 'optional', title: '站点名', state: 'done', hint: '', module: 'system', tab: 'site' },
        { key: 'site_url', level: 'optional', title: '主域名', state: 'done', hint: '', module: 'system', tab: 'site' },
        { key: 'telegram', level: 'optional', title: 'Telegram 通知', state: 'todo', hint: '没开：管理员告警和用户绑定通知不会走 Telegram', module: 'system', tab: 'notify' },
        { key: 'captcha', level: 'optional', title: '注册人机验证', state: 'todo', hint: '没开：开放注册时机器人可以批量注册', module: 'users', tab: 'signup' },
      ]
      const counted = items.filter((i) => i.level !== 'optional')
      ctx.send(200, { items, done: counted.filter((i) => i.state === 'done').length, total: counted.length })
    },
  },
}
