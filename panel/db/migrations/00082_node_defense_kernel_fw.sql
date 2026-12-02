-- +goose Up
-- node 模块：节点上报内核层（root 助手 + nft 表）的状态（DEF-701 的缺口：后台看不到「这台节点的内核层有没有在工作」）。
-- kernel_fw 是状态码（off / idle / ok / truncated / helper_error / no_helper / no_snapshot），空串表示节点没有桥接（旧节点、非 Linux）；
-- kernel_fw_scan_flags 是内核层检测到的端口扫描来源的累计数。都是节点自本次启动以来的值，每次上报整行覆盖。
--
-- 锁与耗时：每台服务器一行，加两个带常量缺省值的列，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_defense_status
  ADD COLUMN kernel_fw            text   NOT NULL DEFAULT '',
  ADD COLUMN kernel_fw_scan_flags bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE node_defense_status
  DROP COLUMN kernel_fw_scan_flags,
  DROP COLUMN kernel_fw;
