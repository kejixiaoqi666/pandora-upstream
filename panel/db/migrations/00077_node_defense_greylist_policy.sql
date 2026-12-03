-- +goose Up
-- node 模块：外部情报灰名单策略（docs/node-defense/DESIGN.md §3、§9，特性 DEF-602）。
-- 策略表原来只允许 cn_datacenter 一个键；加上 greylist：公开扫描器 / 滥用名单与 CrowdSec 拦截器的决定编成灰名单规则（L2 / L3，只降级不丢弃）。
-- 缺省 off：旧版节点不认识灰名单规则，会把整个规则包拒收，所以要先把节点都升级，再把它开到 monitor / enforce。
--
-- 锁与耗时：策略表只有个位数行，换一个检查约束并插一行；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_defense_policies DROP CONSTRAINT node_defense_policies_key_check;
ALTER TABLE node_defense_policies ADD CONSTRAINT node_defense_policies_key_check CHECK (key IN ('cn_datacenter', 'greylist'));
INSERT INTO node_defense_policies (key, mode) VALUES ('greylist', 'off');

-- +goose Down
DELETE FROM node_defense_policies WHERE key = 'greylist';
ALTER TABLE node_defense_policies DROP CONSTRAINT node_defense_policies_key_check;
ALTER TABLE node_defense_policies ADD CONSTRAINT node_defense_policies_key_check CHECK (key IN ('cn_datacenter'));
