-- +goose Up
-- 观察组（属 security 模块）：怀疑有内鬼、但还不能确定是谁时，把一批订阅隔离进观察组，给组内订阅下发诱饵地址。
-- 每组按「真地址 → 诱饵地址」配置（real_host 是节点下发给用户的连接地址），组内订阅拉到的线路里这个真地址换成诱饵地址，
-- 没配的线路照旧。多组各配指向不同 IP 的诱饵，哪组的诱饵被封就说明内鬼在哪组；查清后正常订阅放回，确认的升内鬼组。
-- 成员按订阅（分销商下游各订阅各自独立），只追加事件：入组 join（换组也是 join 到另一组）、放回 release、升内鬼组 promote；
-- 订阅现在在哪组看它最后一条事件。不换节点身份（观察组只是怀疑，不误伤正常用户手里的配置）。
-- 发布开关 release.security.watch_groups 种为关：关着时组内订阅照旧拿真地址，也不能入组；放回照常。
--
-- 锁与耗时：三张新表、feature_switches 插一行，瞬间完成；lock_timeout 5 秒兜底。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE guard_watch_groups (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name       text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 40),
  note       text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  closed_at  timestamptz,
  created_by uuid,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- 开着的组不重名（关掉的组名字可以再用）
CREATE UNIQUE INDEX guard_watch_groups_open_name_key ON guard_watch_groups (lower(name)) WHERE closed_at IS NULL;

-- 组只能关、不能删：成员事件引用它
CREATE TRIGGER guard_watch_groups_no_delete
  BEFORE DELETE OR TRUNCATE ON guard_watch_groups
  FOR EACH STATEMENT EXECUTE FUNCTION deny_delete();

CREATE TABLE guard_watch_group_baits (
  group_id   bigint NOT NULL REFERENCES guard_watch_groups (id),
  real_host  text NOT NULL CHECK (char_length(real_host) BETWEEN 1 AND 253 AND real_host = lower(real_host)),
  bait_host  text NOT NULL CHECK (char_length(bait_host) BETWEEN 1 AND 253),
  bait_port  integer CHECK (bait_port BETWEEN 1 AND 65535),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (group_id, real_host)
);

CREATE TABLE guard_watch_member_events (
  id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  subscription_id uuid NOT NULL,
  user_id         uuid NOT NULL,
  group_id        bigint REFERENCES guard_watch_groups (id),
  action          text NOT NULL CHECK (action IN ('join', 'release', 'promote')),
  reason          text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 200),
  created_by      uuid,
  created_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
  CONSTRAINT guard_watch_member_events_group_chk CHECK ((action = 'join') = (group_id IS NOT NULL))
);

CREATE INDEX guard_watch_member_events_sub_idx ON guard_watch_member_events (subscription_id, id DESC);
CREATE INDEX guard_watch_member_events_group_idx ON guard_watch_member_events (group_id) WHERE group_id IS NOT NULL;

CREATE TRIGGER guard_watch_member_events_append_only
  BEFORE UPDATE OR DELETE OR TRUNCATE ON guard_watch_member_events
  FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation();

INSERT INTO feature_switches (code, enabled, reason) VALUES
  ('release.security.watch_groups', false, '上线验收后打开');

-- +goose Down
-- 观察组的成员历史与诱饵配置随表一起删除（不可恢复）；先导出 guard_watch_* 再回滚。
SET LOCAL lock_timeout = '5s';

DELETE FROM feature_switches WHERE code = 'release.security.watch_groups';
DROP TABLE guard_watch_member_events;
DROP TABLE guard_watch_group_baits;
DROP TABLE guard_watch_groups;
