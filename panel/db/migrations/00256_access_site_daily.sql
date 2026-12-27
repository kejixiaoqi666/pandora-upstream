-- +goose Up
-- 访问留证按天汇总成网站排行（机场主 2026-12-27 反馈：想知道用户常去哪些网站）。属 access 模块。
--
-- 每行是一个站点时区的自然日里一个网站（可注册域名，如 example.com）有多少份订阅访问过；不存账号、来源与完整域名。
-- worker 每半小时从 access_daily 重算今天和昨天整份替换，仪表盘「流量」的网站排行只读这张表，不在请求里扫留证明细。
-- 锁与耗时：只建一张空表，不碰已有的表，瞬间完成。
--   预检：不需要。
--   失败回滚：整笔回滚，库保持原样，直接重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

CREATE TABLE access_site_daily (
  day       date    NOT NULL,
  site      text    NOT NULL CHECK (char_length(site) BETWEEN 1 AND 255),
  -- 这一天访问过这个网站的订阅数
  users     integer NOT NULL CHECK (users > 0),
  -- 这一天有访问记录的订阅总数，同一天各行相同：算「多少用户访问过」的分母
  day_users integer NOT NULL,
  PRIMARY KEY (day, site),
  CHECK (users <= day_users)
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

DROP TABLE access_site_daily;
