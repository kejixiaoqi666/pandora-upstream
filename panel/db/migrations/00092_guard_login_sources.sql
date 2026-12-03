-- +goose Up
-- guard：账号的登录与注册来源。订阅网关有两条行为规则（境外注册付款后无使用、面板登录地与订阅拉取地对不上）
-- 需要知道账号是从哪个网络登录、注册的；审计里的来源 IP 只存哈希与密文，且与订阅拉取日志用的不是同一把哈希密钥，
-- 规则作业又不该批量解封明文，所以登录、注册成功时在内存里用离线库把来源归类，这里只存归类结果：
-- 运营商号（ASN）、国家、网络性质、是否中国大陆、次数与首末次时间。不存 IP，也不存 IP 的哈希。
-- 每个账号最多留固定个数的来源（由 guard 服务控制），保留 90 天。
--
-- 锁与耗时：只建新表（外键指向 users，不改 users），瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE guard_login_sources (
  user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  asn        bigint NOT NULL CHECK (asn >= 0),
  country    text NOT NULL CHECK (char_length(country) <= 8),
  kind       text NOT NULL CHECK (char_length(kind) <= 32),
  domestic   boolean NOT NULL,
  registered boolean NOT NULL DEFAULT false,
  hits       integer NOT NULL CHECK (hits > 0),
  first_at   timestamptz NOT NULL,
  last_at    timestamptz NOT NULL CHECK (last_at >= first_at),
  PRIMARY KEY (user_id, asn, country)
);
CREATE INDEX guard_login_sources_last_idx ON guard_login_sources (last_at);

-- +goose Down
DROP TABLE guard_login_sources;
