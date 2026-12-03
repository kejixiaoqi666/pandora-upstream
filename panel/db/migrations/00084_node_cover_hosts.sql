-- +goose Up
-- node 模块：订阅里的「伪装域名」。订阅中节点的 server 写伪装域名，真实入口 IPv4 只由订阅链接下的私有 DoH 解析出来，
-- 订阅文件里不出现入口 IP。伪装域名挂在入口地址上：同一地址的节点与中转线路共用一个伪装域名，端口各自不同。
-- address 是 IPv4 字面量（DoH 只回 A 记录）；cover_host 全库唯一，保证一个伪装域名只对应一个地址。
--
-- 锁与耗时：只建一张新表，不动已有表。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_cover_hosts (
  address     text PRIMARY KEY
                CHECK (address ~ '^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$'),
  cover_host  text NOT NULL
                CHECK (char_length(cover_host) BETWEEN 3 AND 253
                       AND cover_host ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$'),
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT node_cover_hosts_cover_key UNIQUE (cover_host)
);

-- +goose Down
DROP TABLE node_cover_hosts;
