-- +goose Up
-- appearance 模块：去掉主题上的「用户端界面」（site_themes.skin，00096 加、00120 扩成四个值）。
-- 用户 11-30 定：外部分支做的几套用户端界面都不合进来，用户端只有现在这一套，主题只管颜色。
-- 跟着删掉只为界面存在的两套内置主题 vitayr、aurora（tokens 是空的，颜色原本由前端各自的界面样式给，
-- 去掉界面后和缺省配色没有区别）；生效的是它们时先切回「默认 · 森林绿」（paper，配色就是前端缺省值）。
-- 内置的「顶栏」主题（topnav）带自己的一组颜色，保留，只是不再带界面。
-- 基于任何主题另存的自定义主题保留，界面一律回到现在这一套。
-- 原号 00178，11-30 让给朋友生产库已应用的 00178_route_audit.sql，顺延到这一波最后一个号（只改号与这行注释，内容不变）。
--
-- 锁与耗时：site_themes 只有个位数行；删列只改目录（ACCESS EXCLUSIVE 锁，瞬间完成），不重写表。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

UPDATE site_themes SET is_active = false, updated_at = now()
WHERE code IN ('vitayr', 'aurora') AND is_builtin AND is_active;
UPDATE site_themes SET is_active = true, updated_at = now()
WHERE code = 'paper' AND NOT EXISTS (SELECT 1 FROM site_themes WHERE is_active);
DELETE FROM site_themes WHERE code IN ('vitayr', 'aurora') AND is_builtin;

ALTER TABLE site_themes DROP CONSTRAINT site_themes_skin_check;
ALTER TABLE site_themes DROP COLUMN skin;

-- +goose Down
-- 加回列与 00120 的 CHECK，缺省 classic；内置的 topnav 回到 topnav 界面，补回 vitayr、aurora 两套内置主题（同 00120）。
-- 自定义主题原来是哪套界面已经丢了，一律是 classic。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE site_themes
  ADD COLUMN skin text NOT NULL DEFAULT 'classic',
  ADD CONSTRAINT site_themes_skin_check CHECK (skin IN ('classic', 'topnav', 'vitayr', 'aurora'));

UPDATE site_themes SET skin = 'topnav' WHERE code = 'topnav' AND is_builtin;

INSERT INTO site_themes (code, name, is_builtin, is_active, skin, tokens, branding)
VALUES
  ('vitayr', 'Vitayr', true, false, 'vitayr', '{"light":{},"dark":{}}'::jsonb, '{}'::jsonb),
  ('aurora', '极光', true, false, 'aurora', '{"light":{},"dark":{}}'::jsonb, '{}'::jsonb)
ON CONFLICT (code) DO NOTHING;
