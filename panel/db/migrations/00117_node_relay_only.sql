-- +goose Up
-- 节点「只出中转线」开关（00117）：入口转发在别的面板做，Pandora 只配订阅参数；
-- 为真且节点有启用的中转时，订阅里只出中转线，不出节点自己的直连线（落地地址）。默认 false，存量行为不变。
-- 锁与耗时：加带常量默认值的 NOT NULL 列，PG 18 不重写表；锁持到提交，瞬间完成。
-- 预检：无。失败回滚：整笔回滚，库保持 00116 状态，排查后重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE nodes ADD COLUMN relay_only boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE nodes DROP COLUMN relay_only;
