-- +goose Up
-- appearance 模块：用户端在代码里统一叫 customer（改名批次 N1，用户 2026-11-30 定，规划第 11 节）。
-- site_slots 的插槽键 portal.login.notice 等 5 个改成 customer.*，内容、开关、改动人、改动时间原样保留；
-- slot_key 的 CHECK 随之换成新键（与 appearance service 的 SlotCatalog、用户端挂载点三处一致，
-- 守卫 TestSlotCatalogMatchesMigration 读本文件）。
-- 库里别的带旧名的对象：约束 orders_member_discount_portal_only 已在 00052 随 member_discount_amount 列一起删掉，
-- 现在只出现在 00046、00052 的正文与 00052 的 Down 里，没有要改名的。
-- 审计里已存的登录失败原因 staff_portal_blocked 不改（只追加、留 400 天，历史行不改写），不在这里。
-- 前端与后端编在同一个二进制里：升级时先迁移再起新进程，新代码只认 customer.*；升级那一刻还开着旧页面的浏览器，
-- 刷新前看不到插槽内容（旧页面按 portal.* 取），不影响别的操作。
--
-- 锁与耗时（整个迁移在一个事务里，锁持到提交）：site_slots 拿 ACCESS EXCLUSIVE（换 CHECK）。表最多 5 行，
--   UPDATE 与改约束都是毫秒级；期间只挡住插槽的读写。
--   预检：SELECT slot_key FROM site_slots;   -- 只应有 portal.* 这 5 个键里的几个
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，换低峰重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE site_slots DROP CONSTRAINT site_slots_slot_key_check;
UPDATE site_slots SET slot_key = 'customer.' || substr(slot_key, length('portal.') + 1) WHERE slot_key LIKE 'portal.%';
ALTER TABLE site_slots ADD CONSTRAINT site_slots_slot_key_check CHECK (slot_key IN (
  'customer.login.notice',
  'customer.home.banner',
  'customer.home.aside',
  'customer.subscribe.notice',
  'customer.plans.notice'
));

-- +goose Down
-- 反向：插槽键改回 portal.*（内容原样），CHECK 换回 00062 的那 5 个键。没有丢数据的步骤。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE site_slots DROP CONSTRAINT site_slots_slot_key_check;
UPDATE site_slots SET slot_key = 'portal.' || substr(slot_key, length('customer.') + 1) WHERE slot_key LIKE 'customer.%';
ALTER TABLE site_slots ADD CONSTRAINT site_slots_slot_key_check CHECK (slot_key IN (
  'portal.login.notice',
  'portal.home.banner',
  'portal.home.aside',
  'portal.subscribe.notice',
  'portal.plans.notice'
));
