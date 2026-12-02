-- +goose Up
-- appearance 模块：主题多一个「用户端界面」（skin）。颜色令牌之外，主题还决定用户端用哪一套页面外观：
-- classic 是现有用户端，capsule 是胶囊主题（对着 Xboard 的 ez-theme 在 Pandora 门户里重做）。
-- 同一时刻仍只有一套主题生效（site_themes_one_active），所以界面也只有一套生效；自定义主题另存为时继承被另存的那套的界面。
-- 新加内置主题「胶囊」：不生效，管理员在后台切换才用；现有的「默认 · 森林绿」不动。
--
-- 锁与耗时：给 site_themes（个位数行）加带缺省值的 NOT NULL 列，PG 18 不重写表，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE site_themes
  ADD COLUMN skin text NOT NULL DEFAULT 'classic',
  ADD CONSTRAINT site_themes_skin_check CHECK (skin IN ('classic', 'capsule'));

-- 胶囊主题的主色取自 ez-theme 的默认主色 #355cc2；只写品牌相关的令牌，其余沿用门户缺省，
-- 深色组的品牌令牌由前端按浅色 --brand 现算（见 styles/brand-palette.ts）。
INSERT INTO site_themes (code, name, is_builtin, is_active, skin, tokens, branding)
VALUES ('capsule', '胶囊', true, false, 'capsule',
  '{
    "light":{
      "--brand":"#355cc2","--brand-hover":"#2c4ea8","--brand-ink":"#243f87",
      "--brand-soft":"#e3eafa","--brand-tint":"#f3f6fd","--brand-deep":"#243f87",
      "--brand-line":"#bccaec","--brand-mark":"#5b86e5","--on-brand":"#fff",
      "--bg":"#f5f7fa","--text":"#333333","--text-2":"#666666","--border":"#e8e8e8"
    },
    "dark":{}
  }'::jsonb,
  '{"tagline":"高速网络服务"}'::jsonb);

-- +goose Down
-- 回滚后代码不认识 skin：先把生效主题切回「默认 · 森林绿」，再丢掉胶囊主题（及基于它另存的自定义主题保留，只是界面回到 classic）。
SET LOCAL lock_timeout = '5s';
UPDATE site_themes SET is_active = false WHERE skin <> 'classic' AND is_active;
UPDATE site_themes SET is_active = true WHERE code = 'paper' AND NOT EXISTS (SELECT 1 FROM site_themes WHERE is_active);
DELETE FROM site_themes WHERE code = 'capsule' AND is_builtin;
ALTER TABLE site_themes DROP CONSTRAINT IF EXISTS site_themes_skin_check;
ALTER TABLE site_themes DROP COLUMN IF EXISTS skin;
