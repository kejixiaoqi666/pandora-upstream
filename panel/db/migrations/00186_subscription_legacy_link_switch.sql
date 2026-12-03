-- +goose Up
-- 旧版（Xboard）订阅地址兼容的发布开关（settings 模块的 feature_switches）：GET /api/v1/client/subscribe?token=。
-- 关闭（enabled=false）时这条路径回与「路径不存在」同形的 404（subscription/handler/legacy.go）；之后管理员在后台「安全 → 开关」里随时可改。
-- 为什么要开关：令牌在查询串里（会进沿途的访问日志），路径本身是 Xboard 的指纹，不该在每个部署上默认暴露。
--
-- 种成开还是关，看这个库是不是从 Xboard 迁入的（用户 2026-11-30 定：在用的功能升级后不能被关，新装和没用过的种成关）：
--   - legacy_orders 有行（order 模块，迁入的旧订单，source 只有 'xboard'；只读留档，只在账号注销清理时跟着删），或
--   - user_legacy_passwords 有行（identity 模块，迁入账号的旧口令哈希；用户登录一次或满 730 天后删掉），或
--   - commission_openings 有行（commission 模块，迁入的期初佣金，source 只有 'xboard'；只追加，不会被清掉：
--     前两张表都可能已经清空时，迁入过的库也不会被误判成关）
--   任一成立就种成开，否则种成关。
-- 为什么用这几张表而不是拉取日志：旧地址补上路径前缀后走的是同一条拉取，subscription_fetch_log 不记请求路径，
--   日志里分不出一次拉取走的是旧地址还是新地址。迁入过的站点，用户手里就可能还留着旧链接（旧令牌迁入后仍是有效凭据），
--   所以判定的是「可能在用」，宁可多开：误开只是多暴露一条要有效令牌才拉得到的路径，误关是老用户的订阅全部失效。
-- 三张表都属别的模块，这里只在迁移当下读一次有没有行，不写、不建依赖；它们由 00093、00098、00099 建，早于本迁移。
-- 升级之后才从 Xboard 导入数据的站点，这一行已经种成关，导入后要在后台手动打开。
--
-- 锁与耗时：三个 EXISTS 各读到第一行就停；feature_switches 只有个位数行，INSERT 瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

INSERT INTO feature_switches (code, enabled, reason)
SELECT 'release.subscription.legacy_link',
       m.from_xboard,
       -- 关着的开关必须有原因（feature_switches_disable_needs_reason）；开着的不写
       CASE WHEN m.from_xboard THEN NULL ELSE '从 Xboard 迁入的站点才需要，按需打开' END
  FROM (SELECT EXISTS (SELECT 1 FROM legacy_orders)
            OR EXISTS (SELECT 1 FROM user_legacy_passwords)
            OR EXISTS (SELECT 1 FROM commission_openings) AS from_xboard) m;

-- +goose Down
SET LOCAL lock_timeout = '5s';

DELETE FROM feature_switches WHERE code = 'release.subscription.legacy_link';
