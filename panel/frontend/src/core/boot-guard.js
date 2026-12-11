// 启动哨兵：前端整页起不来时（老浏览器不认新语法、不支持 module、入口脚本没拿到、依赖在加载时就抛错）上报一条。
// 为什么不靠 shell/crash-report.ts：它装在入口模块里，入口解析失败或 import 时抛错，它根本没机会装上。
// 所以这里是入口页里第一个脚本（在 theme-boot 之前）、外链经典脚本（CSP 不许内联），只用 ES5 写：
// 构建时用 acorn 按 ES5 解析（vite.config.ts 的 bootScripts），不认的语法直接构建失败。
// 正常页面不发任何请求：入口装好报错上报（installCrashReporter）时设 window.__pandoraBooted，之后的报错归它管；
// 页面 load 后再等 5 秒还没设，才把收集到的报错（最多 3 条）连同原因发到本入口的 POST v1/client-errors（source=boot）。
// 只发报错本身与 hash 路由的模块名，发不出去就算了。
;(function () {
  if (!window.addEventListener || !window.XMLHttpRequest) return
  var errors = [], sent = false

  // 只留文件名与行列号（栈的样子），服务端还会再脱敏一遍
  function where(file, line, col) {
    var name = String(file || '').split('?')[0].split('#')[0]
    name = name.slice(name.lastIndexOf('/') + 1)
    return name ? 'at ' + name + ':' + (line || 0) + ':' + (col || 0) : ''
  }

  // 捕获阶段：脚本与样式表加载失败的 error 事件不冒泡，只在捕获阶段看得到
  function onError(event) {
    if (window.__pandoraBooted || errors.length >= 3) return
    var target = event.target
    // window 自己没有 tagName：抛出的报错走下面
    if (target && target.tagName) {
      if (target.tagName !== 'SCRIPT' && target.tagName !== 'LINK') return
      errors.push({ name: 'LoadError', message: target.tagName.toLowerCase() + ' failed to load', at: where(target.src || target.href) })
      return
    }
    var thrown = event.error
    errors.push({
      name: (thrown && thrown.name) || 'Error',
      message: String((thrown && thrown.message) || event.message || ''),
      at: where(event.filename, event.lineno, event.colno),
    })
  }
  addEventListener('error', onError, true)

  // 与 Go clientlog 的 Page 同口径：只留 hash 路由第一段的模块名，后面的段（编号、令牌）不发
  function page() {
    var first = String(location.hash).replace(/^#\/?/, '').split('?')[0].split('/')[0]
    if (!first) return '/'
    return /^[a-z]{1,12}(-[a-z]{1,12}){0,3}$/.test(first) ? '/' + first : '/:x'
  }

  // 能力探测：UA 自报的内核版本不可信（12-11 两台写 Chromium 89、91 的安卓都不认 ??），按内置 API 有没有估真实引擎版本。
  // 7 位依次是 Array#flat、globalThis、Promise.allSettled、String#replaceAll、Array#at、Array#findLast、Array#toSorted，
  // Chromium 依次从 69、71、76、85、92、97、110 起有（error-groups.sh 的 probe 照这张表估区间，改了两边同改）。
  // ?? 与 ?. 能不能解析测不了：CSP 不许 eval，而解析失败本身就是上报的报错。只在要上报时才探，正常页面不跑。
  function probe() {
    var a = Array.prototype, bits = ''
    var has = [a.flat, typeof globalThis == 'object', typeof Promise == 'function' && Promise.allSettled, ''.replaceAll, a.at, a.findLast, a.toSorted]
    for (var i = 0; i < 7; i++) bits += has[i] ? 1 : 0
    return bits
  }

  function report() {
    if (sent || window.__pandoraBooted) return
    sent = true
    var first = errors[0], name = 'BootTimeout', message = 'app did not start within 5s after load', stack = []
    if (!('noModule' in document.createElement('script'))) {
      name = 'NoModule'
      message = 'browser does not support module scripts'
    } else if (first) {
      name = first.name
      message = first.message
    }
    for (var i = 0; i < errors.length; i++) stack.push(errors[i].name + ': ' + errors[i].message + (errors[i].at ? ' ' + errors[i].at : ''))
    try {
      var xhr = new XMLHttpRequest()
      xhr.open('POST', 'v1/client-errors')
      xhr.setRequestHeader('Content-Type', 'application/json')
      xhr.send(JSON.stringify({
        source: 'boot',
        name: name.slice(0, 200),
        message: message.slice(0, 1000),
        stack: stack.join('\n').slice(0, 4000),
        page: page(),
        probe: probe()
      }))
      // ES5 的 catch 必须带参数（省略参数是 ES2019），参数用不上
      // eslint-disable-next-line @typescript-eslint/no-unused-vars
    } catch (e) {
      // 发不出去：不报了
    }
  }

  addEventListener('load', function () {
    setTimeout(report, 5000)
  })
})()
