-- +goose Up
-- 内置主题「默认 · 森林绿」的 --text-3 再加深一档（设计系统 D1，2026-11-30）。属 appearance 模块。
-- 两端改成同一套颜色后，--text-3 也落在 --surface-3（分段控件底、中性标签）和各个 -soft 底上：
-- 浅色 #6a706b 在 --surface-3 上只有 4.45:1、在 --brand-soft 上 4.05:1；深色 #8a948d 在 --brand-soft 上 4.41:1，
-- 都不到 WCAG 的 4.5:1。改成浅色 #636864、深色 #8d9790，所有浅底上 ≥ 4.5:1，
-- 与前端 styles/design-tokens.ts 的 COLOR_TOKENS 同步（appearance service 的 seed 测试逐条对照）。
-- 只改「值还是旧默认」的内置主题；管理员改过的值不动，自定义主题不动。
--
-- 锁与耗时：site_themes 只有几行，一条 UPDATE。
-- 预检：无需。失败回滚：整个迁移一个事务，重跑即可。
SET LOCAL lock_timeout = '5s';

UPDATE site_themes
   SET tokens = jsonb_set(jsonb_set(tokens,
         '{light,--text-3}', '"#636864"'),
         '{dark,--text-3}', '"#8d9790"'),
       updated_at = now()
 WHERE code = 'paper' AND is_builtin
   AND tokens #>> '{light,--text-3}' = '#6a706b'
   AND tokens #>> '{dark,--text-3}' = '#8a948d';

-- +goose Down
SET LOCAL lock_timeout = '5s';

UPDATE site_themes
   SET tokens = jsonb_set(jsonb_set(tokens,
         '{light,--text-3}', '"#6a706b"'),
         '{dark,--text-3}', '"#8a948d"'),
       updated_at = now()
 WHERE code = 'paper' AND is_builtin
   AND tokens #>> '{light,--text-3}' = '#636864'
   AND tokens #>> '{dark,--text-3}' = '#8d9790';
