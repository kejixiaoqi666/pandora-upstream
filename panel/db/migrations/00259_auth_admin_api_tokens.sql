-- +goose Up
-- AI 运维令牌（MCP）：管理员在后台建长期令牌，交给 AI 客户端经 POST /v1/mcp 调后台接口。属 auth 模块（管理员名单也归它）。
--
-- 只有 auth 的 repo 读写 admin_api_tokens。令牌明文只在创建时回一次，库里只存 SHA-256（32 字节随机串，不怕离线猜）；
-- epoch 是建令牌时管理员的凭据纪元（Redis uepoch:），改密、停用、授予或取消管理员都会推进它，之后旧令牌一律不认。
-- user_id 对 admins 级联删：取消管理员时他的令牌跟着没了；改密、停用这类推进纪元的事也把他的令牌记成吊销（不只靠 Redis）。被吊销、过期的行由建新令牌时顺手清掉 30 天以前的（auth service）。
-- 发布开关 release.admin.mcp 种成关：关着时令牌接口与 MCP 端点都回 503，不写这张表，只换程序回滚不留旧程序不认的数据。
--
-- 锁与耗时（整个迁移在一个事务里）：只建一张新表和一个索引、往 feature_switches 插一行，不碰大表，毫秒级。
--   预检：无。
--   失败回滚：任一步失败整笔回滚，库保持原样，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

CREATE TABLE admin_api_tokens (
  id           uuid        PRIMARY KEY DEFAULT uuidv7(),
  user_id      uuid        NOT NULL REFERENCES admins (user_id) ON DELETE CASCADE,
  name         text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 40),
  -- read 只能读（GET 与两条只读的 POST），write 还能改
  scope        text        NOT NULL CHECK (scope IN ('read', 'write')),
  token_hash   bytea       NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
  -- 明文末 4 位，列表里认令牌用
  token_tail   text        NOT NULL CHECK (char_length(token_tail) = 4),
  epoch        text        NOT NULL CHECK (char_length(epoch) BETWEEN 1 AND 32),
  created_at   timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,
  last_used_at timestamptz,
  revoked_at   timestamptz,
  CONSTRAINT admin_api_tokens_expiry CHECK (expires_at > created_at),
  CONSTRAINT admin_api_tokens_revoked_after CHECK (revoked_at IS NULL OR revoked_at >= created_at)
);

-- 列表（按人、新的在前）与建令牌时数这个人还在用的令牌
CREATE INDEX admin_api_tokens_user_idx ON admin_api_tokens (user_id, created_at DESC);

INSERT INTO feature_switches (code, enabled, reason) VALUES
  ('release.admin.mcp', false, '上线验收后打开');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

DELETE FROM feature_switches WHERE code = 'release.admin.mcp';
DROP TABLE admin_api_tokens;
