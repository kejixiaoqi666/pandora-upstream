-- +goose Up
-- 审计的认证方式多一个取值 api_token：经 AI 运维令牌（MCP）做的后台操作记成它，和登录会话（session）分开。属 audit 模块。
--
-- 锁与耗时：换 audit_events 上的一条 CHECK。新约束带 NOT VALID，只管之后写入的行、不扫存量（存量只有 session、reauth 与空，本就满足），
--   所以只在改目录的一瞬间持 ACCESS EXCLUSIVE；拿不到锁 5 秒就失败。
--   预检：无（不扫表，耗时与行数无关）。
--   失败回滚：整个迁移一个事务，失败即全部回滚、旧约束原样，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE audit_events
  DROP CONSTRAINT audit_events_auth_context_check,
  ADD CONSTRAINT audit_events_auth_context_check
    CHECK (auth_context IN ('session', 'reauth', 'api_token')) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 已记的 api_token 行是审计证据（只追加，不能改、不能删），所以旧约束以 NOT VALID 加回：只管以后写入的行。
ALTER TABLE audit_events
  DROP CONSTRAINT audit_events_auth_context_check,
  ADD CONSTRAINT audit_events_auth_context_check
    CHECK (auth_context IN ('session', 'reauth')) NOT VALID;
