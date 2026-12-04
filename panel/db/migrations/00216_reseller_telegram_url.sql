-- +goose Up
-- 分销商的 TG 群链接（用户 12-04 定）：分销商可选填，填了他卖出的订阅的导入页才显示「一键加入 TG 群」；空串 = 不显示。
-- 只收 https://t.me/ 或 https://telegram.me/ 的群链接（校验在 internal/pkg/tglink，这里只兜长度）。
-- 与 #163 的 00216_ticket_attachments_webp 同号：迁移号要连续，各分支只能接自己的最大号，后合的那边改号（同 00213→00215 的做法）。
--
-- 锁与耗时：加一列带常量默认值，PG 11+ 只改目录不重写表，毫秒级。失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE resellers
  ADD COLUMN telegram_url text NOT NULL DEFAULT '' CHECK (char_length(telegram_url) <= 200);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE resellers DROP COLUMN telegram_url;
