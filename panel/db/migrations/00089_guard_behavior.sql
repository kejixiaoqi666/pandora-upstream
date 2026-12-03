-- +goose Up
-- guard：账号行为判定。四张新表，都由 guard 模块拥有：
--   guard_pull_daily   每个用户每天（北京时间）的订阅拉取汇总，拉取日志只留 31 天，这里长期留存，看长期节奏；
--   guard_rule_hits    账号 × 行为规则 的当前命中（规则作业每次重算，覆盖旧值）；
--   guard_verdicts     账号级判定（watch 观察 / would_ban 本应拉黑，只是记录，不会自己动账号）与人工复核标记；
--   guard_cases        案件：对一个被标记账号的复核档案，附带冻结的证据快照（带 SHA-256，可前后对比）。
--
-- 锁与耗时：只建新表，不碰已有表，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

-- 猜链接检测：同一来源 10 分钟内试了多少个不存在的订阅令牌就判命中（0 = 不启用）。
ALTER TABLE guard_settings ADD COLUMN sub_enum_limit integer NOT NULL DEFAULT 0 CHECK (sub_enum_limit BETWEEN 0 AND 200);
ALTER TABLE guard_settings ADD COLUMN sub_watermark boolean NOT NULL DEFAULT false;

-- 按 IP 查防御事件（溯源抽屉用）。拉取日志不加 ip_hash 索引（最热的写路径，见 module-subscription.md），IP 画像只看最近 7 天。
CREATE INDEX guard_events_ip_idx ON guard_events (ip, at DESC) WHERE ip <> '';

CREATE TABLE guard_pull_daily (
  user_id  uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  day      date NOT NULL,
  pulls    integer NOT NULL CHECK (pulls >= 0),
  failures integer NOT NULL CHECK (failures >= 0),
  ips      integer NOT NULL CHECK (ips >= 0),
  PRIMARY KEY (user_id, day)
);
CREATE INDEX guard_pull_daily_day_idx ON guard_pull_daily (day);

CREATE TABLE guard_rule_hits (
  user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  rule_code  text NOT NULL CHECK (char_length(rule_code) BETWEEN 1 AND 64),
  score      integer NOT NULL CHECK (score > 0),
  evidence   jsonb NOT NULL DEFAULT '{}'::jsonb,
  first_seen timestamptz NOT NULL DEFAULT now(),
  last_seen  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, rule_code)
);
CREATE INDEX guard_rule_hits_code_idx ON guard_rule_hits (rule_code);

CREATE TABLE guard_verdicts (
  user_id         uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  verdict         text NOT NULL CHECK (verdict IN ('watch', 'would_ban')),
  score           integer NOT NULL CHECK (score >= 0),
  rules           integer NOT NULL CHECK (rules >= 0),
  strong          boolean NOT NULL DEFAULT false,
  updated_at      timestamptz NOT NULL DEFAULT now(),
  -- 人工复核：confirmed 属实 / false_positive 误报（误报在 reviewed_until 之前不再出现在待处理里）
  review          text CHECK (review IN ('confirmed', 'false_positive')),
  reviewed_at     timestamptz,
  reviewed_until  timestamptz,
  CONSTRAINT guard_verdicts_review_shape CHECK ((review IS NULL) = (reviewed_at IS NULL))
);
CREATE INDEX guard_verdicts_verdict_idx ON guard_verdicts (verdict, score DESC);

CREATE TABLE guard_cases (
  id         uuid PRIMARY KEY DEFAULT uuidv7(),
  user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  status     text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'confirmed', 'false_positive', 'closed')),
  title      text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 200),
  note       text NOT NULL DEFAULT '' CHECK (char_length(note) <= 4000),
  opened_by  uuid REFERENCES users(id) ON DELETE SET NULL,
  opened_at  timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  closed_at  timestamptz,
  revision   integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
  CONSTRAINT guard_cases_closed_shape CHECK ((status = 'open') = (closed_at IS NULL))
);
-- 一个账号同时只有一个进行中的案件
CREATE UNIQUE INDEX guard_cases_one_open_idx ON guard_cases (user_id) WHERE status = 'open';
CREATE INDEX guard_cases_status_idx ON guard_cases (status, updated_at DESC);

CREATE TABLE guard_case_snapshots (
  id        uuid PRIMARY KEY DEFAULT uuidv7(),
  case_id   uuid NOT NULL REFERENCES guard_cases(id) ON DELETE CASCADE,
  taken_at  timestamptz NOT NULL DEFAULT now(),
  taken_by  uuid REFERENCES users(id) ON DELETE SET NULL,
  evidence  jsonb NOT NULL,
  sha256    bytea NOT NULL CHECK (octet_length(sha256) = 32)
);
CREATE INDEX guard_case_snapshots_case_idx ON guard_case_snapshots (case_id, taken_at DESC);

-- 快照是证据，只追加：不许改（随案件整体删除时才会一起没）
CREATE TRIGGER guard_case_snapshots_no_update BEFORE UPDATE ON guard_case_snapshots
  FOR EACH ROW EXECUTE FUNCTION deny_mutation();

-- +goose Down
DROP INDEX guard_events_ip_idx;
ALTER TABLE guard_settings DROP COLUMN sub_watermark;
ALTER TABLE guard_settings DROP COLUMN sub_enum_limit;
DROP TABLE guard_case_snapshots;
DROP TABLE guard_cases;
DROP TABLE guard_verdicts;
DROP TABLE guard_rule_hits;
DROP TABLE guard_pull_daily;
