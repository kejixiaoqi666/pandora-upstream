-- +goose Up
-- settings：用户定分店管理的新卡分两版发布。只种开关，回滚目标认识新卡后再开。
-- 锁与耗时：feature_switches 单行插入，不扫卡表；预检同名 code 应不存在。
-- 失败回滚：事务撤销，排除冲突后重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';
INSERT INTO feature_switches (code, enabled, reason) VALUES
  ('release.reseller.shop_managed', false, '回滚目标支持店铺管理的礼品卡后再打开');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';
DELETE FROM feature_switches WHERE code = 'release.reseller.shop_managed';
