# 第三方数据与署名

面板的 IP 归属地展示用到下面几份离线数据。它们只用于后台展示（IP 画像、访问明细等），风控与封禁判定不用它们（判定只认 `ipintel` 的 ASN 表和名单）。

| 数据 | 用在哪 | 授权 | 获取与更新 |
|---|---|---|---|
| DB-IP Lite（城市库、ASN 库，MMDB） | 外部兜底：IPv6、海外 IPv4 的国家、省、城市和运营商；归属单位兜底 | CC BY 4.0（可离线商用，须署名） | `https://download.db-ip.com/free/`，每月 1 日发布，`deploy/update-geoip.sh` 每月自动更新 |
| ip2region（IPv4、IPv6 xdb） | 国内省市运营商、国家 | 仓库为 Apache-2.0；数据文件是否另有条款未单独核实 | 发布包自带；`deploy/update-geoip.sh` 从上游 master 拉新版 |
| 纯真 qqwry.dat | 画像的「归属单位」（IPv4，优先于外部库） | 未核实授权条款；官方新版（czdb）需注册取密钥 | 手工放到 `/opt/pandora/geoip/qqwry.dat`，没有自动更新，状态页只显示库日期 |

## 署名

DB-IP Lite 按 CC BY 4.0 要求署名。本项目的署名放在这份文档里，并写进后台「系统状态 › IP 归属地库」一行对应的运维手册章节（`panel/deploy/RUNBOOK.md` 第 20 章）；**用户端（门户、订阅页）不放署名或链接**（用户 2026-11-11 经主会话要求：对外页面不放开源标记）。

署名文字：

> IP Geolocation by [DB-IP](https://db-ip.com)（IP to City Lite、IP to ASN Lite，CC BY 4.0）

如果要把后台页面公开给第三方看，或改成需要页面内署名的分发方式，先回头核对 CC BY 4.0 的署名条件。
