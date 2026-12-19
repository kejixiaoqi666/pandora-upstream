-- +goose Up
-- 节点端收敛（rollout）的设置：面板记一个目标版本，每分钟看一遍所有机器，判定给谁发升级（2026-12-19 重构节点升级）。
-- 属 fleet 模块（每张表只有一个属主模块，见 docs/architecture.md 4.1）。
--
-- 原来节点放量由面板机上的 bash 脚本调度，状态记在面板机的文件里；换成面板进程里的收敛后，设置落库，只有 fleet 的 repo 读写。
-- 每台机器的进度不另存：从它对这个目标的任务记录（server_instance_upgrades）算。
--   fleet_rollout：单行表（id 恒为 1，写法同 node_ca），总开关、是否跟随面板带来的新包（缺省跟随）、目标版本与试点服务器。
--   fleet_rollout_excluded：暂不升的服务器与原因，一台服务器一行。
-- 锁与耗时（整个迁移在一个事务里，锁持到提交）：只新建两张表并插入一行；外键要 servers 的 SHARE ROW EXCLUSIVE 锁，
--   瞬间完成，不碰已有表的数据，毫秒级。
--   预检：不需要（不读写已有的行）。
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

CREATE TABLE fleet_rollout (
  id                  smallint PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  -- off 不动；observe 只判定、不下发；on 下发
  mode                text NOT NULL DEFAULT 'observe' CHECK (mode IN ('off', 'observe', 'on')),
  -- 面板机上出现序号更高、清单与签名齐全的节点包时自动把它定为目标（xiaobai 12-19：节点像 Amp runner 那样自己跟上新版本；
  -- 面板只看签名结构，验签在节点）。不想自动跟就 pandora fleet rollout set --follow=false，之后要人 --target current 指定
  follow              boolean NOT NULL DEFAULT true,
  -- 目标：清单摘要（也是归档目录名）、清单里的 version 与 serial、定下它的时刻（只看这之后建的任务）；四列同空同有
  target_manifest_sha text CHECK (target_manifest_sha ~ '^[0-9a-f]{64}$'),
  target_version      text CHECK (char_length(target_version) BETWEEN 1 AND 64),
  target_serial       bigint CHECK (target_serial > 0),
  target_since        timestamptz,
  -- 试点服务器，按顺序优先；不加外键（数组列加不了），已删的服务器留在里面不影响判定
  pilots              uuid[] NOT NULL DEFAULT '{}',
  updated_at          timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT fleet_rollout_target_shape CHECK (
    num_nulls(target_manifest_sha, target_version, target_serial, target_since) IN (0, 4))
);

INSERT INTO fleet_rollout (id) VALUES (1);

CREATE TABLE fleet_rollout_excluded (
  server_id  uuid PRIMARY KEY REFERENCES servers(id) ON DELETE CASCADE,
  reason     text NOT NULL CHECK (char_length(reason) BETWEEN 1 AND 200),
  created_at timestamptz NOT NULL DEFAULT now()
);

-- 授权不写在迁移里：安装与升级在 migrate up 之后跑 configure-app-role.sql，给 pandora_app 全部表的 DML。

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

-- 两张表只是收敛的设置，退回上一版（没有收敛）时一并删掉；机器上已装的版本与任务记录不受影响。
DROP TABLE IF EXISTS fleet_rollout_excluded;
DROP TABLE IF EXISTS fleet_rollout;
