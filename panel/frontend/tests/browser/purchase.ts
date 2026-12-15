import { createHash, randomUUID } from 'node:crypto'
import type { Browser } from '@playwright/test'
import { sql, uuid, type Json } from './api.ts'
import { PUB } from './env.ts'
import { expect, newContext } from './fixtures.ts'

export async function registerBuyer(browser: Browser) {
  const context = await newContext(browser, PUB)
  await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: PUB })
  const page = await context.newPage()
  if (process.env.A1_FAULT === 'address') {
    await page.addInitScript(() => {
      const write = navigator.clipboard.writeText.bind(navigator.clipboard)
      navigator.clipboard.writeText = (text) => write(text.replace(/\/[^/]+\/([^/]+)$/, '/bad-prefix/$1'))
    })
  }
  const email = `buyer-${randomUUID()}@example.test`
  const password = `Buyer-${randomUUID()}`
  await page.goto('/#/register')
  await page.getByLabel('邮箱').fill(email)
  await page.getByLabel('设置密码', { exact: true }).fill(password)
  const [response] = await Promise.all([
    page.waitForResponse((r) => r.url().endsWith('/v1/auth/register/complete') && r.request().method() === 'POST'),
    page.getByRole('button', { name: '注册', exact: true }).click(),
  ])
  expect(response.ok(), '页面注册成功').toBe(true)
  const { user_id: id } = (await response.json()) as { user_id: string }
  await expect(page.getByRole('navigation', { name: '主导航' })).toBeVisible()
  return { page, u: { email, password, id: uuid(id) } }
}

// 同一快照查付款页那张单。先数全量再核属性，不能让条件过滤掉多发、串户的记录。
export async function verifyPurchase(order: string, user: string, plan: string, copied: string) {
  const id = uuid(order)
  const buyer = uuid(user)
  const check = `WITH payments AS (
      SELECT id FROM ledger_transactions WHERE source_type='order' AND source_id='${id}' AND kind='order_paid'
    ), entries AS (
      SELECT a.account_type, a.owner_ref, e.direction, e.amount FROM payments p
      JOIN ledger_entries e ON e.transaction_id=p.id JOIN ledger_accounts a ON a.id=e.account_id
    ), rights AS (
      SELECT * FROM subscriptions WHERE source_order_id='${id}' OR user_id='${buyer}'
    ) SELECT json_build_object(
      'paid', EXISTS (SELECT FROM orders WHERE id='${id}' AND user_id='${buyer}' AND status='fulfilled'
        AND total_amount=30 AND paid_amount=30 AND payable_amount=30),
      'payments', (SELECT count(*) FROM payments),
      'balanced', (SELECT count(*)=2 AND
        count(*) FILTER (WHERE account_type='channel_cash' AND owner_ref='w9pay' AND direction='debit' AND amount=30)=1 AND
        count(*) FILTER (WHERE account_type='platform_revenue' AND direction='credit' AND amount=30)=1 FROM entries),
      'rights', (SELECT count(*) FROM rights),
      'proxy', (SELECT proxy_uuid FROM rights WHERE source_order_id='${id}' AND user_id='${buyer}'
        AND plan_id='${uuid(plan)}' AND status='active' LIMIT 1),
      'tokens', (SELECT json_agg(encode(token_hash,'hex')) FROM subscription_credentials
        WHERE subscription_id IN (SELECT id FROM rights) AND status='active')
    );`
  // 负对照只改变本次 psql 会话读到的行。临时视图随连接销毁，不动账本、权益和约束。
  let setup = ''
  if (process.env.A1_FAULT === 'missing') setup = 'CREATE TEMP VIEW subscriptions AS SELECT * FROM public.subscriptions WHERE false;'
  if (process.env.A1_FAULT === 'duplicate') setup = `CREATE TEMP VIEW ledger_transactions AS
    SELECT * FROM public.ledger_transactions UNION ALL SELECT * FROM public.ledger_transactions WHERE source_id='${id}';`
  const facts = JSON.parse(sql('A1 同单核验', setup + check)) as Json
  expect(facts.paid, '本人订单已履约且实付 30 元').toBe(true)
  expect(facts.payments, 'A1 入账笔数').toBe(1)
  expect(facts.balanced, '渠道借方和平台收入贷方各 30 元').toBe(true)
  expect(facts.rights, 'A1 权益份数').toBe(1)
  expect(typeof facts.proxy === 'string' && !!facts.proxy, '同单、本人、所购套餐已生效').toBe(true)

  // 不拼回测试域名、不补 flag、不跟跳转。URL、响应正文与凭据不进失败消息。
  const url = URL.parse(copied)
  if (!url || url.origin !== PUB || url.username || url.password || url.hash) throw new Error('A1 复制地址不是冒烟栈地址')
  const res = await fetch(copied, { headers: { 'User-Agent': 'sing-box 1.13.0' }, redirect: 'manual', signal: AbortSignal.timeout(8000) }).catch(() => null)
  if (res?.status !== 200) throw new Error(`A1 复制地址拉取失败：${res?.status ?? '网络错误'}`)
  const digest = createHash('sha256').update(url.pathname.split('/').at(-1)!).digest('hex')
  expect(Array.isArray(facts.tokens) && facts.tokens.length === 1 && facts.tokens[0] === digest, '唯一有效链接属于该份订阅').toBe(true)
  const config = (await res.json().catch(() => null)) as { outbounds?: Json[] } | null
  const nodes = config?.outbounds?.filter((o) => o.type === 'shadowsocks') ?? []
  expect(nodes.length, 'sing-box 订阅应包含一个冒烟节点').toBe(1)
  const node = nodes[0]!
  expect(node.server === 'edge.example.test' && node.server_port === 8388 && node.method === 'aes-256-gcm', '节点地址、端口和加密方式').toBe(true)
  if (process.env.A1_FAULT === 'foreign') {
    const other = sql('取另一用户的节点凭据', `SELECT proxy_uuid FROM subscriptions WHERE user_id<>'${buyer}' AND status='active' LIMIT 1`)
    if (!other || other === facts.proxy) throw new Error('缺少串户对照样本')
    node.password = other
  }
  expect(node.password === facts.proxy, 'A1 节点凭据属于该份订阅').toBe(true)
}
