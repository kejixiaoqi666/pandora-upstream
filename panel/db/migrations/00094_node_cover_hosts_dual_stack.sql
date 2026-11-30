-- +goose Up
-- node 模块：伪装域名支持 IPv4 + IPv6 双栈。同一个伪装域名可以挂一个 IPv4 和一个 IPv6 入口地址，
-- 私有 DoH 对它的 A 查询回 IPv4、AAAA 查询回 IPv6。原来 cover_host 全库唯一（一个域名一个地址），
-- 改成「每个地址族内唯一」：同一族里一个域名仍只对应一个地址。
--
-- 锁与耗时：node_cover_hosts 只有后台手工登记的几行，改约束与建索引瞬间完成。
-- 预检：无需（放宽约束，现有行都满足新约束）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_cover_hosts DROP CONSTRAINT node_cover_hosts_address_check;
ALTER TABLE node_cover_hosts ADD CONSTRAINT node_cover_hosts_address_check
  CHECK (address ~ '^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$'
         OR address ~ '^[0-9a-f]{0,4}(:[0-9a-f]{0,4}){2,7}$');
ALTER TABLE node_cover_hosts DROP CONSTRAINT node_cover_hosts_cover_key;
CREATE UNIQUE INDEX node_cover_hosts_cover_v4_key ON node_cover_hosts (cover_host) WHERE position(':' in address) = 0;
CREATE UNIQUE INDEX node_cover_hosts_cover_v6_key ON node_cover_hosts (cover_host) WHERE position(':' in address) > 0;

-- +goose Down
-- 退回单栈：IPv6 行没有地方放，直接删掉（它们只是 DoH 的 AAAA 答案，订阅里不出现）。
DELETE FROM node_cover_hosts WHERE position(':' in address) > 0;
DROP INDEX node_cover_hosts_cover_v6_key;
DROP INDEX node_cover_hosts_cover_v4_key;
ALTER TABLE node_cover_hosts ADD CONSTRAINT node_cover_hosts_cover_key UNIQUE (cover_host);
ALTER TABLE node_cover_hosts DROP CONSTRAINT node_cover_hosts_address_check;
ALTER TABLE node_cover_hosts ADD CONSTRAINT node_cover_hosts_address_check
  CHECK (address ~ '^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$');
