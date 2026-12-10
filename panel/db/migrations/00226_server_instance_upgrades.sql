-- +goose Up
-- 在线升级按机器（实例）建任务（用户 12-10 定：多机服务器的每台机器都要能在线升级，此前只发给主实例，加进来的机器一直停在旧版）。
-- 属 fleet 模块（只有 fleet 的 repo 读写）。
--
-- 新表 server_instance_upgrades：一行是「让一台机器升级到某一版」的一次任务，状态机与 server_upgrades（00060）相同，多一列 instance_id；
-- 同一次发起给一台服务器的几台机器各建一行，created_at 相同。未结束任务的唯一性按机器（每台机器至多一条）。
-- 为什么另建表、不在 server_upgrades 上加列改唯一索引：上一个 Release 的程序写 server_upgrades 时不带 instance_id、
-- 用 ON CONFLICT (server_id) WHERE status IN ('sent', 'staged')，改了那张表，只换程序的回滚后它发起在线升级就报错（42P10 / 23502）。
-- 所以 server_upgrades 原样留给旧程序（这一版不再读写它），存量任务原样复制过来（id 不变，在途任务的回报照样对得上），
-- 实例取主实例（存量都发给了当时的代表会话，主实例优先）；没有主实例行的取最早接入的那台；一台机器都没有的服务器不复制（只是留档）。
-- server_upgrades 在下一个 Release 之后另写迁移删掉（删表分两步，见 .agents/rules/panel-migrations.md）。
-- 锁与耗时（整个迁移在一个事务里，锁持到提交）：建表与索引；从 server_upgrades 复制（每次发版每台一条，几百行），
--   对它只取 ACCESS SHARE，不挡读写；毫秒级。
--   预检：SELECT count(*) FROM server_upgrades;（几千行以内照此做）
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库停在上一版，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

CREATE TABLE server_instance_upgrades (
  id             uuid PRIMARY KEY DEFAULT uuidv7(),
  server_id      uuid NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
  -- 升级的是这台机器（主实例的 id 等于服务器 id）；机器行随服务器删，任务跟着它
  instance_id    uuid NOT NULL REFERENCES server_instances(id) ON DELETE CASCADE,
  -- 目标：取自发布清单 pdnd-manifest.json（version、serial、这台机器架构的 sha256）
  target_version text NOT NULL CHECK (char_length(target_version) BETWEEN 1 AND 64),
  target_serial  bigint NOT NULL CHECK (target_serial > 0),
  target_sha256  text NOT NULL CHECK (target_sha256 ~ '^[0-9a-f]{64}$'),
  -- 发起时这台机器上的版本（Hello 自报，可能未知）
  from_version   text CHECK (char_length(from_version) BETWEEN 1 AND 64),
  from_sha256    text CHECK (from_sha256 ~ '^[0-9a-f]{64}$'),
  status         text NOT NULL CHECK (status IN ('sent', 'staged', 'succeeded', 'failed', 'rolled_back', 'timed_out')),
  reason_code    text CHECK (char_length(reason_code) BETWEEN 1 AND 64),
  detail         text CHECK (octet_length(detail) <= 1024),
  created_by     uuid REFERENCES users(id) ON DELETE SET NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  sent_at        timestamptz,
  staged_at      timestamptz,
  finished_at    timestamptz,
  deadline_at    timestamptz NOT NULL,
  CONSTRAINT server_instance_upgrades_finished_shape CHECK (
    (status IN ('succeeded', 'failed', 'rolled_back', 'timed_out')) = (finished_at IS NOT NULL)),
  CONSTRAINT server_instance_upgrades_staged_shape CHECK (status <> 'staged' OR staged_at IS NOT NULL),
  CONSTRAINT server_instance_upgrades_reason_shape CHECK (status NOT IN ('failed', 'rolled_back') OR reason_code IS NOT NULL),
  CONSTRAINT server_instance_upgrades_deadline_order CHECK (deadline_at > created_at),
  CONSTRAINT server_instance_upgrades_finished_order CHECK (finished_at IS NULL OR finished_at >= created_at)
);

-- 每台机器至多一条未结束的任务
CREATE UNIQUE INDEX server_instance_upgrades_open_key ON server_instance_upgrades (instance_id) WHERE status IN ('sent', 'staged');
-- 后台列表取一批服务器下每台机器最近一次任务（server_id IN … DISTINCT ON (instance_id)）
CREATE INDEX server_instance_upgrades_server_created ON server_instance_upgrades (server_id, created_at DESC);
-- 按机器取最近一次任务、按摘要对账
CREATE INDEX server_instance_upgrades_instance_created ON server_instance_upgrades (instance_id, created_at DESC);
-- 超时巡检只扫未结束的
CREATE INDEX server_instance_upgrades_open_deadline ON server_instance_upgrades (deadline_at) WHERE status IN ('sent', 'staged');

INSERT INTO server_instance_upgrades
  (id, server_id, instance_id, target_version, target_serial, target_sha256, from_version, from_sha256, status, reason_code,
   detail, created_by, created_at, sent_at, staged_at, finished_at, deadline_at)
SELECT u.id, u.server_id, si.id, u.target_version, u.target_serial, u.target_sha256, u.from_version, u.from_sha256, u.status,
       u.reason_code, u.detail, u.created_by, u.created_at, u.sent_at, u.staged_at, u.finished_at, u.deadline_at
  FROM server_upgrades u
  JOIN LATERAL (
    SELECT s.id FROM server_instances s
     WHERE s.server_id = u.server_id
     ORDER BY (s.id = u.server_id) DESC, s.created_at, s.id
     LIMIT 1
  ) si ON true;

-- 授权不写在迁移里：安装与升级在 migrate up 之后跑 configure-app-role.sql，给 pandora_app 全部表的 DML。

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

-- 任务记录只是升级过程的留档，退回上一版时一并删掉（与 00060 的 Down 同一口径；机器上已装的版本不受影响）。
-- 这一版建的任务不回写 server_upgrades：上一版只在那张表里找任务，这一版在途的任务退回后对不上，回报被忽略，等节点下次 Hello 看版本。
DROP TABLE IF EXISTS server_instance_upgrades;
