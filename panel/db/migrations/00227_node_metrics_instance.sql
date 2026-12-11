-- +goose Up
-- 机器指标按机器分开记（用户 12-10 批准的节点升级重新设计第 2 步，属 node）：一个服务器 id 下可以有几台机器（server_instances），
-- 各自每拍心跳写一个指标点，原来只记服务器 id，几台的累计发送字节、连接数混在一起，按「最近两个点」算发送速率时会两台互减
-- （12-10 节点放量的健康闸误判就是这样来的）。新列记写这个点的机器；空 = 这一版之前写的点，或旧版程序（回滚后）写的点，
-- 读的一方按主机器（id 等于服务器 id）算。
-- 不加到 server_instances 的外键：指标表只追加、不许删，外键 RESTRICT 会让以后任何删机器的路径被指标点永久挡住；
-- 值只由会话层按 mTLS 证书认出的机器写（node repo/beat.go），不收后台或节点自报的输入。
--
-- 锁与耗时：加一列可空、无缺省值，PG 只改目录不重写表，毫秒级；ACCESS EXCLUSIVE 只在 ALTER 的瞬间，lock_timeout 5 秒拿不到锁就失败
-- （心跳写入短事务，不会长时间挡住）。
-- 预检：无（不回填、不建索引）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE node_metrics ADD COLUMN instance_id uuid;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE node_metrics DROP COLUMN instance_id;
