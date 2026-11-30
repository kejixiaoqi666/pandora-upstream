-- +goose Up
-- 访问留证旧日打包（access 模块）：超过最近几天的 access_daily 行，由 access 的定时任务按（账号, 日）整批取出，
-- 编成一个列式、变长整数、flate 压缩的二进制块存进这张表，原行随即删除。每个字段都完整保留（目标、端口、来源、连接数、失败数、
-- 首末时间、活跃分钟都不丢），只是换了存法：真实数据上一天 30 万行（约 70 MB 含索引）压成约 5 MB。
-- 读的时候由面板解开；块的格式见 access/service/pack.go（首字节是版本号）。
--
-- 锁与耗时：只建新表与索引，不动 access_daily，几乎瞬时。保留期同 access_daily（90 天，由 access 的保留期任务清）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚。
-- Down：删表，会丢掉已打包日子的访问明细（块只有面板代码能解开）；回滚前先确认是否需要这些天的明细。
SET LOCAL lock_timeout = '5s';

CREATE TABLE access_packed_daily (
  node_uid   bigint   NOT NULL,
  day        date     NOT NULL,
  -- 块里的行数（等于打包前 access_daily 里同键的行数，重打包合并后会变）
  n          integer  NOT NULL CHECK (n > 0),
  -- 块里出现过的 access_origins.id，给「这个账号用过哪些服务器」（缺口查询）用，不必解块
  origin_ids integer[] NOT NULL,
  blob       bytea    NOT NULL CHECK (octet_length(blob) > 1),
  PRIMARY KEY (node_uid, day)
);
-- 块已经压缩过，不让 TOAST 再压一遍白耗 CPU
ALTER TABLE access_packed_daily ALTER COLUMN blob SET STORAGE EXTERNAL;
CREATE INDEX access_packed_daily_day_idx ON access_packed_daily (day);

-- +goose Down
DROP TABLE access_packed_daily;
