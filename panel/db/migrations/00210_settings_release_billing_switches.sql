-- +goose Up
-- 三个用户端售卖入口的发布开关（属 settings）：独立节点、流量加油包、易支付渠道里的链上 USDT 方式。
-- 关闭（enabled=false）时：用户端的独立节点商品列表为空、报价与建单被拒；加油包报价为空、建单被拒；
-- 支付方式里不列 usdt*，也不能用它发起支付。已经买下的权益、已建的订单与在途支付不受影响。
-- 开关缺行按开启，所以每个都要种一行。
-- 原号 00181，12-01 让给朋友生产库已应用的 00181_chain_member_route_group.sql，顺延到 00208（M4，仍紧跟 security_defaults_off）；
-- 12-02 又让出 00182、00183，再顺延到 00210（Y1）。内容只改了这几行。
--   00180–00209 没有改动本迁移判定所读的行与列，也不读它种下的开关（逐个核过，见 panel-migrations.md），挪后判定结果不变。
--
-- 种成开还是关，看迁移这一刻库里是不是已经在用（用户 2026-11-30 定：已经在用的功能升级后不能被关；
-- 新装和没用过的种成关，要卖时在管理后台的开关页打开）。判定只在迁移时做这一次，之后由后台管：
--   release.billing.node_shop     在用 = 有上架的节点商品（node_products.status = 'active'），
--                                 或有买来的、还有效的节点授权（node_grants：source = 'order'、status = 'active'、没到期；
--                                 后台赠的授权不算，它不经过售卖入口）。
--   release.billing.traffic_boost 在用 = 有套餐配了加油包档位（plan_boosts 有行），或有过加油包订单（orders.kind = 'boost'）。
--   release.billing.onchain       在用 = 有启用的易支付渠道（adapter = 'epay'、enabled）能选到以 usdt 开头的方式：
--                                 methods 非空时看 methods，为空时看 default_method（与 payment 的 providerMethods 同口径）。
-- 为了这个判定，本迁移做一次性的跨模块读：只读 catalog（node_products、plan_boosts）、subscription（node_grants）、
-- order（orders）、payment（payment_providers）的表，不写它们；写的只有 settings 的 feature_switches。
-- 运行时代码不照这个做，各模块仍只读写自己的表。
-- 分销不在这里：它的总开关是设置行 reseller.enabled，库里已有的值升级后原样保留。
--
-- 锁与耗时：feature_switches 只有十来行，INSERT 瞬间完成。五个 EXISTS 各自找到一行就停；
-- 没有命中时扫的是 node_products、node_grants、plan_boosts、payment_providers 这些小表，
-- orders 上没有 kind 的单列索引，没有加油包订单的库会顺序扫一遍 orders（十万行量级在一秒内）。只读，不挡写。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

INSERT INTO feature_switches (code, enabled, reason)
SELECT s.code, s.in_use, CASE WHEN s.in_use THEN NULL ELSE '还没用过，要卖时在后台打开' END
  FROM (VALUES
    ('release.billing.node_shop',
      EXISTS (SELECT 1 FROM node_products WHERE status = 'active')
      OR EXISTS (SELECT 1 FROM node_grants
                  WHERE source = 'order' AND status = 'active' AND (expires_at IS NULL OR expires_at > now()))),
    ('release.billing.onchain',
      EXISTS (SELECT 1 FROM payment_providers p
               WHERE p.adapter = 'epay' AND p.enabled
                 AND CASE WHEN jsonb_array_length(p.methods) > 0
                          THEN EXISTS (SELECT 1 FROM jsonb_array_elements_text(p.methods) AS m(method) WHERE m.method LIKE 'usdt%')
                          ELSE p.default_method LIKE 'usdt%'
                     END)),
    ('release.billing.traffic_boost',
      EXISTS (SELECT 1 FROM plan_boosts)
      OR EXISTS (SELECT 1 FROM orders WHERE kind = 'boost'))
  ) AS s(code, in_use);

-- +goose Down
SET LOCAL lock_timeout = '5s';

DELETE FROM feature_switches
 WHERE code IN ('release.billing.node_shop', 'release.billing.onchain', 'release.billing.traffic_boost');
