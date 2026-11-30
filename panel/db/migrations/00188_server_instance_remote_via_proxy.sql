-- +goose Up
-- node 模块：server_instances.remote_ip 记的是接入时的 TCP 对端地址。节点经 WebSocket 接入、外层 TLS 由 CDN 终结时，
-- 这个地址是 CDN 边缘，不是机器的（P3.5 复审）。加一列 remote_via_proxy 记「这次接入可能经过代理」：
-- 后台机器列表在地址旁标「经 CDN」，迁移新地址时不拿它预填（node/service/enroll.go 的 EnrollInput.ViaProxy）。
-- 存量行一律记为 false：以前没记，分不出来；之后每次接入（主实例只在第一次插入时写地址）照实写。
--
-- 锁与耗时：ADD COLUMN 带常量缺省（NOT NULL DEFAULT false）只改目录、不重写表，ACCESS EXCLUSIVE 锁瞬间释放；
--   server_instances 是每台机器一行，几十到几百行。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败（含 lock_timeout 超时）全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE server_instances ADD COLUMN remote_via_proxy boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE server_instances DROP COLUMN remote_via_proxy;
