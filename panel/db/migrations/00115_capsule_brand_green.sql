-- +goose Up
-- 统一胶囊主题的品牌色（00115）。此前 00096 沿用了 ez-theme 的蓝色 #355cc2，
-- 但 Pandora 当前站点品牌令牌是森林绿；所有主按钮、链接、焦点框和选中态都应跟随同一品牌色。
-- 锁与耗时：site_themes 只有少量主题行，更新一条 jsonb，锁持到提交。
-- 预检：上线前确认 capsule 主题存在；不存在时本语句不改行，迁移仍可安全完成。
-- 失败回滚：事务失败保持 00114 状态；Down 恢复 00096 的蓝色令牌。
SET LOCAL lock_timeout = '5s';

UPDATE site_themes
SET tokens = jsonb_set(
  tokens,
  '{light}',
  (tokens->'light') || '{
    "--brand":"#2c5a3f",
    "--brand-hover":"#244c35",
    "--brand-ink":"#1f3d2b",
    "--brand-soft":"#dfe8e1",
    "--brand-tint":"#f3f7f4",
    "--brand-deep":"#1f3d2b",
    "--brand-line":"#b4c8ba",
    "--brand-mark":"#4cbb72",
    "--on-brand":"#ffffff"
  }'::jsonb,
  true
), updated_at = now()
WHERE code = 'capsule' AND is_builtin;

-- +goose Down
SET LOCAL lock_timeout = '5s';

UPDATE site_themes
SET tokens = jsonb_set(
  tokens,
  '{light}',
  (tokens->'light') || '{
    "--brand":"#355cc2",
    "--brand-hover":"#2c4ea8",
    "--brand-ink":"#243f87",
    "--brand-soft":"#e3eafa",
    "--brand-tint":"#f3f6fd",
    "--brand-deep":"#243f87",
    "--brand-line":"#bccaec",
    "--brand-mark":"#5b86e5",
    "--on-brand":"#fff"
  }'::jsonb,
  true
), updated_at = now()
WHERE code = 'capsule' AND is_builtin;
