-- +goose Up
-- node 模块：伪装域名表的入口地址除了 IPv4、IPv6 字面量，也可以写域名（自家 DDNS）。私有 DoH 回答时现解析成 IP，
-- 入口 IP 变了不用再改库。域名行归在「非 IPv6」那一族的唯一索引里（position(':') = 0），同一伪装域名至多挂一个 IPv4 或域名。
--
-- 锁与耗时：node_cover_hosts 只有后台手工登记的几行，改约束瞬间完成。
-- 预检：无需（放宽约束，现有行都满足新约束）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_cover_hosts DROP CONSTRAINT node_cover_hosts_address_check;
ALTER TABLE node_cover_hosts ADD CONSTRAINT node_cover_hosts_address_check
  CHECK (address ~ '^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$'
         OR address ~ '^[0-9a-f]{0,4}(:[0-9a-f]{0,4}){2,7}$'
         OR (char_length(address) <= 253
             AND address ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*\.[a-z]([a-z0-9-]{0,61}[a-z0-9])?$'));

-- +goose Down
-- 域名行没有地方放，直接删掉（它们只是 DoH 的解析来源，订阅里不出现）。
DELETE FROM node_cover_hosts
 WHERE address !~ '^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$' AND position(':' in address) = 0;
ALTER TABLE node_cover_hosts DROP CONSTRAINT node_cover_hosts_address_check;
ALTER TABLE node_cover_hosts ADD CONSTRAINT node_cover_hosts_address_check
  CHECK (address ~ '^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$'
         OR address ~ '^[0-9a-f]{0,4}(:[0-9a-f]{0,4}){2,7}$');
