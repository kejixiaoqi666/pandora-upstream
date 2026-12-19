-- +goose Up
-- 发布开关按账号先开（xiaobai 12-18 定方向，产品规则由发版协调线程定的默认值）。属 settings 模块（feature_switches 的属主）。
--
-- 发布开关（release.*）全站关着时，只对这张表里列出的账号开；全站开着时对所有人开，名单不起作用。
-- 降级开关不收名单（CHECK 只许 release.* 的 code）。每个开关最多 50 个账号由 settings service 在锁住开关行后判。
-- 账号被注销或停用后不再算：读名单时由 settings 经 identity 只留 active 账号，这里不删行，管理员在后台能看到并移出。
-- 只有 settings 的 repo 读写这张表。
-- 锁与耗时（整个迁移在一个事务里）：新建空表；外键对 feature_switches、users 只拿 SHARE ROW EXCLUSIVE（挡住这一刻对它们的写，毫秒级）。
--   预检：无（新表）。
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE feature_switch_accounts (
  switch_code text NOT NULL REFERENCES feature_switches (code) ON DELETE CASCADE,
  user_id     uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  created_by  uuid REFERENCES users (id) ON DELETE SET NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (switch_code, user_id),
  CONSTRAINT feature_switch_accounts_release_only CHECK (switch_code LIKE 'release.%')
);

-- 彻底删除用户时按 user_id 级联删行
CREATE INDEX feature_switch_accounts_user_idx ON feature_switch_accounts (user_id);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- 名单只决定发布开关关着时谁先用上，退回后全站按开关值走，丢掉名单不丢业务数据
DROP TABLE IF EXISTS feature_switch_accounts;
