-- +goose Up
-- appearance 模块：用户端界面（site_themes.skin）再加两套：vitayr、aurora（照 Xboard 的 Vitayr / aurora 主题在 Pandora 门户里重做，
-- 共用左侧栏 + 顶栏外框，颜色与圆角由前端各自的 skin.css 给，所以这两套内置主题的 tokens 留空：管理员改过颜色才下发）。
-- 00096 的 CHECK 只认 classic / capsule，这里换成四个值；两套内置主题不生效，管理员在后台切换才用。
--
-- 锁与耗时：site_themes 只有个位数行，换 CHECK 要全表校验，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE site_themes DROP CONSTRAINT IF EXISTS site_themes_skin_check;
ALTER TABLE site_themes
  ADD CONSTRAINT site_themes_skin_check CHECK (skin IN ('classic', 'capsule', 'vitayr', 'aurora'));

INSERT INTO site_themes (code, name, is_builtin, is_active, skin, tokens, branding)
VALUES
  ('vitayr', 'Vitayr', true, false, 'vitayr', '{"light":{},"dark":{}}'::jsonb, '{}'::jsonb),
  ('aurora', '极光', true, false, 'aurora', '{"light":{},"dark":{}}'::jsonb, '{}'::jsonb)
ON CONFLICT (code) DO NOTHING;

-- +goose Down
-- 回滚后代码不认识这两个界面：生效的是它们就切回「默认 · 森林绿」，基于它们另存的自定义主题保留、界面回到 classic，再删内置的两套。
SET LOCAL lock_timeout = '5s';
UPDATE site_themes SET is_active = false WHERE skin IN ('vitayr', 'aurora') AND is_active;
UPDATE site_themes SET is_active = true WHERE code = 'paper' AND NOT EXISTS (SELECT 1 FROM site_themes WHERE is_active);
DELETE FROM site_themes WHERE code IN ('vitayr', 'aurora') AND is_builtin;
UPDATE site_themes SET skin = 'classic', updated_at = now() WHERE skin IN ('vitayr', 'aurora');
ALTER TABLE site_themes DROP CONSTRAINT IF EXISTS site_themes_skin_check;
ALTER TABLE site_themes
  ADD CONSTRAINT site_themes_skin_check CHECK (skin IN ('classic', 'capsule'));
