---
globs:
  - "pdnd/panels.go"
  - "pdnd/tenants.go"
  - "pdnd/addpanel.go"
  - "pdnd/node/multipanel_kernel_test.go"
---

# 节点端与面板 · 多面板

通道总述与分层在 `pdnd-node-panel.md`。

## 多面板（一个进程接多个面板）

- 主面板是 `config.json` 的 `panel` 段（安装器只管它）；其余面板写在 `panels` 数组或配置目录的 `panels.d/<名>.json`（`pandora-native add-panel` 写的就是这个，`addpanel.go`）。接入顺序固定：主面板、数组、抽屉文件按文件名；同机端口先到先得，顺序决定冲突时谁占端口（`panels.go` 的 `loadPanelDropins`）。名字与身份目录不许重（`validatePanels`），两个面板身份相同或 tag 前缀碰撞直接启动失败。
- 每个面板一个 tenant（`tenants.go`）：自己的身份、会话、`node.Server`、落盘缓存与证书目录（`<cache_dir>/panels/<名>/`），共用同一个内核。单面板时 `kernelFor` 给的就是内核本身，行为与加多面板之前一致；多面板时给加了 tag 前缀的视图，流量、在线人数按前缀拆分，两个面板碰巧用同一个节点 id、用户 id 也不串账。
- 身份读不到：单面板启动失败；多面板时只跳过那个面板、记 Error，全都不可用才失败（`loadTenantIdentities`）。证书来源拼成一份，同一域名取到期最晚的那张（`certSources`）。只有主面板声明在线升级。
- 关停（`shutdownTenants`）：先关内核取走最后一轮流量，再各面板并行把属于自己的那份报给自己的面板；某个面板卡住不拖累别的，总时限要落在 systemd 的 `TimeoutStopSec` 里。
- 面板之间互信、不做隔离（用户 11-30 定）：记账隔开了，权限没隔开；加进来的面板一样能下发整机生效的防御设置与规则包、让本机替它申请入站证书。`add-panel --help`（`addPanelUsage`）与 `release/README.md`「多面板」一节写同样的话，改一处同步另一处。
- 守卫：`panels_test.go`（配置顺序与校验、身份跳过、证书取舍、关停分账）、`node/multipanel_kernel_test.go`（两面板一内核账目精确、端口冲突不泄露别的面板的节点 id、吊销一个面板不影响另一个、关停分账）。
