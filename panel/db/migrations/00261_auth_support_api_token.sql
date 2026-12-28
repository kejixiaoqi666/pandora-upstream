-- +goose Up
-- AI 令牌多一个范围 support（客服）：只能经 MCP 列、读、回复工单和转人工，碰不到别的后台接口。属 auth 模块。
--
-- 锁与耗时：换 admin_api_tokens 上的一条 CHECK。这张表每个管理员最多 10 枚在用的令牌，扫表毫秒级。
--   预检：无（新约束比旧的宽，存量行本就满足）。
--   失败回滚：整个迁移一个事务，失败即全部回滚、旧约束原样，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE admin_api_tokens
  DROP CONSTRAINT admin_api_tokens_scope_check,
  ADD CONSTRAINT admin_api_tokens_scope_check
    CHECK (scope IN ('read', 'write', 'support'));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 旧程序不认客服令牌（前缀不同，回 401），留着也用不了，删掉才能加回旧约束；建与吊销的审计还在。
DELETE FROM admin_api_tokens WHERE scope = 'support';
ALTER TABLE admin_api_tokens
  DROP CONSTRAINT admin_api_tokens_scope_check,
  ADD CONSTRAINT admin_api_tokens_scope_check
    CHECK (scope IN ('read', 'write'));
