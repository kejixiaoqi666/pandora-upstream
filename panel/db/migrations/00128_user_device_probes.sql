-- +goose Up
-- 关联团伙的设备特征（2026-11-10 第 3 批 d，用户选「加采设备特征」，对照订阅网关的团伙识别）：
--   user_device_probes：用户端登录后上报一次的粗粒度设备特征（平台、屏幕、核数、时区拼成的 device 串，≤128 字），
--     按（用户, 设备, 来源 IP 哈希）去重计次；来源 IP 只存 HMAC（与 audit_events.ip_hash 同一用途串，可对上注册 IP）
--     与封存密文，不存明文。保留 90 天（retention:identity 按 last_at 分批清）；属主 identity，彻底删除用户时一并清。
--   团伙只在「同设备 + 同来源 IP」时把两个账号连起来（设备特征很粗，单靠它会把同款手机的陌生人连成一伙）。
--
-- 锁与耗时：新建空表，不碰已有表，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE user_device_probes (
  user_id  uuid        NOT NULL REFERENCES users (id),
  device   text        NOT NULL CHECK (char_length(device) BETWEEN 1 AND 128),
  ip_hash  bytea       NOT NULL CHECK (octet_length(ip_hash) = 32),
  ip_enc   bytea       NOT NULL CHECK (octet_length(ip_enc) BETWEEN 1 AND 256),
  first_at timestamptz NOT NULL,
  last_at  timestamptz NOT NULL,
  hits     integer     NOT NULL DEFAULT 1 CHECK (hits >= 1),
  PRIMARY KEY (user_id, device, ip_hash),
  CONSTRAINT user_device_probes_time_order CHECK (last_at >= first_at)
);

-- 团伙计算按时间窗取（last_at），保留期清理也按它
CREATE INDEX user_device_probes_last_idx ON user_device_probes (last_at);

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- 设备特征只用于团伙识别，没有别处引用；回滚丢掉已采的特征（重新上线后用户再登录会重新上报）
DROP TABLE user_device_probes;
