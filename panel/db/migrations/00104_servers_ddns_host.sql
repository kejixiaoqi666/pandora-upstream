-- +goose Up
-- servers 加 ddns_host（node 模块）：动态地址的家宽机器填它的 DDNS 域名。
-- 家宽 IP 会变，接入时记下的 public_ipv4 很快过期；自家基础设施的防御豁免要按域名现解析，不能再信旧 IP
-- （旧 IP 可能已经是别人的，新 IP 又没豁免）。域名不是节点自报的：节点通道只写 hostname（机器自己的主机名），不碰这一列。
--
-- 锁与耗时：ADD COLUMN 可空、无默认值，只改元数据，瞬间完成；CHECK 对已有行（全是 NULL）没有扫描代价。
--   lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE servers ADD COLUMN ddns_host text
  CONSTRAINT servers_ddns_host_shape CHECK (ddns_host IS NULL OR (
    char_length(ddns_host) BETWEEN 3 AND 253
    AND ddns_host = lower(ddns_host)
    AND ddns_host ~ '^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$'));

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE servers DROP COLUMN ddns_host;
