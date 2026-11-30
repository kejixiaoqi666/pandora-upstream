-- +goose Up
-- 订阅分流组（settings 键 subscription.rule_groups，用户 2026-11-30 定，待拍板清单第 57 项）：原来写死在订阅渲染器里、
-- 每份订阅都带的 Claude、Antigravity 两组，改成后台「订阅下发 → 分流规则」里可开关、可编辑的两组预置。
-- 新装缺省关：settings 缺行时取代码缺省（两组预置、都关着，settings/service/subscription_rule_groups.go），本迁移在新装库上不写行。
--
-- 只在从 Xboard 迁入的库上种「两组开着、内容与原来相同」（用户 11-30：在用的功能升级后不能被关）。判定沿用 00184 的口径：
--   legacy_orders（order 模块，迁入的旧订单）、user_legacy_passwords（identity 模块，迁入账号的旧口令哈希）、
--   commission_openings（commission 模块，迁入的期初佣金，只追加、不会被清）任一有行，就是从 Xboard 迁入的那个站，
--   Claude 组是它在用的功能。三张表都属别的模块，这里只在迁移当下读一次有没有行，不写、不建依赖；它们由 00093、00098、00099 建，早于本迁移。
--   升级之后才导入 Xboard 数据的站点，这一行不会补种，要在后台手动打开。
-- 种的值与代码缺省除 enabled 外逐项相同（守卫：settings/service 的 TestRuleGroupsMigrationSeedMatchesDefaults）；
--   预置组的特殊规则（浏览器例外、通配）不在这里，由渲染器按 preset 带出。
-- 已经有这一行（不该有：键是本迁移引入的）就不动它（ON CONFLICT DO NOTHING）。
--
-- 锁与耗时：三个 EXISTS 各读到第一行就停；settings 只插一行（按 key 唯一约束），瞬间完成，不锁别的行。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

INSERT INTO settings (key, value)
SELECT 'subscription.rule_groups', $json$
[
  {"preset": "claude", "name": "Claude", "enabled": true, "exclude_countries": ["HK"],
   "rules": [
     "DOMAIN-SUFFIX,anthropic.com",
     "DOMAIN-SUFFIX,claude.ai",
     "DOMAIN-SUFFIX,claude.com",
     "DOMAIN-SUFFIX,claudeusercontent.com",
     "DOMAIN-SUFFIX,clau.de",
     "DOMAIN-SUFFIX,modelcontextprotocol.io",
     "DOMAIN-SUFFIX,claudemcpclient.com",
     "DOMAIN-SUFFIX,claudemcpcontent.com",
     "DOMAIN,anthropic.auth0.com",
     "DOMAIN,anthropic-com.ghost.io",
     "DOMAIN,servd-anthropic-website.b-cdn.net",
     "DOMAIN,anthropic.com.cdn.cloudflare.net",
     "DOMAIN,cdn.usefathom.com",
     "DOMAIN,cdn.growthbook.io",
     "DOMAIN-SUFFIX,statsigapi.net",
     "DOMAIN,browser-intake-us5-datadoghq.com",
     "DOMAIN,http-intake.logs.us5.datadoghq.com",
     "IP-CIDR,160.79.104.0/21",
     "IP-CIDR6,2607:6bc0::/32",
     "IP-ASN,399358",
     "DOMAIN-SUFFIX,withpersona.com",
     "DOMAIN-SUFFIX,frompersona.com",
     "DOMAIN,maps.googleapis.com"
   ]},
  {"preset": "antigravity", "name": "Antigravity", "enabled": true, "exclude_countries": ["HK"],
   "rules": [
     "DOMAIN-KEYWORD,antigravity",
     "DOMAIN,cloudcode-pa.googleapis.com",
     "DOMAIN,daily-cloudcode-pa.googleapis.com",
     "DOMAIN,aicode.googleapis.com",
     "DOMAIN,cloudaicompanion.googleapis.com",
     "DOMAIN,daily-cloudcode-pa.sandbox.googleapis.com",
     "DOMAIN,autopush-cloudcode-pa.sandbox.googleapis.com"
   ]}
]
$json$::jsonb
 WHERE EXISTS (SELECT 1 FROM legacy_orders)
    OR EXISTS (SELECT 1 FROM user_legacy_passwords)
    OR EXISTS (SELECT 1 FROM commission_openings)
ON CONFLICT (key) DO NOTHING;

-- +goose Down
-- 删掉这一行就回到「没有这项设置」：回退后的代码不读这个键，订阅里照旧写死带两组。
-- 后台改过的分流组（含新加的组）随这一行一起丢掉，再 Up 时按上面的口径重新种。
SET LOCAL lock_timeout = '5s';

DELETE FROM settings WHERE key = 'subscription.rule_groups';
