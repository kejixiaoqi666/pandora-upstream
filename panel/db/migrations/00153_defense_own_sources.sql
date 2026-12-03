-- +goose Up
-- 防御层的「自己的机器」标记（2026-11-13，用户「不算豁免做一个标记，因为可以避免是别人用我们机器干坏事」）：
--   管理员在误判回放里把认证成功的机房来源标成自家的中转、出口等。标记不是豁免：封国内机房照样会封它，
--   7 天自动豁免也不再护着它（防别人借我们的机器作恶）；只表示「这个来源有人看过、知道是谁」，不再推高启用风险等级。
--   与 node_defense_exemptions 同口径：cidr 唯一，IPv4 至少 /16、IPv6 至少 /48。
--
-- 锁与耗时：新建空表，不碰已有表。
-- 预检：无需。
-- 失败回滚：整笔回滚，库保持原样。
SET LOCAL lock_timeout = '5s';
CREATE TABLE node_defense_own_sources (
  id         uuid PRIMARY KEY,
  prefix     cidr NOT NULL UNIQUE,
  note       text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  created_by uuid REFERENCES users(id) ON DELETE SET NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT node_defense_own_sources_width CHECK (
    (family(prefix) = 4 AND masklen(prefix) >= 16) OR (family(prefix) = 6 AND masklen(prefix) >= 48))
);

-- +goose Down
DROP TABLE node_defense_own_sources;
