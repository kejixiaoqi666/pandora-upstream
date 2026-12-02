-- +goose Up
-- 内鬼组假订阅的发布开关（feature-switches.md）：先关着发布，上线验收后在后台「安全 → 开关」把「暂停内鬼组假订阅」关掉才生效。
-- 关闭（enabled=false，即暂停）时内鬼组账号照旧拿真订阅，也不能入组；开关缺行按开启。
--
-- 锁与耗时：feature_switches 只有个位数行，INSERT 瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

INSERT INTO feature_switches (code, enabled, reason) VALUES
  ('release.security.insider_group', false, '上线验收后打开');

-- +goose Down
SET LOCAL lock_timeout = '5s';

DELETE FROM feature_switches WHERE code = 'release.security.insider_group';
