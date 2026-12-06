-- +goose Up
-- security 模块：节点防御的「按域名豁免」。自家入口、中转多是动态 IP（DDNS），按地址登记的人工豁免在换 IP 后就失效，
-- 换下来的旧地址还留在豁免里。这里按域名登记，后台任务定时解析（A / AAAA），解析出的地址与人工豁免同等参与规则编译、
-- 决策引擎与告警评估。旧表 node_defense_exemptions 不动。
--   hostname       小写、不带结尾点的完整域名，唯一
--   addrs          最近一次成功解析的地址（只收公网地址；IPv4 单个地址、IPv6 单个地址，比对时 IPv6 按 /64）。
--                  解析失败时保留上一次的结果，避免 DNS 一抖就把自家入口放回去挨封
--   resolved_at    最近一次成功解析的时间；resolve_error 最近一次失败的原因（成功后清空）
--
-- 锁与耗时：只建新表和索引，不碰已有表；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- Down：删表，已登记的域名豁免丢失（对应地址回到可被自动规则处置）。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_defense_exemption_hosts (
  id            uuid PRIMARY KEY,
  hostname      text NOT NULL UNIQUE CHECK (char_length(hostname) BETWEEN 1 AND 253 AND hostname = lower(hostname)),
  note          text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  created_by    uuid REFERENCES users(id) ON DELETE SET NULL,
  created_at    timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz,
  addrs         inet[] NOT NULL DEFAULT '{}',
  resolved_at   timestamptz,
  resolve_error text NOT NULL DEFAULT '' CHECK (char_length(resolve_error) <= 200)
);
CREATE INDEX node_defense_exemption_hosts_expires_idx ON node_defense_exemption_hosts (expires_at) WHERE expires_at IS NOT NULL;

-- +goose Down
DROP TABLE node_defense_exemption_hosts;
