-- +goose Up
-- security 模块：分销订阅的行为判定单独算。
-- 分销商卖出的订阅都挂在分销商账号下，按账号汇总会把他所有客户的 IP、设备算成一个人（实测一个分销商 24 小时 163 个 IP、
-- 88 台设备，被判「建议封禁」）。所以分销订阅按订阅各算各的，结果放在这两张新表里，不再混进账号级的 guard_rule_hits / guard_verdicts：
--   guard_sub_rule_hits   分销订阅 × 行为规则 的当前命中（规则作业每次重算，覆盖旧值）；
--   guard_sub_verdicts    分销订阅级判定（watch / would_ban）与人工复核标记，形状同 guard_verdicts。
-- owner_user_id 是订阅属主（分销商账号），只用来在后台显示是谁的客户订阅。
--
-- 锁与耗时：只建新表，不碰已有表，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE guard_sub_rule_hits (
  subscription_id uuid NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
  owner_user_id   uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  rule_code       text NOT NULL CHECK (char_length(rule_code) BETWEEN 1 AND 64),
  score           integer NOT NULL CHECK (score > 0),
  evidence        jsonb NOT NULL DEFAULT '{}'::jsonb,
  first_seen      timestamptz NOT NULL DEFAULT now(),
  last_seen       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (subscription_id, rule_code)
);
CREATE INDEX guard_sub_rule_hits_owner_idx ON guard_sub_rule_hits (owner_user_id);

CREATE TABLE guard_sub_verdicts (
  subscription_id uuid PRIMARY KEY REFERENCES subscriptions(id) ON DELETE CASCADE,
  owner_user_id   uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  verdict         text NOT NULL CHECK (verdict IN ('watch', 'would_ban')),
  score           integer NOT NULL CHECK (score >= 0),
  rules           integer NOT NULL CHECK (rules >= 0),
  strong          boolean NOT NULL DEFAULT false,
  updated_at      timestamptz NOT NULL DEFAULT now(),
  review          text CHECK (review IN ('confirmed', 'false_positive')),
  reviewed_at     timestamptz,
  reviewed_until  timestamptz,
  CONSTRAINT guard_sub_verdicts_review_shape CHECK ((review IS NULL) = (reviewed_at IS NULL))
);
CREATE INDEX guard_sub_verdicts_verdict_idx ON guard_sub_verdicts (verdict, score DESC);
CREATE INDEX guard_sub_verdicts_owner_idx ON guard_sub_verdicts (owner_user_id);

-- +goose Down
DROP TABLE guard_sub_verdicts;
DROP TABLE guard_sub_rule_hits;
