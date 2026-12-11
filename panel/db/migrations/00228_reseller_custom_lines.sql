-- +goose Up
-- 分销商的自定义线路（用户 12-11 定）：分销商在分销中心填几行字（如官网、群组），他卖出的订阅在客户端里多出同名的占位节点，
-- 只显示名字、连不上（与剩余流量、套餐到期那几条信息节点同一种写法）。属 reseller 模块；订阅渲染经 ResellerBrands 端口现读。
-- 存 jsonb 字符串数组，空数组 = 不加。条数与每条长度的上限校验在 reseller/service（最多 3 条、每条 30 字），这里只兜数组形状与条数。
--
-- 锁与耗时：加一列带常量默认值，PG 11+ 只改目录不重写表；同一语句里的 CHECK 要按缺省值把已有行校验一遍，
-- 耗时与 resellers 行数成正比（分销商只有几十到几百行，毫秒级），期间持 ACCESS EXCLUSIVE，lock_timeout 5 秒拿不到就失败。
-- 预检：SELECT count(*) FROM resellers。失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE resellers
  ADD COLUMN custom_lines jsonb NOT NULL DEFAULT '[]'
    CHECK (jsonb_typeof(custom_lines) = 'array' AND jsonb_array_length(custom_lines) <= 3);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE resellers DROP COLUMN custom_lines;
