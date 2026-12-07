-- +goose Up
-- 预置 Claude 分流组的缺省规则加了 DOMAIN,claude.googleapis.com（settings/service/subscription_rule_groups.go 的 claudePresetRules）。
-- 渲染时用库里存的整份分流组，改代码缺省只影响没有这一行的站；00190 种过行、或管理员保存过的站要在这里补上，
-- 否则 Claude 访问这个域名会落到节点选择、可能从被排除的香港出口出去。
-- 只改 preset = claude 的组：规则里还没有这一条就追加到末尾（与代码缺省的顺序相同，00190 种的值补完后与缺省逐项相同，
-- 守卫：rule_groups_test.go 的 TestRuleGroupsSeededOnExistingSites）；已有（管理员自己加过）不重复；
-- 规则已到每组上限 500 条（MaxSubscriptionRuleGroupRules）的不加，免得管理员之后保存被校验拒绝。
-- 别的组、组名、开关、排除国家都不动；没有这一行（新装、缺省）不写行。rules 不是数组（null 等坏形状）的组跳过：
-- 类型判断放在 CASE 里，同层 AND 不保证先算它，否则 jsonb_array_length 报错会让整次升级回滚。
--
-- 锁与耗时：settings 按主键改一行，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

UPDATE settings s
   SET value = (
         SELECT jsonb_agg(
                  CASE WHEN g->>'preset' = 'claude'
                         AND CASE WHEN jsonb_typeof(g->'rules') = 'array'
                                  THEN NOT (g->'rules' ? 'DOMAIN,claude.googleapis.com') AND jsonb_array_length(g->'rules') < 500
                                  ELSE false END
                       THEN jsonb_set(g, '{rules}', (g->'rules') || '["DOMAIN,claude.googleapis.com"]'::jsonb)
                       ELSE g END
                  ORDER BY ord)
           FROM jsonb_array_elements(s.value) WITH ORDINALITY AS t(g, ord))
 WHERE s.key = 'subscription.rule_groups'
   AND CASE WHEN jsonb_typeof(s.value) = 'array' THEN EXISTS (
         SELECT 1 FROM jsonb_array_elements(s.value) AS g
          WHERE g->>'preset' = 'claude'
            AND CASE WHEN jsonb_typeof(g->'rules') = 'array'
                     THEN NOT (g->'rules' ? 'DOMAIN,claude.googleapis.com') AND jsonb_array_length(g->'rules') < 500
                     ELSE false END)
       ELSE false END;

-- +goose Down
-- 不撤：补进去的一条与管理员自己加的同一条分不开，撤了可能删掉管理员的规则；回退后的代码照常认这条域名规则，留着无害。
SELECT 1;
