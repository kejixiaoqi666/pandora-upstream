-- +goose Up
-- 订单记下单来源（xiaobai 12-19 定收下外部 PR #279 这项功能，重做）。属 order 模块。
--   source        ''（本迁移之前的历史订单，没有记录）/ web（网页，明细是来源页域名）/ client（客户端，明细是后台
--                 「客户端识别」规则的名称）/ api（既不是认得的客户端、也没带来源页）/ admin（后台人工开单）/ reseller（分销中心）
--   source_detail 域名或客户端名，至多 64 字；没有为空串
-- 只是记录，不参与金额、履约与权限。两列都带常量缺省值，上一个 Release 的程序插单不写它们、取 ''，满足 CHECK，只换程序的回滚照常可用。
--
-- 锁与耗时：ALTER TABLE 拿 orders 的 ACCESS EXCLUSIVE 锁到提交。加带常量缺省值的列只改目录、不重写表；两个 CHECK 要扫一遍现有行核对，
--   耗时与订单行数成正比。12-19 只读查生产 orders 约 1600 行、416 kB，毫秒级。
--   预检：SELECT count(*) FROM orders; 到百万行级时改成先加列、CHECK 写 NOT VALID，另一个迁移里 VALIDATE。
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库停在上一个迁移，换低峰重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE orders
  ADD COLUMN source text NOT NULL DEFAULT ''
    CONSTRAINT orders_source_check CHECK (source IN ('', 'web', 'client', 'api', 'admin', 'reseller')),
  ADD COLUMN source_detail text NOT NULL DEFAULT ''
    CONSTRAINT orders_source_detail_check CHECK (char_length(source_detail) <= 64);

-- +goose Down
-- 删两列（来源只是记录，丢掉不影响钱与履约）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE orders DROP COLUMN source_detail, DROP COLUMN source;
