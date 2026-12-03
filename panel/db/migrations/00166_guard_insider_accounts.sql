-- +goose Up
-- 内鬼组：后台手动确认的内鬼账号。组内账号的订阅拉取只下发按真订阅克隆出的假线路（地址与密钥都是假的），
-- 续费、购买、门户页面不变。只增不删：UPDATE / DELETE / TRUNCATE 由 deny_mutation 触发器拒绝（永不移出）。
-- user_id 不挂外键：语句级 deny_mutation 的表上，对 users 的 SET NULL / CASCADE 外键动作会让删用户失败；
-- 操作人以审计 guard.insider_account.add 为准，created_by 只是便于查看。
--
-- 锁与耗时：只建新表，不动已有表。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE guard_insider_accounts (
  user_id    uuid PRIMARY KEY,
  reason     text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 200),
  created_by uuid,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TRIGGER guard_insider_accounts_append_only
  BEFORE UPDATE OR DELETE OR TRUNCATE ON guard_insider_accounts
  FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation();

-- +goose Down
-- 回滚会丢掉整份内鬼组名单（不可逆）：先导出再回滚；回滚后这些账号立刻恢复拿到真订阅，但已被换掉的节点身份不会还原（新订阅拉取即可）。
SET LOCAL lock_timeout = '5s';
DROP TABLE guard_insider_accounts;
