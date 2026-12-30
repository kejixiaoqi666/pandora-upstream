// 为什么不写进入口模块：module 脚本是延迟执行的，浏览器可能先按浅色画一帧，
// 深色用户每次打开都会闪白。CSP 没有 unsafe-inline，不能用内联脚本，
// 所以它是一个独立的外链经典脚本，阻塞解析、只做首帧前必须做的事。
(function () {
  var theme = 'light'
  var storage = null
  var root = document.documentElement
  try {
    storage = window.localStorage
    if (storage.getItem('pandora-theme') === 'dark') theme = 'dark'
  } catch {
    // 隐私模式等禁用存储的环境：按默认浅色
  }
  root.setAttribute('data-theme', theme)
  // 密度（D1）：用户端舒适、管理后台紧凑。字号、控件高度、间距、动效都按它取值（styles/tokens.css、roles.css），
  // 不写就没有这些令牌，所以和主题一样在首帧前写。入口由 index.html 的 <html data-app> 给出
  root.setAttribute('data-density', root.getAttribute('data-app') === 'customer' ? 'comfortable' : 'compact')

  // 一次性搬迁（改名批次 N1，2026-11-30）：用户端在浏览器里的登录标志与外观缓存从 pandora-portal-* 改名为
  // pandora-customer-*。升级前就登录着的浏览器，第一次打开新版页面时在这里搬一次：旧键在、新键不在就搬过去，
  // 旧键一律删掉；新键已经有了就以新键为准。必须在下面任何一处读这两个键之前做，否则新页面读不到登录标志，
  // 不去恢复会话，用户看起来像掉线。两个入口同源、共用存储，哪边先打开都搬。2027-01-29 起删（到期由 Amp 一次性日程提醒）
  try {
    if (storage) {
      var renamed = ['session', 'appearance']
      for (var r = 0; r < renamed.length; r++) {
        var before = storage.getItem('pandora-portal-' + renamed[r])
        if (before === null) continue
        if (storage.getItem('pandora-customer-' + renamed[r]) === null) storage.setItem('pandora-customer-' + renamed[r], before)
        storage.removeItem('pandora-portal-' + renamed[r])
      }
    }
  } catch {
    // 存储读写不了：不搬，按未登录处理，与没有标志时一样
  }
  // 这一端有登录标志（冷启动多半是刷新后仍登录着）：让 styles/boot.css 在脚本到齐前先画外框剪影；没有标志要去登录页或首页，不画
  try {
    var bootApp = root.getAttribute('data-app')
    if ((bootApp === 'admin' || bootApp === 'customer') && storage && storage.getItem('pandora-' + bootApp + '-session') === '1') root.setAttribute('data-boot', '1')
  } catch {
    // 存储读不了就不画剪影
  }

  // 用户端首页片段（服务端插在 #root 之前，见 customer/home.ts）：有用户端登录标志（pandora-customer-session，不含秘密；令牌只在内存）、地址带 hash 页面或邀请码时，
  // 首帧前先藏起来（<html data-home="off">，样式在 customer/home.css），免得已登录用户和直接进登录页的访客闪一下首页；
  // 真值由 App.tsx 挂载后按登录状态与地址再定。只在用户端入口；后台与用户端同源，不碰后台。
  // 地址与登录标志分两步读：存储读不了（隐私模式）时地址照样算数
  if (root.getAttribute('data-app') === 'customer') {
    var homeOff = false
    try {
      // 与 router 的 parseHash 同口径：只看 ? 之前的路径，#/?x=1 仍算空地址
      var hash = (window.location.hash || '').split('?')[0]
      homeOff = (hash !== '' && hash !== '#' && hash !== '#/') || /[?&]invite=/.test(window.location.search || '')
    } catch {
      // 读不到地址：按没有页面
    }
    try {
      if (!homeOff && storage && storage.getItem('pandora-customer-session') === '1') homeOff = true
    } catch {
      // 读不到存储：按未登录，App 挂载后再定
    }
    if (homeOff) root.setAttribute('data-home', 'off')
  }

  // 有登录标志（不含秘密）的冷启动：恢复登录的 refresh 在这里先发出，不等入口模块下载、解析完再发，
  // 省掉一轮串行往返（后台的入口脚本没走 CDN，冷启动要下好一阵）。这里只发请求、不读响应：
  // 响应（Promise<Response>）挂在 window.__pandoraBootRefresh 上，由 core/boot-refresh.ts 取走一次、交给 api.ts
  // 按原来的口径解析与写内存令牌（令牌照旧只在 api 的闭包里，不进任何存储）；没人取就作废。
  // 与 api.ts 同一把 navigator.locks（跨标签页串行），同样带 cookie、不走缓存。
  // 地址带快捷 / 邮件登录令牌时不发：那时入口不恢复旧会话（customer/main.tsx 的 restoreSession: false）
  try {
    var app = root.getAttribute('data-app')
    var path = (window.location.hash || '').split('?')[0]
    if (
      (app === 'customer' || app === 'admin') &&
      typeof window.fetch === 'function' &&
      storage &&
      storage.getItem('pandora-' + app + '-session') === '1' &&
      !/^#\/(quick-login|mail-login)\//.test(path)
    ) {
      // 用户端停在「我的套餐」（空地址按它算，同 customer/main.tsx 的预取口径）时让面板顺带回套餐正文，
      // 停在订单页（含点开的一笔）时顺带回待支付单：页面第一次画就知道有没有待支付，不会先画骨架再被顶下去。
      // 省掉 refresh 回来再取的那一轮往返；正文由 api.ts 交给入口校验后写进查询缓存（auth handler 的 preload.go）
      var preload =
        app !== 'customer'
          ? ''
          : path === '' || path === '#' || path === '#/' || path === '#/subs'
            ? 'subscriptions'
            : /^#\/orders(\/|$)/.test(path)
              ? 'pending_orders'
              : ''
      var send = function () {
        return window.fetch(preload ? 'v1/auth/refresh?preload=' + preload : 'v1/auth/refresh', {
          method: 'POST',
          headers: { Accept: 'application/json' },
          credentials: 'same-origin',
          cache: 'no-store',
        })
      }
      var locks = window.navigator && window.navigator.locks
      var pending = locks && locks.request ? locks.request('pandora-' + app + '-refresh', send) : send()
      // 先接住失败，免得没人取时报未处理的拒绝；取走的一方仍会看到原来的拒绝
      pending.catch(function () {})
      Object.defineProperty(window, '__pandoraBootRefresh', { value: pending, configurable: true })
      // 发出之后别的标签页登录或退出（换了人）：这次响应可能是上一个人的令牌与套餐，作废。
      // 从这里就开始听，入口模块还没起来时的广播也算；本页自己的 TokenStore 只在用过这次响应之后才广播，不会误判。
      // 由 core/boot-refresh.ts 的 bootRefreshStale 读，api.ts 据此丢掉整份响应、当场重新 refresh
      var stale = false
      var markStale = function () {
        stale = true
      }
      try {
        if (typeof window.BroadcastChannel === 'function') {
          new window.BroadcastChannel('pandora-' + app + '-auth').addEventListener('message', markStale)
        } else {
          window.addEventListener('storage', function (e) {
            if (e.key === 'pandora-' + app + '-session' || e.key === null) markStale()
          })
        }
      } catch {
        // 听不了就按没换人处理，与改动前一样
      }
      Object.defineProperty(window, '__pandoraBootRefreshStale', {
        value: function () {
          return stale
        },
        configurable: true,
      })
    }
  } catch {
    // 发不出去：入口照旧自己 refresh
  }

  // 用户端的生效主题（后台「外观」里切的那套颜色）：上次从 v1/appearance 拿到的值由
  // customer/appearance.ts 缓存在 pandora-customer-appearance，这里在首帧前写到 <html> 上，
  // 自定义主题的站点不再先画默认色、等接口回来再换色。只在用户端入口（<html data-app="customer">）；
  // 后台与用户端同源、共用 localStorage，不能把用户端的颜色套到后台上。
  // 走 CSSOM（style.setProperty），不受 style-src 约束；只认 -- 开头的属性名。
  // 真值仍以接口为准：appearance.ts 拿到后覆盖页面上的值并刷新缓存
  try {
    if (!storage || root.getAttribute('data-app') !== 'customer') return
    var cached = JSON.parse(storage.getItem('pandora-customer-appearance') || 'null')
    var tokens = cached && cached.v === 1 ? cached[theme] : null
    if (!tokens || typeof tokens !== 'object') return
    var names = Object.keys(tokens)
    for (var i = 0; i < names.length; i++) {
      var value = tokens[names[i]]
      if (/^--[a-z0-9-]+$/.test(names[i]) && typeof value === 'string' && value.length <= 200) {
        root.style.setProperty(names[i], value)
      }
    }
  } catch {
    // 缓存坏了：按默认主题画，接口回来后照常套上
  }
})()
