-- +goose Up
-- 内鬼名单：后台独立的一份「内鬼邮箱 + 内鬼 IP」记录（来自风险情报库），只存、可查；
-- 不参与防御判定、不拦注册登录、不进守卫名单，也不受守卫名单的一键重置与到期清理影响。
-- 只增不删：UPDATE / DELETE / TRUNCATE 由 deny_mutation 触发器拒绝（永不解除）。
--
-- 锁与耗时：只建新表，不动已有表。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE guard_insiders (
  id          uuid PRIMARY KEY DEFAULT uuidv7(),
  kind        text NOT NULL CHECK (kind IN ('email', 'ip')),
  value       text NOT NULL CHECK (char_length(value) BETWEEN 3 AND 254 AND value = btrim(value)),
  label       text NOT NULL DEFAULT '' CHECK (char_length(label) <= 100),
  note        text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  -- 不挂外键：语句级 deny_mutation 的表上，SET NULL 的外键动作会让删用户失败；操作人以审计为准
  created_by  uuid,
  created_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT guard_insiders_unique UNIQUE (kind, value),
  -- 邮箱统一小写存
  CONSTRAINT guard_insiders_email_lower CHECK (kind <> 'email' OR (value = lower(value) AND value LIKE '%_@_%'))
);
CREATE INDEX guard_insiders_kind_idx ON guard_insiders (kind, created_at DESC);

CREATE TRIGGER guard_insiders_append_only
  BEFORE UPDATE OR DELETE OR TRUNCATE ON guard_insiders
  FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation();

-- +goose Down
-- 回滚会丢掉整份内鬼名单（不可逆）：先导出再回滚；旧代码不读这张表。
SET LOCAL lock_timeout = '5s';
DROP TABLE guard_insiders;
