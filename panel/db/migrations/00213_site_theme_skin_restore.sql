-- +goose Up
-- appearance 模块：加回主题上的「用户端界面」（site_themes.skin），即 00201 的反向：
-- classic 是现有用户端；topnav 是顶栏主题的顶部导航外框；vitayr、aurora 照 Xboard 同名主题重做，共用左侧栏 + 顶栏外框，
-- 颜色与圆角由前端各自的 skin.css 给，所以这两套内置主题的 tokens 留空（管理员改过颜色才下发）。
-- 现有主题一律是 classic（用户端看到的不变）；内置的 topnav 回到 topnav 界面；两套新的内置主题不生效，管理员在后台切换才用。
--
-- 锁与耗时：site_themes 只有个位数行；加带缺省值的列只改目录（PG 11 起不重写表），加 CHECK 全表校验也是瞬间。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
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

-- +goose Down
-- 同 00201 的 Up：生效的是 vitayr、aurora 时先切回「默认 · 森林绿」（paper），删掉这两套内置主题，再删列。
-- 基于任何主题另存的自定义主题保留，界面一律回到现在这一套。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

UPDATE site_themes SET is_active = false, updated_at = now()
WHERE code IN ('vitayr', 'aurora') AND is_builtin AND is_active;
UPDATE site_themes SET is_active = true, updated_at = now()
WHERE code = 'paper' AND NOT EXISTS (SELECT 1 FROM site_themes WHERE is_active);
DELETE FROM site_themes WHERE code IN ('vitayr', 'aurora') AND is_builtin;

ALTER TABLE site_themes DROP CONSTRAINT site_themes_skin_check;
ALTER TABLE site_themes DROP COLUMN skin;
