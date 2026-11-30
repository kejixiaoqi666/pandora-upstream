# 面板待办清单

面板重构时的前后端接口契约（原在 `panel/docs/redesign/`）已删除，以后以代码为准。删除前（2026-10-06）逐条核对过契约里的全部「待补」标记、第 5 节待决与定案（D-x-n）、第 7 节既有缺陷；下面只列核对时仍未实现或只实现了一部分的条目。2026-10-13 换栈（P7）后按新代码复核：原第 1、2 条已修，原第 3、4 条随旧代码删除不再适用（新栈 node 模块没有「换池冻结」这一概念，`PATCH` 改池不另做冻结检查）。

「出处」指原契约的节号或条目，原文可在 git 历史里按契约路径查。

## 前端

1. **设备策略「接近上限」按邮箱找用户**
   - 要做：改为按 `user_id` 直接打开用户抽屉。
   - 现状：后端 `GET v1/devices` 每行已带 `user_id`（`panel/internal/module/node/handler/devices.go` 的 `UserID` 字段），但 `panel/frontend/src/admin/screens/users/DevicePolicy.tsx` 仍用 `find(row.email)` 搜索后再打开。
   - 出处：§8.2「其他发现」（后台-03 用户 · 设备策略）。

2. **续费下单遇 409「所选价格已下架」不切换到改价视图**
   - 要做：续费提交回 409 价格已下架时，重新拉取订阅，进入改价视图：只列当前有效价格，默认选同周期，订单预览显示「原价格已调整」。
   - 现状：下单页在 `panel/frontend/src/customer/screens/checkout/Confirm.tsx` 的提交逻辑里只对 `quote_changed` 重新拉报价，其他 409（包括 catalog 的 `ErrPriceArchived`「该价格已下架」，见 `panel/internal/module/catalog/service/service.go`）经 `refusalOf` 显示后端原话。
   - 出处：§4 用户端-03「POST v1/me/subscriptions/{id}/renew」待补·前端。

3. **到期删掉用户端浏览器存储的改名搬迁（2027-01-29 起）**
   - 要做：2027-01-29（N1 合入日 2026-11-30 加 60 天；实际合入晚了就顺延同样天数）之后，删掉 `panel/frontend/src/core/theme-boot.js` 里「一次性搬迁」那一段，和 `panel/frontend/tests/theme-boot.test.ts` 的 `moves the pre-rename customer keys` 与 `panel/frontend/tests/browser/customer-session.spec.ts` 的 S2 一起删。
   - 现状：改名批次 N1 把 localStorage 的 `pandora-portal-session`、`pandora-portal-appearance` 改名为 `pandora-customer-*`。升级前就登录着的浏览器，第一次打开新版页面时由这段搬过去。用户端会话最长 30 天，留够 60 天，之后还没打开过的浏览器本来也该重新登录了。
   - 同一天一起删：`.gitignore` 里的 `/panel/web/portal/*`（本机构建过旧版的开发机上留着的旧嵌入目录，删之前提醒开发者删掉那个目录），以及 `.github/scripts/legacy-names.sh` 里对应的例外。
   - 新旧页面同时开着时的副作用（不掉线，搬迁删掉时自然消失，不用修）：两边的跨标签页广播频道名不同（`core/token.ts` 的 `authChannelName`，旧 `pandora-portal-auth`、新 `pandora-customer-auth`），
     - 在新标签页退出，旧标签页收不到广播，要等它下一次请求回 401 才知道已退出；
     - 没有 BroadcastChannel 的老浏览器（如 Safari 15.4 以前）改听 storage 事件，新页面搬迁时删掉旧登录标志，旧标签页就把自己清成未登录（`token.ts` 的 `onStorage`）。服务端会话还在，刷新就好。
   - 出处：合并规划第 11 节「浏览器里已有的登录状态不掉线」。
