-- +goose Up
-- 内置主题「默认 · 森林绿」的深色组按用户端展示稿定稿再调一次（2026-12-04，用户定稿）。属 appearance 模块。
-- 底更深（--bg #0e1210 → #0b0f0d），三层面板拉开（--surface / -2 / -3），线条提亮（--border、--border-strong），
-- 三级文字提亮（--text、--text-2、--text-3），卡片浮起阴影 --lift 的 1px 边线不透明度 .04 → .07；浅色组不动。
-- 文字在 bg、surface、surface-2 与各 -soft 底上的对比度都高于改前（--text 在 surface-3 上 12.7 → 12.3）。
-- 与前端 styles/design-tokens.ts 的 COLOR_TOKENS 同步（appearance service 的 seed 测试逐条对照）。
-- 只改深色组这 10 个键还全是旧默认值的内置主题；管理员改过的值不动（内置主题不能原地改，正常不会有），自定义主题不动。
--
-- 锁与耗时：site_themes 只有几行，一条 UPDATE。
-- 预检：无需。失败回滚：整个迁移一个事务，重跑即可。
SET LOCAL lock_timeout = '5s';

UPDATE site_themes
   SET tokens = jsonb_set(tokens, '{dark}', (tokens -> 'dark') || '{
         "--bg":"#0b0f0d","--surface":"#171d19","--surface-2":"#1e2520","--surface-3":"#262e28",
         "--border":"#2f3832","--border-strong":"#3b463e",
         "--text":"#eef2ee","--text-2":"#b8c2bb","--text-3":"#97a39b",
         "--lift":"0 0 0 1px rgba(255,255,255,.07),0 30px 60px -32px rgba(0,0,0,.7),0 6px 16px -8px rgba(0,0,0,.4)"
       }'::jsonb),
       updated_at = now()
 WHERE code = 'paper' AND is_builtin
   AND tokens -> 'dark' @> '{
         "--bg":"#0e1210","--surface":"#161b18","--surface-2":"#1a201c","--surface-3":"#202722",
         "--border":"#262e29","--border-strong":"#2f3832",
         "--text":"#e7ebe7","--text-2":"#9ba59e","--text-3":"#8d9790",
         "--lift":"0 0 0 1px rgba(255,255,255,.04),0 30px 60px -32px rgba(0,0,0,.7),0 6px 16px -8px rgba(0,0,0,.4)"
       }'::jsonb;

-- +goose Down
SET LOCAL lock_timeout = '5s';

UPDATE site_themes
   SET tokens = jsonb_set(tokens, '{dark}', (tokens -> 'dark') || '{
         "--bg":"#0e1210","--surface":"#161b18","--surface-2":"#1a201c","--surface-3":"#202722",
         "--border":"#262e29","--border-strong":"#2f3832",
         "--text":"#e7ebe7","--text-2":"#9ba59e","--text-3":"#8d9790",
         "--lift":"0 0 0 1px rgba(255,255,255,.04),0 30px 60px -32px rgba(0,0,0,.7),0 6px 16px -8px rgba(0,0,0,.4)"
       }'::jsonb),
       updated_at = now()
 WHERE code = 'paper' AND is_builtin
   AND tokens -> 'dark' @> '{
         "--bg":"#0b0f0d","--surface":"#171d19","--surface-2":"#1e2520","--surface-3":"#262e28",
         "--border":"#2f3832","--border-strong":"#3b463e",
         "--text":"#eef2ee","--text-2":"#b8c2bb","--text-3":"#97a39b",
         "--lift":"0 0 0 1px rgba(255,255,255,.07),0 30px 60px -32px rgba(0,0,0,.7),0 6px 16px -8px rgba(0,0,0,.4)"
       }'::jsonb;
