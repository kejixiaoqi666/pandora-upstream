-- +goose Up
-- 内置主题「默认 · 森林绿」的次要文字色加深：浅色的 --text-3（#969b96）在页面底色上对比度只有 2.6:1、--text-2（#6a706b）4.45:1，
-- 日期、提示、表头这些小字看不清（WCAG 要求 4.5:1）；深色的 --text-3（#7a847d）4.28:1 也不够。
-- 与前端 styles/design-tokens.ts 的默认值同步：浅色 text-2 #596059、text-3 #6a706b，深色 text-3 #8a948d。
-- 只改「值还是旧默认」的内置主题；管理员改过的值不动。
--
-- 锁与耗时：site_themes 只有几行，一条 UPDATE。
-- 预检：无需。失败回滚：整个迁移一个事务，重跑即可。
SET LOCAL lock_timeout = '5s';

UPDATE site_themes
   SET tokens = jsonb_set(jsonb_set(jsonb_set(tokens,
         '{light,--text-2}', '"#596059"'),
         '{light,--text-3}', '"#6a706b"'),
         '{dark,--text-3}', '"#8a948d"'),
       updated_at = now()
 WHERE code = 'paper' AND is_builtin
   AND tokens #>> '{light,--text-2}' = '#6a706b'
   AND tokens #>> '{light,--text-3}' = '#969b96'
   AND tokens #>> '{dark,--text-3}' = '#7a847d';

-- +goose Down
SET LOCAL lock_timeout = '5s';

UPDATE site_themes
   SET tokens = jsonb_set(jsonb_set(jsonb_set(tokens,
         '{light,--text-2}', '"#6a706b"'),
         '{light,--text-3}', '"#969b96"'),
         '{dark,--text-3}', '"#7a847d"'),
       updated_at = now()
 WHERE code = 'paper' AND is_builtin
   AND tokens #>> '{light,--text-2}' = '#596059'
   AND tokens #>> '{light,--text-3}' = '#6a706b'
   AND tokens #>> '{dark,--text-3}' = '#8a948d';
