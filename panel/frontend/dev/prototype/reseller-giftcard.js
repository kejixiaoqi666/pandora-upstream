// 分销礼品卡原型的脚本（见同名 .html）。纯前端假数据，刷新即复原。
const $ = (s, r = document) => r.querySelector(s)
const app = $('#app')
const dlg = $('#dlg')
const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c])
const yuan = (c) => '¥' + (c / 100).toFixed(2)
function toast(t) {
  const el = $('#toast')
  el.textContent = t
  el.style.display = 'block'
  clearTimeout(toast.t)
  toast.t = setTimeout(() => (el.style.display = 'none'), 2600)
}

const PLANS = [
  { id: 'm', name: '标准月卡', spec: '30 天 · 每月 100 GB', retail: 1500, price: 1050 },
  { id: 'q', name: '标准季卡', spec: '90 天 · 每月 100 GB', retail: 4000, price: 2800 },
  { id: 'f', name: '永久 200 GB', spec: '不限天数 · 共 200 GB', retail: 3000, price: 2100 },
]
const PREFIX = 'PD'
let seq = 0
function newCode() {
  const A = '23456789ABCDEFGHJKMNPQRSTVWXYZ'
  let s = ''
  for (let i = 0; i < 16; i++) s += A[(seq * 7 + i * 13 + (seq * i) % 11) % A.length]
  seq++
  return `${PREFIX}-${s.slice(0, 4)}-${s.slice(4, 8)}-${s.slice(8, 12)}-${s.slice(12)}`
}
const mask = (c) => c.slice(0, 2) + '-…-' + c.slice(-4)

// ---------------- 场景 ----------------
const SCEN = {
  rs1: '分销商：有库存、已取、已兑换、已作废',
  rs0: '分销商：还没开过卡',
  rs2: '分销商：资格已暂停',
  rd: '公共兑换页',
  imp: '兑换后的导入页',
}
const SCREENS = { cards: '分销中心·礼品卡', settings: '分销中心·设置', redeem: '兑换页', manage: '兑换页·管理', import: '导入页' }
const q = new URLSearchParams(location.hash.slice(1))
const S = { s: q.get('s') || 'rs1', screen: q.get('screen') || 'cards' }
if (q.get('clean') === '1') document.body.classList.add('clean')

let st
function seed() {
  seq = 0
  st = {
    active: S.s !== 'rs2',
    balance: 32000,
    dailyLimit: 200,
    todayOpened: 30,
    brand: '星河加速',
    tagline: '稳定好用，售后 24 小时在线',
    intro: '使用遇到问题请联系店铺客服。\n换手机：在新手机的 App 里添加订阅链接即可。',
    cards: [],
    batches: [],
    filter: 'all',
    sel: new Set(),
    lastBatchOpen: null,
  }
  Object.assign(st, JSON.parse(localStorage.getItem('proto-gc-brand') || '{}'))
  if (S.s === 'rs1' || S.s === 'rs2') {
    addBatch('m', 15, '12-10 09:12')
    addBatch('f', 3, '12-11 20:40')
    const c = st.cards
    for (let i = 0; i < 5; i++) Object.assign(c[i], { revealed: '12-10 09:30' })
    Object.assign(c[0], { redeemed: '12-10 21:05' })
    Object.assign(c[1], { redeemed: '12-12 08:47' })
    Object.assign(c[14], { voided: '12-11 10:02' })
  }
}
function addBatch(planId, n, at) {
  const p = PLANS.find((x) => x.id === planId)
  const b = { id: 'B' + (st.batches.length + 1), plan: p, n, at, total: p.price * n }
  st.batches.unshift(b)
  for (let i = 0; i < n; i++) st.cards.push({ id: 'C' + st.cards.length, code: newCode(), plan: p, batch: b.id, opened: at })
  return b
}
const status = (c) => (c.voided ? 'void' : c.redeemed ? 'used' : c.revealed ? 'out' : 'stock')
const ST_TEXT = { stock: '没取出', out: '已取出', used: '已兑换', void: '已退款' }
const ST_TAG = { stock: 't-stock', out: 't-out', used: 't-used', void: 't-void' }

// ---------------- 分销中心：礼品卡 ----------------
function centerHead(active) {
  return `
  <h1>分销中心</h1>
  ${!st.active ? '<div class="note" role="status">分销资格已暂停：不能开卡、取卡密。已卖出的卡照常能兑换，已兑换的客户照常使用。</div>' : ''}
  <section class="card"><div class="row">
    <div><div class="muted">余额</div><div class="big">${yuan(st.balance)}</div></div><span class="sp"></span>
    <button class="btn" id="openSubs">开订阅</button>
    <button class="btn hot" id="openCards" ${st.active ? '' : 'disabled'}>开礼品卡</button>
  </div><div class="muted" style="margin-top:6px">今天还能开 ${st.dailyLimit - st.todayOpened} 份（订阅和礼品卡合计）</div></section>
  <nav class="tabs"><button class="tab">订阅</button><button class="tab ${active === 'cards' ? 'on' : ''}" data-go="cards">礼品卡</button><button class="tab" data-toast="统计是原来的功能，原型里不演示">统计</button><!-- --><button class="tab ${active === 'settings' ? 'on' : ''}" data-go="settings">设置</button></nav>`
}

function renderCards() {
  const cs = st.cards
  const cnt = { all: cs.length, stock: 0, out: 0, used: 0, void: 0 }
  cs.forEach((c) => cnt[status(c)]++)
  const needle = norm(st.q || '')
  const shown = cs
    .filter((c) => st.filter === 'all' || status(c) === st.filter)
    .filter((c) => !needle || norm(c.code).endsWith(needle))
    .reverse()
  const selCards = cs.filter((c) => st.sel.has(c.id))
  const selStock = selCards.filter((c) => status(c) === 'stock').length
  const selOut = selCards.filter((c) => status(c) === 'out').length
  app.className = ''
  app.innerHTML = `${centerHead('cards')}
  ${
    cs.length === 0
      ? `<section class="card"><h2>还没有礼品卡</h2><p class="muted">礼品卡是一张卡密：你开好卡，把卡密卖给客户；客户在兑换页自己兑换，拿到订阅链接。<br>没取出过的卡可以随时退款，按开卡时付的钱原数退回余额。</p>
      <button class="btn hot" id="openCards2" ${st.active ? '' : 'disabled'}>开第一批礼品卡</button></section>`
      : `<section class="card">
    <div class="row"><h2 style="margin:0">礼品卡</h2><span class="sp"></span>
      <button class="btn sm" id="takeN" ${st.active && cnt.stock ? '' : 'disabled'}>取卡密</button></div>
    <p class="muted" style="margin:6px 0 12px">没取出的卡能退款，开卡时付的钱原数退回余额。卡密第一次显示、复制或下载后就不能自助退款了，所以要卖几张取几张。</p>
    <label class="f" style="margin-bottom:8px">按卡号末尾找<input id="cq" class="mono" placeholder="如 GYEW" value="${esc(st.q || '')}" autocomplete="off"></label>
    <div class="chips">${['all', 'stock', 'out', 'used', 'void'].map((k) => `<button class="chip ${st.filter === k ? 'on' : ''}" data-f="${k}">${k === 'all' ? '全部' : ST_TEXT[k]} ${cnt[k]}</button>`).join('')}</div>
    ${
      st.sel.size
        ? `<div class="row" style="position:sticky;top:8px;z-index:2;margin:0 0 8px;padding:8px 10px;background:#eef3ef;border-radius:10px;box-shadow:0 4px 12px -6px rgba(0,0,0,.25)">已选 ${st.sel.size} 张<span class="sp"></span>
      <button class="btn sm" id="selReveal" ${st.active && selStock + selOut ? '' : 'disabled'}>取卡密</button>
      <button class="btn sm danger" style="margin-left:18px" id="selRefund" ${st.active && selStock ? '' : 'disabled'}>退款${selStock ? `（${selStock} 张没取出的）` : ''}</button>
      <button class="btn sm" id="selClear">取消选择</button></div>`
        : ''
    }
    <label class="check" style="margin:0 0 4px"><input type="checkbox" id="selAll"> 全选这里能取卡密的</label>
    <ul class="clist">
    ${shown
      .map((c) => {
        const s = status(c)
        const when = s === 'used' ? `兑换于 ${c.redeemed}` : s === 'out' ? `取出于 ${c.revealed}` : s === 'void' ? `退款于 ${c.voided}` : `开于 ${c.opened}`
        const act =
          s === 'stock'
            ? `<button class="btn sm" data-reveal="${c.id}" ${st.active ? '' : 'disabled'}>取卡密</button><button class="btn sm danger" data-refund="${c.id}" ${st.active ? '' : 'disabled'}>退款</button>`
            : s === 'out'
              ? `<button class="btn sm" data-reveal="${c.id}" ${st.active ? '' : 'disabled'}>看卡密</button>`
              : ''
        return `<li class="crow"><input type="checkbox" data-sel="${c.id}" ${st.sel.has(c.id) ? 'checked' : ''} ${s === 'used' || s === 'void' ? 'disabled' : ''} aria-label="选择 ${mask(c.code)}">
        <div class="cmain"><div><span class="mono">${mask(c.code)}</span> <span class="tag ${ST_TAG[s]}">${ST_TEXT[s]}</span></div><div class="muted">${c.plan.name} · ${when}</div></div>
        <div class="cact">${act}</div></li>`
      })
      .join('')}
    </ul>
    <p class="muted">已兑换的卡由客户自己管理，这里只显示兑换时间。<button class="btn sm" id="helpBuyer">买家来问怎么办</button></p>
  </section>
  <section class="card"><h2>开卡记录</h2><table><thead><tr><th>时间</th><th>套餐</th><th>张数</th><th>花费</th><th class="hide-sm">现状</th></tr></thead><tbody>
  ${st.batches
    .map((b) => {
      const mine = cs.filter((c) => c.batch === b.id)
      const k = { stock: 0, out: 0, used: 0, void: 0 }
      mine.forEach((c) => k[status(c)]++)
      return `<tr><td>${b.at}</td><td>${b.plan.name}</td><td>${b.n}</td><td>${yuan(b.total)}<div class="muted">每张 ${yuan(b.plan.price)}</div></td>
      <td class="hide-sm muted">${['stock', 'out', 'used', 'void'].filter((x) => k[x]).map((x) => `${ST_TEXT[x]} ${k[x]}`).join(' · ')}</td></tr>`
    })
    .join('')}</tbody></table></section>`
  }`
  bindCenter()
  $('#openCards2')?.addEventListener('click', openDialog)
  $('#takeN')?.addEventListener('click', takeDialog)
  $('#cq')?.addEventListener('input', (e) => {
    st.q = e.target.value
    const pos = e.target.selectionStart
    renderCards()
    const el = $('#cq')
    el.focus()
    el.setSelectionRange(pos, pos)
  })
  $('#helpBuyer')?.addEventListener('click', () =>
    show(
      `<h2>买家来问怎么办</h2>
      <p class="muted" style="margin-top:0">兑换页：<span class="mono">https://redeem.example.test/redeem</span></p>
      <dl class="kv"><dt>换手机、链接丢了</dt><dd>让买家打开兑换页，点「找回已兑换的」，用兑换时给他的管理编号和他设的密码找回链接；在那里也能换新链接，让旧手机不能再用。</dd>
      <dt>管理密码忘了</dt><dd>我们没法替他找回，也没法替他改。请他带上卡号末尾和购买记录提交工单，客服核实后处理。</dd>
      <dt>已取出、还没兑换的卡说用不了</dt><dd>先请买家核对是否输错。还不行，提交工单写明卡号末尾，客服核查。</dd></dl>
      <p class="muted">已兑换的卡归买家自己，你这里不能看链接、不能退款或停用。</p>
      <div class="row"><a class="btn" href="#">提交工单</a><span class="sp"></span><button class="btn hot" data-close>知道了</button></div>`,
    ),
  )
  app.querySelectorAll('[data-f]').forEach((b) => b.addEventListener('click', () => ((st.filter = b.dataset.f), renderCards())))
  app.querySelectorAll('[data-sel]').forEach((b) =>
    b.addEventListener('change', () => {
      b.checked ? st.sel.add(b.dataset.sel) : st.sel.delete(b.dataset.sel)
      renderCards()
    }),
  )
  $('#selAll')?.addEventListener('change', (e) => {
    shown.filter((c) => ['stock', 'out'].includes(status(c))).forEach((c) => (e.target.checked ? st.sel.add(c.id) : st.sel.delete(c.id)))
    renderCards()
  })
  $('#selClear')?.addEventListener('click', () => (st.sel.clear(), renderCards()))
  $('#selReveal')?.addEventListener('click', () => revealDialog(selCards.filter((c) => ['stock', 'out'].includes(status(c)))))
  $('#selRefund')?.addEventListener('click', () => refundDialog(selCards.filter((c) => status(c) === 'stock')))
  app.querySelectorAll('[data-reveal]').forEach((b) => b.addEventListener('click', () => revealDialog([st.cards.find((c) => c.id === b.dataset.reveal)])))
  app.querySelectorAll('[data-refund]').forEach((b) => b.addEventListener('click', () => refundDialog([st.cards.find((c) => c.id === b.dataset.refund)])))
}
function bindCenter() {
  $('#openCards')?.addEventListener('click', openDialog)
  app.querySelectorAll('[data-toast]').forEach((b) => b.addEventListener('click', () => toast(b.dataset.toast)))
  $('#openSubs')?.addEventListener('click', () => toast('开订阅是原来的功能，原型里不演示'))
  app.querySelectorAll('[data-go]').forEach((b) => b.addEventListener('click', () => go(b.dataset.go)))
}

function show(html, bind) {
  dlg.innerHTML = html
  if (!dlg.open) dlg.showModal()
  dlg.querySelectorAll('[data-close]').forEach((b) => b.addEventListener('click', () => dlg.close()))
  bind?.()
}

function openDialog() {
  const left = st.dailyLimit - st.todayOpened
  show(
    `<h2>开礼品卡</h2>
    <label class="f">套餐<select id="oPlan">${PLANS.map((p) => `<option value="${p.id}">${p.name} · 每张 ${yuan(p.price)}</option>`).join('')}</select></label>
    <label class="f">张数<input id="oN" type="number" min="1" max="200" value="10" inputmode="numeric"><small>一次 1–200 张，今天还能开 ${left} 份</small></label>
    <div class="kv"><dt>合计</dt><dd id="oTotal"></dd><dt>开完余额</dt><dd id="oLeft"></dd></div>
    <div class="ok" style="background:#f1f4f1;color:var(--text-2)">卡密永不过期。客户兑换后，第一次在 App 里更新才开始计时。礼品卡不能续费，到期后客户再买一张新卡。</div>
    <div id="oErr"></div>
    <div class="row"><span class="sp"></span><button class="btn" data-close>取消</button><button class="btn hot" id="oGo">付款开卡</button></div>`,
    () => {
      const calc = () => {
        const p = PLANS.find((x) => x.id === $('#oPlan').value)
        const n = Math.max(0, parseInt($('#oN').value || '0', 10))
        $('#oTotal').textContent = `${yuan(p.price * n)}（${n} 张 × ${yuan(p.price)}）`
        $('#oLeft').textContent = yuan(st.balance - p.price * n)
        return { p, n }
      }
      calc()
      $('#oPlan').addEventListener('change', calc)
      $('#oN').addEventListener('input', calc)
      $('#oGo').addEventListener('click', () => {
        const { p, n } = calc()
        if (n < 1 || n > 200) return ($('#oErr').innerHTML = '<div class="err">一次开 1–200 张</div>')
        if (n > left) return ($('#oErr').innerHTML = `<div class="err">每天最多开 ${st.dailyLimit} 份，今天还能开 ${left} 份</div>`)
        if (p.price * n > st.balance) return ($('#oErr').innerHTML = '<div class="err">余额不够，请先充值</div>')
        st.balance -= p.price * n
        st.todayOpened += n
        addBatch(p.id, n, '12-13 15:20')
        st.filter = 'stock'
        dlg.close()
        toast(`已开 ${n} 张${p.name}，要卖的时候再取卡密`)
        renderCards()
      })
    },
  )
}

function takeDialog() {
  const stockBy = PLANS.map((p) => ({ p, n: st.cards.filter((c) => c.plan === p && status(c) === 'stock').length })).filter((x) => x.n)
  show(
    `<h2>取卡密</h2>
    <label class="f">套餐<select id="tPlan">${stockBy.map((x) => `<option value="${x.p.id}">${x.p.name}（还有 ${x.n} 张没取出）</option>`).join('')}</select></label>
    <label class="f">取几张<input id="tN" type="number" min="1" value="1" inputmode="numeric"></label>
    <div class="note">取出后，这几张就<b>不能自助退款</b>了（我们没法确认卡密有没有给出去）。没取的照样能退。</div>
    <div class="row"><span class="sp"></span><button class="btn" data-close>取消</button><button class="btn hot" id="tGo">取出卡密</button></div>`,
    () =>
      $('#tGo').addEventListener('click', () => {
        const p = PLANS.find((x) => x.id === $('#tPlan').value)
        const n = parseInt($('#tN').value || '0', 10)
        const pool = st.cards.filter((c) => c.plan === p && status(c) === 'stock').slice(0, Math.max(n, 0))
        if (!pool.length) return
        doReveal(pool)
      }),
  )
}

function revealDialog(cards) {
  const fresh = cards.filter((c) => status(c) === 'stock').length
  if (!fresh) return doReveal(cards)
  show(
    `<h2>取出 ${cards.length} 张卡密</h2>
    <div class="note">${fresh === cards.length ? `这 ${fresh} 张` : `其中 ${fresh} 张还没取出过，`}取出后就<b>不能自助退款</b>了（我们没法确认卡密有没有给出去）。要卖几张取几张。</div>
    <div class="row"><span class="sp"></span><button class="btn" data-close>取消</button><button class="btn hot" id="rGo">取出卡密</button></div>`,
    () => $('#rGo').addEventListener('click', () => doReveal(cards)),
  )
}
function doReveal(cards) {
  cards.forEach((c) => (c.revealed ||= '12-13 15:22'))
  st.sel.clear()
  const text = cards.map((c) => c.code).join('\n')
  show(
    `<h2>${cards.length} 张卡密</h2>
    <p class="muted">客户在兑换页输入卡密就能兑换。兑换页地址：<span class="mono">https://redeem.example.test/redeem</span></p>
    <div class="codebox" id="codes">${esc(text)}</div>
    <div class="row" style="margin-top:12px"><button class="btn" id="cCopy">复制全部</button><button class="btn" id="cTxt">下载 TXT</button><span class="sp"></span><button class="btn hot" data-close>好了</button></div>`,
    () => {
      $('#cCopy').addEventListener('click', () => (navigator.clipboard?.writeText('兑换页：https://redeem.example.test/redeem\n' + text).catch(() => {}), toast(`已复制 ${cards.length} 张卡密，开头带兑换页地址`)))
      $('#cTxt').addEventListener('click', () => toast(`已下载 礼品卡-${cards[0].plan.name}-${cards.length}张.txt`))
    },
  )
  renderCards()
}

function refundDialog(cards) {
  const sum = cards.reduce((a, c) => a + c.plan.price, 0)
  show(
    `<h2>退款 ${cards.length} 张</h2>
    <p class="muted">${[...new Set(cards.map((c) => c.plan.name))].map((n) => `${n} ${cards.filter((c) => c.plan.name === n).length} 张`).join('、')}：尾号 ${cards.map((c) => c.code.slice(-4)).join('、')}</p>
    <p>退回 <b>${yuan(sum)}</b> 到你的余额（开卡时付的钱原数退回）。</p>
    <div class="note">退款后这${cards.length > 1 ? '些' : '张'}卡作废，卡密不能再兑换。</div>
    <div class="row"><span class="sp"></span><button class="btn" data-close>取消</button><button class="btn danger" id="fGo">退款 ${yuan(sum)}</button></div>`,
    () =>
      $('#fGo').addEventListener('click', () => {
        cards.forEach((c) => (c.voided = '12-13 15:25'))
        st.balance += sum
        st.sel.clear()
        dlg.close()
        toast(`已退 ${yuan(sum)} 到余额`)
        renderCards()
      }),
  )
}

function renderSettings() {
  app.className = ''
  app.innerHTML = `${centerHead('settings')}
  <section class="card"><h2>品牌</h2>
    <p class="muted">客户兑换后、用浏览器打开订阅链接时看到的页面上显示这些内容，不填就不显示。改了以后，已经卖出的卡也显示新内容。</p>
    <label class="f">品牌名<input id="sB" maxlength="40" value="${esc(st.brand)}"><small>也是客户 App 里这份订阅显示的名字，最多 40 个字</small></label>
    <label class="f">简介<input id="sT" maxlength="60" value="${esc(st.tagline)}"><small>一句话，最多 60 个字</small></label>
    <label class="f">介绍<textarea id="sI" rows="5" maxlength="500">${esc(st.intro)}</textarea><small>使用说明、售后方式，最多 500 个字。写的网址只显示文字，不能点</small></label>
    <div class="row"><a class="btn" href="#s=imp&screen=import&clean=1">看看客户看到的页面</a><span class="sp"></span><button class="btn hot" id="sSave" ${st.active ? '' : 'disabled'}>保存</button></div>
  </section>`
  bindCenter()
  $('#sSave')?.addEventListener('click', () => {
    st.brand = $('#sB').value.trim()
    st.tagline = $('#sT').value.trim()
    st.intro = $('#sI').value.trim()
    localStorage.setItem('proto-gc-brand', JSON.stringify({ brand: st.brand, tagline: st.tagline, intro: st.intro }))
    toast('已保存')
  })
}

// ---------------- 公共兑换页 ----------------
const RD = { codes: {}, attempts: 0, failNext: false }
function seedRedeem() {
  RD.codes = {
    'PD7K3MQ9XA2BHCW5RT': { plan: PLANS[0], used: false },
    'PDAAAABBBBCCCCDDDD': { plan: PLANS[2], used: false },
    'PD2222333344445555': { plan: PLANS[0], used: true },
  }
  RD.accounts = { 'G7Q4-M2KX-9TPA': { pw: 'abc12345', plan: PLANS[0], link: 'https://sub.example.test/s/8f3kQ2', pending: true } }
  RD.attempts = 0
  // 跨页面保留兑换结果（换机找回要用）；地址带 reset=1 时清空
  if (q.get('reset') === '1') localStorage.removeItem('proto-gc-rd')
  const saved = JSON.parse(localStorage.getItem('proto-gc-rd') || 'null')
  if (saved) {
    Object.entries(saved.used).forEach(([k, v]) => RD.codes[k] && (RD.codes[k].used = v))
    Object.entries(saved.accounts).forEach(([k, a]) => (RD.accounts[k] = { ...a, plan: PLANS.find((p) => p.id === a.plan) }))
  }
}
function saveRedeem() {
  const used = Object.fromEntries(Object.entries(RD.codes).map(([k, v]) => [k, v.used]))
  const accounts = Object.fromEntries(Object.entries(RD.accounts).map(([k, a]) => [k, { ...a, plan: a.plan.id }]))
  localStorage.setItem('proto-gc-rd', JSON.stringify({ used, accounts }))
}
const norm = (s) => s.toUpperCase().replace(/[^0-9A-Z]/g, '')
let rdState = { step: 'code', code: '', card: null, err: '', result: null, mg: null }

function redeemShell(inner, tab) {
  app.className = 'narrow'
  app.innerHTML = `<h1>兑换礼品卡</h1><p class="sub">不用注册。兑换后直接拿到订阅链接。</p>
  <div class="seg" role="tablist"><button role="tab" class="${tab === 'redeem' ? 'on' : ''}" data-tab="redeem">兑换卡密</button><button role="tab" class="${tab === 'manage' ? 'on' : ''}" data-tab="manage">找回已兑换的</button></div>${inner}`
  app.querySelectorAll('[data-tab]').forEach((b) => b.addEventListener('click', () => go(b.dataset.tab)))
}

function renderRedeem() {
  const r = rdState
  if (r.result) return renderRedeemDone()
  let inner
  if (r.step === 'code') {
    inner = `<section class="card"><label class="f">卡密<input id="rC" class="mono" autocomplete="off" autocapitalize="characters" placeholder="PD-XXXX-XXXX-XXXX-XXXX" value="${esc(r.code)}"><small>空格、横线、大小写都没关系</small></label>
      ${r.err ? `<div class="err" role="alert">${r.err}</div>` : ''}
      <button class="btn hot full" id="rNext">下一步</button></section>`
  } else {
    inner = `<section class="card"><div class="ok"><b>${r.card.plan.name}</b> · ${r.card.plan.spec}<br>App 第一次连上后才开始计时</div>
      <h2 style="margin-top:14px">设一个管理密码</h2>
      <p class="muted" style="margin-top:0">换手机、链接找不到时，用它和兑换后给你的<b>管理编号</b>找回订阅。我们没有你的手机号和邮箱，忘了没法找回。</p>
      <label class="f">管理密码<input id="rP1" type="password" autocomplete="new-password" minlength="8"><small>至少 8 位</small></label>
      <label class="f">再输一次<input id="rP2" type="password" autocomplete="new-password"></label>
      ${r.err ? `<div class="err" role="alert">${r.err}</div>` : ''}
      <button class="btn hot full" id="rGo">兑换</button>
      <p style="text-align:center;margin:10px 0 0"><button class="btn sm" id="rBack">换一张卡</button></p></section>`
  }
  redeemShell(inner, 'redeem')
  $('#rNext')?.addEventListener('click', () => {
    r.code = $('#rC').value
    const n = norm(r.code)
    RD.attempts++
    if (RD.attempts > 8) r.err = '试得太多了，请 10 分钟后再试'
    else if (!RD.codes[n] || RD.codes[n].used) r.err = '这个卡密用不了：可能输错了、已经兑换过或已退款。请核对后再试，或联系卖给你的店家。'
    else ((r.err = ''), (r.card = RD.codes[n]), (r.step = 'pw'))
    renderRedeem()
  })
  $('#rBack')?.addEventListener('click', () => ((r.step = 'code'), (r.err = ''), renderRedeem()))
  $('#rGo')?.addEventListener('click', () => {
    const p1 = $('#rP1').value
    const p2 = $('#rP2').value
    if (p1.length < 8) return ((r.err = '管理密码至少 8 位'), renderRedeem())
    if (p1 !== p2) return ((r.err = '两次输入的密码不一样'), renderRedeem())
    if (RD.failNext) {
      RD.failNext = false
      r.err = '网络断了，没收到结果。再点一次「兑换」就行，不会重复兑换。'
      r.pwKeep = p1
      return renderRedeem()
    }
    r.card.used = true
    const id = 'G7Q4-M2KX-' + norm(r.code).slice(-4)
    RD.accounts[id] = { pw: p1, plan: r.card.plan, link: 'https://sub.example.test/s/' + norm(r.code).slice(2, 10).toLowerCase(), pending: true }
    r.result = { id, ...RD.accounts[id] }
    saveRedeem()
    r.err = ''
    renderRedeem()
  })
}

function renderRedeemDone() {
  const x = rdState.result
  redeemShell(
    `<section class="card"><div class="ok" role="status"><b>兑换成功</b>。原卡密已失效。</div>
    <h2><span class="stepnum">1</span>把订阅链接添加到 App</h2>
    <div class="linkbox" id="lk">${esc(x.link)}</div>
    <div class="row" style="margin:10px 0 4px"><button class="btn hot" id="dCopy">复制链接</button><a class="btn" href="#s=imp&screen=import&clean=1">添加到 App</a></div>
    <p class="muted">没装 App 或一键添加没反应：复制链接，在 App 里选「从剪贴板导入」。</p>
    <p class="muted">${x.plan.name} · ${x.plan.spec}。App 第一次连上后才开始计时。</p>
    <h2 style="margin-top:18px"><span class="stepnum">2</span>保存管理编号</h2>
    <p class="muted" style="margin-top:0">换手机或链接找不到时，用管理编号 + 刚才设的密码在本页「找回已兑换的」里找回。</p>
    <div class="big mono" style="font-size:22px">${x.id}</div>
    <div class="row" style="margin-top:10px"><button class="btn" id="dId">复制管理编号</button><button class="btn" id="dTxt">下载保存（TXT）</button></div>
    <p class="muted">下载的文件里有链接和管理编号，没有密码。</p></section>`,
    'redeem',
  )
  $('#dCopy').addEventListener('click', () => toast('已复制订阅链接'))
  $('#dId').addEventListener('click', () => toast('已复制管理编号'))
  $('#dTxt').addEventListener('click', () => toast('已下载 订阅凭证.txt'))
}

function renderManage() {
  const m = rdState.mg
  if (m?.ok) {
    const a = RD.accounts[m.id]
    redeemShell(
      `<section class="card"><div class="muted">管理编号 <span class="mono">${m.id}</span></div>
      <dl class="kv"><dt>套餐</dt><dd>${a.plan.name}</dd><dt>状态</dt><dd>${a.pending ? '还没开始计时（App 第一次连上后开始）' : '可用到 01-12 21:05'}</dd><dt>流量</dt><dd>${a.pending ? '100 GB 未用' : '已用 12.4 GB / 100 GB'}</dd></dl>
      <h2 style="margin-top:12px">订阅链接</h2><div class="linkbox">${esc(a.link)}</div>
      <div class="row" style="margin-top:10px"><button class="btn hot" id="mCopy">复制链接</button><a class="btn" href="#s=imp&screen=import&clean=1">添加到 App</a></div>
      <p class="muted">换手机：在新手机的 App 里添加这条链接就行。</p>
      <div class="row" style="margin-top:6px"><button class="btn sm" id="mTxt">下载保存（TXT）</button></div>
      <hr style="border:0;border-top:1px solid var(--line);margin:16px 0">
      <h2>手机丢了，或链接被别人知道了？</h2><p class="muted" style="margin-top:0">换一条新链接，旧链接马上失效：丢了的手机、别人的设备都不能再用。你自己的设备要重新添加新链接。</p>
      <button class="btn danger" id="mRot">换新链接</button>
      <p style="margin:14px 0 0"><button class="btn sm" id="mOut">退出</button></p></section>`,
      'manage',
    )
    $('#mCopy').addEventListener('click', () => toast('已复制订阅链接'))
    $('#mTxt').addEventListener('click', () => toast('已下载 订阅凭证.txt（新链接）'))
    $('#mOut').addEventListener('click', () => ((rdState.mg = null), renderManage()))
    $('#mRot').addEventListener('click', () =>
      show(
        `<h2>换新链接</h2><div class="note">旧链接马上失效。手机、电脑上用旧链接的 App 都会断开，要重新添加新链接。</div>
        <div class="row"><span class="sp"></span><button class="btn" data-close>取消</button><button class="btn danger" id="mRotGo">换新链接</button></div>`,
        () =>
          $('#mRotGo').addEventListener('click', () => {
            a.link = 'https://sub.example.test/s/n' + Math.random().toString(36).slice(2, 8)
            saveRedeem()
            dlg.close()
            toast('已换新链接，旧链接已失效。请重新添加到 App，并重新下载保存。')
            renderManage()
          }),
      ),
    )
    return
  }
  redeemShell(
    `<section class="card"><p class="muted" style="margin-top:0">兑换时给你的管理编号和你设的管理密码。</p>
    <label class="f">管理编号<input id="mI" class="mono" autocapitalize="characters" placeholder="XXXX-XXXX-XXXX" value="${esc(m?.id || '')}"></label>
    <label class="f">管理密码<input id="mP" type="password" autocomplete="current-password"></label>
    ${m?.err ? `<div class="err" role="alert">${m.err}</div>` : ''}
    <button class="btn hot full" id="mGo">找回订阅</button>
    <p class="muted">还没兑换？在「兑换卡密」里输入卡密。管理密码忘了没法找回，请联系卖给你的店家。</p></section>`,
    'manage',
  )
  $('#mGo').addEventListener('click', () => {
    const raw = $('#mI').value
    const id = Object.keys(RD.accounts).find((k) => norm(k) === norm(raw))
    RD.attempts++
    if (RD.attempts > 8) rdState.mg = { id: raw, err: '试得太多了，请 10 分钟后再试' }
    else if (!id || RD.accounts[id].pw !== $('#mP').value) rdState.mg = { id: raw, err: '管理编号或密码不对' }
    else rdState.mg = { id, ok: true }
    renderManage()
  })
}

// ---------------- 导入页 ----------------
function renderImport() {
  app.className = 'narrow'
  app.innerHTML = `<section class="card">
    <p class="imp-brand">${esc(st.brand || '标准月卡')}</p>${st.tagline ? `<p class="imp-tag">${esc(st.tagline)}</p>` : ''}
    <dl class="kv"><dt>状态</dt><dd>App 第一次连上后才开始计时</dd><dt>流量</dt><dd>100 GB</dd></dl>
    <div class="row" style="margin:12px 0"><button class="btn hot">一键导入 Clash</button><button class="btn">一键导入 Shadowrocket</button><button class="btn">复制链接</button></div>
    ${st.intro ? `<h2 style="margin-top:16px">店家说明</h2><div class="imp-intro">${esc(st.intro)}</div>` : ''}
  </section>`
}

// ---------------- 路由 ----------------
function go(screen) {
  S.screen = screen
  const h = new URLSearchParams(location.hash.slice(1))
  h.set('screen', screen)
  history.replaceState(null, '', '#' + h.toString())
  render()
}
function render() {
  if (S.screen === 'cards') renderCards()
  else if (S.screen === 'settings') renderSettings()
  else if (S.screen === 'redeem') renderRedeem()
  else if (S.screen === 'manage') renderManage()
  else renderImport()
}
// 只改 # 后面时浏览器不重新加载：一律重新加载，场景与页面从地址重来
window.addEventListener('hashchange', () => location.reload())
const sSel = $('#sSel')
const pSel = $('#pSel')
sSel.innerHTML = Object.entries(SCEN).map(([k, v]) => `<option value="${k}">${k} ${v}</option>`).join('')
pSel.innerHTML = Object.entries(SCREENS).map(([k, v]) => `<option value="${k}">${v}</option>`).join('')
sSel.value = S.s
pSel.value = S.screen
sSel.addEventListener('change', () => {
  location.hash = `s=${sSel.value}&screen=${pSel.value}`
  location.reload()
})
pSel.addEventListener('change', () => go(pSel.value))
// 测「网络重试」：地址带 &flaky=1 时第一次兑换假装断网
if (q.get('flaky') === '1') RD.failNext = true
seed()
seedRedeem()
if (S.s === 'rs0') st.cards = []
render()
