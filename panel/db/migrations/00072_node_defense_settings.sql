-- +goose Up
-- node 模块：防御层的后台开关（期望模式）。一行：总开关 + L2 到 L5 各级的 off / monitor / enforce，修订号随每次修改递增，
-- 面板把它下发给协商了 defense_v1 的节点，节点回报已应用的修订号和各级实际生效的状态（node_defense_status 新增两列）。
-- 缺省值与节点端未配置时的行为一致（总开关 enforce、L2 enforce、L3 到 L5 monitor），所以迁移本身不改变任何线上行为。
-- 节点本机 defense.json 的总开关是上限：本机写 off，面板设什么都不会生效。
--
-- 锁与耗时：建一张一行的新表，给 00071 的新表加两列（带常量缺省值，不重写表）；node_defense_status 在 00071 之后才建，行数 = 服务器数。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_defense_settings (
  -- 单行表：id 恒为真，主键保证只有一行。
  id         boolean PRIMARY KEY DEFAULT true CHECK (id),
  mode       text NOT NULL DEFAULT 'enforce' CHECK (mode IN ('off', 'monitor', 'enforce')),
  level2     text NOT NULL DEFAULT 'enforce' CHECK (level2 IN ('off', 'monitor', 'enforce')),
  level3     text NOT NULL DEFAULT 'monitor' CHECK (level3 IN ('off', 'monitor', 'enforce')),
  level4     text NOT NULL DEFAULT 'monitor' CHECK (level4 IN ('off', 'monitor', 'enforce')),
  level5     text NOT NULL DEFAULT 'monitor' CHECK (level5 IN ('off', 'monitor', 'enforce')),
  revision   bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  updated_at timestamptz NOT NULL DEFAULT now(),
  updated_by uuid REFERENCES users(id) ON DELETE SET NULL
);
INSERT INTO node_defense_settings (id) VALUES (true);

ALTER TABLE node_defense_status
  ADD COLUMN effective_levels text NOT NULL DEFAULT '',
  ADD COLUMN applied_revision bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE node_defense_status
  DROP COLUMN applied_revision,
  DROP COLUMN effective_levels;
DROP TABLE node_defense_settings;
