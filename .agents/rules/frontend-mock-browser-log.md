---
globs:
  - "panel/frontend/dev/browser-log.ts"
  - "panel/frontend/tests/browser-log.test.ts"
  - "panel/frontend/tests/theme-boot.test.ts"
---

# 假后端：浏览器控制台转发

- 浏览器控制台转发 `dev/browser-log.ts` 同样只在 `vite serve` 时挂：注入 `/@pandora-dev/console.js`，把 `console.*`、未捕获错误与未处理的 Promise 拒绝 POST 到 `/@pandora-dev/log`，追加写进 `PANDORA_DEV_LOG`（缺省仓库根 `.amp/in/dev.log`），每行 `时间 [browser] <入口> <级别> <页面> <内容>`。凭据尽力不落盘（**尽力打码，不是保证**：只覆盖下面列的写法，没列的照样会漏，比如键名里夹零宽字符、凭据写在无键名的散文里）。页面脚本序列化对象时按键名打码（`sensitiveKey`），`console.log('token', v)` 这种「标签、值」两个参数的写法按标签打码后一个参数；整条先截断到 4000 字再按文本打码（`redactText`），服务端落盘前同样先截断再打一遍（打码是幂等的）。已覆盖：键名含 token / passw / secret / cookie / authoriz / api key / credential / refresh / private key / `pandora_rt`、`pandora_admin_rt` / recovery（恢复码） / session id、sessionid、sid / otp、totp / qr（两步验证二维码含密钥）的键值；键名是 code 或以 code 结尾（验证码、兑换码）的值，错误响应的 code（`validation_failed` 这类）照留；分隔符 `=`、`:`、全角 `：`，键名与值带不带引号、带转义引号（JSON 字符串里嵌的请求体，最多嵌 4 层）；登录链接 `#/mail-login/`、`#/quick-login/` 与订阅链接 `/<12 位十六进制>/<令牌>` 的令牌段；Bearer / Basic；JWT。正则只从固定锚点起、先截断后打码，长日志不卡（用例限定耗时）。vite 自己的浏览器日志转发（vite 8 见到 `AI_AGENT` 就开，不打码）在 `vite.config.ts` 里关掉（`server.forwardConsole: false`）。端点只收同源（`Sec-Fetch-Site: same-origin`，或 Origin 的主机等于 Host）的 `application/json` POST（`checkLogRequest`）；每个字段去掉换行与控制字符、`level` 只收 log / info / warn / error / debug，一条上报写不出第二行、冒充不了 `[pandora-serve]`。守卫：`tests/theme-boot.test.ts`（build 时不挂、vite 自带转发关着）、`tests/browser-log.test.ts`（行格式、每种打码写法一条、长输入耗时、伪造、同源）、`panel/web/app_test.go`（嵌入的真产物里没有 `/@pandora-dev/`）
