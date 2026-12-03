-- +goose Up
-- 出站类型加 group（出站组：在同一份生效配置的普通出站里按策略选一个、坏了换下一个；朋友版合并 X3-6）。属 node 模块。
--
-- node_outbounds 的 type CHECK 是 00021 建表时写的内联约束（自动名 node_outbounds_type_check），没有 group，
-- 面板保存出站组会被库拒（23514）。只读写它的是 node 的 repo（ReplaceScopeRouting）；组的 settings 由 node service 校验（routing_group.go）。
-- 锁与耗时（整个迁移在一个事务里，锁持到提交）：ALTER TABLE 拿 node_outbounds 的 ACCESS EXCLUSIVE，加 CHECK 扫一遍全表；
--   这张表每个范围至多 200 行（maxScopeOutbounds），整表通常几百行，毫秒级。
--   预检：SELECT count(*) FROM node_outbounds; 到十万行级时改成 ADD … NOT VALID 再另起语句 VALIDATE。
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，约束保持原样，换低峰重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

ALTER TABLE node_outbounds DROP CONSTRAINT node_outbounds_type_check;
ALTER TABLE node_outbounds ADD CONSTRAINT node_outbounds_type_check CHECK (type IN (
  'direct', 'block', 'group',
  'socks', 'http', 'shadowsocks', 'vmess', 'vless', 'trojan',
  'hysteria', 'hysteria2', 'tuic', 'anytls', 'shadowtls', 'wireguard'));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

-- 退回后放不下出站组：有组就拒绝，先在后台把出站组删掉（引用它的规则一并改掉）再退。
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM node_outbounds WHERE type = 'group') THEN
    RAISE EXCEPTION '还有出站组（node_outbounds.type = group），退回前先在后台删掉出站组';
  END IF;
END
$$;
-- +goose StatementEnd
ALTER TABLE node_outbounds DROP CONSTRAINT node_outbounds_type_check;
ALTER TABLE node_outbounds ADD CONSTRAINT node_outbounds_type_check CHECK (type IN (
  'direct', 'block',
  'socks', 'http', 'shadowsocks', 'vmess', 'vless', 'trojan',
  'hysteria', 'hysteria2', 'tuic', 'anytls', 'shadowtls', 'wireguard'));
