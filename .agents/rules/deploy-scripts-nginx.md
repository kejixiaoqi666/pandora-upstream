---
globs:
  - "panel/deploy/nginx-pandora.conf"
  - "panel/deploy/render-nginx*.sh"
  - "panel/deploy/nginx-error-pages_real_test.sh"
  - "panel/deploy/cloudflare-realip_mock_test.sh"
  - "panel/deploy/update-cloudflare-realip.sh"
  - "panel/deploy/edge-tls.sh"
---

# 部署脚本与模板：边缘 nginx

`deploy-scripts.md` 的子领域（所有部署脚本共用的约定与索引在那份）。

- 边缘 nginx 规约：
  - 仅反向代理 HTTP 流量（用户端 9000、管理后台 9001）。节点端通过 gRPC 端口 9443 与备用通道 9444 直连面板（mTLS 认证），不穿过 nginx，nginx 中不得包含节点路由。
  - 后台构建产物 `location ^~ /<后台前缀>/assets/`：只放 GET / HEAD，不套 `limit_req`（冷启动约 90 个分包请求，套上 `pandora_adm` 会限成 429、后台加载失败），仍受 server 级 `limit_conn`；后台接口与登录照旧限速。守卫：`render-nginx_test.sh`（配置形状）、`nginx-error-pages_real_test.sh`（真 nginx 上连打 100 次没有 429、POST 回 403，对照组后台接口连打出 429）。
  - 站点 80 端口非面板域名请求直接返回 444；面板域名 80 端口除 `/.well-known/acme-challenge/` 外全量返回 308 重定向至 HTTPS。
  - 本机回环入口 `127.0.0.1:9080` 供安装及运维脚本进行本地健康校验。
  - 限速区分设：`pandora_auth`、`pandora_api`、`pandora_adm_auth`、`pandora_adm`、`pandora_refresh`、`pandora_conn`；主 443 server 与订阅域名的 443 里 `limit_req_status` / `limit_conn_status` 是 429（与面板的 `rate_limited` 同码）。守卫：`render-nginx_test.sh`。
  - JSON 错误页：http 级 `map $uri $pandora_api`（`/v1/…` 与 `/<后台前缀>/v1/…` 为 1），主 443 server 的 `error_page 413 429 502 504` 各指向命名 location `@pandora_<码>`（nginx 自己不产生 503，面板的 503 原样透传，不登记）：API 路径回与面板同形的信封（413 `payload_too_large`、429 `rate_limited`、502 `service_unavailable`、504 `timeout`；中文写成 `\uXXXX`；`types { }` 后 `default_type application/json`，不受 URI 扩展名影响；带 `Cache-Control: no-store`、`nosniff`；不带后台 location 的 X-Frame-Options / Referrer-Policy，JSON 正文不需要），别的路径 `return <码>;` 回 nginx 默认页。信封里的 `request_id` 是 nginx 的 `$request_id`（访问日志同值），不是面板的 X-Request-ID。不开 `proxy_intercept_errors`：面板自己回的错误原样透传。码表改了要同步这里与前端 `core/api.ts`。订阅域名的 server 块不带 JSON 错误页。守卫：`render-nginx_test.sh`（逐个校验 JSON 正文）；真 nginx 上的行为由 `nginx-error-pages_real_test.sh` 实测（`panel-deploy.yml` 的 `deploy-nginx-error-pages`：apt 装 nginx、渲染正式模板、面板不起，用户端与后台 API 经 9080 与 443 回 502 信封，核正文、Content-Type、no-store、nosniff，非 API 路径回默认 502 页；另验带扩展名的 API 路径仍是 JSON、413 / 429 信封、边缘 `/readyz` `/healthz` 403、80 上面板域名 308 与未知 Host 444、缺省信任表不采信客户端自填的 X-Real-IP / CF-Connecting-IP；要 root，本机不跑）。
  - 订阅域名：`deploy.env` 可选键 `PANDORA_SUB_DOMAINS`（逗号分隔，最多 50 个，须是 DNS 域名、不能等于面板域名、不能重复），由 `render-nginx.sh` 内的 heredoc 给每个域名追加一个 80（ACME + 308）与一个 443（只放行 `= /v1/sub-probe`（用户端探测，GET/HEAD）、订阅拉取正则 `^/[0-9a-f]{12}/[A-Za-z0-9_-]{16,}(\.[a-z]{2,4})?$` 及其 `/dns-query`（GET、POST）与 `/e`（导入页点击上报，POST）、分销礼品卡公共兑换（`= /redeem` 只 GET/HEAD；`^/v1/redeem(/preview|/holder|/holder/rotate)?$` 只 POST、正文上限 4k，按 IP 与网段的严格限频在面板里），其余 404；不含后台前缀；探测页、票据只走用户端主域名）。带 `{n}` 量词的正则 location 一律加双引号（不加时 nginx 把花括号当块边界，`nginx -t` 失败；守卫在 `render-nginx_test.sh`）。证书自备在 `/etc/pandora/tls/sub/<域名>/{fullchain,privkey}.pem`，缺证书只渲染 80 并在 stderr 告警；`PANDORA_SUB_TLS_DIR` 只给测试换目录。不写或留空时输出与原来逐字节相同。订阅拉取路径形状改了要同步这里的正则与 subscription 的前缀规则。订阅域名 443 的放行清单同时写在 RUNBOOK 第 21 章「外部反向代理要做的事」第 10 条（给 `PANDORA_SKIP_NGINX=1` 的反向代理照着配，12-14 生产兑换页曾因那边漏配 404），第 14 章按类列路径与自检 curl；加、改、删 location 要同步这三处。守卫：`render-nginx_test.sh`（含第 10 条与渲染出的 443 块双向比对；第 14 章靠评审）。
