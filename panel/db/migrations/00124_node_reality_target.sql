-- +goose Up
-- 节点 REALITY 目标站的自测结果（用户 2026-11-10 定「先补自测」）。属 node 模块。
--
-- 节点端从本机对 security=reality 入站的 dest（SNI 用入站自己的 server name）握手，入站装上时测一次、之后每 6 小时测一次，
-- 结果随心跳 NodeRuntime.reality_target 上报：是否 TLS 1.3、只带 X25519MLKEM768 能否握手、同时带两种 key share 时站点选的组、
-- 是否协商到 h2、握手耗时，失败时是原因码。只有 node 的 repo 读写，与运行状态、证书状态同一条写路径、只在变化时写
-- （检测时间每 6 小时变一次，所以每个节点约 6 小时写一次）；心跳不带（不是 REALITY、旧节点端、还没测完）时清空；
-- 绑定 / 改绑 / 解绑服务器时与运行状态一起清空。
-- 锁与耗时：nodes 上加 7 个可空、无缺省值的列与几条 CHECK。ADD COLUMN 只改目录、不重写表；新列全为 NULL，
--   CHECK 校验只扫一遍 nodes（几百到几千行的小表），瞬间完成。要 nodes 的 ACCESS EXCLUSIVE 锁：心跳写运行状态与订阅读线路
--   会短暂排队，lock_timeout 5 秒内拿不到就整笔放弃。
--   预检：SELECT count(*) FROM nodes;（小表，无需 NOT VALID）。
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库停在上一版，换个时间重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE nodes
  ADD COLUMN reality_checked_at timestamptz,
  ADD COLUMN reality_error_code text,
  ADD COLUMN reality_tls13 boolean,
  ADD COLUMN reality_hybrid_ok boolean,
  ADD COLUMN reality_group integer,
  ADD COLUMN reality_h2 boolean,
  ADD COLUMN reality_handshake_ms integer,
  -- 节点端的机器可读原因码（pdnd/node/reality_probe.go：dial_failed / tls_failed / not_tls13 / timeout）
  ADD CONSTRAINT nodes_reality_error_code_shape CHECK (reality_error_code ~ '^[a-z0-9_]{1,32}$'),
  -- TLS 命名组编号是 16 位
  ADD CONSTRAINT nodes_reality_group_range CHECK (reality_group BETWEEN 0 AND 65535),
  -- 节点端每次握手限时 5 秒，上限留足余量
  ADD CONSTRAINT nodes_reality_handshake_ms_range CHECK (reality_handshake_ms BETWEEN 0 AND 600000),
  -- 有检测时间就有全部结果字段，没有就全空；原因码可空（成功）
  ADD CONSTRAINT nodes_reality_state_shape CHECK (
    (reality_checked_at IS NULL) = (reality_tls13 IS NULL)
    AND (reality_checked_at IS NULL) = (reality_hybrid_ok IS NULL)
    AND (reality_checked_at IS NULL) = (reality_group IS NULL)
    AND (reality_checked_at IS NULL) = (reality_h2 IS NULL)
    AND (reality_checked_at IS NULL) = (reality_handshake_ms IS NULL)
    AND (reality_error_code IS NULL OR reality_checked_at IS NOT NULL));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- 自测结果只是节点端回报的现状，下一次心跳会重报；退回上一版时直接删掉，不需要数据守卫。
ALTER TABLE nodes
  DROP CONSTRAINT IF EXISTS nodes_reality_state_shape,
  DROP CONSTRAINT IF EXISTS nodes_reality_handshake_ms_range,
  DROP CONSTRAINT IF EXISTS nodes_reality_group_range,
  DROP CONSTRAINT IF EXISTS nodes_reality_error_code_shape,
  DROP COLUMN IF EXISTS reality_handshake_ms,
  DROP COLUMN IF EXISTS reality_h2,
  DROP COLUMN IF EXISTS reality_group,
  DROP COLUMN IF EXISTS reality_hybrid_ok,
  DROP COLUMN IF EXISTS reality_tls13,
  DROP COLUMN IF EXISTS reality_error_code,
  DROP COLUMN IF EXISTS reality_checked_at;
