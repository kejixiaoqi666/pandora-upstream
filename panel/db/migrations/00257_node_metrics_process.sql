-- +goose Up
-- 机器指标加节点端进程自己的三项（xiaobai 12-28 定，属 node）：整机的 CPU、内存含机器上别的进程，
-- 分不清资源是不是节点端用掉的，判断节点端要不要做性能迭代先要这份数。值来自心跳 HostMetrics.process_*：
-- 进程常驻内存（字节）、两次心跳之间本进程 CPU 占整机的万分比（与 cpu_bp 同口径）、goroutine 数。
-- 三列同空同有：空 = 旧节点端或没采到（非 Linux），这一版之前写的点也都是空。
--
-- 锁与耗时：加三列可空、无缺省值，只改目录不重写表；约束带 NOT VALID 只管之后写入的行，不扫存量（存量三列全空，本就满足），
-- ACCESS EXCLUSIVE 只在 ALTER 的瞬间，lock_timeout 5 秒拿不到锁就失败（心跳写入是短事务）。
-- 预检：无（不回填、不建索引）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE node_metrics
  ADD COLUMN process_rss_bytes bigint,
  ADD COLUMN process_cpu_bp integer,
  ADD COLUMN process_goroutines integer,
  ADD CONSTRAINT node_metrics_process_shape CHECK (
    (process_rss_bytes IS NULL AND process_cpu_bp IS NULL AND process_goroutines IS NULL)
    OR (process_rss_bytes IS NOT NULL AND process_cpu_bp IS NOT NULL AND process_goroutines IS NOT NULL
        AND process_rss_bytes > 0 AND process_cpu_bp BETWEEN 0 AND 10000 AND process_goroutines >= 0)
  ) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE node_metrics
  DROP CONSTRAINT node_metrics_process_shape,
  DROP COLUMN process_goroutines,
  DROP COLUMN process_cpu_bp,
  DROP COLUMN process_rss_bytes;
