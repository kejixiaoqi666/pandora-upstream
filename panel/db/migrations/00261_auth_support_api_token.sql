-- +goose Up
-- AI 令牌多一种范围 support（客服）：只能经 MCP 列、读、回复工单和转人工，碰不到别的后台接口。属 auth 模块。
-- 这种令牌的明文前缀是 pdsup_（运维令牌是 pdmcp_）：上一版程序只认 pdmcp_，回滚后见到客服令牌一律 401，
-- 不会把它当成能读全部后台的只读令牌。
--
-- 锁与耗时：换 admin_api_tokens 上的一条 CHECK；表只有管理员建的令牌（每人至多 10 行），扫一遍是毫秒级。
--   预检：无（存量只有 read、write，本就满足新约束）。
--   失败回滚：整个迁移一个事务，失败即全部回滚、旧约束原样，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE admin_api_tokens
  DROP CONSTRAINT admin_api_tokens_scope_check,
  ADD CONSTRAINT admin_api_tokens_scope_check CHECK (scope IN ('read', 'write', 'support'));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 旧程序不认 客服令牌（前缀对不上，一律 401），留着也没用；删掉才能加回旧约束。
-- 这些是令牌凭据、不是业务数据，删了的令牌管理员重建即可；建与吊销的审计记录照旧保留。
DELETE FROM admin_api_tokens WHERE scope = 'support';
ALTER TABLE admin_api_tokens
  DROP CONSTRAINT admin_api_tokens_scope_check,
  ADD CONSTRAINT admin_api_tokens_scope_check CHECK (scope IN ('read', 'write'));
