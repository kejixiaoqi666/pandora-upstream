-- +goose Up
-- 订单的下单来源（属 order 模块）：建单时记下这张单是从哪里下的，后台订单列表显示与筛选、管理员收款提醒带上。
--   source        ''（本迁移之前的历史订单，没有记录）/ web（网页，明细是来源域名）/ client（客户端，明细是后台「客户端 UA」
--                 规则里的名称）/ api（既不是认得的客户端、也没带来源页的直接调用）/ admin（后台人工开单）/ reseller（分销中心）
--   source_detail 域名或客户端名，最长 64 字；没有为空串
-- 只是记录，不参与金额、履约与权限。上一个 Release 的程序不认这两列：插单取缺省 ''，只换程序的回滚照常可用。
--
-- 锁与耗时：加两列带常量默认值，PG 11+ 只改目录不重写表，毫秒级（CHECK 要扫一遍现有行核对，缺省值恒满足，与订单行数成正比、
-- 万级订单在毫秒级）。预检：无。失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE orders
  ADD COLUMN source text NOT NULL DEFAULT ''
    CONSTRAINT orders_source_check CHECK (source IN ('', 'web', 'client', 'api', 'admin', 'reseller')),
  ADD COLUMN source_detail text NOT NULL DEFAULT ''
    CONSTRAINT orders_source_detail_check CHECK (char_length(source_detail) <= 64);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE orders DROP COLUMN source_detail, DROP COLUMN source;
