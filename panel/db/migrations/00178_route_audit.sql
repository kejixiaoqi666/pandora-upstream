-- +goose Up
-- 分流规则审计（pdnd 批 1e，特性 audit_v1）：规则可带「审计名」，节点按（账号, 审计编号）计命中次数随上报周期送来。
-- 只记编号与次数，不记访问目标。
--   audit_names  归 access：审计名登记，编号稳定（node_routes 保存时整组替换，行 id 不稳定，不能当编号）；名字不分大小写唯一。
--   node_routes.audit_id  归 node：规则引用的审计编号，可空；保存时由 node 经 access 的服务把名字换成编号。
--   audit_reports  归 access：按（服务器, report_id）去重，节点重发同一份不重复计数；保留 35 天。
--   audit_daily    归 access：按 UTC 日汇总的命中次数；保留 90 天（与访问留证日汇总一致）。
--
-- 锁与耗时：node_routes 加可空列不重写表；加外键要短暂 SHARE ROW EXCLUSIVE 并扫一遍表校验（新列全空，规则表行数很少）。
--   lock_timeout 5s 拿不到锁就失败、不排队堵住保存分流。
-- 预检：无需（全是新表与新的可空列）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

CREATE TABLE audit_names (
  id         integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name       text NOT NULL CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 32),
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX audit_names_lower_name_key ON audit_names (lower(name));

ALTER TABLE node_routes ADD COLUMN audit_id integer REFERENCES audit_names(id) ON DELETE RESTRICT;

CREATE TABLE audit_reports (
  server_id   uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  report_id   text NOT NULL CHECK (char_length(report_id) BETWEEN 1 AND 64),
  hits        integer NOT NULL CHECK (hits >= 0),
  received_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (server_id, report_id)
);
CREATE INDEX audit_reports_received_at_idx ON audit_reports (received_at);

CREATE TABLE audit_daily (
  node_uid  bigint NOT NULL CHECK (node_uid > 0),
  day       date NOT NULL,
  audit_id  integer NOT NULL REFERENCES audit_names(id) ON DELETE RESTRICT,
  server_id uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  hits      bigint NOT NULL CHECK (hits > 0),
  PRIMARY KEY (node_uid, day, audit_id, server_id)
);
CREATE INDEX audit_daily_day_audit_idx ON audit_daily (day, audit_id);

-- +goose Down
-- 丢审计名登记、命中汇总与规则上的审计编号（不可逆：Down 后再 Up，命中历史没有了，规则要重新填审计名）。
-- 回滚程序前先回滚本迁移；旧程序不读这些表与列，不回滚也能跑。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

DROP TABLE audit_daily;
DROP TABLE audit_reports;
ALTER TABLE node_routes DROP COLUMN audit_id;
DROP TABLE audit_names;
