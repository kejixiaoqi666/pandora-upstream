-- +goose Up
-- node 模块：防御开关按节点池覆盖（DEF-701「按节点组开关」，docs/node-defense/DESIGN.md I5「面板按级、按节点组开关」）。
--
-- 为什么是节点池：防御开关最终下发给 pdnd 进程，一个进程一台服务器；服务器本身没有分组字段，
-- 项目里唯一有 UI、有归属关系、按「卖在一起的一组节点」组织的是节点池（node_pools + nodes.pool_id）。
-- 一台服务器上可能挂着多个池的节点，这时逐级取最保守的一档（与「多个面板共用一个节点取最保守」同一规则）。
--
-- 为什么多一个 push_revision：节点的 applied_revision 与面板的 revision 是同一根尺子。若每个池各自从 1 数，
-- 池覆盖被添加 / 移除时有效修订号会倒退，会话层的「只发更大的修订号」就会把它挡掉。所以所有开关行
-- （全局这一行与每个池的覆盖行）共用一个序列，push_revision 只增不减；有效开关取覆盖行的 push_revision，
-- 于是「加覆盖」「改覆盖」「撤覆盖」「改全局」四种动作对每台服务器的有效修订号都是严格递增的。
-- revision 仍是各自那一行的展示版号（后台显示「第 N 版」）。
--
-- 锁与耗时：建一张新表 + 一个序列；单行表加两列，其中 push_revision 有 volatile 默认值，PostgreSQL 会重写这张一行的小表（瞬间）。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE SEQUENCE node_defense_settings_push_seq AS bigint START WITH 1;

CREATE TABLE node_defense_group_settings (
  -- 一个节点池最多一条覆盖；删池即删覆盖（池里的节点已经不在池里了）
  pool_id        uuid PRIMARY KEY REFERENCES node_pools(id) ON DELETE CASCADE,
  mode           text NOT NULL CHECK (mode IN ('off', 'monitor', 'enforce')),
  level2         text NOT NULL CHECK (level2 IN ('off', 'monitor', 'enforce')),
  level3         text NOT NULL CHECK (level3 IN ('off', 'monitor', 'enforce')),
  level4         text NOT NULL CHECK (level4 IN ('off', 'monitor', 'enforce')),
  level5         text NOT NULL CHECK (level5 IN ('off', 'monitor', 'enforce')),
  revision       bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  push_revision  bigint NOT NULL DEFAULT nextval('node_defense_settings_push_seq'),
  note           text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  updated_by     uuid REFERENCES users(id) ON DELETE SET NULL
);

ALTER TABLE node_defense_settings
  ADD COLUMN push_revision bigint NOT NULL DEFAULT nextval('node_defense_settings_push_seq'),
  ADD COLUMN group_revision bigint NOT NULL DEFAULT 0;
COMMENT ON COLUMN node_defense_settings.group_revision IS
  '有任意节点池覆盖变动时加一：全局编辑页据此知道「有覆盖在用」，同时让 push_revision 前进（撤覆盖时有效修订号才不会倒退）。';

-- 迁移前的存量行为：没有覆盖，所以全局这一行就是所有服务器的有效开关。
-- 序列已经给这一行发了一个 push_revision（1），节点回报的 applied_revision 也是从 1 起的旧版号，语义连续。

-- +goose Down
ALTER TABLE node_defense_settings
  DROP COLUMN group_revision,
  DROP COLUMN push_revision;
DROP TABLE node_defense_group_settings;
DROP SEQUENCE node_defense_settings_push_seq;
