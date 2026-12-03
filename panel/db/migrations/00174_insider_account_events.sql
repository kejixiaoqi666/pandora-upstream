-- +goose Up
-- 内鬼组改为只追加的事件表：入组（add）与移出（remove）各记一行，账号是否在组 = 他最后一条事件是 add。
-- 原表 guard_insider_accounts（00166）只能入组、永不移出；现有成员原样迁成 add 事件（原因、操作人、时间不变），原表删除。
-- 事件表同样拒绝 UPDATE / DELETE / TRUNCATE（deny_mutation），入组、移出都留痕可查。
-- 先后以自增 id 为准：service 在事务里先按账号加咨询锁再判断、再插入，id 在拿到锁之后分配，顺序与真实先后一致；
-- created_at 用 clock_timestamp() 只作展示。user_id 不挂外键（理由同 00166：语句级 deny_mutation 的表上外键动作会让删用户失败）。
--
-- 锁与耗时：原表只有十几行，复制与删表瞬间完成；DROP 会短暂锁原表，lock_timeout 5 秒兜底。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE guard_insider_account_events (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  user_id    uuid NOT NULL,
  action     text NOT NULL CHECK (action IN ('add', 'remove')),
  reason     text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 200),
  created_by uuid,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX guard_insider_account_events_user_idx ON guard_insider_account_events (user_id, id DESC);

CREATE TRIGGER guard_insider_account_events_append_only
  BEFORE UPDATE OR DELETE OR TRUNCATE ON guard_insider_account_events
  FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation();

INSERT INTO guard_insider_account_events (user_id, action, reason, created_by, created_at)
SELECT user_id, 'add', reason, created_by, created_at
FROM guard_insider_accounts
ORDER BY created_at, user_id;

DROP TABLE guard_insider_accounts;

-- +goose Down
-- 不可逆部分：移出记录与重复入组的历史会丢，只按「当前在组」重建原表（每人保留最后一次入组的原因、操作人、时间）。
-- 回滚后被移出的账号仍不在组里；先导出 guard_insider_account_events 再回滚。
SET LOCAL lock_timeout = '5s';

CREATE TABLE guard_insider_accounts (
  user_id    uuid PRIMARY KEY,
  reason     text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 200),
  created_by uuid,
  created_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO guard_insider_accounts (user_id, reason, created_by, created_at)
SELECT user_id, reason, created_by, created_at
FROM (
  SELECT DISTINCT ON (user_id) user_id, action, reason, created_by, created_at
  FROM guard_insider_account_events
  ORDER BY user_id, id DESC
) last
WHERE action = 'add';

CREATE TRIGGER guard_insider_accounts_append_only
  BEFORE UPDATE OR DELETE OR TRUNCATE ON guard_insider_accounts
  FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation();

DROP TABLE guard_insider_account_events;
